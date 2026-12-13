package check

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Preserve the shuffled relative order within each priority group.
func labPriorityOrder(order []int, priorities []uint8) []int {
	out := make([]int, 0, len(order))
	for level := 2; level >= 0; level-- {
		for _, i := range order {
			if min(priorities[i], 2) == uint8(level) {
				out = append(out, i)
			}
		}
	}
	return out
}

// A local test may inherit memberships from an earlier source audit.
// This is historical attribution, not a claim that the source was fetched now.
func (a *sourceAudit) restoreProvenance(dir string) error {
	f, e := os.Open(filepath.Join(dir, "sources.csv"))
	if e != nil {
		return e
	}
	defer f.Close()
	r := csv.NewReader(f)
	h, e := r.Read()
	if e != nil || len(h) < 3 || strings.TrimPrefix(h[0], "\ufeff") != "source_id" || h[1] != "url" {
		return fmt.Errorf("invalid source report")
	}
	sources := map[string]string{}
	for {
		row, e := r.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		sources[row[0]] = row[1]
	}
	m, e := os.Open(filepath.Join(dir, "memberships.csv"))
	if e != nil {
		return e
	}
	defer m.Close()
	r = csv.NewReader(m)
	h, e = r.Read()
	if e != nil || len(h) != 2 || strings.TrimPrefix(h[0], "\ufeff") != "config_id" || h[1] != "source_id" {
		return fmt.Errorf("invalid membership report")
	}
	local := sourceID("local:quality-input")
	for {
		row, e := r.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		n := a.nodes[row[0]]
		if n == nil {
			continue
		}
		url, ok := sources[row[1]]
		if !ok {
			continue
		}
		sid := row[1]
		if a.sources[sid] == nil {
			a.sources[sid] = &auditSource{url: url, status: "historical_attribution"}
		}
		delete(n.sources, local)
		n.sources[sid] = struct{}{}
	}
	return nil
}
