//go:build linux

package check

import (
	"os"
 "fmt"
	"strconv"
	"strings"
 "syscall"
 "time"
)

func(r *catalogResource)sample()(cpu,host,memory float64){
	cpu,host,memory=-1,-1,-1
	r.signals.available,r.signals.total=-1,-1
	r.signals.cpuPSI,r.signals.memoryPSI,r.signals.ioPSI,r.signals.softIRQ=-1,-1,-1,-1
	r.signals.networkCongested=false
	r.signals.forwardPPS=-1
	if raw,err:=os.ReadFile("/proc/net/snmp");err==nil{
		count,ok:=parseRouterForward(string(raw))
		if ok{
			if v,e:=os.ReadFile("/proc/net/snmp6");e==nil{
				for _,line:=range strings.Split(string(v),"\n"){
					fields:=strings.Fields(line)
					if len(fields)==2&&fields[0]=="Ip6OutForwDatagrams"{
						if n,e:=strconv.ParseUint(fields[1],10,64);e==nil{count+=n}
					}
				}
			}
			now:=time.Now()
			if !r.forwardTime.IsZero()&&count>=r.forwarded&&now.After(r.forwardTime){
				r.signals.forwardPPS=float64(count-r.forwarded)/now.Sub(r.forwardTime).Seconds()
			}
			r.forwarded,r.forwardTime=count,now
		}
	}
	if raw,err:=os.ReadFile("/proc/meminfo");err==nil{r.signals.available,r.signals.total=parseRouterMeminfo(string(raw))}
	r.signals.cpuPSI=readRouterPSI("/proc/pressure/cpu","some")
	r.signals.memoryPSI=readRouterPSI("/proc/pressure/memory","some")
	r.signals.ioPSI=readRouterPSI("/proc/pressure/io","full")
	if raw,err:=os.ReadFile("/proc/net/softnet_stat");err==nil{
		drops,squeeze,ok:=parseRouterSoftnet(string(raw))
		if ok{
			if r.netSampled&&drops>=r.netDrops&&squeeze>=r.netSqueeze{
				r.signals.networkCongested=drops>r.netDrops||squeeze-r.netSqueeze>=4
			}
			r.netDrops,r.netSqueeze,r.netSampled=drops,squeeze,true
		}
	}
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF,&usage)==nil{
		seconds:=float64(usage.Utime.Sec)+float64(usage.Utime.Usec)/1e6+float64(usage.Stime.Sec)+float64(usage.Stime.Usec)/1e6
		cpu=r.processCPU(time.Now(),seconds)
	}
	if raw,err:=os.ReadFile("/proc/stat");err==nil{
		line,_,_:=strings.Cut(string(raw),"\n")
		fields:=strings.Fields(line)
		if len(fields)>=5&&fields[0]=="cpu"{
			var total,idle,soft uint64
			for i,s:=range fields[1:min(len(fields),9)]{
				n,err:=strconv.ParseUint(s,10,64)
				if err!=nil{break}
				total+=n
				if i==3||i==4{idle+=n}
				if i==6{soft=n}
			}
			if r.total>0&&total>r.total&&idle>=r.idle&&idle-r.idle<=total-r.total{host=1-float64(idle-r.idle)/float64(total-r.total)}
			r.signals.softIRQ=-1
			if r.total>0&&total>r.total&&soft>=r.softIRQ{r.signals.softIRQ=float64(soft-r.softIRQ)/float64(total-r.total)}
			r.total,r.idle,r.softIRQ=total,idle,soft
		}
	}
	// CPU quota saturation is visible even when actual usage cannot exceed
	// its cap. Avoid growing the worker pool into sustained throttling.
	statPath:="/sys/fs/cgroup/proxy-lab/cpu.stat"
	if os.Getenv("PROXY_LAB_CPU_MANAGED")=="1"{statPath="/sys/fs/cgroup/proxy-lab/workload/cpu.stat"}
	if raw,err:=os.ReadFile(statPath);err==nil{
		var periods,throttled,usec uint64
		for _,line:=range strings.Split(string(raw),"\n"){
			fields:=strings.Fields(line)
			if len(fields)!=2{continue}
			n,err:=strconv.ParseUint(fields[1],10,64)
			if err!=nil{continue}
			switch fields[0]{case "nr_periods":periods=n;case "nr_throttled":throttled=n;case "throttled_usec":usec=n}
		}
		r.throttling=0
		if r.cpuPeriods>0&&periods>r.cpuPeriods&&throttled>=r.cpuThrottled{
			r.throttling=float64(throttled-r.cpuThrottled)/float64(periods-r.cpuPeriods)
		}
		r.cpuPeriods,r.cpuThrottled=periods,throttled
		now:=time.Now()
		r.stallRatio=0
		if !r.throttleTime.IsZero()&&usec>=r.throttleUsec&&now.After(r.throttleTime){
			r.stallRatio=float64(usec-r.throttleUsec)/1e6/now.Sub(r.throttleTime).Seconds()/float64(catalogCPUCores())
		}
		r.throttleUsec,r.throttleTime=usec,now
	}
	// OpenWrt launcher places the service in this cgroup. Elsewhere the
	// Go soft memory limit still controls admissions.
	a,ea:=os.ReadFile("/sys/fs/cgroup/proxy-lab/memory.current")
	b,eb:=os.ReadFile("/sys/fs/cgroup/proxy-lab/memory.max")
	if ea==nil&&eb==nil{
		current,e1:=strconv.ParseUint(strings.TrimSpace(string(a)),10,64)
		limit,e2:=strconv.ParseUint(strings.TrimSpace(string(b)),10,64)
		if e1==nil&&e2==nil&&limit>0{
			// Reclaimable page cache should not halt useful work. The hard
			// cgroup memory.max continues to account for the complete usage.
			if stats,err:=os.ReadFile("/sys/fs/cgroup/proxy-lab/memory.stat");err==nil{
				for _,line:=range strings.Split(string(stats),"\n"){
					parts:=strings.Fields(line)
					if len(parts)==2&&parts[0]=="inactive_file"{
						if cached,err:=strconv.ParseUint(parts[1],10,64);err==nil{current-=min(current,cached)}
					}
				}
			}
			memory=float64(current)/float64(limit)
		}
	}
	return
}


// Only the fixed child cpu.max is writable. Its parent ceiling and memory
// limits remain root-owned. On unsupported kernels use adaptive admission.
func applyCatalogCPUQuota(percent int)bool{
 if os.Getenv("PROXY_LAB_CPU_MANAGED")!="1"{return false}
 if percent<5||percent>CatalogCPUCeiling(){return false}
 const path="/sys/fs/cgroup/proxy-lab/workload/cpu.max"
 file,err:=os.OpenFile(path,os.O_WRONLY,0)
 if err!=nil{return false}
 want:=fmt.Sprintf("%d 100000",catalogCPUQuota(percent))
 _,err=fmt.Fprintln(file,want)
 closeErr:=file.Close()
 if err!=nil||closeErr!=nil{return false}
 raw,err:=os.ReadFile(path)
 return err==nil&&strings.TrimSpace(string(raw))==want
}


func parseRouterMeminfo(raw string)(available,total int64){
 available,total=-1,-1
 for _,line:=range strings.Split(raw,"\n"){
  fields:=strings.Fields(line)
  if len(fields)<2{continue}
  if fields[0]!="MemAvailable:"&&fields[0]!="MemTotal:"{continue}
  n,err:=strconv.ParseInt(fields[1],10,64)
  if err!=nil||n<0{continue}
  if fields[0]=="MemAvailable:"{available=n*1024}else{total=n*1024}
 }
 return
}
func parseRouterPSI(raw,kind string)float64{
 for _,line:=range strings.Split(raw,"\n"){
  fields:=strings.Fields(line)
  if len(fields)<2||fields[0]!=kind{continue}
  for _,field:=range fields[1:]{
   if value,ok:=strings.CutPrefix(field,"avg10=");ok{
    if n,err:=strconv.ParseFloat(value,64);err==nil&&n>=0&&n<=100{return n}
   }
  }
 }
 return -1
}
func readRouterPSI(path,kind string)float64{
 raw,err:=os.ReadFile(path)
 if err!=nil{return -1}
 return parseRouterPSI(string(raw),kind)
}
func parseRouterSoftnet(raw string)(drops,squeeze uint64,ok bool){
 for _,line:=range strings.Split(strings.TrimSpace(raw),"\n"){
  fields:=strings.Fields(line)
  if len(fields)<3{return 0,0,false}
  d,e:=strconv.ParseUint(fields[1],16,64)
  s,f:=strconv.ParseUint(fields[2],16,64)
  if e!=nil||f!=nil{return 0,0,false}
  drops+=d;squeeze+=s;ok=true
 }
 return
}


func parseRouterForward(raw string)(uint64,bool){
 var headers []string
 for _,line:=range strings.Split(raw,"\n"){
  fields:=strings.Fields(line)
  if len(fields)<2||fields[0]!="Ip:"{continue}
  if headers==nil{headers=fields;continue}
  if len(headers)!=len(fields){return 0,false}
  for i,name:=range headers{
   if name=="ForwDatagrams"{
    n,err:=strconv.ParseUint(fields[i],10,64)
    return n,err==nil
   }
  }
  return 0,false
 }
 return 0,false
}
