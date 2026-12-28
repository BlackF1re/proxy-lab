//go:build linux

package check

import (
	"os"
 "fmt"
 "path/filepath"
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
	r.signals.externalKnown=false
	r.signals.memoryCeiling=-1
	dirs:=catalogCgroupDirectories()
	r.capacity=float64(catalogCPUCores())
	// The launcher's dynamic child quota is measured against device CPUs,
	// not fed back as a new capacity. A foreign/container quota is different:
	// it defines the actual CPU capacity available to the process.
	limitingGroup:=""
	// Even without a delegated child, OpenWrt sets a fixed ceiling in
 // the parent. Counting that quota as device capacity applies it twice.
 routerGroup:=os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1" && len(dirs)>0 &&
  (dirs[0]=="/sys/fs/cgroup/proxy-lab" || dirs[0]=="/sys/fs/cgroup/proxy-lab/workload")
 if !routerGroup && os.Getenv("PROXY_LAB_CPU_MANAGED")!="1"{
		for _,dir:=range dirs{
			if raw,e:=os.ReadFile(filepath.Join(dir,"cpu.max"));e==nil{
				if n:=parseCatalogCPUCapacity(string(raw));n>0&&n<=r.capacity{
					r.capacity=n;limitingGroup=dir
				}
			}
		}
	}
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
			if cpu>=0&&host>=0{
				// /proc/stat counts host CPUs; processCPU may instead be
				// normalized to a fractional container capacity.
				hostCores:=0
				for _,line:=range strings.Split(string(raw),"\n"){
					if len(line)>3&&strings.HasPrefix(line,"cpu")&&line[3]>='0'&&line[3]<='9'{hostCores++}
				}
				r.signals.externalCPU=max(0.,host-cpu*min(1.,r.capacity/float64(max(1,hostCores))))
				r.signals.externalKnown=true
			}
			r.total,r.idle,r.softIRQ=total,idle,soft
		}
	}
	// CPU quota saturation is visible even when actual usage cannot exceed
	// its cap. Avoid growing the worker pool into sustained throttling.
	if limitingGroup!=""{
		if raw,e:=os.ReadFile(filepath.Join(limitingGroup,"cpu.stat"));e==nil{
			if usage,ok:=parseCatalogCPUUsage(string(raw));ok{
				now:=time.Now()
				if r.groupCPUPath==limitingGroup&&!r.groupCPUTime.IsZero()&&usage>=r.groupCPUUsage&&now.After(r.groupCPUTime){
					groupLoad:=min(1.,float64(usage-r.groupCPUUsage)/1e6/now.Sub(r.groupCPUTime).Seconds()/r.capacity)
					host=max(host,groupLoad)
					if cpu>=0{
						external:=max(0.,groupLoad-cpu)
						if r.signals.externalKnown{external=max(external,r.signals.externalCPU)}
						r.signals.externalCPU=external;r.signals.externalKnown=true
					}
				}
				r.groupCPUPath,r.groupCPUUsage,r.groupCPUTime=limitingGroup,usage,now
			}
		}
	}
	statPath:=""
	if len(dirs)>0{statPath=filepath.Join(dirs[0],"cpu.stat")}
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
	for _,dir:=range dirs{
		limit:=readCatalogLimit(filepath.Join(dir,"memory.max"))
		current:=readCatalogLimit(filepath.Join(dir,"memory.current"))
		if limit<=0||current<0{continue}
		if r.signals.memoryCeiling<0||limit<r.signals.memoryCeiling{r.signals.memoryCeiling=limit}
		if stats,err:=os.ReadFile(filepath.Join(dir,"memory.stat"));err==nil{
			for _,line:=range strings.Split(string(stats),"\n"){
				parts:=strings.Fields(line)
				if len(parts)==2&&parts[0]=="inactive_file"{
					if cached,e:=strconv.ParseInt(parts[1],10,64);e==nil&&cached>=0{current-=min(current,cached)}
				}
			}
		}
		memory=max(memory,float64(current)/float64(limit))
		// Parent cgroup pressure is also a safety signal, even if the
		// process itself is using little memory.
		r.signals.memoryPSI=max(r.signals.memoryPSI,readRouterPSI(filepath.Join(dir,"memory.pressure"),"some"))
		r.signals.ioPSI=max(r.signals.ioPSI,readRouterPSI(filepath.Join(dir,"io.pressure"),"full"))
	}
	return
}


// Only the fixed child cpu.max is writable. Its parent ceiling and memory
// limits remain root-owned. On unsupported kernels use adaptive admission.
func applyCatalogCPUQuota(percent int)bool{
 if os.Getenv("PROXY_LAB_CPU_MANAGED")!="1"{return false}
 rawMembership,e:=os.ReadFile("/proc/self/cgroup")
 if e!=nil||catalogCgroupPath(string(rawMembership))!="/sys/fs/cgroup/proxy-lab/workload"{return false}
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


// Read the actual cgroup v2 membership, not a sibling service's counters.
// The standard Linux mount is used; missing telemetry falls back to host RAM.
func catalogCgroupPath(raw string)string{
 for _,line:=range strings.Split(raw,"\n"){
  if v,ok:=strings.CutPrefix(line,"0::");ok&&strings.HasPrefix(v,"/"){
   if strings.Contains(v,".."){return ""}
   return filepath.Join("/sys/fs/cgroup",filepath.Clean(v))
  }
 }
 return ""
}
func catalogCgroupDirectories()[]string{
 raw,e:=os.ReadFile("/proc/self/cgroup")
 if e!=nil{return nil}
 path:=catalogCgroupPath(string(raw))
 var dirs []string
 for path!=""&&strings.HasPrefix(path,"/sys/fs/cgroup"){
  dirs=append(dirs,path)
  if path=="/sys/fs/cgroup"{break}
  path=filepath.Dir(path)
 }
 return dirs
}
func readCatalogLimit(path string)int64{
 raw,e:=os.ReadFile(path);if e!=nil{return -1}
 n,e:=strconv.ParseInt(strings.TrimSpace(string(raw)),10,64)
 if e!=nil||n<=0{return -1}
 return n
}
func platformCatalogMemoryEnvelope()int64{
 raw,e:=os.ReadFile("/proc/meminfo")
 if e!=nil{return -1}
 _,total:=parseRouterMeminfo(string(raw))
 if total<=0{return -1}
 envelope:=total/2
 for _,dir:=range catalogCgroupDirectories(){
  if n:=readCatalogLimit(filepath.Join(dir,"memory.max"));n>0{envelope=min(envelope,n)}
 }
 return envelope
}

func platformCatalogAvailableMemory()(int64,int64){
 raw,e:=os.ReadFile("/proc/meminfo")
 if e!=nil{return -1,-1}
 available,total:=parseRouterMeminfo(string(raw))
 return available,total
}

func parseCatalogCPUCapacity(raw string)float64{
 fields:=strings.Fields(raw)
 if len(fields)!=2{return -1}
 quota,e:=strconv.ParseFloat(fields[0],64)
 period,f:=strconv.ParseFloat(fields[1],64)
 if e!=nil||f!=nil||quota<=0||period<=0{return -1}
 return quota/period
}
func parseCatalogCPUUsage(raw string)(uint64,bool){
 for _,line:=range strings.Split(raw,"\n"){
  fields:=strings.Fields(line)
  if len(fields)==2&&fields[0]=="usage_usec"{
   n,e:=strconv.ParseUint(fields[1],10,64);return n,e==nil
  }
 }
 return 0,false
}
