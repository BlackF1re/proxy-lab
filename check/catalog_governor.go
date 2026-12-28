package check

import (
 "os"
 "strconv"
 "math"
)

// CPU percentages are fractions of all device CPUs, not a core count.
// Missing optional kernel telemetry is represented by -1.
type routerSignals struct {
 available, total int64
 cpuPSI, memoryPSI, ioPSI, softIRQ float64
 forwardPPS float64
 networkCongested bool
 externalCPU float64
 externalKnown bool
 memoryCeiling int64
 // Managed small routers need extra headroom for kernel/network buffers.
 routingReserve int64
 transitBusy bool
}

func routerMemoryReserve(s routerSignals)int64{return max(int64(32<<20),s.total/8,s.routingReserve)}

func routerRoutingReserve(total int64,managed,small bool)int64{
 if !managed||!small||total<=0{return 0}
 return min(int64(64<<20),total/3)
}

// Do not ramp a constrained router up to desktop-level CPU occupancy.
// The configured ceiling remains an upper bound, never a target.
// Single-core: 50%. Dual-core home routers (hEX-class): 60%.
func routerSafetyCeiling(ceiling,cores int,managed,small bool)int{
 if managed&&small{
  if cores<=1{return min(ceiling,50)}
  if cores==2{return min(ceiling,60)}
  return min(ceiling,65)
 }
 return ceiling
}

// A real congestion/pressure event must not immediately restart work on
// the first apparently healthy sample. Five quiet samples = ten seconds.
type routerPauseGate struct{ quiet int; paused bool }
func(g *routerPauseGate)step(hazard bool)bool{
 if hazard{g.paused=true;g.quiet=0;return true}
 if g.paused{g.quiet++;if g.quiet>=5{g.paused=false;g.quiet=0}}
 return g.paused
}

 type routerDecision struct {
 cpuTarget int
 memoryPressure, cpuPressure, ioPressure, critical, criticalMemory bool
 reason string
}

type routerGovernor struct {
 target, quiet int
 memoryRecovery int
}

func catalogInitialCPU(ceiling int) int {
 initial:=20
 if n,err:=strconv.Atoi(os.Getenv("PROXY_LAB_INITIAL_CPU_PERCENT"));err==nil&&n>=5&&n<=100{initial=n}
 return max(5,min(initial,ceiling))
}

func(g *routerGovernor) step(ceiling int,cpu,host,memory,throttling float64,s routerSignals) routerDecision {
 if g.target==0{g.target=catalogInitialCPU(ceiling)}
 g.target=max(5,min(g.target,ceiling))
 reserve:=routerMemoryReserve(s)
 criticalReserve:=max(int64(16<<20),s.total/16)
 hostMemory:=s.available>=0&&s.available<reserve
 // Keep bulk transfers paused for three healthy samples after RAM pressure.
 if hostMemory || memory>=.85 || s.memoryPSI>=2 {
  g.memoryRecovery=3
 } else if g.memoryRecovery>0 {
  g.memoryRecovery--
 }
 criticalMemory:=s.available>=0&&s.available<criticalReserve
 d:=routerDecision{
  memoryPressure:memory>=.85||hostMemory||s.memoryPSI>=2,
  cpuPressure:host>=.90||s.networkCongested||s.transitBusy||(host>=.75&&(s.cpuPSI>=20||s.softIRQ>=.18)),
  ioPressure:s.ioPSI>=5,
  criticalMemory:criticalMemory||memory>=.95||s.memoryPSI>=10,
  critical:criticalMemory||memory>=.95||s.memoryPSI>=10||host>=.98,
 }
 // Separate a busy checker from competing system work. Keep at least
 // 20% aggregate capacity free whenever Linux exposes both measurements.
 headroom:=ceiling
 if cpu>=0&&host>=0{
  external:=max(0.,host-cpu)
  if s.externalKnown{external=max(0.,s.externalCPU)}
  headroom=max(5,min(ceiling,int((.80-external)*100)))
 }
 switch{
 case d.critical:
  g.target=5;g.quiet=0;d.reason="critical"
 case s.transitBusy||s.networkCongested:
  // Reduce even an already-low target on each congested sample; 5% is the floor.
  g.target=max(5,min(headroom,g.target*7/10,15));g.quiet=0;d.reason="network"
 case d.memoryPressure||d.cpuPressure||d.ioPressure:
  g.target=max(5,min(headroom,g.target*7/10));g.quiet=0
  switch{case d.memoryPressure:d.reason="memory";case s.networkCongested:d.reason="network";case d.ioPressure:d.reason="io";default:d.reason="cpu"}
 case g.target>headroom:
  g.target=headroom;g.quiet=0;d.reason="system-reserve"
 default:
  d.reason="stable"
  healthy:=memory<.73&&host>=0&&host<.80&&(s.available<0||s.available>=reserve+(8<<20))&&s.memoryPSI<1&&s.ioPSI<2
  demand:=cpu>=float64(g.target)*.0065||throttling>=.05
  if healthy&&demand{g.quiet=min(5,g.quiet+1)}else{g.quiet=0}
  // Slow recovery (at least 10 seconds); no quota inflation when idle.
  if g.quiet>=5&&g.target<headroom{
   g.target=min(headroom,g.target+5);g.quiet=0;d.reason="increase"
  }
 }
 d.cpuTarget=g.target
 return d
}


// Give sustained transit traffic priority over bulk downloads.
type routerTrafficGate struct{ busy bool; quiet int }
func (g *routerTrafficGate) step(pps,threshold float64)bool{
 if threshold<=0{g.busy=false;g.quiet=0;return false}
 if pps<0{return g.busy}
 if pps>=threshold{g.busy=true;g.quiet=0}
 if g.busy&&pps<threshold*.5{
  g.quiet++
  if g.quiet>=5{g.busy=false;g.quiet=0}
 }else if g.busy{g.quiet=0}
 return g.busy
}
func catalogForwardThreshold()float64{
 if v:=os.Getenv("PROXY_LAB_FORWARD_BUSY_PPS");v!=""{
  if n,err:=strconv.Atoi(v);err==nil&&n>=0&&n<=1000000{return float64(n)}
 }
 // Conservative bulk-transfer gate scales with processing capacity.
 if lowMemoryProfile(){return float64(250*catalogCPUCores())}
 return 0
}

// Adjust only Go's soft memory target, never the privileged hard limit.
// Protect the live heap and runtime to avoid runaway GC.
func nextRouterMemoryLimit(base,current,live int64,s routerSignals,healthy bool)int64{
 if base<=0||base==math.MaxInt64{return base}
 floor:=min(base,max(live+(8<<20),int64(32<<20)))
 reserve:=routerMemoryReserve(s)
 if (s.available>=0&&s.available<reserve)||s.memoryPSI>=2{
  return max(floor,current-max(int64(4<<20),current/8))
 }
 // Available system headroom constrains how far the soft target can grow.
 if healthy{
  upper:=base
  if s.available>=0{upper=min(base,max(floor,live+max(int64(0),s.available-reserve)/2))}
  if current>upper{return max(upper,current-max(int64(4<<20),current/8))}
  return min(upper,max(floor,current+max(int64(2<<20),current/32)))
 }
 return min(base,max(floor,current))
}
