package proxies

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"time"

	"github.com/metacubex/mihomo/component/resolver"
)

var errLabPrivate = errors.New("lab destination is private or reserved")
var labReserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func LabTrustedNetwork() bool {
	return os.Getenv("SUB_CHECK_TRUST_PRIVATE_NETWORK") == "1"
}

func labPublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range labReserved {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

type LabPublicDialer struct {
	Timeout   time.Duration
	MihomoDNS bool
}

func (d LabPublicDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
		ips = append(ips, literal)
	} else if d.MihomoDNS {
		ips, err = resolver.LookupIP(ctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: d.Timeout}
	last := errLabPrivate
	for _, ip := range ips {
		if !labPublicAddress(ip) {
			continue
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

func (d LabPublicDialer) ListenPacket(ctx context.Context, network, address string, remote netip.AddrPort) (net.PacketConn, error) {
	if remote.IsValid() && !labPublicAddress(remote.Addr()) {
		return nil, errLabPrivate
	}
	conn, err := (&net.ListenConfig{}).ListenPacket(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return labPacketConn{conn}, nil
}

type labPacketConn struct{ net.PacketConn }

func (c labPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	peer, ok := addr.(*net.UDPAddr)
	if !ok || !labPublicAddress(peer.AddrPort().Addr()) {
		return 0, errLabPrivate
	}
	return c.PacketConn.WriteTo(p, addr)
}
