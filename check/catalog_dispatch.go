package check

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// A short lease bounds recovery after a failed release. Quality transfers
// retain their separate, longer lease.
const probeLease = 2 * time.Minute

type probeLane struct {
	class  int
	retry  bool
	weight int
}

var probeLanes = []probeLane{
	{catalogNew, false, 10}, {catalogAlive, false, 6},
	{catalogNew, true, 3}, {catalogFailed, false, 1},
}

type probeCandidate struct {
	job       *catalogJob
	raw       []byte
	source    int64
	refreshed int64
	score     float64
}

func (c *labCatalog) readLane(ctx context.Context, tx *sql.Tx, scope string, lane probeLane, now time.Time, limit int) ([]probeCandidate, error) {
	due := "j.next_probe<=?"
	if lane.class == catalogNew {
		if lane.retry {
			due = "j.next_probe>0 AND j.next_probe<=?"
		} else {
			due = "j.next_probe=0 AND j.next_probe<=?"
		}
	}
	query := `SELECT j.config_id,k.config,j.failures,j.latency_ms,coalesce(h.preferred,''),coalesce(h.timeout_ms,0),
 susp.config_id IS NOT NULL, coalesce(s.id,0),coalesce(s.last_success,0)
 FROM catalog_jobs j INDEXED BY catalog_probe_due
 JOIN catalog_configs k ON k.id=j.config_id
 LEFT JOIN catalog_probe_hints h ON h.scope=j.scope AND h.config_id=j.config_id
 LEFT JOIN catalog_suspicions susp ON susp.scope=j.scope AND susp.config_id=j.config_id
 LEFT JOIN catalog_sources s ON s.id=(SELECT min(m.source_id) FROM catalog_memberships m WHERE m.config_id=j.config_id)
 WHERE j.scope=? AND j.class=? AND ` + due + ` AND j.probe_until<=? AND ` + catalogActive +
		" ORDER BY j.next_probe,j.config_id LIMIT ?"
	rows, err := tx.QueryContext(ctx, query, scope, lane.class, now.Unix(), now.Unix(), c.scope, c.sourceCutoff(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []probeCandidate
	for rows.Next() {
		j := &catalogJob{class: lane.class}
		candidate := probeCandidate{job: j}
		var ms, hint int64
		if err := rows.Scan(&j.id, &candidate.raw, &j.failures, &ms, &j.preferred, &hint, &j.suspected, &candidate.source, &candidate.refreshed); err != nil {
			return nil, err
		}
		j.latency = time.Duration(ms) * time.Millisecond
		j.timeout = time.Duration(hint) * time.Millisecond
		out = append(out, candidate)
	}
	return out, rows.Err()
}

func (r *catalogRuntime) claimBatch(ctx context.Context, n int, now time.Time) ([]*catalogJob, error) {
	c := r.catalog
	scope := c.jobScope()
	return storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) ([]*catalogJob, error) {
		if err := c.checkLock(ctx, tx); err != nil {
			return nil, err
		}
		lanes := make([][]probeCandidate, len(probeLanes))
		remaining := n
		// At high failure rates an initial attempt generates nearly one
		// confirmation. Borrow discovery slots while confirmations lag.
		var late bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM catalog_jobs INDEXED BY catalog_probe_due WHERE scope=? AND class=0 AND next_probe>0 AND next_probe<=? AND probe_until<=? LIMIT 1)", scope, now.Add(-time.Minute).Unix(), now.Unix()).Scan(&late); err != nil {
			return nil, err
		}
		for i, lane := range probeLanes {
			limit := min(remaining, max(1, n*lane.weight/20))
			if i == 0 && late {
				limit = max(1, n/3)
			}
			if lane.retry {
				// Idle live slots go to confirmations before first attempts.
				limit = min(remaining, max(limit, remaining-max(1, n/20)))
			}
			if limit == 0 {
				continue
			}
			var err error
			lanes[i], err = c.readLane(ctx, tx, scope, lane, now, limit)
			if err != nil {
				return nil, err
			}
			remaining -= len(lanes[i])
		}
		// Borrow idle slots. Keep both new work and confirmations moving.
		for i, lane := range probeLanes {
			if remaining == 0 {
				break
			}
			if len(lanes[i]) == 0 {
				continue
			}
			before := len(lanes[i])
			more, err := c.readLane(ctx, tx, scope, lane, now, before+remaining)
			if err != nil {
				return nil, err
			}
			lanes[i] = more
			remaining -= len(more) - before
		}
		// Completion and release always match scope, config ID and lease.
		// Reserve the entire batch in one statement under the same write lock.
		token, err := catalogToken()
		if err != nil {
			return nil, err
		}
		args := []any{token, now.Add(probeLease).Unix(), scope}
		for i, lane := range lanes {
			for k := range lane {
				candidate := &lane[k]
				j := candidate.job
				if err := decodeCatalogConfig(candidate.raw, &j.node); err != nil {
					if _, err = tx.ExecContext(ctx, "UPDATE catalog_jobs SET class=2,eligible=0,probe_lease='',probe_until=0,next_probe=?,quality_lease='',quality_until=0,result=NULL WHERE scope=? AND config_id=?", now.Add(24*time.Hour).Unix(), scope, j.id); err != nil {
						return nil, err
					}
					candidate.job = nil
					continue
				}
				j.node["name"] = fmt.Sprintf("catalog-%d", j.id)
				j.source = candidate.source
				j.transport = auditField(j.node["type"]) + "/" + auditField(j.node["network"])
				j.token = token
				j.claimed = now
				args = append(args, j.id)
				if i == 0 {
					candidate.score = r.ranking.score(j, candidate.refreshed, now)
				}
			}
			// Only reorder a bounded FIFO window, so even rare transports get served.
			if i == 0 {
				sort.SliceStable(lane, func(a, b int) bool { return lane[a].score > lane[b].score })
			}
		}
		if count := len(args) - 3; count > 0 {
			marks := strings.Repeat("?,", count-1) + "?"
			res, err := tx.ExecContext(ctx, "UPDATE catalog_jobs SET probe_lease=?,probe_until=? WHERE scope=? AND config_id IN ("+marks+")", args...)
			if err != nil {
				return nil, err
			}
			if changed, err := res.RowsAffected(); err != nil || changed != int64(count) {
				return nil, fmt.Errorf("incomplete probe batch lease: %d of %d", changed, count)
			}
		}
		jobs := make([]*catalogJob, 0, n)
		for round := 0; len(jobs) < n; round++ {
			found := false
			for _, lane := range lanes {
				if round < len(lane) {
					found = true
					if j := lane[round].job; j != nil {
						jobs = append(jobs, j)
					}
				}
			}
			if !found {
				break
			}
		}
		return jobs, nil
	})
}

func (r *catalogRuntime) dispatch(ctx context.Context) {
	for ctx.Err() == nil {
		slots := int(r.probeLimit.Load())
		if slots < 1 || r.diskPressure.Load() || r.routingPause.Load() || len(r.pending) > slots/2 {
			if !catalogWait(ctx, 100*time.Millisecond) {
				return
			}
			continue
		}
		start := time.Now()
		jobs, err := r.claimBatch(ctx, min(128, max(8, slots*2)), start)
		r.stages.claim.record(start)
		if err != nil || len(jobs) == 0 {
			if err != nil && ctx.Err() == nil {
				r.workerFailed("claim_batch", err)
			}
			if !catalogWait(ctx, time.Second) {
				return
			}
			continue
		}
		for _, j := range jobs {
			select {
			case <-ctx.Done():
				return
			case r.pending <- j:
			}
		}
	}
}
