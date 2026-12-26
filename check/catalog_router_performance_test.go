package check

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "net/http"
 "os"
 "sync/atomic"
 "log/slog"
 "path/filepath"
 "strconv"
 "strings"
 "testing"
 "time"

 "github.com/BlackF1re/proxy-lab/config"
 "github.com/BlackF1re/proxy-lab/utils"
 proxyutils "github.com/BlackF1re/proxy-lab/proxy"
 "github.com/juju/ratelimit"
 "math"
)

// Runs the actual catalog engine in the isolated, booted OpenWrt guest.
// The host supplies a deterministic HTTPS source and authenticated HTTP
// proxy fixture. All private-network access is confined to the test network.
func TestRouterPerformance(t *testing.T){
 if os.Getenv("PROXY_LAB_ROUTER_BENCH")!="1"{t.Skip("isolated router benchmark only")}
 if os.Getenv("SUB_CHECK_TRUST_PRIVATE_NETWORK")!="1"{t.Fatal("fixture network not enabled")}
 n,err:=strconv.Atoi(os.Getenv("ROUTER_BENCH_CPU"))
 if err!=nil||n<0||(n>0&&n<5)||n>100{t.Fatal("invalid CPU ceiling",n,err)}
 seconds,err:=strconv.Atoi(os.Getenv("ROUTER_BENCH_SECONDS"))
 if err!=nil||seconds<90||seconds>600{t.Fatal("invalid duration",seconds,err)}
 base:=os.Getenv("SUB_CHECK_AUDIT_DIR")
 if base==""{t.Fatal("missing persistent fixture directory")}
 if err=os.MkdirAll(base,0700);err!=nil{t.Fatal(err)}
 nodes,err:=strconv.Atoi(os.Getenv("ROUTER_BENCH_NODES"))
 if err!=nil||(nodes!=2000&&nodes!=10000){t.Fatal("invalid fixture size")}
 sources:=make([]string,0,nodes/100)
 for i:=0;i<nodes/100;i++{sources=append(sources,fmt.Sprintf("%s/sources/%04d",routerFixtureURL(),i))}
 c:=configureRouterFixture(t,n,sources)
 slog.SetLogLoggerLevel(slog.LevelInfo)
 raw,err:=json.Marshal(c)
 if err!=nil{t.Fatal(err)}
 path:=filepath.Join(base,"control.json")
 if err=os.WriteFile(path,raw,0600);err!=nil{t.Fatal(err)}
 t.Setenv("SUB_CHECK_CONTROL_FILE",path)
 ctx,cancel:=context.WithTimeout(t.Context(),time.Duration(seconds)*time.Second)
 defer cancel()
 ctx=context.WithValue(ctx,catalogGovernorObserverKey{},func(s catalogGovernorSample){
  fmt.Printf("BENCH_GOVERNOR %d %d %d %d %d %d\n",time.Now().Unix(),s.cpu,s.memory,s.probes,s.quality,s.available)
 })
 started:=time.Now()
 var published atomic.Int64
 // A bounded watchdog prevents an empty catalog from masquerading as
 // a low-resource success. Stop only after the shell's measured phases.
 watcherDone:=make(chan struct{})
 var ready atomic.Bool
 go func(){
  defer close(watcherDone)
  ticker:=time.NewTicker(time.Second)
  defer ticker.Stop()
  for{
   select{case <-ctx.Done():return;case <-ticker.C:}
   if _,e:=os.Stat(filepath.Join(base,"bench-stop"));e==nil{cancel();return}
   if ready.Load(){continue}
   if time.Since(started)>300*time.Second{
    fmt.Println("BENCH_WARMUP_TIMEOUT")
    cancel();return
   }
   raw,e:=os.ReadFile(filepath.Join(base,"catalog-status.json"))
   if e!=nil{continue}
   var status struct{
    Configs int64 `json:"catalog_configs"`
    Probes int64 `json:"probes"`
    Quality int64 `json:"quality_checks"`
   }
   count:=published.Load()
   if json.Unmarshal(raw,&status)==nil&&status.Configs>=100&&status.Probes>0&&status.Quality>0&&count>0&&hasCatalogGeneration(base){
    // One atomic handshake for the shell and the host. Never require the
    // independently refreshed status file to contain the same publication.
    if e:=writeRouterBenchReady(base,status.Configs,status.Probes,status.Quality,count);e!=nil{
     fmt.Println("BENCH_READY_ERROR",e)
     cancel();return
    }
    ready.Store(true)
    fmt.Printf("BENCH_WORK_READY configs=%d probes=%d quality=%d published=%d\n",status.Configs,status.Probes,status.Quality,count)
   }
  }
 }()
 err=RunLabCatalog(ctx,func(dir string,results []Result)(int,error){
  if _,err:=os.Stat(filepath.Join(dir,"quality-managed.json"));err!=nil{return 0,err}
  published.Store(int64(len(results)))
  return len(results),nil
 })
 cancel()
 <-watcherDone
 if !errors.Is(err,context.DeadlineExceeded)&&!errors.Is(err,context.Canceled){t.Fatal("engine stopped early",err)}
 elapsed:=time.Since(started).Seconds()
 store,err:=openLabStore(base,c,"bench-report")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 catalog,err:=openLabCatalog(store,c)
 if err!=nil{t.Fatal(err)}
 _,stopErr:=os.Stat(filepath.Join(base,"bench-stop"))
 report:=map[string]any{"seconds":elapsed,"published":published.Load(),"ready":ready.Load(),"measurement_stopped":stopErr==nil}
 var states []string
 statusRows,err:=store.db.Query("SELECT status,count(*) FROM catalog_sources GROUP BY status ORDER BY status")
 if err!=nil{t.Fatal(err)}
 for statusRows.Next(){
  var state string;var count int
  if err=statusRows.Scan(&state,&count);err!=nil{statusRows.Close();t.Fatal(err)}
  states=append(states,fmt.Sprintf("%s=%d",state,count))
 }
 if err=statusRows.Err();err!=nil{statusRows.Close();t.Fatal(err)}
 statusRows.Close()
 report["source_status"]=strings.Join(states,",")
 reasons,err:=store.db.Query("SELECT kind,reason,count(*) FROM catalog_observations GROUP BY kind,reason ORDER BY kind,reason")
 if err!=nil{t.Fatal(err)}
 var observations []string
 for reasons.Next(){
  var kind,count int;var reason string
  if err=reasons.Scan(&kind,&reason,&count);err!=nil{reasons.Close();t.Fatal(err)}
  observations=append(observations,fmt.Sprintf("%d:%s=%d",kind,reason,count))
 }
 if err=reasons.Err();err!=nil{reasons.Close();t.Fatal(err)}
 reasons.Close()
 report["observations"]=strings.Join(observations,",")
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
 if !ready.Load()||stopErr!=nil||configs==0||probes==0{t.Fatal("no end-to-end catalog progress",report["source_status"],report["observations"])}
 if aliveFP+qualityFP>0{t.Fatal("incorrect acceptance")}
}


// The endpoint is fixed to the isolated WAN namespace. The native preflight
// can use the same fixture on loopback, without touching production settings.
func routerFixtureURL()string{
 if os.Getenv("PROXY_LAB_ROUTER_NATIVE_PREFLIGHT")=="1"{return "https://127.0.0.1:8443"}
 return "https://198.51.100.1:8443"
}

func configureRouterFixture(t *testing.T,n int,sources []string)*LabControl{
 t.Helper()
 original:=*config.GlobalConfig
 t.Cleanup(func(){*config.GlobalConfig=original})
 endpoint:=routerFixtureURL()
 config.GlobalConfig.AliveTestUrl=endpoint+"/204"
 config.GlobalConfig.Timeout=8000
 config.GlobalConfig.SubUrlsTimeout=60
 config.GlobalConfig.SubUrlsReTry=1
 config.GlobalConfig.SubUrlsGetUA="router-bench"
 config.GlobalConfig.SubUrls=sources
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
   TimeoutSeconds:30,RepeatCount:1,QualityWindow:1,QualityMinPasses:1,NameTemplate:"{id}"}}
 if err:=ValidateLabControl(c);err!=nil{t.Fatal(err)}
 return c

}

// Verify the exact download/spool/commit/adapter path before timing six VMs.
// No synthetic rows and no skip-probe flags.
func TestRouterFixturePreflight(t *testing.T){
 if os.Getenv("PROXY_LAB_ROUTER_BENCH")!="1"{t.Skip("isolated fixture only")}
 if os.Getenv("SUB_CHECK_TRUST_PRIVATE_NETWORK")!="1"{t.Fatal("fixture network not enabled")}
 base:=t.TempDir()
 t.Setenv("SUB_CHECK_AUDIT_DIR",base)
 t.Setenv("PROXY_LAB_LOW_MEMORY","1")
 t.Setenv("PROXY_LAB_ENGINE","catalog")
 endpoint:=routerFixtureURL()
 c:=configureRouterFixture(t,35,[]string{endpoint+"/preflight"})
 ctx,cancel:=context.WithTimeout(t.Context(),90*time.Second)
 defer cancel()
 if err:=quality204(&http.Client{Timeout:15*time.Second},endpoint+"/204",ctx);err!=nil{t.Fatal("direct HTTPS",err)}
 store,err:=openLabStore(base,c,"fixture-preflight")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 catalog,err:=openLabCatalog(store,c)
 if err!=nil{t.Fatal(err)}
 locked,unlock,err:=catalog.lock(ctx)
 if err!=nil{t.Fatal(err)}
 defer unlock()
 if err=catalog.refresh(locked);err!=nil{t.Fatal("fixture import",err)}
 var count int
 if err=catalog.db.QueryRow("SELECT count(*) FROM catalog_configs").Scan(&count);err!=nil||count!=3{t.Fatal("fixture snapshot",count,err)}
 Bucket=ratelimit.NewBucketWithRate(float64(math.MaxInt64),math.MaxInt64)
 // The real adapter must distinguish good/poor availability and reject dead.
 for i:=0;i<3;i++{
  j,err:=catalog.claimJob(locked,false,catalogNew,time.Now())
  if err!=nil||j==nil{t.Fatal("claim",err)}
  user,_:=j.node["username"].(string)
  dead:=strings.HasPrefix(user,"dead-")
  poor:=strings.HasPrefix(user,"poor-")
  audit:=catalogAudit(locked,c,j.node)
  pc:=&ProxyChecker{stats:&RoundStats{audit:audit}}
  alive:=pc.checkAliveWithHint(j.node,"",8*time.Second,false)
  if (alive==nil)!=dead{t.Fatalf("fixture availability %s: got alive=%t",user,alive!=nil)}
  if ok,err:=catalog.completeProbe(locked,j,alive!=nil,0,time.Now());err!=nil||!ok{t.Fatal("probe commit",ok,err)}
  if dead{continue}
  // Quality uses the same adapter, content and speed settings as the engine.
  result:=pc.checkMedia(*alive)
  ready:=audit.prepareQuality(result)
  if ready{audit.checkQuality(result)}
  outcome:=audit.qualityResults[proxyutils.ConfigID(j.node)]
  if result.QualityPassed==poor{t.Fatalf("fixture quality %s: %s %s",user,outcome.stage,outcome.failure)}
 }
 fmt.Println("BENCH_PREFLIGHT_OK")
}


// Bench readiness is deliberately independent of the minute-resolution UI
// telemetry. The marker is installed only once a real publication exists.
func writeRouterBenchReady(base string,configs,probes,quality,published int64)error{
 if configs<100||probes<1||quality<1||published<1{return fmt.Errorf("incomplete readiness")}
 raw,err:=json.Marshal(map[string]int64{"configs":configs,"probes":probes,"quality":quality,"published":published})
 if err!=nil{return err}
 return utils.WriteFileAtomic(filepath.Join(base,"bench-ready"),raw)
}

func TestRouterBenchReadyHandshake(t *testing.T){
 base:=t.TempDir()
 stale:=[]byte(`{"catalog_configs":400,"probes":47,"quality_checks":1,"published":0}`)
 if err:=os.WriteFile(filepath.Join(base,"catalog-status.json"),stale,0600);err!=nil{t.Fatal(err)}
 if err:=writeRouterBenchReady(base,400,47,1,0);err==nil{t.Fatal("no publication accepted")}
 if _,err:=os.Stat(filepath.Join(base,"bench-ready"));!os.IsNotExist(err){t.Fatal("premature ready marker",err)}
 if err:=writeRouterBenchReady(base,400,47,1,1);err!=nil{t.Fatal(err)}
 body,err:=os.ReadFile(filepath.Join(base,"bench-ready"))
 if err!=nil{t.Fatal(err)}
 var v map[string]int64
 if err=json.Unmarshal(body,&v);err!=nil||v["published"]!=1{t.Fatal(v,err)}
 body,err=os.ReadFile(filepath.Join(base,"catalog-status.json"))
 if err!=nil||string(body)!=string(stale){t.Fatal("UI status should remain independent",err)}
}
