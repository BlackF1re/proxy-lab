package check

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"sort"
	"time"
)

func (c *labCatalog) probeFreshness() time.Duration {
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED") == "1" {
		return 12 * time.Minute
	}
	return max(30*time.Minute, 3*c.workingInterval())
}
func (c *labCatalog) qualityFreshness() time.Duration {
	return max(time.Hour, 3*c.qualityRefresh())
}
func (c *labCatalog) qualityRefresh() time.Duration {
	if c.qualityInterval > 0 {
		return c.qualityInterval
	}
	return c.workingInterval()
}
func (c *labCatalog) failureDelay(failures int) time.Duration {
	d := retryDelay(c.control.FailureRetryMinutes, c.control.FailureMaxMinutes, failures)
	if failures < 6 {
		return d
	}
	cold := 7 * 24 * time.Hour
	for i := 6; i < failures && cold < 180*24*time.Hour; i++ {
		cold = min(2*cold, 180*24*time.Hour)
	}
	return max(d, cold, time.Duration(c.coldRetry.Load()))
}
func (c *labCatalog) workingInterval() time.Duration {
	d := time.Duration(c.control.IntervalMinutes) * time.Minute
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED") == "1" {
		return min(d, 5*time.Minute)
	}
	return d
}
func (c *labCatalog) releaseJob(ctx context.Context, j *catalogJob, quality bool, now time.Time) error {
	due, lease, until := "next_probe", "probe_lease", "probe_until"
	if quality {
		due, lease, until = "next_quality", "quality_lease", "quality_until"
	}
	_, err := storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
		_, err := tx.ExecContext(ctx, "UPDATE catalog_jobs SET "+lease+"='',"+until+"=0,"+due+"=? WHERE scope=? AND config_id=? AND "+lease+"=?", now.Add(2*time.Minute).Unix(), c.jobScope(), j.id, j.token)
		return err == nil, err
	})
	return err
}

func appendCatalogSample(raw []byte, s catalogSample, window int) ([]byte, rollingScore, error) {
	var samples []catalogSample
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &samples); err != nil {
			return nil, rollingScore{}, err
		}
	}
	samples = append(samples, s)
	window = max(1, min(10, window))
	if len(samples) > window {
		samples = samples[len(samples)-window:]
	}
	score := rollingScore{Samples: len(samples)}
	var speeds []float64
	for _, sample := range samples {
		if sample.Passed {
			score.Passes++
		}
		if sample.Mbps > 0 {
			speeds = append(speeds, sample.Mbps)
		}
	}
	if len(speeds) > 0 {
		sort.Float64s(speeds)
		i := len(speeds) / 2
		score.Median = speeds[i]
		if len(speeds)%2 == 0 {
			score.Median = (speeds[i-1] + speeds[i]) / 2
		}
	}
	b, err := json.Marshal(samples)
	return b, score, err
}
