package check

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type discoveryStub func(*http.Request) (*http.Response, error)

func (f discoveryStub) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		calls  int
		reason string
	}{
		{"silent", 2, "web_unreachable"}, {"dns", 1, "web_unconfirmed"}, {"response", 2, "web_unconfirmed"}, {"cancel", 1, "web_unconfirmed"}, {"same", 1, "web_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			targets := catalogPages()
			if tc.name == "same" {
				targets[1] = targets[0]
			}
			calls := 0
			c := &http.Client{Timeout: time.Second, Transport: discoveryStub(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.name == "cancel" {
					cancel()
				}
				if tc.name == "dns" {
					return nil, &net.DNSError{Err: "timeout", IsTimeout: true}
				}
				if tc.name == "response" && calls == 2 {
					return &http.Response{StatusCode: 403, Body: http.NoBody, Header: make(http.Header), Request: r}, nil
				}
				return nil, io.EOF
			})}
			_, ok, reason := discoverWeb(ctx, c, targets, time.Second)
			if ok || reason != tc.reason || calls != tc.calls {
				t.Fatal(ok, reason, calls)
			}
		})
	}
}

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
	for _, tc := range []struct {
		path, kind string
		want       bool
	}{{"/page", "page", true}, {"/bad", "page", false}, {"/204", "204", false}} {
		if _, ok := verifyWebMode(context.Background(), c, []webTarget{{s.URL + tc.path, tc.kind}}, true, time.Second, true); ok != tc.want {
			t.Fatal(tc)
		}
	}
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
	base := t.TempDir()
	store, err := openLabStore(base, control, "test")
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
	reader, err := readCatalog(base, control)
	if err != nil || reader == nil {
		t.Fatal(err)
	}
	c.reader = reader.db
	defer c.reader.Close()
	tx, err := c.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE catalog_jobs SET class=1"); err != nil {
		t.Fatal(err)
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var count int
	if err = c.readDB().QueryRowContext(readCtx, "SELECT count(*) FROM catalog_jobs WHERE class=0").Scan(&count); err != nil || count != 80 {
		t.Fatal(count, err)
	}
	tx.Rollback()
	r := &catalogRuntime{catalog: c}
	jobs, err := r.claimBatch(ctx, 20, now)
	if err != nil || len(jobs) != 20 {
		t.Fatal(len(jobs), err)
	}
	for i := 0; i < 2; i++ {
		ok, e := c.completeProbe(ctx, jobs[2], false, 0, now, "web_unreachable")
		if e != nil || ok != (i == 0) {
			t.Fatal("first miss lease", ok, e)
		}
	}
	if e := c.db.QueryRow("SELECT count(*) FROM catalog_observations WHERE config_id=? AND reason='web_unreachable'", jobs[2].id).Scan(&count); e != nil || count != 1 {
		t.Fatal(count, e)
	}
	// A reader may see the same candidates before another writer reserves them.
	stale := []probeCandidate{{job: jobs[0]}, {job: jobs[1]}}
	if taken, e := c.reserveCandidates(ctx, c.jobScope(), stale, now); e != nil || len(taken) != 0 {
		t.Fatal("stole active lease", taken, e)
	}
	if ok, err := c.confirmProbeFailure(ctx, jobs[0], now, "web_unconfirmed"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := c.completeProbe(ctx, jobs[1], true, time.Millisecond, now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if taken, e := c.reserveCandidates(ctx, c.jobScope(), stale, now.Add(2*time.Minute)); e != nil || len(taken) != 0 {
		t.Fatal("leased rescheduled snapshot", taken, e)
	}
	if pool, e := c.publicationPool(ctx, now); e != nil || len(pool) != 1 {
		t.Fatal(len(pool), e)
	}
	if err = c.startWebPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if pool, e := c.publicationPool(ctx, now); e != nil || len(pool) != 0 {
		t.Fatal(len(pool), e)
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

func TestDBCeiling(t *testing.T) {
	if nextDBCeiling(0, 128, 5000, 0) != 96 || nextDBCeiling(96, 128, 100, 24) != 72 || nextDBCeiling(72, 128, 100, 0) != 76 || nextDBCeiling(4, 128, 5000, 0) != 4 || nextDBCeiling(1, 1, 5000, 0) != 1 {
		t.Fatal("database pressure or recovery")
	}
}

func TestExpiryWindowAdvances(t *testing.T) {
	ctx := context.Background()
	control := &LabControl{NetworkID: "expiry", IntervalMinutes: 15, FailureRetryMinutes: 5, FailureMaxMinutes: 60, SourceRefreshMinutes: 180, Quality: &qualitySettings{QualityWindow: 1, QualityMinPasses: 1}}
	store, err := openLabStore(t.TempDir(), control, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	c, err := openLabCatalog(store, control)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	nodes := make([]map[string]any, 513)
	for i := range nodes {
		nodes[i] = map[string]any{"server": fmt.Sprintf("n%d.example.org", i), "type": "ss", "port": 443}
	}
	if err = c.record(ctx, "source", "partial", nodes, now); err != nil {
		t.Fatal(err)
	}
	if _, err = c.db.Exec("UPDATE catalog_partial_seen SET seen=1 WHERE config_id=(SELECT max(config_id) FROM catalog_partial_seen)"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{513, 512} {
		if err = c.maintain(ctx, now); err != nil {
			t.Fatal(err)
		}
		var n int
		if err = c.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&n); err != nil || n != want {
			t.Fatal(n, want, err)
		}
	}
}
