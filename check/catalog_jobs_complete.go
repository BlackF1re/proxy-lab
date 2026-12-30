package check

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

func (c *labCatalog) completeProbe(ctx context.Context, j *catalogJob, alive bool, latency time.Duration, now time.Time, reasons ...string) (bool, error) {
	return storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
		var err error
		if err := c.checkLock(ctx, tx); err != nil {
			return false, err
		}
		scope := c.jobScope()
		// The common first miss needs neither a read-modify-write nor a
		// suspicion delete. Fall back on any non-pristine row or stale lease.
		if !alive && j.class == catalogNew && !j.suspected && j.token != "" {
			sample, _, e := appendCatalogSample(nil, catalogSample{}, c.control.Quality.QualityWindow)
			if e != nil {
				return false, e
			}
			res, e := tx.ExecContext(ctx, `UPDATE catalog_jobs SET class=2,failures=1,probe_checked=?,next_probe=?,probe_lease='',probe_until=0,samples=?
              WHERE scope=? AND config_id=? AND probe_lease=? AND probe_until>? AND class=0 AND failures=0 AND next_probe=0 AND probe_checked=0
              AND samples IS NULL AND NOT EXISTS (SELECT 1 FROM catalog_suspicions WHERE scope=? AND config_id=?)`,
				now.Unix(), now.Add(c.failureDelay(1)).Unix(), sample, scope, j.id, j.token, now.Unix(), scope, j.id)
			if e != nil {
				return false, e
			}
			n, e := res.RowsAffected()
			if e != nil {
				return false, e
			}
			if n == 1 {
				reason := "failed"
				if len(reasons) > 0 && reasons[0] != "" {
					reason = reasons[0]
				}
				e = writeCatalogObservation(ctx, tx, scope, j.id, now.Unix(), 0, false, reason, latency.Milliseconds(), nil)
				return e == nil, e
			}
		}
		var class, failures int
		var samples []byte
		err = tx.QueryRowContext(ctx, "SELECT class,failures,samples FROM catalog_jobs WHERE scope=? AND config_id=? AND probe_lease=? AND probe_until>?", scope, j.id, j.token, now.Unix()).Scan(&class, &failures, &samples)
		if err == sql.ErrNoRows {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var old catalogGeography
		if alive && class == catalogAlive {
			_, old, err = c.latestGeo(ctx, tx, j.id)
			if err != nil {
				return false, err
			}
		}
		if alive {
			_, err = tx.ExecContext(ctx, `UPDATE catalog_jobs SET class=1,failures=0,probe_checked=?,latency_ms=?,next_probe=?,probe_lease='',probe_until=0,
			next_quality=CASE WHEN class<>1 THEN 0 ELSE next_quality END WHERE scope=? AND config_id=?`,
				now.Unix(), latency.Milliseconds(), now.Add(c.workingInterval()).Unix(), scope, j.id)
		} else {
			failures++
			samples, _, err = appendCatalogSample(samples, catalogSample{}, c.control.Quality.QualityWindow)
			if err != nil {
				return false, err
			}
			_, err = tx.ExecContext(ctx, `UPDATE catalog_jobs SET class=2,failures=?,probe_checked=?,latency_ms=0,next_probe=?,probe_lease='',probe_until=0,
			eligible=0,result=NULL,samples=?,quality_lease='',quality_until=0,next_quality=0 WHERE scope=? AND config_id=?`,
				failures, now.Unix(), now.Add(c.failureDelay(failures)).Unix(), samples, scope, j.id)
		}
		if err != nil {
			return false, err
		}
		if alive && j.timeout > 0 {
			if _, err = tx.ExecContext(ctx, "INSERT INTO catalog_probe_hints VALUES(?,?,?,?) ON CONFLICT(scope,config_id) DO UPDATE SET preferred=excluded.preferred,timeout_ms=excluded.timeout_ms", scope, j.id, j.preferred, j.timeout.Milliseconds()); err != nil {
				return false, err
			}
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM catalog_suspicions WHERE scope=? AND config_id=?", scope, j.id); err != nil {
			return false, err
		}
		reason := "failed"
		if alive {
			reason = "ok"
		} else if len(reasons) > 0 && reasons[0] != "" {
			reason = reasons[0]
		}
		var geography []byte
		if alive {
			geography, err = json.Marshal(mergeGeo(old, j.egress, j.shareFailed, now.Unix()))
			if err != nil {
				return false, err
			}
		}
		if err := writeCatalogObservation(ctx, tx, scope, j.id, now.Unix(), 0, alive, reason, latency.Milliseconds(), geography); err != nil {
			return false, err
		}
		return true, nil
	})
}

type catalogPoolResult struct {
	ShareFailed bool         `json:"-"`
	Checked     int64        `json:"-"`
	Result      Result       `json:"result"`
	Score       rollingScore `json:"score"`
	Expires     int64        `json:"expires"`
}

func (c *labCatalog) completeQuality(ctx context.Context, j *catalogJob, r Result, o qualityOutcome, now time.Time) (bool, error) {
	return storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
		var err error
		if err := c.checkLock(ctx, tx); err != nil {
			return false, err
		}
		scope := c.jobScope()
		var failures int
		var samples []byte
		err = tx.QueryRowContext(ctx, "SELECT quality_failures,samples FROM catalog_jobs WHERE scope=? AND config_id=? AND class=1 AND quality_lease=? AND quality_until>?", scope, j.id, j.token, now.Unix()).Scan(&failures, &samples)
		if err == sql.ErrNoRows {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		passed := o.stage == "passed" && r.QualityPassed
		samples, score, err := appendCatalogSample(samples, catalogSample{Passed: passed, Mbps: o.large}, c.control.Quality.QualityWindow)
		if err != nil {
			return false, err
		}
		eligible := passed && score.Samples >= c.control.Quality.QualityWindow && score.Passes >= c.control.Quality.QualityMinPasses
		next := now.Add(c.qualityRefresh())
		if passed && !eligible {
			next = now.Add(min(c.workingInterval(), 30*time.Minute))
		}
		var result []byte
		if passed {
			failures = 0
			result, err = json.Marshal(catalogPoolResult{Result: r, Score: score})
			if err != nil {
				return false, err
			}
		} else {
			failures++
			next = now.Add(retryDelay(c.control.QualityRetryMinutes, c.control.QualityRetryMaxMinutes, failures))
		}
		_, err = tx.ExecContext(ctx, `UPDATE catalog_jobs SET quality_checked=?,quality_failures=?,next_quality=?,quality_lease='',quality_until=0,eligible=?,result=?,samples=? WHERE scope=? AND config_id=?`,
			now.Unix(), failures, next.Unix(), eligible, result, samples, scope, j.id)
		if err != nil {
			return false, err
		}
		diagnostic, err := json.Marshal(map[string]any{"policy": labQualityPolicy(c.control), "stage": o.stage, "failure": o.failure, "speed_fallback_reason": o.speedFallback, "small_mbps": o.small, "large_mbps": o.large, "country": o.country, "egress_ip": o.egressIP, "egress_state": o.egressState, "content_passes": o.content})
		if err != nil {
			return false, err
		}
		if err := writeCatalogObservation(ctx, tx, scope, j.id, now.Unix(), 1, passed, o.stage, j.latency.Milliseconds(), diagnostic); err != nil {
			return false, err
		}
		return true, nil
	})
}
