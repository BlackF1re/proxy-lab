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
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF,&usage)==nil{
		seconds:=float64(usage.Utime.Sec)+float64(usage.Utime.Usec)/1e6+float64(usage.Stime.Sec)+float64(usage.Stime.Usec)/1e6
		cpu=r.processCPU(time.Now(),seconds)
	}
	if raw,err:=os.ReadFile("/proc/stat");err==nil{
		line,_,_:=strings.Cut(string(raw),"\n")
		fields:=strings.Fields(line)
		if len(fields)>=5&&fields[0]=="cpu"{
			var total,idle uint64
			for i,s:=range fields[1:min(len(fields),9)]{
				n,err:=strconv.ParseUint(s,10,64)
				if err!=nil{break}
				total+=n
				if i==3{idle=n}
			}
			if r.total>0&&total>r.total&&idle>=r.idle&&idle-r.idle<=total-r.total{host=1-float64(idle-r.idle)/float64(total-r.total)}
			r.total,r.idle=total,idle
		}
	}
	// CPU quota saturation is visible even when actual usage cannot exceed
	// its cap. Avoid growing the worker pool into sustained throttling.
	statPath:="/sys/fs/cgroup/proxy-lab/cpu.stat"
	if os.Getenv("PROXY_LAB_CPU_MANAGED")=="1"{statPath="/sys/fs/cgroup/proxy-lab/workload/cpu.stat"}
	if raw,err:=os.ReadFile(statPath);err==nil{
		var periods,throttled uint64
		for _,line:=range strings.Split(string(raw),"\n"){
			fields:=strings.Fields(line)
			if len(fields)!=2{continue}
			n,err:=strconv.ParseUint(fields[1],10,64)
			if err!=nil{continue}
			switch fields[0]{case "nr_periods":periods=n;case "nr_throttled":throttled=n}
		}
		r.throttling=0
		if r.cpuPeriods>0&&periods>r.cpuPeriods&&throttled>=r.cpuThrottled{
			r.throttling=float64(throttled-r.cpuThrottled)/float64(periods-r.cpuPeriods)
		}
		r.cpuPeriods,r.cpuThrottled=periods,throttled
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
