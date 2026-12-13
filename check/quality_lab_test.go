package check

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
)

type qualityProbeTransport func(*http.Request) (*http.Response, error)

func (probe qualityProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return probe(r)
}

func TestQualityAvailabilityFallback(t *testing.T) {
	var requests []string
	fallbackStatus := http.StatusNoContent
	client := &http.Client{Transport: qualityProbeTransport(func(r *http.Request) (*http.Response, error) {
		target := r.URL.String()
		requests = append(requests, target)
		status := http.StatusServiceUnavailable
		if target == qualityAvailabilityFallback {
			status = fallbackStatus
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	const customURL = "https://example.org/check"
	for _, tt := range []struct {
		name, primary, preferred, want string
		requests                       []string
	}{
		{"fallback", config.DefaultAliveTestURL, "", qualityAvailabilityFallback, []string{config.DefaultAliveTestURL, qualityAvailabilityFallback}},
		{"repeat working host", config.DefaultAliveTestURL, qualityAvailabilityFallback, qualityAvailabilityFallback, []string{qualityAvailabilityFallback}},
		{"custom endpoint", customURL, "", "", []string{customURL}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests = nil
			got, _, err := qualityAvailability(t.Context(), client, tt.primary, tt.preferred)
			if got != tt.want || (err == nil) != (tt.want != "") || !slices.Equal(requests, tt.requests) {
				t.Fatalf("target = %q, err = %v, requests = %v", got, err, requests)
			}
		})
	}
	fallbackStatus = http.StatusOK
	if got, _, err := qualityAvailability(t.Context(), client, config.DefaultAliveTestURL, ""); err == nil || got != "" {
		t.Fatal("fallback accepted a response other than HTTP 204")
	}
}

func TestQualityContentQuorum(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unavailable" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("expected content"))
	}))
	defer server.Close()
	targets := []qualityTarget{
		{URL: server.URL + "/unavailable", Marker: "expected", MinBytes: 10},
		{URL: server.URL + "/first", Marker: "expected", MinBytes: 10},
		{URL: server.URL + "/second", Marker: "expected", MinBytes: 10},
	}
	probe := func(target qualityTarget) error {
		return qualityContent(server.Client(), target, time.Second)
	}
	tests := []struct {
		name      string
		required  int
		passed    bool
		attempted int
	}{
		{name: "tolerates one outage", required: 2, passed: true, attempted: 3},
		{name: "legacy requires all", attempted: 1},
		{name: "explicitly requires all", required: 3, attempted: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &qualitySettings{Targets: targets, MinContentPasses: tt.required}
			var outcome qualityOutcome
			if passed := checkQualityTargets(t.Context(), q, &outcome, probe); passed != tt.passed {
				t.Fatalf("passed = %t, want %t", passed, tt.passed)
			}
			if len(outcome.targets) != tt.attempted || outcome.targets[0].Reason != "http_response" {
				t.Fatalf("unexpected target diagnostics: %+v", outcome.targets)
			}
			if tt.passed && (outcome.content != 2 || outcome.failure != "") {
				t.Fatalf("unexpected successful outcome: %+v", outcome)
			}
		})
	}
}

func TestRecordQualityReleasesLockAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	audit := &sourceAudit{ctx: ctx, qualityResults: make(map[string]qualityOutcome)}
	cancel()
	audit.recordQuality("candidate", qualityOutcome{stage: "content_failed"})
	if !audit.mu.TryLock() {
		t.Fatal("recordQuality retained the lock after cancellation")
	}
	audit.mu.Unlock()
}

func TestQualityRejectsFalsePositive(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/204":
			w.WriteHeader(204)
		case "/bad":
			w.Write([]byte("fake HTTP 200"))
		case "/good":
			w.Write([]byte("expected content"))
		case "/redirect":
			http.Redirect(w, r, "/good", 302)
		case "/short":
			w.Write([]byte("short"))
		}
	}))
	defer s.Close()
	c := s.Client()
	c.Timeout = time.Second
	if quality204(c, s.URL+"/204") != nil || quality204(c, s.URL+"/bad") == nil {
		t.Fatal("strict 204 failed")
	}
	h := sha256.Sum256([]byte("expected content"))
	g := qualityTarget{URL: s.URL + "/good", Marker: "expected", SHA256: hex.EncodeToString(h[:]), MinBytes: 10}
	if e := qualityContent(c, g, time.Second); e != nil {
		t.Fatal(e)
	}
	g.URL = s.URL + "/bad"
	if qualityContent(c, g, time.Second) == nil {
		t.Fatal("accepted wrong body")
	}
	g.URL = s.URL + "/redirect"
	if qualityContent(c, g, time.Second) == nil {
		t.Fatal("accepted redirect")
	}
	g.URL = s.URL + "/good"
	g.SHA256 = hex.EncodeToString(make([]byte, 32))
	if qualityContent(c, g, time.Second) == nil {
		t.Fatal("accepted wrong hash")
	}
	if _, e := qualitySpeedDetailed(c, s.URL+"/short", 1<<20, time.Second); e == nil {
		t.Fatal("accepted partial speed payload")
	}
	if v, e := qualitySpeedDetailed(c, s.URL+"/short", 5, time.Second); e != nil || v.BodyMbps <= 0 {
		t.Fatalf("valid speed: %v %v", v, e)
	}
}
func TestQualityLocalInput(t *testing.T) {
	f := filepath.Join(t.TempDir(), "all.yaml")
	if e := os.WriteFile(f, []byte("proxies:\n- name: x\n  server: example.com\n  port: 443\n  type: vless\n"), 0600); e != nil {
		t.Fatal(e)
	}
	p, e := loadQualityInput(f)
	if e != nil || len(p) != 1 || p[0]["sub_url"] != "local:quality-input" {
		t.Fatalf("%v %v", p, e)
	}
}

func TestSummarizeThroughput(t *testing.T) {
	if got := summarizeThroughput(nil)["count"]; got != 0 {
		t.Fatalf("empty count: %v", got)
	}
	got := summarizeThroughput([]float64{30, 10, 20})
	if got["count"] != 3 || got["median"] != float64(20) || got["min"] != float64(10) || got["max"] != float64(30) || got["p90"] != float64(28) {
		t.Fatalf("summary: %v", got)
	}
}
