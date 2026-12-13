package proxies

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestSubscriptionRejectsUntrustedTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("proxies: []"))
	}))
	defer srv.Close()
	c := config.GlobalConfig
	oldRetry, oldDNS := c.SubUrlsReTry, c.DNS.Enable
	c.SubUrlsReTry, c.DNS.Enable = 1, false
	defer func() { c.SubUrlsReTry, c.DNS.Enable = oldRetry, oldDNS }()
	if _, err := GetDateFromSubs(srv.URL); err == nil {
		t.Fatal("untrusted TLS certificate accepted")
	}
}
