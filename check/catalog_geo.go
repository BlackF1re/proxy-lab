package check

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// A successful web check alone never extends the lifetime of a country.
const geoTTL int64 = 12 * 60
const geoRefresh int64 = 5 * 60

type geoMetricsKey struct{}
type geoStats struct {
	requestTimeout, requestIO, requestHTTP, requestInvalid              atomic.Int64
	pending, active, resolved, timeout, empty, mismatch, invalid, stale atomic.Int64
}
type geoTask struct {
	id, checked int64
	raw         []byte
	old         catalogGeography
}

func mergeGeo(old catalogGeography, v egressObservation, shareFailed bool, now int64) catalogGeography {
	v = normalizeEgress(v)
	old.ShareFailed = shareFailed
	if old.Evidence == 0 {
		old.Evidence = now
	}
	if v.IP == "" {
		return old
	}
	if v.IP != old.IP {
		old = catalogGeography{IP: v.IP, ShareFailed: shareFailed}
	}
	old.Evidence = now
	if v.Country != "" {
		old.Country = v.Country
		old.Confirmed = now
		old.Retry = 0
	}
	return old
}

func (c *labCatalog) latestGeo(ctx context.Context, tx *sql.Tx, id int64) (int64, catalogGeography, error) {
	var g catalogGeography
	var raw []byte
	var row, stamp int64
	err := tx.QueryRowContext(ctx, `SELECT o.id,o.checked,o.quality FROM catalog_jobs j JOIN catalog_observations o ON o.scope=j.scope AND o.config_id=j.config_id AND o.checked=j.probe_checked
 WHERE j.scope=? AND j.config_id=? AND j.class=1 AND o.kind=0 AND o.passed=1 ORDER BY o.id DESC LIMIT 1`, c.jobScope(), id).Scan(&row, &stamp, &raw)
	if err == sql.ErrNoRows {
		return 0, g, nil
	}
	if err != nil {
		return 0, g, err
	}
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &g); err != nil {
			return 0, g, err
		}
	}
	if g.Evidence == 0 {
		g.Evidence = stamp
	}
	if g.Confirmed == 0 && g.Country != "" {
		g.Confirmed = stamp
	}
	return row, g, nil
}

// The latest committed observation is the queue. No per-node channel or
// destructive dequeue. After restart or cancellation all due jobs remain.
func (c *labCatalog) geoBatch(ctx context.Context, now time.Time, limit int) ([]geoTask, int64, error) {
	stamp := now.Unix()
	rows, err := c.readDB().QueryContext(ctx, `WITH candidates AS MATERIALIZED (
 SELECT j.config_id,j.probe_checked,cast(o.quality AS TEXT) AS data
 FROM catalog_jobs j INDEXED BY catalog_probe_due
 LEFT JOIN catalog_observations o ON o.id=(SELECT x.id FROM catalog_observations x WHERE x.scope=j.scope AND x.config_id=j.config_id AND x.kind=0 AND x.checked=j.probe_checked AND x.passed=1 ORDER BY x.id DESC LIMIT 1)
 WHERE j.scope=? AND j.class=1 AND j.probe_checked>=? AND `+catalogNoSuspicion+` AND `+catalogActive+`),
 due AS (SELECT *,coalesce(json_extract(data,'$.retry'),0) retry_at,
 coalesce(json_extract(data,'$.confirmed'),CASE WHEN length(json_extract(data,'$.country'))=2 THEN probe_checked ELSE 0 END) confirmed_at FROM candidates),
 batch AS MATERIALIZED (SELECT *,count(*) OVER() total FROM due WHERE confirmed_at<=? AND retry_at<=?
 ORDER BY (confirmed_at<=?) DESC, CASE WHEN retry_at>0 THEN retry_at ELSE probe_checked END,config_id LIMIT ?)
 SELECT b.config_id,b.probe_checked,b.data,k.config,b.total FROM batch b CROSS JOIN catalog_configs k ON k.id=b.config_id`,
		c.jobScope(), now.Add(-c.probeFreshness()).Unix(), c.scope, c.sourceCutoff(now), stamp-geoRefresh, stamp, stamp-geoTTL, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var tasks []geoTask
	var total int64
	for rows.Next() {
		var t geoTask
		var data []byte
		if err = rows.Scan(&t.id, &t.checked, &data, &t.raw, &total); err != nil {
			return nil, 0, err
		}
		if len(data) > 0 {
			if err = json.Unmarshal(data, &t.old); err != nil {
				return nil, 0, err
			}
		}
		if t.old.Evidence == 0 {
			t.old.Evidence = t.checked
		}
		tasks = append(tasks, t)
	}
	return tasks, total, rows.Err()
}

func (c *labCatalog) saveGeo(ctx context.Context, t geoTask, v egressObservation, now int64) (bool, error) {
	return storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
		if err := c.checkLock(ctx, tx); err != nil {
			return false, err
		}
		row, g, err := c.latestGeo(ctx, tx, t.id)
		if err != nil || row == 0 {
			return false, err
		}
		// A later probe with no new information can use this result. A new
		// address or independently confirmed country takes precedence.
		if g.Evidence != t.old.Evidence && (g.IP != v.IP || g.Confirmed > t.checked || v.IP == "") {
			return false, nil
		}
		if v.Country != "" && v.IP != "" {
			g = mergeGeo(g, v, g.ShareFailed, now)
		} else {
			if publicEgress(v.IP) && v.IP != g.IP {
				g = mergeGeo(g, v, g.ShareFailed, now)
			}
			g.Retry = now + 45
		}
		data, err := json.Marshal(g)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE catalog_observations SET quality=? WHERE id=?", data, row)
		return err == nil, err
	})
}

// Race two independent services, then hedge with the other providers.
// A targeted lookup is allowed only for a public IP actually observed.
func lookupGeo(parent context.Context, c *http.Client, expected string, fetch func(context.Context, *http.Client, string) egressObservation) (egressObservation, string) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	results := make(chan egressObservation, 4)
	launch := func(p string) {
		wg.Add(1)
		go func() { defer wg.Done(); results <- normalizeEgress(fetch(ctx, c, p)) }()
	}
	launch("www-trace")
	launch("ipwho")
	timer := time.NewTimer(2500 * time.Millisecond)
	defer timer.Stop()
	hedge := timer.C
	extra := func() { hedge = nil; launch("ipinfo"); launch("ip.sb") }
	reason := "empty"
	var ip string
	for done := 0; done < 4; {
		select {
		case <-ctx.Done():
			return egressObservation{}, "timeout"
		case <-hedge:
			extra()
		case v := <-results:
			done++
			if v.IP != "" {
				if expected != "" && v.IP != expected {
					reason = "mismatch"
				} else {
					if v.Country != "" {
						return v, ""
					}
					ip = v.IP
				}
			}
			if done == 1 && hedge != nil {
				extra()
			}
		}
	}
	if ip == "" {
		ip = expected
	}
	if reason != "mismatch" && publicEgress(ip) && ctx.Err() == nil {
		v := readEgressURL(ctx, c, "ip.sb", "https://api.ip.sb/geoip/"+ip)
		if v.IP == ip && v.Country != "" {
			return v, ""
		}
	}
	if ctx.Err() != nil {
		reason = "timeout"
	}
	if reason != "mismatch" && publicEgress(ip) {
		return egressObservation{IP: ip}, reason
	}
	return egressObservation{}, reason
}

func (t geoTask) client() *ProxyClient {
	var node map[string]any
	if decodeClientNode(t.raw, t.id, "", &node) != nil {
		return nil
	}
	return createClientWithTimeout(node, true, 7*time.Second)
}

func (r *catalogRuntime) runGeo(ctx context.Context, t geoTask, index int) {
	r.geo.active.Add(1)
	defer r.geo.active.Add(-1)
	start := time.Now()
	lookup, cancel := context.WithCancel(ctx)
	r.trackQuality(-1-index, cancel)
	var v egressObservation
	reason := "invalid"
	if client := t.client(); client != nil {
		expected := ""
		if t.old.Evidence == t.checked {
			expected = t.old.IP
		}
		v, reason = lookupGeo(context.WithValue(lookup, geoMetricsKey{}, &r.geo), client.Client, expected, readEgress)
		client.Close()
	}
	r.trackQuality(-1-index, nil)
	interrupted := lookup.Err() != nil
	cancel()
	r.stages.geo.record(start)
	if interrupted {
		return
	}
	switch reason {
	case "timeout":
		r.geo.timeout.Add(1)
	case "mismatch":
		r.geo.mismatch.Add(1)
	case "invalid":
		r.geo.invalid.Add(1)
	case "empty":
		r.geo.empty.Add(1)
	}
	save, stop := context.WithTimeout(ctx, 75*time.Second)
	defer stop()
	changed, err := r.catalog.saveGeo(save, t, v, time.Now().Unix())
	if err != nil {
		if ctx.Err() == nil {
			r.workerFailed("egress", err)
		}
		return
	}
	if !changed {
		r.geo.stale.Add(1)
		return
	}
	if reason == "" {
		r.geo.resolved.Add(1)
		r.dirty.Store(true)
	} else if v.IP != "" && v.IP != t.old.IP {
		r.dirty.Store(true)
	}
}

func (r *catalogRuntime) geoSlots() int {
	n := min(4, int(r.qualityLimit.Load())*2, max(1, (int(r.probeLimit.Load())+3)/4))
	if n < 1 || r.probeLimit.Load() == 0 || r.routingPause.Load() || r.memoryPressure.Load() || r.cpuPressure.Load() || r.ioPressure.Load() || r.diskPressure.Load() || r.trafficBusy.Load() {
		return 0
	}
	return n
}
func (r *catalogRuntime) geoLoop(ctx context.Context) {
	for ctx.Err() == nil {
		n := r.geoSlots()
		if n == 0 {
			if !catalogWait(ctx, time.Second) {
				return
			}
			continue
		}
		batch, total, err := r.catalog.geoBatch(ctx, time.Now(), n*3)
		if err != nil && ctx.Err() == nil {
			r.workerFailed("geo_queue", err)
		}
		r.geo.pending.Store(total)
		if err != nil || len(batch) == 0 {
			if !catalogWait(ctx, 4*time.Second) {
				return
			}
			continue
		}
		var wg sync.WaitGroup
		queue := make(chan geoTask, len(batch))
		for _, t := range batch {
			queue <- t
		}
		close(queue)
		for i := 0; i < min(n, len(batch)); i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for task := range queue {
					if ctx.Err() != nil || i >= r.geoSlots() {
						return
					}
					r.runGeo(ctx, task, i)
				}
			}()
		}
		wg.Wait()
	}
}
