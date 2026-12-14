//go:build linux

package check

import (
	"os"
	"strconv"
	"strings"
)

func(r *catalogResource)sample()(cpu,memory float64){
	cpu,memory=-1,-1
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
			if r.total>0&&total>r.total&&idle>=r.idle&&idle-r.idle<=total-r.total{cpu=1-float64(idle-r.idle)/float64(total-r.total)}
			r.total,r.idle=total,idle
		}
	}
	// OpenWrt launcher places the service in this cgroup. Elsewhere the
	// Go soft memory limit still controls admissions.
	a,ea:=os.ReadFile("/sys/fs/cgroup/proxy-lab/memory.current")
	b,eb:=os.ReadFile("/sys/fs/cgroup/proxy-lab/memory.max")
	if ea==nil&&eb==nil{
		current,e1:=strconv.ParseUint(strings.TrimSpace(string(a)),10,64)
		limit,e2:=strconv.ParseUint(strings.TrimSpace(string(b)),10,64)
		if e1==nil&&e2==nil&&limit>0{memory=float64(current)/float64(limit)}
	}
	return
}
