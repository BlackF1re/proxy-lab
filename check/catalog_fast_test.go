package check

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCatalogWebGate(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/204":
			w.WriteHeader(204)
		case "/apple":
			fmt.Fprint(w, "<HTML><HEAD><TITLE>Success</TITLE></HEAD></HTML>")
		case "/page":
			fmt.Fprint(w, strings.Repeat("Example Domain ", 10))
		case "/stall":
			<-r.Context().Done()
		default:
			fmt.Fprint(w, strings.Repeat("Intercepted ", 10))
		}
	}))
	defer s.Close()
	c := s.Client()
	c.Timeout = 2 * time.Second
	stalled := webTarget{s.URL + "/stall", "204"}
	if _, ok := verifyWeb(context.Background(), c, []webTarget{stalled, stalled, {s.URL + "/apple", "apple"}, {s.URL + "/204", "204"}}, true, time.Second); !ok {
		t.Fatal("blocked first pair prevented fallback")
	}
	for _, tc := range []struct {
		path, kind string
		pass       bool
	}{{"/page", "page", true}, {"/bad", "page", false}, {"/204", "204", false}} {
		targets := []webTarget{{s.URL + "/stall", "204"}, {s.URL + "/204", "204"}, {s.URL + tc.path, tc.kind}}
		if !tc.pass {
			targets[0].address = s.URL + "/204"
		}
		if _, ok := verifyWeb(context.Background(), c, targets, true, 2*time.Second); ok != tc.pass {
			t.Fatal(tc, ok)
		}
	}
}
func TestShareFailureOnlyFiltersURI(t *testing.T) {
	now := time.Now()
	pool := []catalogPoolResult{{Result: Result{Proxy: map[string]any{"type": "ss", "server": "node.example.org", "port": 443}}, Expires: now.Unix() + 60, ShareFailed: true}}
	m, _ := buildCatalogManifest(&qualitySettings{}, pool, now)
	if len(m.Profiles["global"]) != 1 || m.Profiles["_share_verified"] == nil || len(m.Profiles["_share_verified"]) != 0 {
		t.Fatal(m.Profiles)
	}
}

func TestCatalogDispatchFairness(t *testing.T) {
	ctx := context.Background()
	control := &LabControl{NetworkID: "dispatch", IntervalMinutes: 15, FailureRetryMinutes: 5, FailureMaxMinutes: 60, SourceRefreshMinutes: 180, Quality: &qualitySettings{QualityWindow: 1, QualityMinPasses: 1}}
	store, err := openLabStore(t.TempDir(), control, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	c, err := openLabCatalog(store, control)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	var nodes []map[string]any
	for i := 0; i < 80; i++ {
		nodes = append(nodes, map[string]any{"server": fmt.Sprintf("node%d.example.org", i), "type": "ss", "port": 443})
	}
	if err = c.record(ctx, "source", "ok", nodes, now); err != nil {
		t.Fatal(err)
	}
	r := &catalogRuntime{catalog: c}
	jobs, err := r.claimBatch(ctx, 20, now)
	if err != nil || len(jobs) != 20 {
		t.Fatal(len(jobs), err)
	}
	if ok, err := c.confirmProbeFailure(ctx, jobs[0], now, "web_unconfirmed"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := c.completeProbe(ctx, jobs[1], true, time.Millisecond, now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err = c.startWebPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := r.claimBatch(ctx, 20, now.Add(61*time.Second))
	if err != nil || len(next) != 20 {
		t.Fatal(len(next), err)
	}
	seen := map[int64]bool{}
	for _, j := range jobs[2:] {
		seen[j.id] = true
	}
	for _, j := range next {
		if seen[j.id] {
			t.Fatal("duplicate lease")
		}
		seen[j.id] = true
	}
	if !seen[jobs[0].id] || !seen[jobs[1].id] {
		t.Fatal("confirmation or recheck starved")
	}
}
