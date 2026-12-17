package app

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNodeSelectionPersistence(t *testing.T) {
	dir := t.TempDir()
	app := &App{configPath: filepath.Join(dir, "config.yaml")}
	a := strings.Repeat("a", 64)
	b := strings.Repeat("b", 64)
	if err := app.writeSelectedNodeIDsLocked([]string{b, a, a}); err != nil {
		t.Fatal(err)
	}
	got, err := app.readSelectedNodeIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("unexpected saved selection: %#v", got)
	}
	if app.selectedNodeDigest() == "" || app.selectedNodeDigest() != selectedIDsDigest([]string{a, b}) {
		t.Fatal("selection digest is not stable")
	}
}

func TestNormalizeSelectedIDsRejectsInvalidHashes(t *testing.T) {
	if _, err := normalizeSelectedIDs([]string{"not-a-config-id"}); err == nil {
		t.Fatal("expected invalid ID error")
	}
	if _, err := normalizeSelectedIDs(make([]string, maxSelectedNodes+1)); err == nil {
		t.Fatal("expected selection limit error")
	}
}
