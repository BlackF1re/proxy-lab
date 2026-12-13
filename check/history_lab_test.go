package check

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

func TestImportPreviousFailures(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	p := map[string]any{"server": "example.org", "port": 443, "type": "vless"}
	q := map[string]any{"server": "example.net", "port": 443, "type": "vless"}
	pid, qid := proxyutils.ConfigID(p), proxyutils.ConfigID(q)
	status := map[string]any{"finished": now, "unique": 2, "checked": 2, "alive": 1, "state": "incomplete", "unidentified": 1}
	b, _ := json.Marshal(status)
	if err := os.WriteFile(filepath.Join(dir, "status.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "nodes.csv"))
	if err != nil {
		t.Fatal(err)
	}
	w := csv.NewWriter(f)
	if err := w.WriteAll([][]string{
		{"\ufeffconfig_id", "protocol", "transport", "server", "port", "checked", "alive", "reason"},
		{pid, "vless", "", "example.org", "443", "true", "false", "timeout"},
		{qid, "vless", "", "example.net", "443", "true", "true", ""},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	failed, err := loadPreviousFailures(dir, now)
	if err != nil || len(failed) != 1 {
		t.Fatalf("import: %v %v", failed, err)
	}
	a := &sourceAudit{previousFailures: failed, nodes: map[string]*auditNode{}, sources: map[string]*auditSource{}}
	a.add(p)
	a.add(q)
	if !a.deferPreviousFailure(p) || a.deferPreviousFailure(q) {
		t.Fatal("incorrect deferral")
	}
	if a.nodes[pid].checked || a.nodes[pid].alive || a.nodes[pid].reason != "deferred_previous_failure" {
		t.Fatal("deferral must not be a fresh probe")
	}
	expired, err := loadPreviousFailures(dir, now.Add(25*time.Hour))
	if err != nil || len(expired) != 0 {
		t.Fatalf("expired: %v %v", expired, err)
	}
}
