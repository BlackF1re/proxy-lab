package check

import "testing"

func TestRouterGovernor(t *testing.T){
 t.Setenv("PROXY_LAB_INITIAL_CPU_PERCENT","35")
 g:=routerGovernor{}
 normal:=routerSignals{available:100<<20,total:256<<20,cpuPSI:0,memoryPSI:0,ioPSI:0}
 d:=g.step(75,.30,.40,.5,0,normal)
 if d.cpuTarget!=35{t.Fatal(d)}
 for i:=0;i<4;i++{d=g.step(75,.30,.40,.5,0,normal)}
 if d.cpuTarget!=40{t.Fatal("no gradual increase",d)}
 for i:=0;i<20;i++{d=g.step(75,0,.05,.5,0,normal)}
 if d.cpuTarget!=40{t.Fatal("increased while idle",d)}
 d=g.step(75,.30,.92,.5,0,normal)
 if d.cpuTarget>=40||!d.cpuPressure{t.Fatal("did not yield",d)}
 normal.available=12<<20
 d=g.step(75,.10,.5,.6,0,normal)
 if d.cpuTarget!=5||!d.critical{t.Fatal("critical memory",d)}
 normal.available=100<<20
 for i:=0;i<5;i++{
  d=g.step(75,.04,.20,.5,0,normal)
  if g.memoryRecovery!=max(0,2-i){t.Fatal("memory recovery countdown",g.memoryRecovery)}
 }
 if d.cpuTarget!=10||d.critical{t.Fatal("did not recover",d)}
 normal.networkCongested=true
 d=g.step(75,.04,.20,.5,0,normal)
 if !d.cpuPressure||d.reason!="network"||d.cpuTarget>=10{t.Fatal("network contention ignored",d)}
}
func TestRouterGovernorReservesOtherCPU(t *testing.T){
 g:=routerGovernor{target:75}
 d:=g.step(75,.10,.75,.5,0,routerSignals{available:-1,total:-1,cpuPSI:-1,memoryPSI:-1,ioPSI:-1})
 if d.cpuTarget>16{t.Fatal("external load ignored",d)}
}

func TestRouterTrafficGate(t *testing.T){
 g:=routerTrafficGate{}
 if g.step(200,250)||!g.step(300,250){t.Fatal("traffic gate")}
 for i:=0;i<4;i++{if !g.step(100,250){t.Fatal("premature recovery")}}
 if g.step(100,250){t.Fatal("did not recover")}
 if g.step(10000,0){t.Fatal("disabled gate")}
}
func TestRouterSoftMemoryLimit(t *testing.T){
 s:=routerSignals{available:20<<20,total:256<<20,memoryPSI:2}
 n:=nextRouterMemoryLimit(64<<20,64<<20,20<<20,s,false)
 if n!=56<<20{t.Fatal(n)}
 for i:=0;i<10;i++{n=nextRouterMemoryLimit(64<<20,n,20<<20,s,false)}
 if n!=32<<20{t.Fatal("memory floor",n)}
 n=nextRouterMemoryLimit(64<<20,n,52<<20,s,false)
 if n!=60<<20{t.Fatal("live allocation protection",n)}
 s.available=100<<20;s.memoryPSI=0
 if n=nextRouterMemoryLimit(64<<20,48<<20,20<<20,s,true);n!=50<<20{t.Fatal("slow recovery",n)}
}

func TestRouterCriticalCPUDoesNotImplyCriticalMemory(t *testing.T){
 g:=routerGovernor{target:35}
 s:=routerSignals{available:128<<20,total:256<<20,cpuPSI:0,memoryPSI:0,ioPSI:0}
 d:=g.step(75,.35,.99,.50,0,s)
 if !d.critical||d.criticalMemory{t.Fatal(d)}
 s.available=8<<20
 d=g.step(75,.05,.20,.50,0,s)
 if !d.criticalMemory{t.Fatal(d)}
}
