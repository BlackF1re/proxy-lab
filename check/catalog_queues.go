package check

import (
	"context"
	"database/sql"
	"time"
)

func (c *labCatalog) readDB() *sql.DB {
	if c.reader != nil {
		return c.reader
	}
	return c.db
}

// Only reduce admission. CPU, routing and memory can still pause the workers.
func nextDBCeiling(current, maximum int, ms int64, queued int) int {
	if current <= 0 {
		current = maximum
	}
	if queued >= 24 || ms >= 4000 {
		return min(maximum, max(4, current*3/4))
	}
	if ms > 0 && ms < 1200 && queued < 8 {
		return min(maximum, current+4)
	}
	return min(maximum, current)
}

// A slow commit is shared by many workers. Do not repeatedly penalize
// that single batch. A real queue backlog still cuts admission immediately.
func (r *catalogRuntime) dbCeiling(maximum int, ms int64, queued int) int {
	current := int(r.dbLimit.Load())
	if current <= 0 {
		current = maximum
	}
	if queued >= 24 {
		r.dbSlowWindows = 0
		return nextDBCeiling(current, maximum, ms, queued)
	}
	if ms == 0 {
		return min(maximum, current)
	}
	if ms >= 4000 && queued >= 4 {
		r.dbSlowWindows++
		if r.dbSlowWindows >= 2 {
			r.dbSlowWindows = 0
			return nextDBCeiling(current, maximum, ms, queued)
		}
	} else {
		r.dbSlowWindows = 0
		if queued < 4 {
			return min(maximum, current+2)
		}
	}
	return min(maximum, current)
}

// A single dispatcher polls SQLite, regardless of how many content workers idle.
func (r *catalogRuntime) dispatchQuality(ctx context.Context) {
	turn := 0
	for ctx.Err() == nil {
		limit := int(r.qualityLimit.Load())
		if limit <= len(r.qualityQueue) || r.diskPressure.Load() || r.routingPause.Load() {
			if !catalogWait(ctx, time.Second) {
				return
			}
			continue
		}
		if !r.qualityBudget.reserve(time.Now()) {
			if !catalogWait(ctx, 5*time.Second) {
				return
			}
			continue
		}
		j, err := r.catalog.claimJob(ctx, true, turn%2, time.Now())
		if err != nil || j == nil {
			r.qualityBudget.refund()
			if err != nil && ctx.Err() == nil {
				r.workerFailed("claim_quality", err)
			}
			if !catalogWait(ctx, 3*time.Second) {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			r.qualityBudget.refund()
			return
		case r.qualityQueue <- j:
			turn++
		}
	}
}
