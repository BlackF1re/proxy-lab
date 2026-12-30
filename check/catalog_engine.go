package check

import (
	"context"
	"bytes"
	"errors"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
		"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/juju/ratelimit"
)

func CatalogEngineEnabled()bool{return os.Getenv("PROXY_LAB_ENGINE")=="catalog"}

type catalogRuntime struct{
 pending chan *catalogJob
 geo geoStats
 qualityQueue chan *catalogJob
 dbLimit atomic.Int32
 dbSlowWindows int
 speedSamples,speedFailures,speedFallbacks atomic.Uint64
 healthyUntil atomic.Int64
 primaryIndex atomic.Int32
 quotaThrottled atomic.Int32
 attempts atomic.Uint64
 confirmations atomic.Uint64
 shareFailures atomic.Uint64
 dirty atomic.Bool
 ranking probeRanking
 stages catalogStages
 accepted atomic.Uint64
 newlyAccepted atomic.Uint64
 oldestCheck atomic.Int64
 nextExpiry atomic.Int64
	catalog *labCatalog
	base string
	health catalogHealth
	uncertain atomic.Uint64
	suspect atomic.Uint64
	speedGate chan struct{}
	probeLimit atomic.Int32
	qualityLimit atomic.Int32
	probes atomic.Uint64
	newProbes atomic.Uint64
	aliveProbes atomic.Uint64
	failedProbes atomic.Uint64
	qualities atomic.Uint64
	sourcePasses atomic.Uint64
	sourceError atomic.Bool
	lastWorkerError atomic.Int64
	memoryPressure atomic.Bool
	diskPressure atomic.Bool
	catalogFull atomic.Bool
	storageBytes atomic.Int64
	freeBytes atomic.Int64
	storageLimit int64
	cpuPressure atomic.Bool
	cpuPercent atomic.Int32
	hostCPUPercent atomic.Int32
	hardCPUQuota atomic.Bool
	governor routerGovernor
	trafficGate routerTrafficGate
	routingGate routerPauseGate
	routingPause atomic.Bool
	trafficBusy atomic.Bool
	forwardPPS atomic.Int64
	forwardThreshold float64
	memoryConfigured int64
	memoryTarget atomic.Int64
	memoryTick int
	observer func(catalogGovernorSample)
	criticalPressure atomic.Bool
	criticalMemory atomic.Bool
	probeCancels map[int]context.CancelFunc
	sourceCancel context.CancelFunc
	targetCPU atomic.Int32
	systemAvailable atomic.Int64
	pressureReason atomic.Value
	ioPressure atomic.Bool
	qualityCancelMu sync.Mutex
	qualityCancels map[int]context.CancelFunc
	pressureEpoch atomic.Uint64

	admission catalogAdmission
	resource catalogResource
	qualityBudget *catalogQualityBudget
	lastStatusTime time.Time
	lastProbeCount uint64
	lastNewProbeCount uint64
	lastAliveProbeCount uint64
	lastFailedProbeCount uint64
	lastQualityCount uint64
	startedAt int64
	lastPublication atomic.Int64
	published atomic.Int64
}

func catalogWait(ctx context.Context,d time.Duration)bool{
	t:=time.NewTimer(d)
	defer t.Stop()
	select{case <-ctx.Done():return false;case <-t.C:return true}
}

func (r *catalogRuntime) workerFailed(operation string, err error){
	r.lastWorkerError.Store(time.Now().Unix())
	// SQL and transport errors may contain raw source credentials. Keep
	// diagnostics generic on the public console.
	slog.Warn("Catalog worker operation failed","operation",operation,"kind",fmt.Sprintf("%T",err))
}

func (r *catalogRuntime) release(job *catalogJob,quality bool){
	ctx,cancel:=context.WithTimeout(context.Background(),35*time.Second)
	defer cancel()
	if err:=r.catalog.releaseJob(ctx,job,quality,time.Now());err!=nil{r.workerFailed("release",err)}
}

func catalogAudit(ctx context.Context,c *LabControl,node map[string]any)*sourceAudit{
	id:=proxyutils.ConfigID(node)
	return &sourceAudit{ctx:ctx,control:c,quality:c.Quality,nodes:map[string]*auditNode{id:{server:auditField(node["server"])}},qualityResults:map[string]qualityOutcome{}}
}

func(r *catalogRuntime) trackProbe(index int,cancel context.CancelFunc){
 r.qualityCancelMu.Lock()
 defer r.qualityCancelMu.Unlock()
 if r.probeCancels==nil{r.probeCancels=make(map[int]context.CancelFunc)}
 if cancel==nil{delete(r.probeCancels,index)}else{
  r.probeCancels[index]=cancel
  if r.criticalPressure.Load()||r.routingPause.Load(){cancel()}
 }
}
func(r *catalogRuntime) trackSource(cancel context.CancelFunc){
 r.qualityCancelMu.Lock()
 defer r.qualityCancelMu.Unlock()
 r.sourceCancel=cancel
 if cancel!=nil&&(r.criticalMemory.Load()||r.routingPause.Load()){cancel()}
}
func(r *catalogRuntime) cancelCritical(){
 r.qualityCancelMu.Lock()
 defer r.qualityCancelMu.Unlock()
 for _,cancel:=range r.probeCancels{cancel()}
 // A CPU quota already protects routing; do not repeatedly discard an
 // entire parsed snapshot due only to CPU contention. Memory emergencies
 // still abort the transaction and preserve the previous snapshot.
 if (r.criticalMemory.Load()||r.routingPause.Load())&&r.sourceCancel!=nil{r.sourceCancel()}
}

func(r *catalogRuntime) probeWorker(ctx context.Context,index int){
	var started time.Time
 defer r.trackProbe(index,nil)
 for ctx.Err()==nil{
  r.trackProbe(index,nil)
  if !started.IsZero()&&!r.hardCPUQuota.Load(){
   delay:=catalogProbeCooldown(time.Since(started),float64(r.cpuPercent.Load())/100,float64(r.targetCPU.Load())/100)
   if delay>0&&!catalogWait(ctx,delay){return}
  }
  started=time.Time{}
		if r.routingPause.Load()||r.diskPressure.Load()||index>=int(r.probeLimit.Load()){
            if !catalogWait(ctx,250*time.Millisecond){return};continue
        }
        var j *catalogJob
        select{
        case <-ctx.Done():return
        case <-time.After(time.Second):continue
        case j=<-r.pending:
        }
        if time.Since(j.claimed)>probeLease-125*time.Second {r.release(j,false);continue}
        if r.routingPause.Load()||r.diskPressure.Load()||index>=int(r.probeLimit.Load()){
            select{case r.pending<-j:default:r.release(j,false)}
            continue
        }
        r.stages.wait.record(j.claimed)
        started=time.Now()
        taskCtx,cancel:=context.WithTimeout(ctx,45*time.Second)
        r.trackProbe(index,cancel)
		if taskCtx.Err()!=nil{cancel();r.release(j,false);continue}
		epoch:=r.pressureEpoch.Load()
		r.attempts.Add(1)
        if j.suspected{r.confirmations.Add(1)}
        result,reason:=r.fastProbe(taskCtx,j)
        if result!=nil{
			j.preferred,j.timeout=result.qualityProbeURL,result.qualityProbeTimeout
			j.egress = result.egress
		}
		if taskCtx.Err()!=nil{
			r.uncertain.Add(1)
			cancel()
			r.release(j,false)
			continue
		}
		cancel()
        r.trackProbe(index,nil)
        taskCtx,cancel=context.WithTimeout(ctx,75*time.Second)
        // Succeed immediately, but require a healthy control path before
		// recording a negative observation.
		var latency time.Duration
		if result!=nil{latency=result.Latency}
		if result==nil && reason!="invalid_config" && reason!="non_proxy_type" {
			if epoch!=r.pressureEpoch.Load()||r.memoryPressure.Load()||r.cpuPressure.Load()||r.healthyUntil.Load()<=time.Now().Unix() {
				r.uncertain.Add(1);cancel();r.release(j,false);continue
			}
			deferred,err:=r.catalog.confirmProbeFailure(taskCtx,j,time.Now(),reason)
			if err!=nil{cancel();r.workerFailed("confirm_probe",err);r.release(j,false);continue}
			if deferred{r.suspect.Add(1);if j.class==catalogAlive{r.dirty.Store(true)};cancel();continue}
		}
		checked:=time.Now()
        ok,err:=r.catalog.completeProbe(taskCtx,j,result!=nil,latency,checked,reason)
        r.stages.write.record(checked)
		cancel()
		if err!=nil{r.workerFailed("complete_probe",err);r.release(j,false)}else if ok{
			r.probes.Add(1)
            r.ranking.observe(j,result!=nil)
            if result!=nil||j.class==catalogAlive{r.dirty.Store(true)}
            if result!=nil{
                r.accepted.Add(1)
                if j.class!=catalogAlive{r.newlyAccepted.Add(1)}
            }
			switch j.class{
			case catalogNew:r.newProbes.Add(1)
			case catalogAlive:r.aliveProbes.Add(1)
			case catalogFailed:r.failedProbes.Add(1)
			}
		}
	}
}

func(r *catalogRuntime) trackQuality(index int,cancel context.CancelFunc){
 r.qualityCancelMu.Lock()
 defer r.qualityCancelMu.Unlock()
 if r.qualityCancels==nil{r.qualityCancels=make(map[int]context.CancelFunc)}
 if cancel==nil{delete(r.qualityCancels,index)}else{
  r.qualityCancels[index]=cancel
  if r.qualityLimit.Load()==0||r.routingPause.Load(){cancel()}
 }
}
func(r *catalogRuntime) cancelQuality(){
 r.qualityCancelMu.Lock()
 defer r.qualityCancelMu.Unlock()
 for _,cancel:=range r.qualityCancels{cancel()}
}

func(r *catalogRuntime) qualityWorker(ctx context.Context,index int){
	defer r.trackQuality(index,nil)
	for ctx.Err()==nil{
		r.trackQuality(index,nil)
		if r.routingPause.Load()||r.diskPressure.Load()||index>=int(r.qualityLimit.Load()){
			if !catalogWait(ctx,time.Second){return};continue
		}
		var j *catalogJob
        select{case <-ctx.Done():return;case j=<-r.qualityQueue:}
        if time.Since(j.claimed)>time.Minute||index>=int(r.qualityLimit.Load())||r.diskPressure.Load()||r.routingPause.Load(){
            r.qualityBudget.refund();r.release(j,true);continue
        }
        taskCtx,cancel:=context.WithTimeout(ctx,catalogLease-time.Minute)
		r.trackQuality(index,cancel)
		if taskCtx.Err()!=nil{cancel();r.qualityBudget.refund();r.release(j,true);continue}
		a:=catalogAudit(taskCtx,r.catalog.control,j.node)
        a.catalogWeb=!(proxyutils.LabTrustedNetwork()&&r.catalog.control.NetworkID=="isolated-router-bench")
		pc:=&ProxyChecker{stats:&RoundStats{audit:a}}
		epoch:=r.pressureEpoch.Load()
		// Only fresh, confirmed probes are claimed. Reuse their measured latency.
        result:=pc.checkMedia(aliveResult{Proxy:j.node,Latency:j.latency,qualityProbeURL:j.preferred,qualityProbeTimeout:j.probeTimeout()})
        if result!=nil && a.catalogWeb {result.Country,result.IP=j.egress.Country,j.egress.IP}
        ready:=result!=nil && a.prepareQuality(result)
		if ready{
			select{
			case r.speedGate<-struct{}{}:
			case <-taskCtx.Done():r.qualityBudget.refundSpeed();cancel();r.release(j,true);continue
			}

			a.checkQuality(result)
			qo:=a.qualityResults[proxyutils.ConfigID(j.node)]
			if qo.speedFallback!=""{r.speedFallbacks.Add(1)}
			if result.SpeedMeasured{r.speedSamples.Add(1)}else if taskCtx.Err()==nil && qo.failure!="" && (qo.stage=="speed_small_failed"||qo.stage=="speed_large_failed"||qo.stage=="confirmation_failed"){r.speedFailures.Add(1)}
		}else{
			r.qualityBudget.refundSpeed()
		}
		o:=a.qualityResults[proxyutils.ConfigID(j.node)]
		inconclusive:=result==nil||taskCtx.Err()!=nil
		if !inconclusive && o.stage!="passed"{
			inconclusive=epoch!=r.pressureEpoch.Load()||r.memoryPressure.Load()||r.cpuPressure.Load()||!r.health.quality(taskCtx,r.catalog.control.Quality,o,auditField(j.node["server"]))||epoch!=r.pressureEpoch.Load()
		}
		if ready{<-r.speedGate}
		if inconclusive{
			r.uncertain.Add(1)
			cancel();r.release(j,true);continue
		}
		cancel()
        r.trackQuality(index,nil)
        saveCtx,saveCancel:=context.WithTimeout(ctx,75*time.Second)
        ok,err:=r.catalog.completeQuality(saveCtx,j,*result,o,time.Now())
        saveCancel()
		if err!=nil{r.workerFailed("complete_quality",err);r.release(j,true)}else if ok{r.qualities.Add(1);r.dirty.Store(true)}
	}
}

func(r *catalogRuntime) sourceLoop(ctx context.Context){
	var discovered time.Time
	for ctx.Err()==nil{
		// An existing source pass is bounded by the configured fetch worker
		// limit and byte limit. Do not launch new passes under memory pressure.
		if r.routingPause.Load()||r.memoryPressure.Load()||r.cpuPressure.Load()||r.ioPressure.Load()||r.trafficBusy.Load()||r.diskPressure.Load(){if !catalogWait(ctx,10*time.Second){return};continue}
		passCtx,cancel:=context.WithCancel(ctx)
		r.trackSource(cancel)
		if !r.catalogFull.Load()&&time.Since(discovered)>=10*time.Minute{
			if err:=r.catalog.discover(passCtx);err!=nil{
				interrupted:=passCtx.Err()!=nil
				r.trackSource(nil);cancel()
				if !interrupted{r.sourceError.Store(true)}
				if !catalogWait(ctx,10*time.Second){return};continue
			}
			discovered=time.Now()
		}
		n,err:=r.catalog.refreshDue(passCtx,max(4,4*r.catalog.control.FetchWorkers),r.catalogFull.Load())
		interrupted:=passCtx.Err()!=nil
		r.trackSource(nil)
		cancel()
		if ctx.Err()!=nil{return}
		if interrupted{if !catalogWait(ctx,2*time.Second){return};continue}
		r.sourceError.Store(err!=nil)
		if n>0{r.sourcePasses.Add(1);r.measureStorage(ctx)}
		if err!=nil{slog.Warn("Catalog source pass incomplete; committed snapshots retained")}
		delay:=time.Second
		if n==0{delay=30*time.Second}
		if err!=nil{
			delay=5*time.Second
			if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{delay=time.Minute}
		}
		if !catalogWait(ctx,delay){return}
	}
}

func(r *catalogRuntime) seedLoop(ctx context.Context){
	for ctx.Err()==nil{
		if r.routingPause.Load()||r.diskPressure.Load()||r.catalogFull.Load()||r.memoryPressure.Load()||r.cpuPressure.Load()||r.ioPressure.Load(){if !catalogWait(ctx,10*time.Second){return};continue}
		n,err:=r.catalog.seedJobs(ctx,min(4096,catalogSeedBatchLimit()))
		if err!=nil{if ctx.Err()==nil{r.workerFailed("seed",err)}}
		delay:=time.Second
		if n==0||err!=nil{delay=10*time.Second}
		if !catalogWait(ctx,delay){return}
	}
}

// Static profile ceilings are never raised. Under Go memory pressure stop
// admitting quality work and reduce primary work; increase with hysteresis.
// Optional in-process observation used by the integration benchmark. No
// extra production file writes or endpoint are needed at two-second cadence.
type catalogGovernorObserverKey struct{}
type catalogGovernorSample struct{
 cpu,probes,quality int
 memory,available int64
}

func(r *catalogRuntime) adapt(){
 r.measureStorageHeadroom()
 var m runtime.MemStats
 runtime.ReadMemStats(&m)
 limit:=debug.SetMemoryLimit(-1)
 pressure:=float64(0)
 if limit>0&&limit!=math.MaxInt64{pressure=float64(m.Sys-m.HeapReleased)/float64(limit)}
 cpu,host,cgroupMemory:=r.resource.sample()
 r.quotaThrottled.Store(int32(r.resource.throttling*100))
 // The cgroup working set is the stronger measure of actual memory use.
 if cgroupMemory>=0{pressure=cgroupMemory}
 if cpu>=0{r.cpuPercent.Store(int32(cpu*100))}
 if host>=0{r.hostCPUPercent.Store(int32(host*100))}
 s:=r.resource.signals
 r.systemAvailable.Store(s.available)
 r.forwardPPS.Store(int64(s.forwardPPS))
 busy:=r.trafficGate.step(s.forwardPPS,r.forwardThreshold)
 r.trafficBusy.Store(busy)
 c:=r.catalog.control
 managed:=os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"
 small:=lowMemoryProfile()
 s.routingReserve=routerRoutingReserve(s.total,managed,small)
 s.transitBusy=busy
 ceiling:=routerSafetyCeiling(catalogCPUUpperBound(c),catalogCPUCores(),managed,small)
 d:=r.governor.step(ceiling,cpu,host,pressure,r.resource.throttling,s)
 // Let bounded work finish during moderate cgroup memory pressure.
 // Pause the router workload when system memory or transit is at risk.
 hostMemoryPressure:=s.available>=0&&s.available<routerMemoryReserve(s)
 pause:=r.routingGate.step(s.networkCongested||(managed&&small&&(busy||hostMemoryPressure||d.cpuPressure||d.ioPressure||d.critical)))
 r.routingPause.Store(pause)
 old:=r.targetCPU.Swap(int32(d.cpuTarget))
 if (old!=int32(d.cpuTarget)||!r.hardCPUQuota.Load())&&os.Getenv("PROXY_LAB_CPU_MANAGED")=="1"{
  r.hardCPUQuota.Store(applyCatalogCPUQuota(d.cpuTarget))
 }
 r.pressureReason.Store(d.reason)
 r.memoryPressure.Store(d.memoryPressure||d.criticalMemory)
 r.criticalPressure.Store(d.critical)
 r.criticalMemory.Store(d.criticalMemory)
 r.cpuPressure.Store(d.cpuPressure)
 r.ioPressure.Store(d.ioPressure)
 target:=float64(d.cpuTarget)/100
 // Self-imposed CPU pacing is independent of whether the network is
 // healthy enough to record a negative observation.
 if pause||d.memoryPressure||d.cpuPressure||d.ioPressure||d.critical{r.pressureEpoch.Add(1)}
 effectiveCPU,effectiveHost,effectiveMemory:=cpu,host,pressure
 if d.cpuPressure||d.ioPressure{effectiveHost=max(effectiveHost,.95)}
 if d.memoryPressure{effectiveMemory=max(effectiveMemory,.85)}
 if d.critical{effectiveMemory=max(effectiveMemory,.96)}
 if r.hardCPUQuota.Load()&&effectiveCPU>=target{effectiveCPU=target}
 r.admission=nextCatalogAdmission(r.admission,c.AliveWorkers,c.ContentWorkers,effectiveCPU,effectiveHost,effectiveMemory,target)
 if b:=r.catalog.batch;b!=nil{
  limit:=r.dbCeiling(c.AliveWorkers,b.slowest.Swap(0),len(b.queue))
  r.dbLimit.Store(int32(limit))
  r.admission.probe=min(r.admission.probe,limit)
 }
 probeLimit:=r.admission.probe
 if pause||d.critical{probeLimit=0}
 r.probeLimit.Store(int32(probeLimit))
 qualityLimit:=r.admission.quality
 if pause||busy || r.governor.memoryRecovery>0 {qualityLimit=0}
 r.qualityLimit.Store(int32(qualityLimit))
 if pause||d.critical||d.cpuPressure||d.memoryPressure||d.ioPressure||busy{r.cancelQuality()}
 if pause||d.critical{r.cancelCritical()}
 softCeiling:=r.memoryConfigured
 if s.memoryCeiling>0{softCeiling=catalogSoftEnvelope(softCeiling,s.memoryCeiling)}
 if softCeiling>0&&limit>softCeiling{
  debug.SetMemoryLimit(softCeiling);limit=softCeiling;r.memoryTarget.Store(limit)
 }
 r.memoryTick++
 if r.memoryTick>=5{
  r.memoryTick=0
  live:=int64(m.HeapAlloc+m.StackInuse+m.MSpanInuse+m.MCacheInuse+m.GCSys+m.OtherSys)
  next:=nextRouterMemoryLimit(softCeiling,limit,live,s,!d.memoryPressure&&!d.critical&&s.memoryPSI<1)
  if next>0&&next!=limit{debug.SetMemoryLimit(next)}
  if next==math.MaxInt64{next=-1}
  r.memoryTarget.Store(next)
 }
 if r.observer!=nil{r.observer(catalogGovernorSample{d.cpuTarget,int(r.probeLimit.Load()),int(r.qualityLimit.Load()),r.memoryTarget.Load(),s.available})}
}

func(r *catalogRuntime) governorLoop(ctx context.Context){
 ticker:=time.NewTicker(2*time.Second)
 defer ticker.Stop()
 for{
  select{case <-ctx.Done():return;case <-ticker.C:r.adapt()}
 }
}

func(r *catalogRuntime) status(ctx context.Context){
 batchWait,batchDuration:=r.catalog.batch.latencyMS()
	var newJobs,aliveJobs,failedJobs,dueQuality,sourceCount,configs,eligible int64
	scope:=r.catalog.jobScope()
	now:=time.Now().Unix()
	for _,q:=range []struct{target *int64; query string; args []any}{
		{&newJobs,"SELECT count(*) FROM catalog_jobs WHERE scope=? AND class=0",[]any{scope}},
		{&aliveJobs,"SELECT count(*) FROM catalog_jobs WHERE scope=? AND class=1",[]any{scope}},
		{&failedJobs,"SELECT count(*) FROM catalog_jobs WHERE scope=? AND class=2",[]any{scope}},
		{&dueQuality,"SELECT count(*) FROM catalog_jobs WHERE scope=? AND class=1 AND next_quality<=?",[]any{scope,now}},
		{&eligible,"SELECT count(*) FROM catalog_jobs j WHERE j.scope=? AND j.class=1 AND j.eligible=1 AND j.probe_checked>=? AND j.quality_checked>=? AND "+catalogNoSuspicion+" AND "+catalogActive,[]any{scope,now-int64(r.catalog.probeFreshness()/time.Second),now-int64(r.catalog.qualityFreshness()/time.Second),r.catalog.scope,r.catalog.sourceCutoff(time.Unix(now,0))}},
		{&sourceCount,"SELECT count(*) FROM catalog_sources WHERE scope=? AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=catalog_sources.id)",[]any{r.catalog.scope}},
		{&configs,"SELECT count(*) FROM catalog_configs",nil},
	}{
		if err:=r.catalog.readDB().QueryRowContext(ctx,q.query,q.args...).Scan(q.target);err!=nil{return}
	}
	probeRate,qualityRate:=float64(0),float64(0)
	newRate,aliveRate,failedRate:=float64(0),float64(0),float64(0)
	current,qualityCurrent:=r.probes.Load(),r.qualities.Load()
	newCurrent,aliveCurrent,failedCurrent:=r.newProbes.Load(),r.aliveProbes.Load(),r.failedProbes.Load()
	if !r.lastStatusTime.IsZero(){
		elapsed:=max(1,time.Since(r.lastStatusTime).Seconds())
		probeRate=float64(current-r.lastProbeCount)/elapsed
		qualityRate=float64(qualityCurrent-r.lastQualityCount)/elapsed
		newRate=float64(newCurrent-r.lastNewProbeCount)/elapsed
		aliveRate=float64(aliveCurrent-r.lastAliveProbeCount)/elapsed
		failedRate=float64(failedCurrent-r.lastFailedProbeCount)/elapsed
		if probeRate>0&&failedJobs>0{
			// Reserve approximately a twentieth of observed capacity for retries.
			days:=min(180.,max(7.,float64(failedJobs)/(probeRate*.05*86400)))
			r.catalog.coldRetry.Store(int64(time.Duration(days*float64(24*time.Hour))))
		}
	}
	r.lastStatusTime,r.lastProbeCount,r.lastNewProbeCount,r.lastAliveProbeCount,r.lastFailedProbeCount,r.lastQualityCount=time.Now(),current,newCurrent,aliveCurrent,failedCurrent,qualityCurrent
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	body,err:=json.Marshal(map[string]any{
        "claim_batch_ms":r.stages.claim.meanMS(),"queue_wait_ms":r.stages.wait.meanMS(),
        "sqlite_wait_ms":batchWait,"sqlite_batch_ms":batchDuration,
        "web_probe_ms":r.stages.probe.meanMS(),"write_ms":r.stages.write.meanMS(),
        "geo_pending":r.geo.pending.Load(),"geo_active":r.geo.active.Load(),"geo_resolved":r.geo.resolved.Load(),
        "speed_samples":r.speedSamples.Load(),"speed_failures":r.speedFailures.Load(),"speed_fallbacks":r.speedFallbacks.Load(),
        "geo_request_timeout":r.geo.requestTimeout.Load(),"geo_request_io":r.geo.requestIO.Load(),"geo_request_http":r.geo.requestHTTP.Load(),"geo_request_invalid":r.geo.requestInvalid.Load(),
        "geo_timeout":r.geo.timeout.Load(),"geo_empty":r.geo.empty.Load(),"geo_mismatch":r.geo.mismatch.Load(),"geo_invalid":r.geo.invalid.Load(),"geo_stale":r.geo.stale.Load(),
        "geo_ms":r.stages.geo.meanMS(),"publish_ms":r.stages.publish.meanMS(),
        "gc_cpu_fraction":m.GCCPUFraction,"db_worker_limit":r.dbLimit.Load(),"quota_throttled_percent":r.quotaThrottled.Load(),"attempts":r.attempts.Load(),"confirmations":r.confirmations.Load(),"share_failures":r.shareFailures.Load(),"web_passes":r.accepted.Load(),"new_web_passes":r.newlyAccepted.Load(),
        "oldest_probe_at":r.oldestCheck.Load(),"control_healthy":r.healthyUntil.Load()>now,
        "updated":now,"started_at":r.startedAt,"uptime_seconds":max(int64(0),now-r.startedAt),"catalog_configs":configs,"sources":sourceCount,"new_jobs":newJobs,"alive_jobs":aliveJobs,"failed_jobs":failedJobs,"quality_due":dueQuality,"eligible":eligible,"probes":r.probes.Load(),"new_probes":newCurrent,"alive_probes":aliveCurrent,"failed_probes":failedCurrent,"new_probe_rate":newRate,"alive_probe_rate":aliveRate,"failed_probe_rate":failedRate,"quality_checks":r.qualities.Load(),"source_passes":r.sourcePasses.Load(),"source_error":r.sourceError.Load(),"worker_error":r.lastWorkerError.Load()>now-300,"memory_pressure":r.memoryPressure.Load(),"disk_pressure":r.diskPressure.Load(),"catalog_full":r.catalogFull.Load(),"cpu_pressure":r.cpuPressure.Load(),"cpu_percent":r.cpuPercent.Load(),"cpu_budget":catalogCPUUpperBound(r.catalog.control),"cpu_auto":r.catalog.control.CPUPercent==0,"memory_envelope_bytes":catalogMemoryEnvelope(),"cpu_hard_limit":r.hardCPUQuota.Load(),"cpu_target":r.targetCPU.Load(),"system_available_bytes":r.systemAvailable.Load(),"pressure_reason":r.pressureReason.Load(),"io_pressure":r.ioPressure.Load(),"traffic_busy":r.trafficBusy.Load(),"routing_pause":r.routingPause.Load(),"forward_pps":r.forwardPPS.Load(),"go_memory_target_bytes":r.memoryTarget.Load(),"host_cpu_percent":r.hostCPUPercent.Load(),"probe_rate":probeRate,"quality_rate":qualityRate,"uncertain":r.uncertain.Load(),"suspected":r.suspect.Load(),"cold_retry_days":float64(r.catalog.coldRetry.Load())/float64(24*time.Hour),"quality_budget_mib_per_hour":r.qualityBudget.limitMiB,"storage_mode":os.Getenv("PROXY_LAB_STORAGE_MODE"),"storage_bytes":r.storageBytes.Load(),"storage_limit_bytes":r.storageLimit,"write_batch_commits":batchCommits(r.catalog.batch),"write_batch_operations":batchOperations(r.catalog.batch),"free_bytes":r.freeBytes.Load(),"probe_workers":r.probeLimit.Load(),"quality_workers":r.qualityLimit.Load(),"memory_bytes":m.Sys-m.HeapReleased,"published":r.published.Load(),"last_publication":r.lastPublication.Load()})
	if err==nil{_ = utils.WriteFileAtomic(CatalogStatusPath(r.base),body)}
}

// RunLabCatalog owns all checker workers until stopped. No legacy round
// executes concurrently inside this process. Use a single writer service
// per data directory. Settings are snapshotted for the lifetime of the engine.
func RunLabCatalog(parent context.Context,saveGeneration func(string,[]Result)(int,error))error{
	catalogEngineStartedAt.Store(time.Now().Unix())
	resetLabProgress()
	for parent.Err()==nil{
		err:=runLabCatalogOnce(parent,saveGeneration)
		if errors.Is(err,errCatalogReload){continue}
		if errors.Is(err,errCatalogBusy){
			if !catalogWait(parent,10*time.Second){break}
			continue
		}
		return err
	}
	return parent.Err()
}

var catalogEngineStartedAt atomic.Int64

var errCatalogReload=errors.New("catalog settings changed")

func catalogRuntimeSettings(control *LabControl) []byte {
	copy:=*control
	copy.LocalShare,copy.Diagnostics=false,false
	copy.LocalSharePort,copy.LocalShareToken=0,""
	copy.PublishURL,copy.PublishUser="",""
	copy.Continuous=false
	raw,_:=json.Marshal(&copy);return raw
}

func runLabCatalogOnce(parent context.Context,saveGeneration func(string,[]Result)(int,error))error{
	control,err:=ReadLabControl()
	if err!=nil{return err}
	previousMemory,softCeiling:=installCatalogMemoryEnvelope()
	defer debug.SetMemoryLimit(previousMemory)
	if control.InputMode=="local"||control.Quality==nil||config.GlobalConfig.SaveMethod!="local"{
		return fmt.Errorf("catalog engine requires subscriptions, quality settings and local saving")
	}
	if control.ForceFull{return fmt.Errorf("disable force_full for the continuous catalog engine")}
	if control.IntervalMinutes>480{return fmt.Errorf("catalog engine requires interval_minutes <= 480")}
	if os.Getenv("SUB_CHECK_SKIP")!=""{return fmt.Errorf("catalog engine does not support skipped probes")}
	if target:=os.Getenv("PROXY_LAB_HEALTH_URL");target!=""&&!validQualityURL(target){return fmt.Errorf("invalid catalog health URL")}
	probe,err:=url.Parse(config.GlobalConfig.AliveTestUrl)
	if err!=nil||probe.Scheme!="https"||probe.Hostname()==""||probe.User!=nil{return fmt.Errorf("invalid availability URL")}
	base:=os.Getenv("SUB_CHECK_AUDIT_DIR")
	if base==""{return fmt.Errorf("missing catalog storage directory")}
	if !catalogStoragePresent(){return fmt.Errorf("selected storage mount unavailable")}
	if err:=os.MkdirAll(base,0700);err!=nil{return err}
	store,err:=openLabStore(base,control,"catalog-engine")
	if err!=nil{return err}
	defer store.close()
	c,err:=openLabCatalog(store,control)
	if err!=nil{return err}
	c.runtimeScope=c.jobScope()
 locked,unlock,err:=c.lock(parent)
	if err!=nil{return err}
	defer unlock()
	cleanCatalogSpools(base)
	cleanCatalogPublicationStages(CatalogPublicationBase(base))
	qualityInterval,err:=catalogQualityInterval()
	if err!=nil{return err}
	c.qualityInterval=qualityInterval
	budget,err:=configuredQualityBudget(control.Quality,control.QualityMiBPerHour)
	if err!=nil{return err}
	if err=c.syncExplicitSources(locked);err!=nil{return err}
 reader,err:=readCatalog(base,control)
 if err!=nil{return err}
 if reader!=nil{c.reader=reader.db;defer c.reader.Close();if _,err=c.reader.Exec("PRAGMA cache_size=-512");err!=nil{return err}}
	ctx,cancel:=context.WithCancel(locked)
	defer cancel()
	defer installPhaseCancel(cancel)()
	if config.GlobalConfig.TotalSpeedLimit>0{
		rate:=int64(config.GlobalConfig.TotalSpeedLimit)*1024*1024
		Bucket=ratelimit.NewBucketWithRate(float64(rate),max(1,rate/10))
	}else{Bucket=ratelimit.NewBucketWithRate(float64(math.MaxInt64),math.MaxInt64)}
	storageLimit,err:=catalogStorageLimit()
	if err!=nil{return err}
	r:=&catalogRuntime{catalog:c,base:base,storageLimit:storageLimit,qualityBudget:budget,speedGate:make(chan struct{},1),startedAt:catalogEngineStartedAt.Load()}
	r.health.catalog=c
    if err:=c.startWebPolicy(ctx);err!=nil{return err}
    r.pending=make(chan *catalogJob,128)
    r.qualityQueue=make(chan *catalogJob,max(1,control.ContentWorkers))
	r.observer,_=parent.Value(catalogGovernorObserverKey{}).(func(catalogGovernorSample))
	r.forwardThreshold=catalogForwardThreshold()
	r.memoryConfigured=softCeiling
	memoryTarget:=debug.SetMemoryLimit(-1)
	if memoryTarget==math.MaxInt64{memoryTarget=-1}
	r.memoryTarget.Store(memoryTarget)
	initial:=catalogInitialCPU(catalogCPUUpperBound(control))
	r.governor.target=initial
	r.targetCPU.Store(int32(initial))
	r.hardCPUQuota.Store(applyCatalogCPUQuota(initial))
	if os.Getenv("PROXY_LAB_CPU_MANAGED")=="1"&&!r.hardCPUQuota.Load(){slog.Warn("CPU quota unavailable; using adaptive admission")}
	r.measureStorage(ctx)
	r.admission=catalogAdmission{probe:min(4,control.AliveWorkers),quality:1}
	r.probeLimit.Store(int32(r.admission.probe))
	r.qualityLimit.Store(int32(r.admission.quality))
	var wg sync.WaitGroup
	start:=func(f func()){wg.Add(1);go func(){defer wg.Done();f()}()}
	r.adapt()
	start(func(){r.governorLoop(ctx)})
	start(func(){r.sourceLoop(ctx)})
	start(func(){r.seedLoop(ctx)})
    start(func(){r.controlLoop(ctx)})
    start(func(){r.dispatch(ctx)})
    start(func(){r.geoLoop(ctx)})
    start(func(){r.dispatchQuality(ctx)})
	for i:=range control.AliveWorkers{start(func(){r.probeWorker(ctx,i)})}
	for i:=range control.ContentWorkers{start(func(){r.qualityWorker(ctx,i)})}
	defer func(){cancel();wg.Wait()}()
	ticker:=time.NewTicker(2*time.Second)
	defer ticker.Stop()
	lastStatus:=time.Time{}
	lastPublish:=time.Time{}
	lastMaintenance:=time.Time{}
	settingsJSON:=catalogRuntimeSettings(control)
	var signature string
	for {
		now:=time.Now()
		if !catalogStoragePresent(){return fmt.Errorf("selected storage mount disappeared; stop and reconnect")}
		if now.Sub(lastMaintenance)>=time.Minute&&!r.routingPause.Load()&&!r.criticalPressure.Load()&&!r.memoryPressure.Load()&&!r.ioPressure.Load(){
			lastMaintenance=now
			if latest,err:=ReadLabControl();err==nil{
				raw:=catalogRuntimeSettings(latest)
				if !bytes.Equal(settingsJSON,raw){return errCatalogReload}
			}
			if err:=c.maintain(ctx,now,r.catalogFull.Load());err!=nil&&ctx.Err()==nil{r.workerFailed("maintenance",err)}
			r.measureStorage(ctx)
		}
		if now.Sub(lastPublish)>=16*time.Second&&(r.dirty.Load()||now.Sub(lastPublish)>=time.Minute||now.Unix()>=r.nextExpiry.Load())&&!r.routingPause.Load()&&!r.diskPressure.Load()&&!r.criticalPressure.Load()&&!r.memoryPressure.Load()&&!r.ioPressure.Load(){
			lastPublish=now
            r.dirty.Store(false)
			next,count,err:=r.publish(ctx,saveGeneration,signature)
			r.stages.publish.record(lastPublish)
            lastPublish=time.Now()
            if err!=nil{r.dirty.Store(true);if ctx.Err()==nil{r.workerFailed("publication",err)}}else if next!=signature{
				signature=next
				r.lastPublication.Store(now.Unix())
				r.published.Store(int64(count))
			}
		}
		if now.Sub(lastStatus)>=time.Minute{lastStatus=now;r.status(ctx)}
		select{case <-ctx.Done():
			if locked.Err()!=nil&&parent.Err()==nil{return errCatalogBusy}
			return ctx.Err()
		case <-ticker.C:}
	}
}

// Telemetry is disposable; the OpenWrt launcher points it at bounded tmpfs.
func CatalogStatusPath(base string)string{
 if path:=os.Getenv("PROXY_LAB_STATUS_FILE");path!=""{return path}
 return filepath.Join(base,"catalog-status.json")
}
func batchCommits(b *storageBatch)uint64{if b==nil{return 0};return b.commits.Load()}
func batchOperations(b *storageBatch)uint64{if b==nil{return 0};return b.operations.Load()}
