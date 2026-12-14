package check

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "os"
 "path/filepath"
 "strconv"
 "strings"
 "testing"
 "time"

 "github.com/BlackF1re/proxy-lab/config"
)

// Runs the actual catalog engine in the isolated, booted OpenWrt guest.
// The host supplies a deterministic HTTPS source and authenticated HTTP
// proxy fixture. All private-network access is confined to the test network.
func TestRouterPerformance(t *testing.T){
 if os.Getenv("PROXY_LAB_ROUTER_BENCH")!="1"{t.Skip("isolated router benchmark only")}
 if os.Getenv("SUB_CHECK_TRUST_PRIVATE_NETWORK")!="1"{t.Fatal("fixture network not enabled")}
 n,err:=strconv.Atoi(os.Getenv("ROUTER_BENCH_CPU"))
 if err!=nil||n<5||n>100{t.Fatal("invalid CPU ceiling",n,err)}
 seconds,err:=strconv.Atoi(os.Getenv("ROUTER_BENCH_SECONDS"))
 if err!=nil||seconds<90||seconds>600{t.Fatal("invalid duration",seconds,err)}
 base:=os.Getenv("SUB_CHECK_AUDIT_DIR")
 if base==""{t.Fatal("missing persistent fixture directory")}
 if err=os.MkdirAll(base,0700);err!=nil{t.Fatal(err)}
 original:=*config.GlobalConfig
 defer func(){*config.GlobalConfig=original}()
 const endpoint="https://198.51.100.1:8443"
 config.GlobalConfig.AliveTestUrl=endpoint+"/204"
 config.GlobalConfig.Timeout=3000
 config.GlobalConfig.SubUrlsTimeout=30
 config.GlobalConfig.SubUrlsReTry=1
 config.GlobalConfig.SubUrlsGetUA="router-bench"
 config.GlobalConfig.SubUrls=[]string{endpoint+"/sources"}
 config.GlobalConfig.SubUrlsRemote=nil
 config.GlobalConfig.NodeType=nil
 config.GlobalConfig.DNS.Enable=false
 config.GlobalConfig.MediaCheck=false
 config.GlobalConfig.TotalSpeedLimit=0
 config.GlobalConfig.SaveMethod="local"
 c:=&LabControl{CPUPercent:n,NetworkID:"isolated-router-bench",Continuous:true,IntervalMinutes:5,
  FailureRetryMinutes:5,FailureMaxMinutes:60,SourceRefreshMinutes:180,
  Quality:&qualitySettings{Targets:[]qualityTarget{{URL:endpoint+"/content",Marker:"router-fixture-content",MinBytes:20}},
   SmallURL:endpoint+"/small",LargeURL:endpoint+"/large",SmallMiB:1,LargeMiB:2,MinMbps:.1,
   TimeoutSeconds:15,RepeatCount:1,QualityWindow:1,QualityMinPasses:1,NameTemplate:"{id}"}}
 if err=ValidateLabControl(c);err!=nil{t.Fatal(err)}
 raw,err:=json.Marshal(c)
 if err!=nil{t.Fatal(err)}
 path:=filepath.Join(base,"control.json")
 if err=os.WriteFile(path,raw,0600);err!=nil{t.Fatal(err)}
 t.Setenv("SUB_CHECK_CONTROL_FILE",path)
 ctx,cancel:=context.WithTimeout(t.Context(),time.Duration(seconds)*time.Second)
 defer cancel()
 started:=time.Now()
 published:=0
 err=RunLabCatalog(ctx,func(dir string,results []Result)(int,error){
  if _,err:=os.Stat(filepath.Join(dir,"quality-managed.json"));err!=nil{return 0,err}
  published=len(results)
  return published,nil
 })
 if !errors.Is(err,context.DeadlineExceeded)&&!errors.Is(err,context.Canceled){t.Fatal("engine stopped early",err)}
 elapsed:=time.Since(started).Seconds()
 store,err:=openLabStore(base,c,"bench-report")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 catalog,err:=openLabCatalog(store,c)
 if err!=nil{t.Fatal(err)}
 report:=map[string]any{"seconds":elapsed,"published":published}
 var configs,probes,quality int
 for _,q:=range []struct{dest *int; sql string}{
  {&configs,"SELECT count(*) FROM catalog_configs"},
  {&probes,"SELECT count(*) FROM catalog_observations WHERE kind=0"},
  {&quality,"SELECT count(*) FROM catalog_observations WHERE kind=1"},
 }{
  if err=store.db.QueryRow(q.sql).Scan(q.dest);err!=nil{t.Fatal(err)}
 }
 report["configs"],report["probes"],report["quality_checks"]=configs,probes,quality
 rows,err:=store.db.Query(`SELECT k.config,j.class,j.probe_checked,j.quality_checked,j.eligible FROM catalog_jobs j JOIN catalog_configs k ON k.id=j.config_id WHERE j.scope=?`,catalog.jobScope())
 if err!=nil{t.Fatal(err)}
 defer rows.Close()
 var checked,eligible,aliveFN,aliveFP,qualityFN,qualityFP,knownGood,knownPoor,knownDead,checkedGood,checkedPoor,checkedDead,qualityGood int
 for rows.Next(){
  var raw []byte
  var class,admitted int
  var probeAt,qualityAt int64
  if err=rows.Scan(&raw,&class,&probeAt,&qualityAt,&admitted);err!=nil{t.Fatal(err)}
  var node map[string]any
  if err=json.Unmarshal(raw,&node);err!=nil{t.Fatal(err)}
  user,_:=node["username"].(string)
  good:=strings.HasPrefix(user,"good-")
  poor:=strings.HasPrefix(user,"poor-")
  switch{case good:knownGood++;case poor:knownPoor++;default:knownDead++}
  if probeAt>0{
   checked++
   switch{case good:checkedGood++;case poor:checkedPoor++;default:checkedDead++}
   if class==catalogFailed&&(good||poor){aliveFN++}
   if class==catalogAlive&&!good&&!poor{aliveFP++}
  }
  if admitted!=0{eligible++;if !good{qualityFP++}}
  if qualityAt>0&&good{qualityGood++;if admitted==0{qualityFN++}}
 }
 if err=rows.Err();err!=nil{t.Fatal(err)}
 report["checked"],report["eligible"]=checked,eligible
 report["availability_fn"],report["availability_fp"]=aliveFN,aliveFP
 report["quality_fn"],report["quality_fp"]=qualityFN,qualityFP
 report["known_good"],report["known_poor"],report["known_dead"]=knownGood,knownPoor,knownDead
 report["checked_good"],report["checked_poor"],report["checked_dead"],report["quality_good"]=checkedGood,checkedPoor,checkedDead,qualityGood
 raw,err=json.Marshal(report)
 if err!=nil{t.Fatal(err)}
 fmt.Printf("BENCH_RESULT %s\n",raw)
 if configs==0||probes==0{t.Fatal("no catalog progress")}
 if aliveFP+qualityFP>0{t.Fatal("incorrect acceptance")}
}
