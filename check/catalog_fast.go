package check

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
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
		targets = append(targets, webTarget{"https://ipwho.is/", "ipwho"})
	}
	if host != "example.com" && !strings.HasSuffix(host, ".example.com") {
		targets = append(targets, catalogPages()[0])
	} else {
		targets = append(targets, webTarget{qualityAvailabilityFallback, "204"})
	}
	if host != "apple.com" && !strings.HasSuffix(host, ".apple.com") {
		targets = append(targets, catalogPages()[1])
	}
	return targets
}

func (t webTarget) check(ctx context.Context, c *http.Client) (egressObservation, bool) {
	switch t.kind {
	case "ipwho":
		v := readEgressURL(ctx, c, "ipwho", t.address)
		return v, v.IP != ""
	case "ipify":
		v := readEgressURL(ctx, c, "ipify", t.address)
		return v, v.IP != ""
	case "trace":
		v := readEgressURL(ctx, c, "cloudflare", t.address)
		return v, v.IP != ""
	case "apple":
		return egressObservation{}, qualityContent(c, qualityTarget{URL: t.address, Marker: "<TITLE>Success</TITLE>", MinBytes: 32}, c.Timeout, ctx) == nil
	case "page":
		return egressObservation{}, qualityContent(c, qualityTarget{URL: t.address, Marker: "Example Domain", MinBytes: 64}, c.Timeout, ctx) == nil
	default:
		return egressObservation{}, quality204(c, t.address, ctx) == nil
	}
}

func catalogPages() []webTarget {
	return []webTarget{{"https://example.com/", "page"}, {"https://www.apple.com/library/test/success.html", "apple"}}
}

type targetResult struct {
	index int
	geo   egressObservation
	ok    bool
}

// One short attempt for unproven endpoints. Only open additional streams
// after a response or on the independent, longer confirmation pass.
func verifyWeb(parent context.Context, c *http.Client, targets []webTarget, retry bool, timeout time.Duration) (egressObservation, bool) {
	return verifyWebMode(parent, c, targets, retry, timeout, false)
}

// The first session needs two origins. A fresh session must reproduce
// authenticated page content even when the IP or 204 service is blocked.
func verifyWebMode(parent context.Context, c *http.Client, targets []webTarget, retry bool, timeout time.Duration, pageOnly bool) (egressObservation, bool) {
	if len(targets) == 0 {
		return egressObservation{}, false
	}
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
	var hedge <-chan time.Time
	if retry && len(targets) > 2 {
		timer := time.NewTimer(timeout / 2)
		defer timer.Stop()
		hedge = timer.C
	}
	for done := 0; done < len(targets); {
		select {
		case <-ctx.Done():
			return geo, false
		case <-hedge:
			hedge = nil
			for launched < len(targets) && ctx.Err() == nil {
				launch()
			}
		case result := <-results:
			done++
			if !retry && !result.ok && done == 1 {
				// Leave alternate routes to the confirmation queue.
				return geo, false
			}
			if result.ok {
				passed++
				if k := targets[result.index].kind; k == "page" || k == "apple" {
					content = true
				}
				if result.geo.IP != "" {
					geo = result.geo
				}
				if (!pageOnly && len(targets) == 1) || content && (pageOnly || passed >= 2) {
					return geo, true
				}
			}
			if !pageOnly && passed+len(targets)-done < 2 {
				return geo, false
			}
			for launched < len(targets) && launched-done < 2 {
				launch()
			}
		}
	}
	return geo, false
}

// Do not queue a minute-later confirmation for two independent silent
// connections. Any HTTP response, established TLS session, DNS problem
// or incomplete attempt leaves the normal deferred confirmation intact.
type discoveryTransport struct {
	base      http.RoundTripper
	uncertain atomic.Bool
	misses    atomic.Int32
}

func (d *discoveryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { d.uncertain.Store(true) }}
	resp, err := d.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	var dns *net.DNSError
	if resp != nil || err == nil || errors.As(err, &dns) || errors.Is(err, context.Canceled) {
		d.uncertain.Store(true)
	} else {
		d.misses.Add(1)
	}
	return resp, err
}

func discoverWeb(ctx context.Context, c *http.Client, targets []webTarget, timeout time.Duration) (egressObservation, bool, string) {
	client := *c
	d := &discoveryTransport{base: c.Transport}
	if d.base == nil {
		d.base = http.DefaultTransport
	}
	client.Transport = d
	geo, ok := verifyWeb(ctx, &client, targets, false, timeout)
	if ok || ctx.Err() != nil || len(targets) < 2 || d.uncertain.Load() || d.misses.Load() != 1 {
		return geo, ok, "web_unconfirmed"
	}
	first, err := url.Parse(targets[0].address)
	if err != nil {
		return geo, false, "web_unconfirmed"
	}
	for i := len(targets) - 1; i > 0; i-- {
		alt := targets[i]
		u, e := url.Parse(alt.address)
		if e != nil || strings.EqualFold(first.Hostname(), u.Hostname()) || (alt.kind != "apple" && alt.kind != "page") {
			continue
		}
		client.Timeout = 5 * time.Second
		_, pass := alt.check(ctx, &client)
		if !pass && ctx.Err() == nil && !d.uncertain.Load() && d.misses.Load() == 2 {
			return geo, false, "web_unreachable"
		}
		break
	}
	return geo, false, "web_unconfirmed"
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

	targets := r.catalogTargets()
	if idx := int(r.primaryIndex.Load()); idx > 0 && idx < len(targets) {
		targets[0], targets[idx] = targets[idx], targets[0]
	}
	if retry && len(targets) >= 3 {
		targets[1], targets[len(targets)-1] = targets[len(targets)-1], targets[1]
	}
	var geo egressObservation
	var ok bool
	reason := "web_unconfirmed"
	if retry {
		geo, ok = verifyWeb(ctx, client.Client, targets, true, timeout)
	} else {
		geo, ok, reason = discoverWeb(ctx, client.Client, targets, timeout)
	}
	client.Close()
	if !ok {
		return nil, reason
	}
	latency := time.Since(start)
	if len(targets) > 1 {
		// Repeat on a separate transport with a fresh connection.
		// Keep YAML eligibility separate if an exported URI loses parameters.
		mapped, supported := proxyutils.ReimportShare(j.node)
		if supported && mapped == nil {
			j.shareFailed = true
		}
		if mapped == nil {
			mapped = j.node
		}
		repeat := func(node map[string]any) bool {
			fresh := createClientWithTimeout(node, true, 5*time.Second)
			if fresh == nil {
				return false
			}
			defer fresh.Close()
			_, pass := verifyWebMode(ctx, fresh.Client, catalogPages(), true, 5*time.Second, true)
			return pass
		}
		if !repeat(mapped) {
			if !supported || j.shareFailed || ctx.Err() != nil || !repeat(j.node) {
				return nil, "web_unconfirmed"
			}
			j.shareFailed = true
		}
		if j.shareFailed {
			r.shareFailures.Add(1)
		}
	}
	return &aliveResult{Proxy: j.node, Latency: latency, qualityProbeTimeout: timeout, qualityProbeURL: config.GlobalConfig.AliveTestUrl, egress: geo}, ""
}

// A transient control outage must not tie up all probe workers or produce
// mass negative observations. Each sample expires even if the loop stalls.
func (r *catalogRuntime) controlLoop(ctx context.Context) {
	for ctx.Err() == nil {
		if !r.routingPause.Load() && !r.memoryPressure.Load() && !r.diskPressure.Load() {
			targets := r.catalogTargets()
			// Direct reachability is only a WAN sentinel. Regional filtering
			// of individual sites must not veto an unrelated proxy success.
			sample, cancel := context.WithTimeout(ctx, 5*time.Second)
			replies := make(chan int, len(targets))
			for i, target := range targets {
				go func() {
					ok := r.health.check(sample, "web:"+target.address, 10*time.Second, "", func(c *http.Client) bool {
						_, ok := target.check(sample, c)
						return ok
					})
					if !ok {
						i = -1
					}
					replies <- i
				}()
			}
			best := len(targets)
			for range targets {
				if i := <-replies; i >= 0 && i < best {
					best = i
				}
			}
			cancel()
			if best < len(targets) && !r.routingPause.Load() {
				r.primaryIndex.Store(int32(best))
				r.healthyUntil.Store(time.Now().Add(35 * time.Second).Unix())
			} else {
				r.healthyUntil.Store(0)
			}
		}
		if !catalogWait(ctx, 12*time.Second) {
			return
		}
	}
}

func (c *labCatalog) startWebPolicy(ctx context.Context) error {
	_, err := storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (bool, error) {
		if err := c.checkLock(ctx, tx); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS catalog_web_policy_v3(scope TEXT PRIMARY KEY)"); err != nil {
			return false, err
		}
		scope := c.jobScope()
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO catalog_web_policy_v3 VALUES(?)", scope)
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
