package proxies

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestShareURIVLESSReality(t *testing.T) {
	node := map[string]any{
		"name":"Finland 1", "type":"vless", "server":"example.org", "port":443,
		"uuid":"11111111-2222-3333-4444-555555555555", "network":"tcp", "tls":true,
		"servername":"www.example.org", "client-fingerprint":"chrome",
		"flow":"xtls-rprx-vision", "reality-opts":map[string]any{"public-key":"pub", "short-id":"abcd"},
	}
	got, err := ShareURI(node)
	if err != nil { t.Fatal(err) }
	u, err := url.Parse(got)
	if err != nil { t.Fatal(err) }
	if u.Scheme!="vless" || u.User.Username()!=node["uuid"] || u.Query().Get("security")!="reality" ||
		u.Query().Get("pbk")!="pub" || u.Query().Get("sid")!="abcd" || u.Query().Get("sni")!="www.example.org" {
		t.Fatalf("unexpected link: %s", got)
	}
}

func TestShareURIVMess(t *testing.T) {
	got, err := ShareURI(map[string]any{
		"type":"vmess", "server":"example.org", "port":443, "uuid":"id", "network":"ws",
		"ws-opts":map[string]any{"path":"/vpn", "headers":map[string]any{"Host":"cdn.example.org"}}, "tls":true,
	})
	if err != nil { t.Fatal(err) }
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got,"vmess://"))
	if err != nil { t.Fatal(err) }
	var data map[string]string
	if json.Unmarshal(raw,&data)!=nil || data["net"]!="ws" || data["path"]!="/vpn" || data["host"]!="cdn.example.org" || data["tls"]!="tls" {
		t.Fatalf("bad VMess link: %s", got)
	}
}

func TestShareURIOtherProtocols(t *testing.T) {
	cases:=[]struct{name string;node map[string]any;prefix string}{
		{"ss",map[string]any{"type":"ss","server":"example.org","port":443,"cipher":"aes-128-gcm","password":"secret"},"ss://"},
		{"trojan",map[string]any{"type":"trojan","server":"example.org","port":443,"password":"secret","tls":true},"trojan://"},
		{"socks",map[string]any{"type":"socks5","server":"example.org","port":1080,"username":"u","password":"p"},"socks://"},
		{"hy2",map[string]any{"type":"hysteria2","server":"example.org","port":443,"password":"secret"},"hysteria2://"},
	}
	for _,tc:=range cases {
		t.Run(tc.name,func(t *testing.T){
			got,err:=ShareURI(tc.node)
			if err!=nil||!strings.HasPrefix(got,tc.prefix){t.Fatalf("%s %v",got,err)}
			parsed,err:=url.Parse(got);if err!=nil{t.Fatal(err)}
			switch tc.name {
			case "ss":
				auth,err:=base64.StdEncoding.DecodeString(parsed.User.Username())
				if err!=nil||string(auth)!="aes-128-gcm:secret"{t.Fatalf("invalid Shadowsocks auth: %q (%v)",auth,err)}
			case "socks":
				user,_:=parsed.User.Username();password,_:=parsed.User.Password()
				if user!="u"||password!="p"{t.Fatalf("invalid SOCKS credentials: %q / %q",user,password)}
			}
		})
	}
}

func TestShareURIWireGuard(t *testing.T) {
	got, err := ShareURI(map[string]any{
		"type":"wireguard", "server":"example.org", "port":51820,
		"private-key":"private", "public-key":"peer", "ip":"10.0.0.2/32",
		"mtu":1420, "reserved":[]any{1,22,33},
	})
	if err != nil { t.Fatal(err) }
	u, err := url.Parse(got)
	if err != nil { t.Fatal(err) }
	if u.Scheme!="wireguard" || u.User.Username()!="private" ||
		u.Query().Get("publickey")!="peer" || u.Query().Get("address")!="10.0.0.2/32" ||
		u.Query().Get("mtu")!="1420" || u.Query().Get("reserved")!="1,22,33" {
		t.Fatalf("unexpected WireGuard link: %s", got)
	}
}
