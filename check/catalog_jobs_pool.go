package check

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"time"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

const catalogNoSuspicion = `NOT EXISTS (SELECT 1 FROM catalog_suspicions susp WHERE susp.scope=j.scope AND susp.config_id=j.config_id)`

func (c *labCatalog) pool(ctx context.Context, now time.Time, limit int) ([]catalogPoolResult, error) {
	rows, err := c.readDB().QueryContext(ctx, `SELECT j.result,j.probe_checked,j.quality_checked,
		(SELECT max(max(coalesce(s.last_success,0),coalesce(seen.seen,0))) FROM catalog_memberships m JOIN catalog_sources s ON s.id=m.source_id LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id WHERE m.config_id=j.config_id AND s.scope=? AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=s.id)) FROM catalog_jobs j
		WHERE j.scope=? AND j.class=1 AND j.eligible=1 AND j.quality_checked>=? AND j.probe_checked>=? AND `+catalogNoSuspicion+` AND `+catalogActive+
		" ORDER BY j.quality_checked DESC,j.config_id LIMIT ?",
		c.scope, c.jobScope(), now.Add(-c.qualityFreshness()).Unix(), now.Add(-c.probeFreshness()).Unix(), c.scope, c.sourceCutoff(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]catalogPoolResult, 0, min(limit, 128))
	var bytesUsed int
	policyCtx := proxyutils.WithProtocolPolicy(ctx, c.control.Protocols)
	for rows.Next() {
		var raw []byte
		var probe, quality, source int64
		if err := rows.Scan(&raw, &probe, &quality, &source); err != nil {
			return nil, err
		}
		bytesUsed += len(raw)
		if bytesUsed > catalogPoolByteLimit() {
			break
		}
		var p catalogPoolResult
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if err := decoder.Decode(&p); err != nil {
			return nil, err
		}
		p.Expires = min(probe+int64(c.probeFreshness()/time.Second), quality+int64(c.qualityFreshness()/time.Second), source+now.Unix()-c.sourceCutoff(now))
		if p.Expires <= now.Unix() {
			continue
		}
		rawProxy, err := json.Marshal(p.Result.Proxy)
		if err != nil {
			return nil, err
		}
		if err := decodeCatalogConfig(rawProxy, &p.Result.Proxy); err != nil {
			return nil, err
		}
		if proxyutils.ProtocolAllowed(policyCtx, p.Result.Proxy) {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func catalogPoolByteLimit() int {
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED") == "1" {
		if n, e := catalogStorageLimit(); e == nil {
			return int(min(int64(8<<20), max(int64(128<<10), n/16)))
		}
	}
	return 8 << 20
}

func writeCatalogObservation(ctx context.Context, tx *sql.Tx, scope string, id, checked int64, kind int, passed bool, reason string, latency int64, quality []byte) error {
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED") == "1" {
		if _, e := tx.ExecContext(ctx, `DELETE FROM catalog_observations WHERE id IN (
   SELECT id FROM catalog_observations WHERE scope=? AND config_id=? AND kind=? ORDER BY checked DESC,id DESC LIMIT 64 OFFSET 2)`, scope, id, kind); e != nil {
			return e
		}
	}
	_, e := tx.ExecContext(ctx, "INSERT INTO catalog_observations(scope,config_id,checked,kind,passed,reason,latency_ms,quality) VALUES(?,?,?,?,?,?,?,?)", scope, id, checked, kind, passed, reason, latency, quality)
	return e
}
