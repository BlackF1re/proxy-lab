package check

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestLabRestoresOnlyCompletedCandidates(t *testing.T) {
	base := t.TempDir()
	t.Setenv("SUB_CHECK_AUDIT_DIR", base)
	t.Setenv("SUB_CHECK_CONTROL_FILE", filepath.Join(base, "settings.json"))
	t.Setenv("SUB_CHECK_QUALITY_FILE", "")
	t.Setenv("SUB_CHECK_HISTORY_DIR", "")
	t.Setenv("SUB_CHECK_IMPORT_DIR", "")
	resetLabProgress()
	t.Cleanup(resetLabProgress)
	a, err := newSourceAudit(base)
	if err != nil {
		t.Fatal(err)
	}
	q, err := newCandidateSpool(a)
	if err != nil {
		t.Fatal(err)
	}
	candidates := []map[string]any{
		{"name": "failed", "type": "http", "server": "example.com", "port": 1},
		{"name": "done", "type": "http", "server": "example.com", "port": 2},
		{"name": "unfinished", "type": "http", "server": "example.com", "port": 3},
	}
	if err = q.add(t.Context(), candidates); err != nil {
		t.Fatal(err)
	}
	if err = a.saveQueue(q); err != nil {
		t.Fatal(err)
	}
	a.probe(candidates[0], "timeout")
	a.probe(candidates[1], "", 250*time.Millisecond)
	a.probe(candidates[2], "")
	if err = a.checkpointResult(q.records[1].ID, Result{Proxy: candidates[1], Latency: 250 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	q.close()
	a.store.close()

	b, err := newSourceAudit(base)
	if err != nil {
		t.Fatal(err)
	}
	if b.dir != a.dir || !HasPendingLabRun() {
		t.Fatalf("run was not recovered: got %s, want %s", b.dir, a.dir)
	}
	r, err := newCandidateSpool(b)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.loadQueue(r); err != nil {
		t.Fatal(err)
	}
	stats := &RoundStats{audit: b}
	done, err := b.restoreResults(r, stats)
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 2 || done[0] != nil || done[1] == nil || done[1].Proxy["name"] != "done" ||
		stats.Failures["timeout"] != 1 || b.nodes[r.records[1].ID].latency != 250 {
		t.Fatalf("unexpected restored results: %+v, failures %+v", done, stats.Failures)
	}
	checker := &ProxyChecker{stats: stats, resumed: done, recordIDs: r.records}
	tasks := make(chan aliveTask, len(candidates))
	shuffle := config.GlobalConfig.ShuffleTestOrder
	config.GlobalConfig.ShuffleTestOrder = false
	defer func() { config.GlobalConfig.ShuffleTestOrder = shuffle }()
	if err = checker.pipelineDispatch(context.Background(), len(candidates), r.read, tasks, r.priorities); err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || (<-tasks).idx != 2 {
		t.Fatal("only the unfinished candidate should be dispatched")
	}
	r.close()
	b.store.close()
	if err = FinishLabCheckpoint(b.dir); err != nil {
		t.Fatal(err)
	}
	if HasPendingLabRun() {
		t.Fatal("finished run still pending")
	}
	for _, file := range []string{"queue.bin", "queue.gob"} {
		if _, err = os.Stat(filepath.Join(b.dir, file)); !os.IsNotExist(err) {
			t.Fatalf("checkpoint file %s was not removed: %v", file, err)
		}
	}
}
