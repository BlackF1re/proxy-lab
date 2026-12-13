package proxies

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestManagedSourceNetworkBlocksLocalDestinations(t *testing.T) {
	t.Setenv("SUB_CHECK_TRUST_PRIVATE_NETWORK", "")
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("private source received a request")
	}))
	defer srv.Close()
	ctx := WithLabSourceTransport(context.Background(), true)
	if _, err := getSubscription(ctx, srv.URL); !errors.Is(err, errLabPrivate) {
		t.Fatalf("expected network policy rejection, got %v", err)
	}
	for _, raw := range []string{"169.254.169.254", "100.64.0.1", "192.168.0.1", "::ffff:10.0.0.1", "fc00::1", "64:ff9b::a00:1"} {
		if labPublicAddress(netip.MustParseAddr(raw)) {
			t.Errorf("accepted reserved IP %s", raw)
		}
	}
	if !labPublicAddress(netip.MustParseAddr("2606:4700::1111")) || !labPublicAddress(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public destinations were rejected")
	}
}
