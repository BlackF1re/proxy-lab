package check

import (
	"context"
	"testing"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

func TestCandidateSpoolPreservesIdentityAndOrder(t *testing.T) {
	ctx := context.Background()
	spool, err := newCandidateSpool()
	if err != nil {
		t.Fatal(err)
	}
	defer spool.close()

	original := map[string]any{
		"name": "one", "type": "vless", "server": "test.example", "port": 443,
		"tls": true, "sub_url": "first",
		"ws-opts": map[string]any{"headers": map[string]string{"User-Agent": "Mozilla/5.0"}},
	}
	duplicate := map[string]any{
		"name": "two", "type": "vless", "server": "test.example", "port": 443,
		"tls": true, "sub_url": "second",
		"ws-opts": map[string]any{"headers": map[string]string{"User-Agent": "Mozilla/5.0"}},
	}
	distinct := map[string]any{"name": "three", "type": "ss", "server": "test.example", "port": 8443}
	if err := spool.add(ctx, []map[string]any{original}); err != nil {
		t.Fatal(err)
	}
	if err := spool.add(ctx, []map[string]any{duplicate, distinct}); err != nil {
		t.Fatal(err)
	}
	if spool.total != 3 || len(spool.records) != 2 || spool.totals["first"] != 1 || spool.totals["second"] != 0 {
		t.Fatalf("queue counts = %d/%d, sources = %v", spool.total, len(spool.records), spool.totals)
	}
	for i, want := range []map[string]any{original, distinct} {
		got, err := spool.read(i)
		if err != nil {
			t.Fatal(err)
		}
		if got["name"] != want["name"] || got["port"] != want["port"] || proxyutils.ConfigID(got) != proxyutils.ConfigID(want) {
			t.Errorf("queue record %d = %v, want %v", i, got, want)
		}
	}
}
