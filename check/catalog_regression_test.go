package check

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSlowHeadersLeaveTimeForConfirmation(t *testing.T) {
	calls := 0
	c := &http.Client{Transport: qualityProbeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		var end int64
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=0-%d", &end); err != nil || end >= 10<<20 {
			t.Fatal(r.Header)
		}
		h := http.Header{}
		h.Set("Content-Range", fmt.Sprintf("bytes 0-%d/10485760", end))
		return &http.Response{StatusCode: 206, Header: h, ContentLength: end + 1, Body: io.NopCloser(io.LimitReader(speedBody{}, end+1))}, nil
	})}
	a := sourceAudit{ctx: t.Context(), catalogWeb: true}
	var o qualityOutcome
	for _, size := range []int64{1024, 16 << 20} {
		m, e := a.measureSpeed(c, fmt.Sprintf("https://speed.cloudflare.com/__down?bytes=%d", size), size, time.Second, &o)
		if e != nil || m.Bytes != size || o.speedFallback != "header_timeout" {
			t.Fatal(e, m, o.speedFallback)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
}
func TestCatalogEgressFormats(t *testing.T) {
	for _, v := range []struct{ provider, body, country string }{
		{"www-trace", "ip=8.8.8.8\nloc=NL\n", "NL"},
		{"ipwho", `{"ip":"8.8.8.8","success":true,"country_code":"FI"}`, "FI"},
		{"ipwho", `{"ip":"8.8.8.8","success":false,"country_code":"FI"}`, ""},
		{"ipinfo", `{"ip":"8.8.8.8","country":"SE"}`, "SE"},
		{"ipinfo", `{"ip":"127.0.0.1","country":"SE"}`, ""},
	} {
		c := &http.Client{Transport: qualityProbeTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, ContentLength: int64(len(v.body)), Body: io.NopCloser(strings.NewReader(v.body))}, nil
		})}
		if got := readEgress(t.Context(), c, v.provider); got.Country != v.country {
			t.Fatal(v, got)
		}
	}
}
func TestCatalogDBPressureWindows(t *testing.T) {
	r := new(catalogRuntime)
	r.dbLimit.Store(16)
	if r.dbCeiling(128, 5000, 0) < 16 || r.dbCeiling(128, 5000, 4) != 16 || r.dbCeiling(128, 5000, 4) >= 16 || r.dbCeiling(128, 0, 24) >= 16 {
		t.Fatal("unexpected pressure response")
	}
}
func TestCatalogNumberRoundTrip(t *testing.T) {
	raw, _, err := catalogConfig(map[string]any{"server": "example.org", "port": 443, "opts": map[string]any{"id": int64(9007199254740993)}})
	var node map[string]any
	if err != nil || decodeCatalogConfig(raw, &node) != nil || node["port"] != 443 || fmt.Sprint(node["opts"].(map[string]any)["id"]) != "9007199254740993" {
		t.Fatal(err, node)
	}
}
