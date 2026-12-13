package proxies

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// GetProxyCountry measures the address seen by an HTTPS endpoint reached
// through the same proxy as the liveness check.
func GetProxyCountry(httpClient *http.Client) (country, ip string) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	primaryCtx, stopPrimary := context.WithTimeout(ctx, 3*time.Second)
	body := readGeo(primaryCtx, &client, "https://ifconfig.co/json")
	stopPrimary()
	var geo struct {
		IP      string `json:"ip"`
		Country string `json:"country_iso"`
	}
	var observedIP string
	if json.Unmarshal(body, &geo) == nil {
		country, ip := normalizeGeo(geo.Country, geo.IP)
		if country != "" {
			return country, ip
		}
		observedIP = ip
	}

	// The default liveness probe uses this host, which many public nodes can reach.
	body = readGeo(ctx, &client, "https://cp.cloudflare.com/cdn-cgi/trace")
	for line := range strings.SplitSeq(string(body), "\n") {
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "ip":
			ip = value
		case "loc":
			country = value
		}
	}
	country, ip = normalizeGeo(country, ip)
	if ip == "" {
		ip = observedIP
	}
	return country, ip
}

func readGeo(ctx context.Context, client *http.Client, endpoint string) []byte {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	const limit = 4096
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil
	}
	return body
}

func normalizeGeo(country, ip string) (string, string) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil || addr.Zone() != "" {
		return "", ""
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return "", ""
	}
	country = strings.ToUpper(strings.TrimSpace(country))
	if len(country) != 2 || country[0] < 'A' || country[0] > 'Z' ||
		country[1] < 'A' || country[1] > 'Z' || country == "XX" {
		return "", addr.String()
	}
	return country, addr.String()
}
