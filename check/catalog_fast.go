package check

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

type stageTime struct{ micros, count atomic.Uint64 }

func (s *stageTime) record(start time.Time) {
	s.micros.Add(uint64(time.Since(start).Microseconds()))
	s.count.Add(1)
}
func (s *stageTime) meanMS() float64 {
	return float64(s.micros.Load()) / float64(max(1, s.count.Load())) / 1000
}

type catalogStages struct{ claim, wait, probe, write, geo, publish stageTime }

type yieldSample struct{ success, total int }
type probeRanking struct {
	mu         sync.Mutex
	sources    map[int64]yieldSample
	transports map[string]yieldSample
}

func (s yieldSample) add(ok bool) yieldSample {
	if s.total >= 64 {
		s.success /= 2
		s.total /= 2
	}
	if ok {
		s.success++
	}
	s.total++
	return s
}
func (s yieldSample) ratio() float64 { return float64(1+s.success) / float64(4+s.total) }
func (r *probeRanking) observe(j *catalogJob, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sources == nil || len(r.sources) > 4096 {
		r.sources = make(map[int64]yieldSample)
	}
	if r.transports == nil || len(r.transports) > 512 {
		r.transports = make(map[string]yieldSample)
	}
	r.sources[j.source] = r.sources[j.source].add(ok)
	r.transports[j.transport] = r.transports[j.transport].add(ok)
}
func (r *probeRanking) score(j *catalogJob, refreshed int64, now time.Time) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	score := r.sources[j.source].ratio() + r.transports[j.transport].ratio()
	if refreshed > now.Add(-time.Hour).Unix() {
		score += .1
	}
	if j.latency > 0 || j.preferred != "" {
		score += 1
	}
	return score
}

type webTarget struct{ address, kind string }

func (r *catalogRuntime) catalogTargets() []webTarget {
	primary := config.GlobalConfig.AliveTestUrl
	targets := []webTarget{{primary, "204"}}
	if proxyutils.LabTrustedNetwork() && r.catalog.control.NetworkID == "isolated-router-bench" {
		return targets
	}
	u, err := url.Parse(primary)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || primary == config.DefaultAliveTestURL {
		targets[0] = webTarget{qualityAvailabilityFallback, "204"}
		u, _ = url.Parse(qualityAvailabilityFallback)
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, ".cloudflare.com") && host != "cloudflare.com" {
		targets = append(targets, webTarget{"https://cp.cloudflare.com/cdn-cgi/trace", "trace"})
	} else {
		targets = append(targets, webTarget{"https://api64.ipify.org?format=json", "ipify"})
	}
	if host != "example.com" && !strings.HasSuffix(host, ".example.com") {
		targets = append(targets, webTarget{"https://example.com/", "page"})
	} else {
		targets = append(targets, webTarget{qualityAvailabilityFallback, "204"})
	}
	return targets
}

func (t webTarget) check(ctx context.Context, c *http.Client) (egressObservation, bool) {
	switch t.kind {
	case "ipify":
		v := readEgressURL(ctx, c, "ipify", t.address)
		return v, v.IP != ""
	case "trace":
		v := readEgressURL(ctx, c, "cloudflare", t.address)
		return v, v.IP != ""
	case "page":
		return egressObservation{}, qualityContent(c, qualityTarget{URL: t.address, Marker: "Example Domain", MinBytes: 64}, c.Timeout, ctx) == nil
	default:
		return egressObservation{}, quality204(c, t.address, ctx) == nil
	}
}

type targetResult struct {
	index int
	geo   egressObservation
	ok    bool
}

// One short attempt for unproven endpoints. Only open additional streams
// after a response or on the independent, longer confirmation pass.
func verifyWeb(parent context.Context, c *http.Client, targets []webTarget, retry bool, timeout time.Duration) (egressObservation, bool) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	results := make(chan targetResult, len(targets))
	launched := 0
	launch := func() {
		i := launched
		launched++
		wg.Add(1)
		go func() {
			defer wg.Done()
			geo, ok := targets[i].check(ctx, c)
			results <- targetResult{i, geo, ok}
		}()
	}
	launch()
	if retry && len(targets) > 1 {
		launch()
	}
	var geo egressObservation
	passed, content := 0, false
	for done := 1; done <= len(targets); done++ {
		select {
		case <-ctx.Done():
			return geo, false
		case result := <-results:
			if !retry && !result.ok && done == 1 {
				// Leave alternate routes to the confirmation queue.
				return geo, false
			}
			if result.ok {
				passed++
				if targets[result.index].kind != "204" {
					content = true
				}
				if result.geo.IP != "" {
					geo = result.geo
				}
				if len(targets) == 1 || passed >= 2 && content {
					return geo, true
				}
			}
			if passed+len(targets)-done < 2 {
				return geo, false
			}
			for launched < len(targets) {
				launch()
			}
		}
	}
	return geo, false
}

func (r *catalogRuntime) fastProbe(ctx context.Context, j *catalogJob) (*aliveResult, string) {
	start := time.Now()
	defer r.stages.probe.record(start)
	if !isRemoteLabProxy(j.node) {
		return nil, "non_proxy_type"
	}
	retry := j.suspected || j.class != catalogNew
	timeout := 3 * time.Second
	if retry {
		timeout = min(8*time.Second, max(6*time.Second, j.probeTimeout()))
	}
	client := createClientWithTimeout(j.node, true, timeout)
	if client == nil {
		return nil, "invalid_config"
	}
	defer client.Close()
	targets := r.catalogTargets()
	if idx := int(r.primaryIndex.Load()); !retry && idx > 0 && idx < len(targets) {
		targets[0], targets[idx] = targets[idx], targets[0]
	}
	if retry && len(targets) == 3 {
		targets[0], targets[2] = targets[2], targets[0]
	}
	geo, ok := verifyWeb(ctx, client.Client, targets, retry, timeout)
	if !ok {
		return nil, "web_unconfirmed"
	}
	return &aliveResult{Proxy: j.node, Latency: time.Since(start), qualityProbeTimeout: timeout, qualityProbeURL: config.GlobalConfig.AliveTestUrl, egress: geo}, ""
}

// A transient control outage must not tie up all probe workers or produce
// mass negative observations. Each sample expires even if the loop stalls.
func (r *catalogRuntime) controlLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if !r.routingPause.Load() && !r.memoryPressure.Load() && !r.diskPressure.Load() {
			healthy := 0
			targets := r.catalogTargets()
			content := len(targets) == 1
			for i, target := range targets {
				if ctx.Err() != nil || r.routingPause.Load() {
					break
				}
				sample, cancel := context.WithTimeout(ctx, 5*time.Second)
				ok := r.health.check(sample, "web:"+target.address, 10*time.Second, "", func(c *http.Client) bool {
					_, ok := target.check(sample, c)
					return ok
				})
				cancel()
				if ok {
					if healthy == 0 {
						r.primaryIndex.Store(int32(i))
					}
					healthy++
					content = content || target.kind != "204"
				}
			}
			if content && healthy >= min(2, len(targets)) {
				r.healthyUntil.Store(time.Now().Add(45 * time.Second).Unix())
			} else {
				r.healthyUntil.Store(0)
			}
		}
		if !catalogWait(ctx, 20*time.Second) {
			return
		}
	}
}

type geoTask struct {
	job     *catalogJob
	checked int64
}

func (r *catalogRuntime) geoLoop(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case task := <-r.geoQueue:
			if r.routingPause.Load() || r.memoryPressure.Load() || r.ioPressure.Load() || r.qualityLimit.Load() == 0 {
				continue
			}
			j := task.job
			client := createClientWithTimeout(j.node, true, 4*time.Second)
			if client == nil {
				continue
			}
			start := time.Now()
			lookup, cancel := context.WithCancel(ctx)
			r.trackQuality(-1, cancel)
			v := observeProbeEgress(lookup, client.Client)
			cancel()
			r.trackQuality(-1, nil)
			client.Close()
			r.stages.geo.record(start)
			if v.Country == "" || j.egress.IP != "" && j.egress.IP != v.IP {
				continue
			}
			data, err := json.Marshal(catalogGeography{IP: v.IP, Country: v.Country})
			if err != nil {
				continue
			}
			c := r.catalog
			changed, err := storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
				if err := c.checkLock(ctx, tx); err != nil {
					return false, err
				}
				res, err := tx.ExecContext(ctx, `UPDATE catalog_observations SET quality=? WHERE scope=? AND config_id=? AND kind=0 AND passed=1 AND checked=?`, data, c.jobScope(), j.id, task.checked)
				if err != nil {
					return false, err
				}
				n, err := res.RowsAffected()
				return n > 0, err
			})
			if err != nil {
				r.workerFailed("egress", err)
			} else if changed {
				r.dirty.Store(true)
			}
		}
	}
}

func (c *labCatalog) startWebPolicy(ctx context.Context) error {
	_, err := storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
		if err := c.checkLock(ctx, tx); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS catalog_web_policy_v2(scope TEXT PRIMARY KEY)"); err != nil {
			return false, err
		}
		scope := c.jobScope()
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO catalog_web_policy_v2 VALUES(?)", scope)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO catalog_suspicions SELECT scope,config_id,0 FROM catalog_jobs WHERE scope=? AND class=1", scope); err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE catalog_jobs SET next_probe=0 WHERE scope=? AND class=1", scope)
		return err == nil, err
	})
	return err
}
