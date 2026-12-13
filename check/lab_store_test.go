package check

import (
	"testing"
	"time"
)

func TestLabStoreRecovery(t *testing.T) {
	dir := t.TempDir()
	c := &LabControl{NetworkID: "test", FailureRetryMinutes: 60, FailureMaxMinutes: 240}
	s, e := openLabStore(dir, c, "run-a")
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	p := map[string]any{"type": "vless", "server": "example.com"}
	if e = s.probe("a", p, "timeout", now); e != nil {
		t.Fatal(e)
	}
	if e = s.probe("b", p, "", now); e != nil {
		t.Fatal(e)
	}
	if e = s.quality("b", qualityOutcome{stage: "passed", large: 25}); e != nil {
		t.Fatal(e)
	}
	s.close()
	s, e = openLabStore(dir, c, "run-b")
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	if due, known, e := s.due("a", now.Add(time.Minute)); e != nil || due || !known {
		t.Fatalf("failure not deferred: %v %v %v", due, known, e)
	}
	if due, _, _ := s.due("a", now.Add(61*time.Minute)); !due {
		t.Fatal("failure never retried")
	}
	if due, _, _ := s.due("b", now); !due {
		t.Fatal("alive incorrectly deferred")
	}
	if e = s.probe("a", p, "timeout", now.Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	if due, _, _ := s.due("a", now.Add(121*time.Minute)); due {
		t.Fatal("backoff not increased")
	}
	if retryDelay(60, 240, 99) != 4*time.Hour {
		t.Fatal("backoff not capped")
	}
	stats, e := ReadLabDBStats(dir, c)
	if e != nil || stats.Known != 2 || stats.Observations != 3 || stats.QualityObservations != 1 {
		t.Fatalf("%+v %v", stats, e)
	}
}
