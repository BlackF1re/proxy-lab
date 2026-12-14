//go:build linux

package check

import "testing"

func TestRouterLinuxTelemetry(t *testing.T){
 a,b:=parseRouterMeminfo("MemTotal: 262144 kB\nMemAvailable: 32768 kB\n")
 if a!=32<<20||b!=256<<20{t.Fatal(a,b)}
 if v:=parseRouterPSI("some avg10=1.23 avg60=0.10 total=123\nfull avg10=0.42 avg60=0.0 total=21","full");v!=.42{t.Fatal(v)}
 if v:=parseRouterPSI("malformed","some");v!=-1{t.Fatal(v)}
 d,s,ok:=parseRouterSoftnet("00001000 00000001 00000002 0000\n00001000 00000003 00000004 0000")
 if !ok||d!=4||s!=6{t.Fatal(d,s,ok)}
}

func TestRouterForwardCounter(t *testing.T){
 n,ok:=parseRouterForward("Ip: Forwarding DefaultTTL InReceives ForwDatagrams OutRequests\nIp: 1 64 123 456 789\n")
 if !ok||n!=456{t.Fatal(n,ok)}
 if _,ok:=parseRouterForward("Ip: ForwDatagrams\nIp: broken\n");ok{t.Fatal("invalid counter accepted")}
}

func TestCatalogCgroupPath(t *testing.T){
 if got:=catalogCgroupPath("0::/proxy-lab/workload\n");got!="/sys/fs/cgroup/proxy-lab/workload"{t.Fatal(got)}
 if got:=catalogCgroupPath("0::/\n");got!="/sys/fs/cgroup"{t.Fatal(got)}
 if got:=catalogCgroupPath("0::/../unsafe\n");got!=""{t.Fatal(got)}
}

func TestCatalogFractionalCPUQuota(t *testing.T){
 for _,v:=range []struct{raw string;want float64}{{"50000 100000",.5},{"250000 100000",2.5},{"max 100000",-1},{"bad",-1},{"0 100000",-1}}{
  if got:=parseCatalogCPUCapacity(v.raw);got!=v.want{t.Fatal(v,got)}
 }
 if n,ok:=parseCatalogCPUUsage("usage_usec 12345\nuser_usec 333\n");!ok||n!=12345{t.Fatal(n,ok)}
}
