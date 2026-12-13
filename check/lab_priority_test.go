package check

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLabPriorityOrder(t *testing.T) {
	if got := labPriorityOrder([]int{3, 1, 0, 2}, []uint8{1, 0, 2, 2}); !reflect.DeepEqual(got, []int{3, 2, 0, 1}) {
		t.Fatal(got)
	}
}
func TestLabHistoricalProvenance(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, "sources.csv"), []byte("source_id,url,status\ns1,https://example.com,ok\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "memberships.csv"), []byte("config_id,source_id\na,s1\n"), 0600); e != nil {
		t.Fatal(e)
	}
	local := sourceID("local:quality-input")
	a := &sourceAudit{nodes: map[string]*auditNode{"a": {sources: map[string]struct{}{local: {}}}, "b": {sources: map[string]struct{}{local: {}}}}, sources: map[string]*auditSource{}}
	if e := a.restoreProvenance(dir); e != nil {
		t.Fatal(e)
	}
	if _, ok := a.nodes["a"].sources["s1"]; !ok || len(a.nodes["a"].sources) != 1 || a.sources["s1"].status != "historical_attribution" {
		t.Fatal("bad historical source")
	}
	if _, ok := a.nodes["b"].sources[local]; !ok {
		t.Fatal("unmatched node lost its source")
	}
}
