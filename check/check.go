package check

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/BlackF1re/proxy-lab/check/platform"
	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/juju/ratelimit"
	"github.com/metacubex/mihomo/adapter"
	_ "github.com/metacubex/mihomo/config" // init() sets dns.ParseNameServer, required by ParseProxy
	"github.com/metacubex/mihomo/constant"
)

// Result 存储节点检测结果
type Result struct {
	SourceID      string
	Proxy         map[string]any
	Openai        *platform.OpenAIResult
	Youtube       string
	Netflix       *platform.NetflixResult
	Google        bool
	Cloudflare    bool
	Disney        *platform.DisneyResult
	Gemini        string
	TikTok        string
	Claude        string
	Spotify       string
	IP            string
	IPRisk        string
	Country       string
	EgressASN, EgressOtherIP, EgressState, EgressProvider string
	Speed         int // KB/s
	SpeedMeasured bool
	QualityPassed bool
	ExportEligible bool
	LabName string
	Latency       time.Duration
	qualityProbeURL string
	qualityProbeTimeout time.Duration
}

// aliveResult 存活检测通过的中间结果
type aliveResult struct {
	Proxy   map[string]any
	Latency time.Duration
	qualityProbeURL string
	qualityProbeTimeout time.Duration
	egress egressObservation
}

// ProxyChecker 处理代理检测的主要结构体
// Per-stage counts live on package-level atomics (Progress / Available /
// MediaDone / FilterPassed / SpeedDone / SpeedOk) so both the CLI progress
// UI and the web admin API can read them without plumbing through a pointer.
type ProxyChecker struct {
	results    []Result
	stats      *RoundStats
	proxyCount int
	progress   int32 // alive-stage done count; shared with showProgress
	available  int32 // alive-stage pass count;  shared with showProgress
	resumed    map[int]*Result
	recordIDs  []candidateRecord
}

var Progress atomic.Uint32
var Available atomic.Uint32
var ProxyCount atomic.Uint32
var TotalBytes atomic.Uint64
var TotalSentBytes atomic.Uint64
var Phase atomic.Uint32 // 0=idle, 1=pipeline running

// Pipeline-wide live counters. These are 0 when idle and reflect
// how many items have cleared each stage during an active run.
// AliveDone/AliveOk mirror Progress/Available for backward-compat
// with the single-phase progress UI.
var (
	MediaDone    atomic.Uint32 // checkMedia completions (pass-through, never drops)
	FilterPassed atomic.Uint32 // items that matched the filter and entered speed/collector
	SpeedDone    atomic.Uint32 // checkSpeed completions (pass + fail)
	SpeedOk      atomic.Uint32 // measurements that meet min-speed
)

// PhaseResult 保存单个阶段的最终结果
type PhaseResult struct {
	Available uint32 `json:"available"`
	Total     uint32 `json:"total"`
}

// PhaseResults 保存各阶段最终结果，供前端展示历史数据
var PhaseResults [4]atomic.Pointer[PhaseResult] // index 1-3 对应三个阶段

func SavePhaseResult(phase int, available, total uint32) {
	if phase >= 1 && phase <= 3 {
		PhaseResults[phase].Store(&PhaseResult{Available: available, Total: total})
	}
}

func GetPhaseResult(phase int) *PhaseResult {
	if phase >= 1 && phase <= 3 {
		return PhaseResults[phase].Load()
	}
	return nil
}

func ResetPhaseResults() {
	for i := 1; i <= 3; i++ {
		PhaseResults[i].Store(nil)
	}
}

var progressPaused atomic.Bool
var progressRendered atomic.Bool

// activeCancelMu guards activeCancel.
var activeCancelMu sync.Mutex

// activeCancel cancels the currently running phase. nil when idle or
// between phases; the per-phase dispatcher installs and clears it.
var activeCancel context.CancelFunc

// RequestCancel aborts the currently running check phase, if any.
// Safe to call from any goroutine; no-op when idle.
// Phases installed after this call are unaffected (per-phase scope,
// matching the pre-context ForceClose-reset-between-phases behaviour).
//
// Deliberately silent: emitting a log here would land between the
// progress renderer's rows and get overwritten by the next frame's
// cursor-up escape. run() logs the cancellation after pauseProgress
// has parked the renderer.
func RequestCancel() {
	activeCancelMu.Lock()
	defer activeCancelMu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}
}

// installPhaseCancel registers cancel as the active phase canceller
// and returns a cleanup closure that cancels and clears it.
// Call the returned closure from a defer in the phase function.
func installPhaseCancel(cancel context.CancelFunc) func() {
	activeCancelMu.Lock()
	activeCancel = cancel
	activeCancelMu.Unlock()
	return func() {
		activeCancelMu.Lock()
		activeCancel = nil
		activeCancelMu.Unlock()
		cancel()
	}
}

var Bucket *ratelimit.Bucket

// effectiveConcurrency 计算阶段实际并发数
func effectiveConcurrency(phaseConcurrency, fallback, itemCount int) int {
	c := phaseConcurrency
	if c <= 0 {
		c = fallback
	}
	if itemCount < c {
		c = itemCount
	}
	if c < 1 {
		c = 1
	}
	return c
}

// Check 执行代理检测的主函数
var ErrNoCandidatesDue=errors.New("no candidates due for checking")

func Check(stats *RoundStats) ([]Result,error) { return CheckContext(context.Background(),stats) }
func CheckContext(parent context.Context, stats *RoundStats) (results []Result, retErr error) {
	if stats == nil {
		stats = &RoundStats{}
	}
	resetLabProgress()
	audit, err := newSourceAudit(os.Getenv("SUB_CHECK_AUDIT_DIR"))
	if err != nil {
		return nil, err
	}
	if audit != nil {
		stats.audit = audit
		stats.AuditDir = audit.dir
		if audit.quality!=nil {stats.QualityDir=audit.dir}
		defer func() {
			defer func() { stats.audit = nil }()
			if retErr != nil && audit.checkpoint {
				audit.store.close()
				return
			}
			if err := audit.finish(results, retErr); err != nil && retErr == nil {
				retErr = err
			}
		}()
	}
	probe, err := url.Parse(config.GlobalConfig.AliveTestUrl)
	if err != nil || probe.Scheme != "https" || probe.Hostname() == "" || probe.User != nil {
		return nil, fmt.Errorf("alive-test-url должен быть HTTPS-адресом без учётных данных")
	}
	proxyutils.ResetRenameCounter()

	ProxyCount.Store(0)
	Available.Store(0)
	Progress.Store(0)
	Phase.Store(0)

	TotalBytes.Store(0)
	TotalSentBytes.Store(0)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer installPhaseCancel(cancel)()
	if audit!=nil {audit.ctx=ctx;ctx=proxyutils.WithLabSourceBytes(ctx,func(n int){audit.sourceBodyBytes.Add(uint64(n))})}
	if audit != nil {
		ctx = proxyutils.WithLabSourceTiming(ctx, func(phase proxyutils.SourcePhase, start time.Time) {
			audit.timing[5+int(phase)].record(start)
		})
	}
	spool, err := newCandidateSpool(audit)
	if err != nil {
		return nil, fmt.Errorf("не удалось создать очередь проверки: %w", err)
	}
	defer spool.close()
	local := os.Getenv("SUB_CHECK_LOCAL_INPUT")
	if audit != nil && audit.control != nil {
		ctx=proxyutils.WithLabSourceTransport(ctx,audit.control.AllowHTTPSource)
		ctx=proxyutils.WithProtocolPolicy(ctx,audit.control.Protocols)
		if audit.control.ForceFull{labProgress.forceFull.Store(1)}
		if audit.quality!=nil{labProgress.qualityEnabled.Store(1)}
		ctx=proxyutils.WithLabSourceCount(ctx,func(n int){labProgress.sourceTotal.Store(uint64(n))})
		if audit.control.InputMode == "subscriptions" {
			local = ""
		}
		if audit.control.InputMode == "local" && local == "" {
			return nil, fmt.Errorf("SUB_CHECK_LOCAL_INPUT is not set")
		}
		if audit.control.Sources != nil {
			ctx = proxyutils.WithLabSources(ctx, *audit.control.Sources, audit.control.FetchWorkers)
		}
		if audit.store!=nil {ctx=proxyutils.WithLabSourceCache(ctx,&sourceCache{store:audit.store,control:audit.control})}
	}
	if audit != nil && audit.quality != nil && config.GlobalConfig.SaveMethod != "local" {
		return nil, fmt.Errorf("quality lab requires save-method: local; use explicit quality publication")
	}
	fetchStarted:=time.Now()
	var resumed map[int]*Result
	if audit != nil && audit.checkpoint {
		if err := audit.loadQueue(spool); err != nil {
			return nil, fmt.Errorf("восстановление очереди: %w", err)
		}
		resumed, err = audit.restoreResults(spool, stats)
		if err != nil {
			return nil, fmt.Errorf("восстановление результатов: %w", err)
		}
		config.GlobalProxies = nil
	} else if local != "" && audit != nil {
		labProgress.sourceTotal.Store(1)
		nodes, err := loadQualityInput(local)
		if err != nil {
			return nil, err
		}
		audit.source("local:quality-input", "ok", len(nodes))
		if err := spool.add(ctx, nodes); err != nil {
			return nil, err
		}
		if provenance := os.Getenv("SUB_CHECK_PROVENANCE_DIR"); provenance != "" {
			if err := audit.restoreProvenance(provenance); err != nil {
				return nil, fmt.Errorf("historical provenance: %w", err)
			}
		}
		config.GlobalProxies = nil
	} else {
		if err := spool.add(ctx, config.GlobalProxies); err != nil {
			return nil, err
		}
		config.GlobalProxies = nil
		if err := proxyutils.GetProxies(ctx, func(nodes []map[string]any) error {
			return spool.add(ctx, nodes)
		}, audit.source); err != nil {
			return nil, fmt.Errorf("не удалось загрузить узлы: %w", err)
		}
	}
	if audit!=nil {audit.timing[4].record(fetchStarted);labProgress.sourceReady.Store(1)}
	labProgress.parsed.Store(uint64(spool.total))
	if audit!=nil{labProgress.unique.Store(uint64(len(audit.nodes)))}
	labProgress.scheduled.Store(uint64(len(spool.records)))
	labProgress.queueReady.Store(1)
	if audit!=nil && len(spool.records)==0 {
		if len(audit.nodes)>0 {return nil,ErrNoCandidatesDue}
		return nil,fmt.Errorf("no usable candidate configurations")
	}
	if audit != nil && !audit.checkpoint {
		if err := audit.saveQueue(spool); err != nil {
			return nil, fmt.Errorf("сохранение очереди: %w", err)
		}
	}
	if audit!=nil && audit.quality!=nil && audit.quality.DirectBaseline && ctx.Err()==nil {audit.measureBaseline()}
	spool.seen = nil
	slog.Info("Подготовлена очередь проверки", "parsed", spool.total, "unique", len(spool.records))

	stats.Parsed = spool.total
	stats.Unique = len(spool.records)
	labProgress.parsed.Store(uint64(spool.total))
	if audit != nil {
		labProgress.unique.Store(uint64(len(audit.nodes)))
	}
	labProgress.scheduled.Store(uint64(len(spool.records)))
	checker := &ProxyChecker{stats: stats, resumed: resumed, recordIDs: spool.records}
	return checker.runCandidates(ctx, cancel, len(spool.records), spool.read, spool.totals, spool.priorities)
}

// run drives the 4-stage pipeline: dispatch → alive → media+filter → speed → collect.
// Stages run concurrently, connected by channels. SuccessLimit cancels the whole
// pipeline as soon as the collector has gathered N passing items; in-flight work
// is drained and un-dispatched items are discarded.
func (pc *ProxyChecker) run(proxies []map[string]any) ([]Result, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer installPhaseCancel(cancel)()
	totals := make(map[string]int)
	for _, proxy := range proxies {
		if source, ok := proxy["sub_url"].(string); ok {
			totals[source]++
		}
	}
	return pc.runCandidates(ctx, cancel, len(proxies), func(i int) (map[string]any, error) {
		return proxies[i], nil
	}, totals)
}

func (pc *ProxyChecker) runCandidates(ctx context.Context, cancel context.CancelFunc, total int,
	read func(int) (map[string]any, error), totals map[string]int, priorities ...[]uint8) ([]Result, error) {
	if config.GlobalConfig.TotalSpeedLimit != 0 {
		Bucket = ratelimit.NewBucketWithRate(float64(config.GlobalConfig.TotalSpeedLimit*1024*1024), int64(config.GlobalConfig.TotalSpeedLimit*1024*1024/10))
	} else {
		Bucket = ratelimit.NewBucketWithRate(float64(math.MaxInt64), int64(math.MaxInt64))
	}

	slog.Info("Checking candidates")
	slog.Info("Active parameters", "timeout", config.GlobalConfig.Timeout, "enable-speedtest", config.GlobalConfig.SpeedTestUrl != "", "min-speed", config.GlobalConfig.MinSpeed, "download-timeout", config.GlobalConfig.DownloadTimeout, "download-mb", config.GlobalConfig.DownloadMB, "total-speed-limit", config.GlobalConfig.TotalSpeedLimit)

	ResetPhaseResults()

	done := make(chan bool)
	if config.GlobalConfig.PrintProgress {
		go pc.showProgress(done)
	}

	// Capture the speed-test URL once at pipeline start so the current run
	// stays consistent even if the user edits config mid-check. Otherwise
	// flipping the URL to empty mid-run would cause every in-flight speed
	// request to fail (no host) and silently drop nearly all results.
	speedTestURL := config.GlobalConfig.SpeedTestUrl
	hasSpeedTest := speedTestURL != "" || (pc.stats != nil && pc.stats.audit != nil && pc.stats.audit.quality != nil)

	aliveConcurrency := effectiveConcurrency(config.GlobalConfig.Concurrent, config.GlobalConfig.Concurrent, total)
	mediaConcurrency := effectiveConcurrency(config.GlobalConfig.MediaConcurrent, config.GlobalConfig.Concurrent, total)
	speedConcurrency := effectiveConcurrency(config.GlobalConfig.SpeedConcurrent, config.GlobalConfig.Concurrent, total)
	qualityMode := pc.stats != nil && pc.stats.audit != nil && pc.stats.audit.quality != nil
	if pc.stats != nil && pc.stats.audit != nil && pc.stats.audit.control != nil {
		c := pc.stats.audit.control
		if c.AliveWorkers > 0 {
			aliveConcurrency = effectiveConcurrency(c.AliveWorkers, 32, total)
		}
		if qualityMode {
			mediaConcurrency = effectiveConcurrency(c.ContentWorkers, 16, total)
			speedConcurrency = effectiveConcurrency(c.SpeedWorkers, 2, total)
		}
	}
	slog.Info(fmt.Sprintf("Pipeline started: input=%d, workers (Availability/Content/Speed)=%d/%d/%d", total, aliveConcurrency, mediaConcurrency, speedConcurrency))

	// showProgress keeps reading pc.progress / pc.available / pc.proxyCount;
	// the alive stage owns these counters throughout the pipeline run.
	pc.resetPhaseCounters(total)
	Phase.Store(1)
	resumeProgress()

	// Compile filter patterns once; media workers re-use the slice.
	patterns := CompileFilterPatterns()
	if len(patterns) > 0 {
		slog.Info(fmt.Sprintf("Applying %d node filter expressions", len(patterns)))
	}

	// Channels sized to each stage's concurrency to keep buffering bounded.
	aliveIn := make(chan aliveTask, aliveConcurrency)
	mediaBuffer, speedBuffer := mediaConcurrency, speedConcurrency
	if qualityMode && !lowMemoryProfile() {
		mediaBuffer = max(mediaBuffer, 256)
		speedBuffer = max(speedBuffer, 128)
	}
	mediaIn := make(chan mediaEntry, mediaBuffer)
	speedIn := make(chan pipelineItem, speedBuffer)
	collectIn := make(chan pipelineItem, speedConcurrency)

	if config.GlobalConfig.ShuffleTestOrder {
		slog.Info("Candidate order shuffled; output order preserved")
	}

	// Dispatcher
	pc.restoreProgress()
	dispatch := make(chan error, 1)
	go func() {
		dispatch <- pc.pipelineDispatch(ctx, total, read, aliveIn, priorities...)
	}()

	// Alive workers
	aliveWg := pc.startAliveWorkers(ctx, aliveConcurrency, aliveIn, mediaIn)
	go func() { aliveWg.Wait(); close(mediaIn) }()

	// Media workers (filter runs inline on each passing item)
	mediaWg := pc.startMediaWorkers(ctx, mediaConcurrency, mediaIn, speedIn, collectIn, hasSpeedTest, patterns)
	go func() {
		mediaWg.Wait()
		close(speedIn)
		if !hasSpeedTest {
			close(collectIn)
		}
	}()

	// Speed workers (optional)
	if hasSpeedTest {
		speedWg := pc.startSpeedWorkers(ctx, speedConcurrency, speedIn, collectIn, speedTestURL)
		go func() { speedWg.Wait(); close(collectIn) }()
	}

	// Collector: place items in pre-allocated slots to preserve subscription order.
	// The SuccessLimit hit notice is *not* logged here: emitting slog output
	// mid-render interleaves with the progress writer and breaks cursor-up
	// positioning. We remember whether we tripped the limit and log it after
	// pauseProgress has parked the renderer.
	out := make([]*Result, total)
	var finalPassed int32
	for i, r := range pc.resumed {
		out[i] = r
		if r != nil { finalPassed++ }
	}
	limitHit := false
	for item := range collectIn {
		r := item.r
		if len(pc.recordIDs) != 0 && pc.stats.audit != nil && pc.stats.audit.checkpoint && ctx.Err() == nil {
			a := pc.stats.audit
			if err := a.checkpointResult(pc.recordIDs[item.idx].ID, r); err != nil { a.rememberStoreError(err) }
		}
		out[item.idx] = &r
		finalPassed++
		if !qualityMode && config.GlobalConfig.SuccessLimit > 0 && finalPassed >= config.GlobalConfig.SuccessLimit && !limitHit {
			limitHit = true
			cancel()
		}
	}

	pauseProgress()

	if limitHit {
		slog.Warn(fmt.Sprintf("Success limit reached: %d; stopping pipeline", config.GlobalConfig.SuccessLimit))
	} else if ctx.Err() != nil {
		// External cancel (RequestCancel via SIGHUP / HTTP force-close).
		// Logged here rather than in RequestCancel because emitting it
		// while the progress renderer is still drawing would let the
		// next frame's cursor-up escape overwrite the warn line.
		slog.Warn("Cancellation requested; pipeline stopped")
	}

	// Snapshot per-stage results. Totals cascade: alive counts against input,
	// media counts against alive, speed counts against filter-passed.
	aliveOk := Available.Load()
	mediaDone := MediaDone.Load()
	filterPassed := FilterPassed.Load()
	SavePhaseResult(1, aliveOk, uint32(total))
	SavePhaseResult(2, mediaDone, aliveOk)
	if hasSpeedTest {
		SavePhaseResult(3, SpeedOk.Load(), filterPassed)
	}

	// Flatten in subscription order, dropping empty slots.
	pc.results = make([]Result, 0, finalPassed)
	for _, r := range out {
		if r != nil {
			pc.results = append(pc.results, *r)
		}
	}

	if config.GlobalConfig.PrintProgress {
		done <- true
	}
	Phase.Store(0)

	if err := <-dispatch; err != nil {
		return nil, err
	}
	if !limitHit && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	slog.Info(fmt.Sprintf("Alive nodes: %d", aliveOk))
	if len(patterns) > 0 {
		slog.Info(fmt.Sprintf("Nodes before filter: %d; after filter: %d", mediaDone, filterPassed))
	} else if hasSpeedTest {
		slog.Info(fmt.Sprintf("Content stage passes: %d", filterPassed))
	}
	slog.Info(fmt.Sprintf("Available nodes: %d", len(pc.results)))
	slog.Info(fmt.Sprintf("Total test traffic: %.3f GB", float64(TotalBytes.Load())/1024/1024/1024))

	pc.checkSubscriptionSuccessRate(totals)

	return pc.results, nil
}

// ======= Pipeline types =======

// aliveTask is an input proxy plus its original index (for order preservation).
type aliveTask struct {
	idx   int
	proxy map[string]any
}

// mediaEntry carries an alive-pass proxy into the media stage.
type mediaEntry struct {
	idx int
	a   aliveResult
}

// pipelineItem flows through filter, speed test, and the collector.
type pipelineItem struct {
	idx int
	r   Result
}

// ======= Pipeline stages =======
//
// The pipeline runs alive / media+filter / speed concurrently, connected
// by channels. An idx field rides along each item so the collector can
// restore original subscription order before emitting the final slice.
//
// Cancellation: a single context.Context covers the entire pipeline.
// SuccessLimit causes the collector to cancel it once N passes have been
// gathered; goroutines then drain their inputs and exit.

// pipelineDispatch feeds proxies into the alive stage. By default it dispatches
// in subscription order; with shuffle-test-order on, it dispatches in a random
// permutation so same-airport / multi-protocol nodes don't cluster in one test
// window. Either way each task carries its original index, so the collector
// restores subscription order on output regardless of dispatch sequence.
// Closes out on exit and honours ctx cancellation.
func (pc *ProxyChecker) pipelineDispatch(ctx context.Context, total int, read func(int) (map[string]any, error), out chan<- aliveTask, priorities ...[]uint8) error {
	defer close(out)

	order := make([]int, total)
	for i := range order {
		order[i] = i
	}
	if config.GlobalConfig.ShuffleTestOrder {
		rand.Shuffle(len(order), func(a, b int) { order[a], order[b] = order[b], order[a] })
	}

	if len(priorities) > 0 && len(priorities[0]) == total {
		order = labPriorityOrder(order, priorities[0])
	}

	for _, i := range order {
		if ctx.Err() != nil {
			return nil
		}
		if _, ok := pc.resumed[i]; ok { continue }
		node, err := read(i)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case out <- aliveTask{idx: i, proxy: node}:
		}
	}
	return nil
}

// startAliveWorkers spawns n alive-check workers.
// Cancellation policy (middle stage): when cancel fires, workers stop
// pulling new items from their input queue *and* allow in-flight items
// to be dropped at the send boundary via a ctx-aware select. This
// prevents items queued at the time of cancel from triggering wasted
// work in the downstream media / speed stages.
// Items already classified as "passed speed" never get dropped — see
// startSpeedWorkers for the asymmetric policy at the last boundary.
func (pc *ProxyChecker) startAliveWorkers(ctx context.Context, n int, in <-chan aliveTask, out chan<- mediaEntry) *sync.WaitGroup {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range in {
				if ctx.Err() != nil {
					return
				}
				started:=time.Now()
				r := pc.checkAlive(t.proxy)
				if pc.stats!=nil&&pc.stats.audit!=nil{pc.stats.audit.timing[0].record(started)}
				pc.incrementProgress()
				if r == nil {
					continue
				}
				pc.incrementAvailable()
				select {
				case <-ctx.Done():
					return
				case out <- mediaEntry{idx: t.idx, a: *r}:
				}
			}
		}()
	}
	return &wg
}

// startMediaWorkers spawns n media-check workers.
// checkMedia always produces a Result; the worker applies the filter inline
// and forwards passing items to speedOut (hasSpeed) or collectOut (!hasSpeed).
// Cancellation policy:
//   - hasSpeed: middle stage, ctx-aware select on speedOut (drops on cancel
//     race so cancel-dropped items don't waste a ~10s speed test)
//   - !hasSpeed: last stage, unconditional send to collectOut so items
//     classified as passing the filter are never dropped at the final hop
func (pc *ProxyChecker) startMediaWorkers(
	ctx context.Context,
	n int,
	in <-chan mediaEntry,
	speedOut, collectOut chan<- pipelineItem,
	hasSpeed bool,
	patterns []*regexp.Regexp,
) *sync.WaitGroup {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for entry := range in {
				if ctx.Err() != nil {
					return
				}
				started:=time.Now()
				res := pc.checkMedia(entry.a)
				if pc.stats!=nil&&pc.stats.audit!=nil{pc.stats.audit.timing[1].record(started);if res!=nil&&res.Country!=""&&res.Country!="XX"&&res.Country!="ZZ"{labProgress.geoPass.Add(1)};labProgress.geoDone.Add(1)}
				MediaDone.Add(1)
				if res == nil || (!qualityModeFor(pc) && !MatchesFilter(*res, patterns)) {
					continue
				}
				FilterPassed.Add(1)
				if pc.stats != nil && pc.stats.audit != nil && pc.stats.audit.quality != nil {
					started:=time.Now()
					prepared:=pc.stats.audit.prepareQuality(res)
					pc.stats.audit.timing[2].record(started)
					if !prepared {
						// Content/stability failures stay in the alive output
						// without taking a scarce bandwidth worker.
						collectOut <- pipelineItem{idx: entry.idx, r: *res}
						continue
					}
				}
				if hasSpeed {
					select {
					case <-ctx.Done():
						return
					case speedOut <- pipelineItem{idx: entry.idx, r: *res}:
					}
				} else {
					// last stage — collector always reads collectIn, so the
					// unconditional send never blocks; guarantees every
					// filter-passed item ends up in the output.
					collectOut <- pipelineItem{idx: entry.idx, r: *res}
				}
			}
		}()
	}
	return &wg
}

// startSpeedWorkers spawns n speed-test workers.
// All eligible items reach the collector. Speed is independent of liveness.
// ctx.Err is only checked at the top of the loop to avoid starting a
// fresh ~10s speed test once we've already tripped SuccessLimit.
//
// speedTestURL is passed through (captured at pipeline start) so the
// run stays self-consistent even if the user edits SpeedTestUrl in
// the config file mid-check.
func (pc *ProxyChecker) startSpeedWorkers(ctx context.Context, n int, in <-chan pipelineItem, out chan<- pipelineItem, speedTestURL string) *sync.WaitGroup {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range in {
				if ctx.Err() != nil {
					return
				}
				started:=time.Now()
				pc.checkSpeed(&item.r, speedTestURL)
				if pc.stats!=nil&&pc.stats.audit!=nil{pc.stats.audit.timing[3].record(started)}
				SpeedDone.Add(1)
				if (pc.stats != nil && pc.stats.audit != nil && pc.stats.audit.quality != nil && item.r.QualityPassed) ||
					((pc.stats == nil || pc.stats.audit == nil || pc.stats.audit.quality == nil) && item.r.SpeedMeasured && item.r.Speed >= config.GlobalConfig.MinSpeed) {
					SpeedOk.Add(1)
				}
				out <- item
			}
		}()
	}
	return &wg
}

// checkAlive 检测单个代理是否存活
func (pc *ProxyChecker) checkAlive(proxy map[string]any) *aliveResult {
	return pc.checkAliveWithHint(proxy,"",0,false)
}

func (pc *ProxyChecker) checkAliveWithHint(proxy map[string]any,preferred string,timeout time.Duration, observeEgress bool) *aliveResult {
	if !isRemoteLabProxy(proxy) {
		pc.stats.recordProbe(proxy, "non_proxy_type")
		return nil
	}
	if os.Getenv("SUB_CHECK_SKIP") != "" {
		return &aliveResult{Proxy: proxy}
	}

	httpClient := createClientWithTimeout(proxy, pc.stats != nil && pc.stats.audit != nil,timeout)
	if httpClient == nil {
		pc.stats.recordProbe(proxy, "invalid_config")
		return nil
	}
	defer httpClient.Close()

	httpClient.Client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	started := time.Now()
	var alive bool
	var err error
	var qualityProbeURL string
	var latency time.Duration
	var probeCtx context.Context
	if pc.stats != nil && pc.stats.audit != nil {
		probeCtx = pc.stats.audit.ctx
	}
	if qualityModeFor(pc) || config.GlobalConfig.AliveTestUrl == config.DefaultAliveTestURL {
		qualityProbeURL, latency, err = qualityAvailability(probeCtx, httpClient.Client, config.GlobalConfig.AliveTestUrl, preferred)
		alive = err == nil
	} else {
		alive, err = platform.CheckAlive(httpClient.Client)
		latency = time.Since(started)
	}
	if err != nil {
		if probeCtx != nil && probeCtx.Err() != nil {
			return nil
		}
		reason := probeFailure(err)
		pc.stats.recordProbe(proxy, reason)
		slog.Debug("Не пройдена проверка доступности", "reason", reason)
		return nil
	}
	if !alive {
		pc.stats.recordProbe(proxy, "http_status")
		return nil
	}

	pc.stats.recordProbe(proxy, "", latency)
	result := &aliveResult{Proxy: proxy, Latency: latency, qualityProbeURL: qualityProbeURL, qualityProbeTimeout: timeout}
	if observeEgress {
		result.egress = observeProbeEgress(probeCtx, httpClient.Client)
	}
	return result
}

// checkSpeed attaches a measurement when the speed test succeeds.
func (pc *ProxyChecker) checkSpeed(r *Result, speedTestURL string) {
	if os.Getenv("SUB_CHECK_SKIP") != "" {
		return
	}

	if pc.stats != nil && pc.stats.audit != nil && pc.stats.audit.quality != nil {
		pc.stats.audit.checkQuality(r)
		return
	}

	httpClient := createClient(r.Proxy, pc.stats != nil && pc.stats.audit != nil)
	if httpClient == nil {
		return
	}
	defer httpClient.Close()

	if pc.stats != nil && pc.stats.audit != nil {
		speed, err := auditSpeed(httpClient.Client, speedTestURL)
		if err == nil {
			r.Speed = speed
			r.SpeedMeasured = true
		}
		return
	}
	speed, _, err := platform.CheckSpeed(httpClient.Client, Bucket, httpClient.BytesRead, speedTestURL)
	if err != nil {
		return
	}

	r.Speed = speed
	r.SpeedMeasured = true
}

// checkMedia 执行流媒体检测和必要的国家查询。
// 不会丢弃节点,不会修改 proxy["name"];检测结果写入 Result 的结构化字段。
// Counter updates are owned by the caller (media pipeline worker).
func (pc *ProxyChecker) checkMedia(a aliveResult) *Result {
	res := &Result{Proxy: a.Proxy, Latency: a.Latency, qualityProbeURL: a.qualityProbeURL,qualityProbeTimeout:a.qualityProbeTimeout}

	if os.Getenv("SUB_CHECK_SKIP") != "" {
		return res
	}

	httpClient := createClientWithTimeout(a.Proxy, pc.stats != nil && pc.stats.audit != nil,a.qualityProbeTimeout)
	if httpClient == nil {
		return res
	}
	defer httpClient.Close()

	if qualityModeFor(pc) && !pc.stats.audit.catalogWeb {
		v,other,state:=resolveEgress(pc.stats.audit.ctx,httpClient.Client)
		res.Country,res.IP,res.EgressASN,res.EgressProvider=v.Country,v.IP,v.ASN,v.Provider
		res.EgressOtherIP,res.EgressState=other,state
	} else if !qualityModeFor(pc) {res.Country, res.IP = proxyutils.GetProxyCountry(httpClient.Client)}
	if config.GlobalConfig.MediaCheck {
		mediaTimeout := config.GlobalConfig.MediaCheckTimeout
		if mediaTimeout <= 0 {
			mediaTimeout = 10
		}
		mediaClient := &http.Client{
			Transport: httpClient.Client.Transport,
			Timeout:   time.Duration(mediaTimeout) * time.Second,
		}

		// 并行检测所有平台
		var mediaWg sync.WaitGroup
		for _, plat := range config.GlobalConfig.Platforms {
			switch plat {
			case "openai":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					res.Openai = platform.CheckOpenAI(mediaClient)
				}()
			case "youtube":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					if region, _ := platform.CheckYoutube(mediaClient); region != "" {
						res.Youtube = region
					}
				}()
			case "netflix":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					nf, _ := platform.CheckNetflix(mediaClient)
					res.Netflix = nf
				}()
			case "disney":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					d, _ := platform.CheckDisney(mediaClient)
					res.Disney = d
				}()
			case "gemini":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					if region, _ := platform.CheckGemini(mediaClient); region != "" {
						res.Gemini = region
					}
				}()
			case "claude":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					if region, _ := platform.CheckClaude(mediaClient); region != "" {
						res.Claude = region
					}
				}()
			case "spotify":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					if region, _ := platform.CheckSpotify(mediaClient); region != "" {
						res.Spotify = region
					}
				}()
			case "iprisk":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					if res.IP == "" {
						return
					}
					risk, err := platform.CheckIPRisk(mediaClient, res.IP)
					if err == nil {
						res.IPRisk = risk
					} else {
						slog.Debug("Не удалось проверить ограничения выходного IP")
					}
				}()
			case "tiktok":
				mediaWg.Add(1)
				go func() {
					defer mediaWg.Done()
					if region, _ := platform.CheckTikTok(mediaClient); region != "" {
						res.TikTok = region
					}
				}()
			}
		}
		mediaWg.Wait()
	}

	return res
}

// pauseProgress 暂停进度条并换行，确保后续日志不会与进度条混在一行
func pauseProgress() {
	progressPaused.Store(true)
	time.Sleep(150 * time.Millisecond) // 等待进度条goroutine停止输出
	if progressRendered.Load() {
		fmt.Println()                 // 仅在进度条实际输出过时才换行
		progressRendered.Store(false) // 标记换行已收尾,避免后续 done 信号重复换行
	}
}

// resumeProgress 恢复进度条显示
func resumeProgress() {
	progressRendered.Store(false)
	progressPaused.Store(false)
}

// 辅助方法
func (pc *ProxyChecker) incrementProgress() {
	atomic.AddInt32(&pc.progress, 1)
	Progress.Add(1)
}

func (pc *ProxyChecker) incrementAvailable() {
	atomic.AddInt32(&pc.available, 1)
	Available.Add(1)
}

func (pc *ProxyChecker) resetPhaseCounters(count int) {
	// Cancellation is scoped per-phase via installPhaseCancel, no reset needed here.
	pc.proxyCount = count
	atomic.StoreInt32(&pc.progress, 0)
	atomic.StoreInt32(&pc.available, 0)
	Progress.Store(0)
	Available.Store(0)
	ProxyCount.Store(uint32(count))

	// Reset downstream pipeline counters as well so a fresh run doesn't
	// inherit totals from a previous one (affects both the web admin UI
	// and the three-line CLI progress renderer).
	MediaDone.Store(0)
	FilterPassed.Store(0)
	SpeedDone.Store(0)
	SpeedOk.Store(0)
}

// checkSubscriptionSuccessRate 检查订阅成功率并发出警告
func (pc *ProxyChecker) checkSubscriptionSuccessRate(totals map[string]int) {
	// 统计每个订阅的节点总数和成功数
	subStats := make(map[string]struct {
		total   int
		success int
	})

	for source, count := range totals {
		stats := subStats[source]
		stats.total = count
		subStats[source] = stats
	}

	// 统计成功节点的订阅来源
	for i := range pc.results {
		result := &pc.results[i]
		if result.Proxy != nil {
			if subUrl, ok := result.Proxy["sub_url"].(string); ok {
				stats := subStats[subUrl]
				stats.success++
				subStats[subUrl] = stats
				result.SourceID = sourceID(subUrl)
			}
			delete(result.Proxy, "sub_url")
			// 可以保持127.0.0.1:8199/sub/all.yaml中的节点tag
			if subTag, ok := result.Proxy["sub_tag"].(string); ok {
				if subTag == "" {
					delete(result.Proxy, "sub_tag")
				}
			}
		}
	}

	if pc.stats != nil {
		pc.stats.Sources = make(map[string]SourceCounts, len(subStats))
	}
	for subUrl, stats := range subStats {
		if pc.stats != nil {
			pc.stats.Sources[sourceID(subUrl)] = SourceCounts{Unique: stats.total, Usable: stats.success}
		}
		if stats.total > 0 {
			successRate := float32(stats.success) / float32(stats.total)

			// 如果成功率低于x，发出警告
			if successRate < config.GlobalConfig.SuccessRate {
				slog.Warn("Низкая доля рабочих узлов", "source_id", sourceID(subUrl),
					"total", stats.total,
					"passed", stats.success,
					"pass_ratio", fmt.Sprintf("%.2f%%", successRate*100))
			} else {
				slog.Debug("Статистика подписки", "source_id", sourceID(subUrl),
					"total", stats.total,
					"passed", stats.success,
					"pass_ratio", fmt.Sprintf("%.2f%%", successRate*100))
			}
		}
	}
}

func sourceID(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return fmt.Sprintf("%x", sum[:12])
}

func probeFailure(err error) string {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var reasons []string
		for _, failure := range joined.Unwrap() {
			reasons = append(reasons, probeFailure(failure))
		}
		if len(reasons) > 1 && reasons[0] != reasons[1] {
			return "availability_" + strings.Join(reasons, "_")
		}
		if len(reasons) != 0 {
			return reasons[0]
		}
	}
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns):
		return "dns"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case errors.Is(err, io.EOF):
		return "eof"
	}
	detail := err.Error()
	switch {
	case strings.Contains(detail, "unexpected HTTP status:"):
		return "http_status"
	case strings.Contains(detail, "REALITY authentication failed"):
		return "reality_authentication"
	case strings.Contains(detail, "tls:") || strings.Contains(detail, "x509:"):
		return "tls"
	default:
		return "connection"
	}
}

// statsConn wraps net.Conn to count bytes read and apply rate limiting
type statsConn struct {
	net.Conn
	bytesRead *uint64
	bytesWritten *uint64
	bucket    *ratelimit.Bucket
}

func (c *statsConn) Read(b []byte) (n int, err error) {
	// 速度限制（全局）
	if c.bucket != nil {
		c.bucket.Wait(int64(len(b)))
	}

	n, err = c.Conn.Read(b)
	atomic.AddUint64(c.bytesRead, uint64(n))

	return n, err
}

func(c *statsConn)Write(b []byte)(int,error){n,e:=c.Conn.Write(b);if c.bytesWritten!=nil{atomic.AddUint64(c.bytesWritten,uint64(n))};return n,e}

// CreateClient creates and returns an http.Client with a Close function
type ProxyClient struct {
	*http.Client
	proxy     constant.Proxy
	BytesRead *uint64
	BytesWritten *uint64

	ctx    context.Context // done on Close, stops watchdog
	cancel context.CancelFunc
}

func CreateClient(mapping map[string]any) *ProxyClient {
	return createClient(mapping, false)
}

func createClient(mapping map[string]any, managed bool) *ProxyClient {
	return createClientWithTimeout(mapping,managed,0)
}

func createClientWithTimeout(mapping map[string]any,managed bool,timeout time.Duration)*ProxyClient{
	if timeout<=0{timeout=time.Duration(config.GlobalConfig.Timeout)*time.Millisecond}
	var options []adapter.ProxyOption
	if managed && !proxyutils.LabTrustedNetwork() {
		options = append(options, adapter.WithDialerForAPI(proxyutils.LabPublicDialer{
			MihomoDNS: true, Timeout: timeout,
		}))
	}
	proxy, err := adapter.ParseProxy(mapping, options...)
	if err != nil {
		reason := "invalid_configuration"
		switch {
		case strings.Contains(err.Error(), "unknown method"):
			reason = "unknown_cipher"
		case strings.Contains(err.Error(), "REALITY requires TLS"):
			reason = "reality_without_tls"
		}
		slog.Debug("Не удалось создать клиент Mihomo", "type", mapping["type"], "reason", reason)
		return nil
	}

	var bytesRead,bytesWritten uint64
	baseTransport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var u16Port uint16
			if port, err := strconv.ParseUint(port, 10, 16); err == nil {
				u16Port = uint16(port)
			}
			conn, err := proxy.DialContext(ctx, &constant.Metadata{
				Host:    host,
				DstPort: u16Port,
			})
			if err != nil {
				return nil, err
			}
			return &statsConn{
				Conn:      conn,
				bytesRead: &bytesRead,
				bytesWritten:&bytesWritten,
				bucket:    Bucket,
			}, nil
		},
		DisableKeepAlives: true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	pc := &ProxyClient{
		Client: &http.Client{
			Timeout:   timeout,
			Transport: baseTransport,
		},
		proxy:     proxy,
		BytesRead: &bytesRead,
		BytesWritten:&bytesWritten,
		ctx:       ctx,
		cancel:    cancel,
	}
	go pc.watchdog(mapping["name"], clientLifetime())
	return pc
}

// clientLifetime is a hang backstop, not a request timeout:
// 10x the largest per-request timeout, at least 10 minutes.
func clientLifetime() time.Duration {
	d := time.Duration(config.GlobalConfig.Timeout) * time.Millisecond
	d = max(d, time.Duration(config.GlobalConfig.MediaCheckTimeout)*time.Second)
	d = max(d, time.Duration(config.GlobalConfig.DownloadTimeout)*time.Second)
	return max(10*d, 10*time.Minute)
}

// watchdog closes the proxy every second after lifetime until Close is called.
// Some transports ignore request timeouts (e.g. mihomo gun stuck in initOnce)
// and gun rebuilds its transport after Close, so one Close is not enough.
func (pc *ProxyClient) watchdog(name any, lifetime time.Duration) {
	timer := time.NewTimer(lifetime)
	defer timer.Stop()
	select {
	case <-pc.ctx.Done():
		return
	case <-timer.C:
	}

	slog.Warn("Node check timed out; closing connection", "proxy", name)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		pc.proxy.Close()
		select {
		case <-pc.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Close closes the proxy client and cleans up resources
// 防止底层库有一些泄露，所以这里手动关闭
func (pc *ProxyClient) Close() {
	if pc.cancel != nil {
		pc.cancel()
	}

	if pc.Client != nil {
		pc.Client.CloseIdleConnections()
	}

	// 即使这里不关闭，底层GC的时候也会自动关闭
	// 这里及时的关闭，方便内存回收
	// 某些底层传输协议的 Close 可能阻塞，超时后放弃等待交由 GC 回收
	if pc.proxy != nil {
		proxy := pc.proxy
		done := make(chan struct{})
		go func() {
			proxy.Close()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			slog.Debug(fmt.Sprintf("Proxy close timed out: %v", proxy))
		}
	}
	pc.Client = nil

	if pc.BytesRead != nil {
		TotalBytes.Add(atomic.LoadUint64(pc.BytesRead))
	}
	if pc.BytesWritten!=nil{TotalSentBytes.Add(atomic.LoadUint64(pc.BytesWritten))}
}

func qualityModeFor(pc *ProxyChecker) bool {return pc.stats!=nil && pc.stats.audit!=nil && pc.stats.audit.quality!=nil}

func isRemoteLabProxy(p map[string]any) bool {
	t,ok:=p["type"].(string)
	if !ok{return false}
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "", "direct","reject","reject-drop","dns","pass","compatible","selector","fallback","load-balance","url-test","relay":return false
	}
	server,ok:=p["server"].(string)
	return ok && strings.TrimSpace(server)!=""
}
