package check

import (
	"context"
	"database/sql"

	"sort"
	"strings"
	"time"
)

// A short lease bounds recovery after a failed release. Quality transfers
// retain their separate, longer lease.
const probeLease = 4 * time.Minute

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
	job          *catalogJob
	raw          []byte
	source       int64
	refreshed    int64
	score        float64
	due, checked int64
}

func (c *labCatalog) readLane(ctx context.Context, tx *sql.Tx, scope string, lane probeLane, now time.Time, limit, offset int) ([]probeCandidate, error) {
	due := "j.next_probe<=?"
	if lane.class == catalogNew {
		if lane.retry {
			due = "j.next_probe>0 AND j.next_probe<=?"
		} else {
			due = "j.next_probe=0 AND j.next_probe<=?"
		}
	}
	hintFields, hintJoin := "'',0", ""
	if lane.class != catalogNew {
		hintFields = "coalesce(h.preferred,''),coalesce(h.timeout_ms,0)"
		hintJoin = "LEFT JOIN catalog_probe_hints h ON h.scope=j.scope AND h.config_id=j.config_id"
	}
	query := `SELECT j.config_id,j.next_probe,j.probe_checked,k.config,j.failures,j.latency_ms,` + hintFields + `,
 susp.config_id IS NOT NULL, coalesce(s.id,0),coalesce(s.last_success,0)
 FROM catalog_jobs j INDEXED BY catalog_probe_due
 JOIN catalog_configs k ON k.id=j.config_id
 ` + hintJoin + `
 LEFT JOIN catalog_suspicions susp ON susp.scope=j.scope AND susp.config_id=j.config_id
 LEFT JOIN catalog_sources s ON s.id=(SELECT min(m.source_id) FROM catalog_memberships m WHERE m.config_id=j.config_id)
 WHERE j.scope=? AND j.class=? AND ` + due + ` AND j.probe_until<=? AND ` + catalogActive +
		" ORDER BY j.next_probe,j.config_id LIMIT ? OFFSET ?"
	rows, err := tx.QueryContext(ctx, query, scope, lane.class, now.Unix(), now.Unix(), c.scope, c.sourceCutoff(now), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []probeCandidate
	for rows.Next() {
		j := &catalogJob{class: lane.class}
		candidate := probeCandidate{job: j}
		var ms, hint int64
		if err := rows.Scan(&j.id, &candidate.due, &candidate.checked, &candidate.raw, &j.failures, &ms, &j.preferred, &hint, &j.suspected, &candidate.source, &candidate.refreshed); err != nil {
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
	// Keep lane scans, decoding and ranking off the serialized writer.
	tx, err := c.readDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	lanes := make([][]probeCandidate, len(probeLanes))
	full := make([]bool, len(lanes))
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
		lanes[i], err = c.readLane(ctx, tx, scope, lane, now, limit, 0)
		if err != nil {
			return nil, err
		}
		full[i] = len(lanes[i]) == limit
		remaining -= len(lanes[i])
	}
	// Borrow idle slots. Keep both new work and confirmations moving.
	for i, lane := range probeLanes {
		if remaining == 0 {
			break
		}
		if !full[i] {
			continue
		}
		before := len(lanes[i])
		more, err := c.readLane(ctx, tx, scope, lane, now, remaining, before)
		if err != nil {
			return nil, err
		}
		lanes[i] = append(lanes[i], more...)
		remaining -= len(more)
	}
	if err := tx.Rollback(); err != nil {
		return nil, err
	}
	var candidates []probeCandidate
	for i, lane := range lanes {
		for k := range lane {
			candidate := &lane[k]
			j := candidate.job
			if err := decodeClientNode(candidate.raw, j.id, "", &j.node); err != nil {
				j.node = nil
				candidates = append(candidates, *candidate)
				candidate.job = nil
				continue
			}
			candidates = append(candidates, *candidate)
			j.source = candidate.source
			j.transport = auditField(j.node["type"]) + "/" + auditField(j.node["network"])

			j.claimed = now

			if i == 0 {
				candidate.score = r.ranking.score(j, candidate.refreshed, now)
			}
		}
		// Only reorder a bounded FIFO window, so even rare transports get served.
		if i == 0 {
			sort.SliceStable(lane, func(a, b int) bool { return lane[a].score > lane[b].score })
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	leased, err := c.reserveCandidates(ctx, scope, candidates, now)
	if err != nil {
		return nil, err
	}
	jobs := make([]*catalogJob, 0, n)
	for round := 0; len(jobs) < n; round++ {
		found := false
		for _, lane := range lanes {
			if round < len(lane) {
				found = true
				if j := lane[round].job; j != nil && leased[j.id] != "" {
					j.token = leased[j.id]
					jobs = append(jobs, j)
				}
			}
		}
		if !found {
			break
		}
	}
	return jobs, nil
}

// Recheck the snapshot under the writer lock. RETURNING is authoritative:
// a concurrent lease, reschedule or retired source simply removes that job.
func (c *labCatalog) reserveCandidates(ctx context.Context, scope string, candidates []probeCandidate, now time.Time) (map[int64]string, error) {
	token, err := catalogToken()
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(candidates)*4+6)
	var bad []probeCandidate
	for _, v := range candidates {
		if v.job.node == nil {
			bad = append(bad, v)
			continue
		}
		args = append(args, v.job.id, v.job.class, v.due, v.checked)
	}
	n := len(args) / 4
	return storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (map[int64]string, error) {
		if err := c.checkLock(ctx, tx); err != nil {
			return nil, err
		}
		for _, v := range bad {
			_, err := tx.ExecContext(ctx, "UPDATE catalog_jobs SET class=2,eligible=0,probe_lease='',probe_until=0,next_probe=?,quality_lease='',quality_until=0,result=NULL WHERE scope=? AND config_id=? AND class=? AND next_probe=? AND probe_checked=? AND probe_until<=?", now.Add(24*time.Hour).Unix(), scope, v.job.id, v.job.class, v.due, v.checked, now.Unix())
			if err != nil {
				return nil, err
			}
		}
		out := make(map[int64]string, n)
		if n == 0 {
			return out, nil
		}
		args = append(args, token, now.Add(probeLease).Unix(), scope, now.Unix(), c.scope, c.sourceCutoff(now))
		query := `WITH picked(id,cls,due,stamp) AS (VALUES ` + strings.TrimSuffix(strings.Repeat("(?,?,?,?),", n), ",") + `)
 UPDATE catalog_jobs AS j SET probe_lease=?,probe_until=?
 WHERE j.scope=? AND j.config_id IN (SELECT id FROM picked) AND j.probe_until<=?
 AND (j.config_id,j.class,j.next_probe,j.probe_checked) IN (SELECT * FROM picked)
 AND ` + catalogActive + ` RETURNING config_id`
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out[id] = token
		}
		return out, rows.Err()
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
		jobs, err := r.claimBatch(ctx, min(48, max(8, slots)), start)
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
