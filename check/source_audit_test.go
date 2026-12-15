package check

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSourceAuditSharedAndExclusive(t *testing.T) {
	a, err := newSourceAudit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s1, s2 := "https://example.org/a", "https://example.org/b"
	a.source(s1, "ok", 2)
	a.source(s2, "ok", 1)
	node := func(server, source string) map[string]any {
		return map[string]any{"server": server, "port": 443, "type": "vless", "sub_url": source}
	}
	shared := node("shared.example", s1)
	other := node("shared.example", s2)
	exclusive := node("exclusive.example", s1)
	a.add(shared)
	a.add(other)
	a.add(exclusive)
	a.probe(shared, "", time.Millisecond*200)
	a.probe(exclusive, "")
	if err := a.finish([]Result{{Proxy: shared, Latency: 200 * time.Millisecond, Speed: 1000, SpeedMeasured: true}, {Proxy: exclusive, Latency: 300 * time.Millisecond, Speed: 500, SpeedMeasured: true}}, nil); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(a.dir, "sources.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows=%v", rows)
	}
	for _, r := range rows[1:] {
		if strings.HasSuffix(r[1], "/a") && (r[4] != "2" || r[6] != "2" || r[9] != "2" || r[10] != "1" || r[11] != "1") {
			t.Fatalf("source A: %v", r)
		}
		if strings.HasSuffix(r[1], "/b") && (r[4] != "1" || r[6] != "1" || r[9] != "1" || r[10] != "0" || r[11] != "0") {
			t.Fatalf("source B: %v", r)
		}
	}
}

func TestRoundDiagnosticsOptIn(t *testing.T){
 for _,enabled:=range []bool{false,true}{
  t.Run(map[bool]string{false:"default",true:"enabled"}[enabled],func(t *testing.T){
   a,err:=newSourceAudit(t.TempDir());if err!=nil{t.Fatal(err)}
   a.control.Diagnostics=enabled
   a.source("https://example.org/a","ok",1)
   p:=map[string]any{"server":"example.org","port":443,"type":"ss","sub_url":"https://example.org/a"}
   a.add(p);a.probe(p,"timeout")
   if err:=a.finish(nil,nil);err!=nil{t.Fatal(err)}
   for _,name:=range []string{"nodes.csv","memberships.csv"}{
    _,err:=os.Stat(filepath.Join(a.dir,name));if enabled&&err!=nil||!enabled&&!os.IsNotExist(err){t.Fatalf("%s enabled=%v err=%v",name,enabled,err)}
   }
   for _,name:=range []string{"status.json","sources.csv"}{if _,err:=os.Stat(filepath.Join(a.dir,name));err!=nil{t.Fatal(err)}}
  })
 }
}
