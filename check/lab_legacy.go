package check

import (
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The r8 audit predates strict HTTP 204. Preserve its metadata separately;
// never count its observations as contemporary strict quality measurements.
func (s *labStore) legacyClassify(id string, now time.Time) (bool, bool, uint8, error) {
	var alive int
	var finished int64
	e := s.db.QueryRow("SELECT n.alive,i.finished FROM legacy_nodes n JOIN legacy_imports i ON i.scope=n.scope WHERE n.scope=? AND n.id=?", s.scope, id).Scan(&alive, &finished)
	if e == sql.ErrNoRows {
		return true, false, 0, nil
	}
	if e != nil {
		return true, false, 0, e
	}
	if alive != 0 {
		return true, true, 1, nil
	}
	// An explicitly imported failure in the same network is a temporary hint.
	// Use the original finish time, never the time of import.
	t := time.Unix(finished, 0)
	if t.After(now) || now.Sub(t) >= 24*time.Hour {
		return true, true, 0, nil
	}
	return false, true, 0, nil
}
func validLegacyID(id string, n int) bool {
	_, e := hex.DecodeString(id)
	return len(id) == n && e == nil
}
func legacyCSV(dir, name string, header []string, fn func([]string) error) error {
	f, e := os.Open(filepath.Join(dir, name))
	if e != nil {
		return e
	}
	defer f.Close()
	r := csv.NewReader(f)
	h, e := r.Read()
	if e != nil {
		return e
	}
	h[0] = strings.TrimPrefix(h[0], "\ufeff")
	if len(h) != len(header) {
		return fmt.Errorf("%s: invalid columns", name)
	}
	for i, x := range header {
		if h[i] != x {
			return fmt.Errorf("%s: unexpected column %d", name, i+1)
		}
	}
	for {
		row, e := r.Read()
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		if e = fn(row); e != nil {
			return e
		}
	}
}
func (s *labStore) importLegacy(dir string, now time.Time) error {
	raw, e := os.ReadFile(filepath.Join(dir, "status.json"))
	if e != nil {
		return e
	}
	var meta struct {
		Finished time.Time `json:"finished"`
		Unique   int       `json:"unique"`
		Checked  int       `json:"checked"`
		Alive    int       `json:"alive"`
		Sources  int       `json:"sources"`
	}
	if e = json.Unmarshal(raw, &meta); e != nil {
		return e
	}
	if meta.Finished.IsZero() || meta.Finished.After(now.Add(time.Minute)) || meta.Unique <= 0 || meta.Unique != meta.Checked || meta.Alive < 0 || meta.Alive > meta.Unique || meta.Sources <= 0 {
		return fmt.Errorf("invalid legacy status")
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	var old string
	var oldFinished int64
	e = s.db.QueryRow("SELECT digest,finished FROM legacy_imports WHERE scope=?", s.scope).Scan(&old, &oldFinished)
	if e == nil {
		if old == digest {
			return nil
		}
		if oldFinished >= meta.Finished.Unix() {
			return fmt.Errorf("older or conflicting historical import")
		}
	} else if e != sql.ErrNoRows {
		return e
	}
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, table := range []string{"legacy_nodes", "legacy_sources", "legacy_memberships", "legacy_imports"} {
		if _, e = tx.Exec("DELETE FROM "+table+" WHERE scope=?", s.scope); e != nil {
			return e
		}
	}
	nodes, e := tx.Prepare("INSERT INTO legacy_nodes VALUES(?,?,?,?,?,?,?,?)")
	if e != nil {
		return e
	}
	defer nodes.Close()
	seen := make(map[string]bool, meta.Unique)
	alive := 0
	e = legacyCSV(dir, "nodes.csv", []string{"config_id", "protocol", "transport", "server", "port", "checked", "alive", "reason", "latency_ms", "speed_KiB_s", "speed_measured", "fast", "source_count"}, func(r []string) error {
		if !validLegacyID(r[0], 64) || r[5] != "true" || seen[r[0]] {
			return fmt.Errorf("invalid or duplicate node")
		}
		a := 0
		switch r[6] {
		case "true":
			a = 1
			alive++
		case "false":
			if r[7] == "" || r[7] == "deferred_previous_failure" {
				return fmt.Errorf("invalid failure")
			}
		default:
			return fmt.Errorf("invalid alive value")
		}
		lat := int64(0)
		if r[8] != "" {
			v, err := strconv.ParseInt(r[8], 10, 64)
			if err != nil || v < 0 {
				return fmt.Errorf("invalid latency")
			}
			lat = v
		}
		seen[r[0]] = true
		_, err := nodes.Exec(s.scope, r[0], r[1], r[3], r[4], a, r[7], lat)
		return err
	})
	if e != nil {
		return e
	}
	if len(seen) != meta.Unique || alive != meta.Alive {
		return fmt.Errorf("legacy node totals mismatch")
	}
	src, e := tx.Prepare("INSERT INTO legacy_sources VALUES(?,?,?,?,?)")
	if e != nil {
		return e
	}
	defer src.Close()
	sources := map[string]bool{}
	e = legacyCSV(dir, "sources.csv", []string{"source_id", "url", "status", "parsed", "unique", "checked", "alive", "alive_percent", "speed_measured", "fast", "exclusive_alive", "exclusive_fast"}, func(r []string) error {
		if !validLegacyID(r[0], 24) || sources[r[0]] {
			return fmt.Errorf("invalid or duplicate source")
		}
		parsed, err := strconv.Atoi(r[3])
		if err != nil || parsed < 0 {
			return fmt.Errorf("invalid parsed count")
		}
		sources[r[0]] = true
		_, err = src.Exec(s.scope, r[0], r[1], r[2], parsed)
		return err
	})
	if e != nil {
		return e
	}
	if len(sources) != meta.Sources {
		return fmt.Errorf("legacy source totals mismatch")
	}
	m, e := tx.Prepare("INSERT INTO legacy_memberships VALUES(?,?,?)")
	if e != nil {
		return e
	}
	defer m.Close()
	e = legacyCSV(dir, "memberships.csv", []string{"config_id", "source_id"}, func(r []string) error {
		if !seen[r[0]] || !sources[r[1]] {
			return fmt.Errorf("orphan historical membership")
		}
		_, err := m.Exec(s.scope, r[0], r[1])
		return err
	})
	if e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT INTO legacy_imports VALUES(?,?,?,?,?)", s.scope, digest, meta.Finished.Unix(), meta.Unique, meta.Alive); e != nil {
		return e
	}
	return tx.Commit()
}
