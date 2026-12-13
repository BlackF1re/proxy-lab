package proxies

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type geoTransport func(*http.Request) (*http.Response, error)

func (transport geoTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestGetProxyCountryFallback(t *testing.T) {
	for _, test := range []struct {
		name, primary, trace, country, ip string
		status                            int
	}{
		{"primary", `{"ip":"1.1.1.1","country_iso":"FI"}`, "", "FI", "1.1.1.1", http.StatusOK},
		{"forbidden", "denied", "ip=8.8.8.8\nloc=EE\n", "EE", "8.8.8.8", http.StatusForbidden},
		{"unknown country", `{"ip":"1.1.1.1","country_iso":"XX"}`, "ip=8.8.8.8\nloc=NL\n", "NL", "8.8.8.8", http.StatusOK},
		{"observed IP", `{"ip":"1.1.1.1"}`, "ip=127.0.0.1\nloc=FI\n", "", "1.1.1.1", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			var paths []string
			client := &http.Client{Transport: geoTransport(func(req *http.Request) (*http.Response, error) {
				paths = append(paths, req.URL.String())
				body, status := test.primary, test.status
				if len(paths) > 1 {
					body, status = test.trace, http.StatusOK
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			country, ip := GetProxyCountry(client)
			if country != test.country || ip != test.ip {
				t.Fatalf("got (%q, %q), want (%q, %q)", country, ip, test.country, test.ip)
			}
			wantPaths := []string{"https://ifconfig.co/json"}
			if test.trace != "" {
				wantPaths = append(wantPaths, "https://cp.cloudflare.com/cdn-cgi/trace")
			}
			if strings.Join(paths, ",") != strings.Join(wantPaths, ",") {
				t.Fatalf("got paths %v, want %v", paths, wantPaths)
			}
		})
	}
}
