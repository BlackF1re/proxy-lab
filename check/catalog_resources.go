package check

import (
	"fmt"
	"os"
 "runtime"
 "runtime/metrics"
 "runtime/debug"
 "math"
	"strconv"
	"sync"
	"time"
)

type catalogResource struct{
 total,idle,softIRQ uint64
 signals routerSignals
 netDrops,netSqueeze uint64
 netSampled bool
 forwarded uint64
 forwardTime time.Time
 lastCPU float64
 lastTime time.Time
 cpuPeriods,cpuThrottled uint64
 throttling float64
 throttleUsec uint64
 throttleTime time.Time
 stallRatio float64
 capacity float64
 groupCPUPath string
 groupCPUUsage uint64
 groupCPUTime time.Time
}

// The privileged launcher can impose a stricter ceiling; the UI controls the
// process's adaptive admission target within this envelope.
func CatalogCPUCeiling()int{
 if n,err:=strconv.Atoi(os.Getenv("PROXY_LAB_CPU_CEILING"));err==nil&&n>=5&&n<=100{return n}
 return 100
}

func catalogCPUCores()int{
 if n,err:=strconv.Atoi(os.Getenv("PROXY_LAB_CPU_CORES"));err==nil&&n>0&&n<=4096{return n}
 return max(1,runtime.NumCPU())
}
func catalogCPUQuota(percent int)int64{return int64(catalogCPUCores())*int64(percent)*1000}

func(r *catalogResource) processCPU(now time.Time,seconds float64)float64{
 previous,stamp:=r.lastCPU,r.lastTime
 r.lastCPU,r.lastTime=seconds,now
 if stamp.IsZero()||seconds<previous||!now.After(stamp){return -1}
 capacity:=r.capacity
 if capacity<=0{capacity=float64(catalogCPUCores())}
 return (seconds-previous)/now.Sub(stamp).Seconds()/capacity
}

// The portable runtime estimate includes Go CPU classes, including GC, but
// not all native execution. Linux uses process accounting instead.
func runtimeCPUSeconds()float64{
 values:=[]metrics.Sample{{Name:"/cpu/classes/total:cpu-seconds"},{Name:"/cpu/classes/idle:cpu-seconds"}}
 metrics.Read(values)
 return max(0.,values[0].Value.Float64()-values[1].Value.Float64())
}

type catalogAdmission struct{probe,quality int; pressured bool}
func nextCatalogAdmission(current catalogAdmission,probeMax,qualityMax int,cpu,host,memory,target float64)catalogAdmission{
 high:=memory>=.85||host>=.92||cpu>=target+.025
 low:=memory<.73&&(host<0||host<.83)&&(cpu<0||cpu<target*.85)
 if high{
  current.pressured=true
  previous:=current.probe
  current.probe=previous/2
  current.quality=0
  // Reduce proportionally on checker-only overshoot. The fallback
  // cooldown also paces starts. Router pressure still takes priority.
  if memory<.85&&(host<0||host<.92)&&cpu>=target+.025{
   current.probe=min(probeMax,max(1,previous/2,int(float64(previous)*target/cpu)))
  }else if memory<.94&&host<.97&&cpu<target+.025{
   current.probe=max(1,current.probe)
  }
 }else if low{
  current.pressured=false
  if current.probe<32 || memory<.65 {
   current.probe=min(probeMax,current.probe+min(4,max(1,current.probe/8)))
  }
  current.quality=min(qualityMax,current.quality+1)
 }else if current.probe<min(8,probeMax) && memory<.73 && host>=0 && host<.75 && cpu>=0 && cpu<=target{
  // CPU-bound imports can keep a mostly idle network pool stuck at
  // one worker throughout the entire hysteresis band.
  current.probe++
 }else if current.probe==0 && memory<.80 && (host<0||host<.88) && cpu<target+.025{
  // Recover one slot in the hysteresis band even when the host never
  // reaches the low threshold. Routing pauses still override admission.
  current.probe=min(1,probeMax)
 }else if !current.pressured{
  current.probe=max(1,current.probe)
  current.quality=max(1,current.quality)
 }
 return current
}

func catalogProbeCooldown(elapsed time.Duration,cpu,target float64)time.Duration{
 if target<=0||cpu<target+.025{return 0}
 return max(time.Second,min(30*time.Second,time.Duration(float64(elapsed)*(cpu/target-1))))
}

func catalogQualityInterval()(time.Duration,error){
	value:=os.Getenv("PROXY_LAB_QUALITY_REFRESH_MINUTES")
	if value==""{return 6*time.Hour,nil}
	n,err:=strconv.Atoi(value)
	if err!=nil||n<15||n>480{return 0,fmt.Errorf("invalid PROXY_LAB_QUALITY_REFRESH_MINUTES (15..480)")}
	return time.Duration(n)*time.Minute,nil
}

// The budget reserves conservative configured quality payload sizes before
// launching a check, rather than throttling the actual speed measurement.
type catalogQualityBudget struct{
	mu sync.Mutex
	limitMiB int64
	cost float64
	speedCost float64
	tokens float64
	last time.Time
}
func newCatalogQualityBudget(q *qualitySettings)(*catalogQualityBudget,error){
 return configuredQualityBudget(q,nil)
}
func configuredQualityBudget(q *qualitySettings,override *int64)(*catalogQualityBudget,error){
	var limit int64
	if override!=nil{
  limit=*override
  if limit<0||limit>1048576{return nil,fmt.Errorf("quality_mib_per_hour must be 0..1048576")}
 }else if value:=os.Getenv("PROXY_LAB_QUALITY_MIB_PER_HOUR");value!=""{
		n,err:=strconv.ParseInt(value,10,64)
		if err!=nil||n<0||n>1048576{return nil,fmt.Errorf("invalid PROXY_LAB_QUALITY_MIB_PER_HOUR")}
		limit=n
	}
	speedCost:=q.SmallMiB+q.LargeMiB+q.ConfirmMiB
	if q.SecondaryURL!=""{speedCost+=q.LargeMiB}
	cost:=speedCost+2*len(q.Targets)+2
	if limit>0&&int64(cost)>limit{return nil,fmt.Errorf("quality traffic budget must cover one quality check")}
	return &catalogQualityBudget{limitMiB:limit,cost:float64(cost),speedCost:float64(speedCost),tokens:float64(cost),last:time.Now()},nil
}
func(b *catalogQualityBudget)reserve(now time.Time)bool{
	if b.limitMiB==0{return true}
	b.mu.Lock()
	defer b.mu.Unlock()
	elapsed:=max(0,now.Sub(b.last).Seconds())
	b.tokens=min(float64(b.limitMiB),b.tokens+elapsed*float64(b.limitMiB)/3600)
	b.last=now
	if b.tokens<b.cost{return false}
	b.tokens-=b.cost
	return true
}
func(b *catalogQualityBudget)refund(){
	b.refundCost(b.cost)
}
func(b *catalogQualityBudget)refundSpeed(){
	b.refundCost(b.speedCost)
}
func(b *catalogQualityBudget)refundCost(amount float64){
	if b.limitMiB==0{return}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens=min(float64(b.limitMiB),b.tokens+amount)
}


// Explicit preferences are optional ceilings; automatic mode does not
// materialize a fixed percentage in the saved settings.
func catalogCPUUpperBound(c *LabControl)int{
 ceiling:=CatalogCPUCeiling()
 if c.CPUPercent>0{ceiling=min(ceiling,c.CPUPercent)}
 return ceiling
}

var platformMemoryEnvelopeOnce=sync.OnceValue(platformCatalogMemoryEnvelope)

func catalogMemoryEnvelope()int64{
 if n,e:=strconv.ParseInt(os.Getenv("PROXY_LAB_MEMORY_CAP_MIB"),10,64);e==nil&&n>=64&&n<=1048576{return n<<20}
 return platformMemoryEnvelopeOnce()
}

func catalogWorkerCeilings(memory int64)(int,int,int,int){
 if os.Getenv("PROXY_LAB_LOW_MEMORY")=="1" || (memory>0&&memory<=192<<20){
  if memory>=64<<20{return 128,1,2,1}
  return 16,1,1,1
 }
 if memory<=0{return 32,1,2,1}
 // Upper bounds are not scheduled concurrency; the governor starts small.
 // A streaming download can occupy tens of MiB on a complex subscription.
 mib:=memory>>20
 return int(min(128,max(16,mib/8))),int(min(6,max(1,mib/128))),int(min(4,max(1,mib/128))),1
}

// Establish a soft Go memory envelope before opening SQLite and workers.
// Preserve a stricter explicit GOMEMLIMIT; never set an unlimited target
// when Linux can supply a finite estimate.
func catalogSoftEnvelope(previous,hard int64)int64{
 if hard<=0{return previous}
 cap:=hard*2/3
 if previous>0&&previous<math.MaxInt64{cap=min(cap,previous)}
 return cap
}

func installCatalogMemoryEnvelope()(previous,ceiling int64){
 previous=debug.SetMemoryLimit(-1)
 ceiling=catalogSoftEnvelope(previous,catalogMemoryEnvelope())
 initial:=ceiling
 if available,total:=platformCatalogAvailableMemory();available>=0&&ceiling>0&&ceiling<math.MaxInt64{
  var m runtime.MemStats
  runtime.ReadMemStats(&m)
  live:=int64(m.HeapAlloc+m.StackInuse+m.MSpanInuse+m.MCacheInuse+m.GCSys+m.OtherSys)
  reserve:=max(int64(32<<20),total/8)
  initial=min(ceiling,max(int64(32<<20),live+(8<<20),live+max(int64(0),available-reserve)/2))
 }
 if initial>0&&initial!=previous{debug.SetMemoryLimit(initial)}
 return
}
