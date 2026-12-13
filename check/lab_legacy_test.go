package check

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLegacyImport(t *testing.T) {
	dir := t.TempDir()
	c := &LabControl{NetworkID: "test", FailureRetryMinutes: 60, FailureMaxMinutes: 1440}
	s, e := openLabStore(dir, c, "run-test")
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	now := time.Now()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	sid := strings.Repeat("c", 24)
	status, _ := json.Marshal(map[string]any{"finished": now.Add(-time.Hour), "unique": 2, "checked": 2, "alive": 1, "sources": 1})
	for name, data := range map[string]string{
		"status.json":     string(status),
		"nodes.csv":       "config_id,protocol,transport,server,port,checked,alive,reason,latency_ms,speed_KiB_s,speed_measured,fast,source_count\n" + a + ",vless,,example.com,443,true,false,timeout,,,false,false,1\n" + b + ",vless,,example.net,443,true,true,,100,,false,false,1\n",
		"sources.csv":     "source_id,url,status,parsed,unique,checked,alive,alive_percent,speed_measured,fast,exclusive_alive,exclusive_fast\n" + sid + ",https://example.com,ok,2,2,2,1,50,0,0,1,0\n",
		"memberships.csv": "config_id,source_id\n" + a + "," + sid + "\n" + b + "," + sid + "\n",
	} {
		if e = os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e = s.importLegacy(dir, now); e != nil {
		t.Fatal(e)
	}
	if e = s.importLegacy(dir, now); e != nil {
		t.Fatal("repeat", e)
	}
	if due, known, _, e := s.classify(a, now); e != nil || due || !known {
		t.Fatalf("old fail: %v %v %v", due, known, e)
	}
	if due, _, _, e := s.classify(a, now.Add(25*time.Hour)); e != nil || !due {
		t.Fatal("old failure must expire")
	}
	if due, _, p, e := s.classify(b, now); e != nil || !due || p != 1 {
		t.Fatal("old success must be rechecked")
	}
	if e = s.probe(a, map[string]any{"server": "example.com"}, "", now); e != nil {
		t.Fatal(e)
	}
	if due, _, _, e := s.classify(a, now); e != nil || !due {
		t.Fatal("fresh result must override imported hint")
	}
	x, e := ReadLabDBStats(dir, c)
	if e != nil || x.Historical != 2 || x.HistoricalAlive != 1 || x.Known != 1 || x.Observations != 1 {
		t.Fatalf("%+v %v", x, e)
	}
}
