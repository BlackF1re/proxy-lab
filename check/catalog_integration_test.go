package check

import (
 "context"
 "encoding/json"
 "fmt"
 "os"
 "path/filepath"
 "runtime"
 "testing"
 "time"
)

func TestCatalogRestartPublicationLifecycle(t *testing.T) {
 ctx:=context.Background()
 base:=t.TempDir()
 control:=&LabControl{NetworkID:"lifecycle",IntervalMinutes:5,FailureRetryMinutes:5,FailureMaxMinutes:60,SourceRefreshMinutes:180,Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1,PreferredCountries:[]string{"FI"},NameTemplate:legacyLabNameTemplate}}
 store,err:=openLabStore(base,control,"test")
 if err!=nil{t.Fatal(err)}
 c,err:=openLabCatalog(store,control)
 if err!=nil{store.close();t.Fatal(err)}
 _,unlock,err:=c.lock(ctx)
 if err!=nil{store.close();t.Fatal(err)}
 now:=time.Now().Add(-6*time.Minute)
 node:=map[string]any{"server":"example.org","type":"ss","port":443,"name":"test"}
 if err=c.record(ctx,"source","ok",[]map[string]any{node},now);err!=nil{unlock();store.close();t.Fatal(err)}
 old,err:=c.claimJob(ctx,false,catalogNew,now)
 if err!=nil||old==nil{unlock();store.close();t.Fatal(old,err)}
 unlock()
 store.close()
 store,err=openLabStore(base,control,"test")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 c,err=openLabCatalog(store,control)
 if err!=nil{t.Fatal(err)}
 _,unlock,err=c.lock(ctx)
 if err!=nil{t.Fatal(err)}
 defer unlock()
 job,err:=c.claimJob(ctx,false,catalogNew,now)
 if err!=nil||job==nil{t.Fatal("recovery",job,err)}
 if ok,err:=c.completeProbe(ctx,old,true,time.Millisecond,now);err!=nil||ok{t.Fatal("old lease accepted",ok,err)}
 job.egress=egressObservation{IP:"8.8.8.8",Country:"FI"}
 if ok,err:=c.completeProbe(ctx,job,true,time.Millisecond,now);err!=nil||!ok{t.Fatal(ok,err)}
 pool,err:=c.publicationPool(ctx,now)
 if err!=nil||len(pool)!=1||pool[0].Result.QualityPassed{t.Fatal("availability-only publication",pool,err)}
 m,_:=buildCatalogManifest(control.Quality,pool,now)
 if len(m.Profiles["global"])!=1||len(m.Profiles["preferred"])!=1||m.Proxies[0]["name"]!="🇫🇮Finland | 8.8.8.8 | ss"{t.Fatal(m)}
 q,err:=c.claimJob(ctx,true,0,now)
 if err!=nil||q==nil{t.Fatal(q,err)}
 result:=Result{Proxy:q.node,QualityPassed:true,Latency:q.latency}
 if ok,err:=c.completeQuality(ctx,q,result,qualityOutcome{stage:"passed",large:20},now);err!=nil||!ok{t.Fatal(ok,err)}
 rows,err:=ReadCatalogNodes(base,control,"quality","example.org",0)
 if err!=nil||len(rows)!=1||!rows[0].Alive{t.Fatal(rows,err)}
 for _,direction:=range []string{"asc","desc"}{
  alive,err:=ReadCatalogNodes(base,control,"alive","",0,"latency",direction)
  if err!=nil||len(alive)!=1||alive[0].ID!=rows[0].ID||len(alive[0].Quality)==0{t.Fatal(direction,alive,err)}
  next,err:=ReadCatalogNodes(base,control,"alive","",100,"latency",direction)
  if err!=nil||len(next)!=0{t.Fatal(direction,next,err)}
 }
 history,err:=ReadCatalogNodeHistory(base,control,rows[0].ID)
 if err!=nil||history.PrimaryPassed!=1||history.QualityPassed!=1||history.MedianMbps!=20{t.Fatal(history,err)}
 r:=&catalogRuntime{catalog:c,base:base}
 save:=func(dir string,results []Result)(int,error){
  raw,err:=os.ReadFile(filepath.Join(dir,"quality-managed.json"))
  if err!=nil{return 0,err}
  var m catalogManifest
  if err=json.Unmarshal(raw,&m);err!=nil{return 0,err}
  if len(m.Proxies)!=len(results)||len(m.ExpiresAt)!=len(results){return 0,fmt.Errorf("invalid generation")}
  return len(results),nil
 }
 sig,count,err:=r.publish(ctx,save,"")
 if err!=nil||count!=1||sig==""{t.Fatal(sig,count,err)}
 // Confirmed failure removes a previously published node, not just its
 // catalog membership. A completed empty generation must be publishable.
 job,err=c.claimJob(ctx,false,catalogAlive,time.Now())
 if err!=nil||job==nil{t.Fatal(job,err)}
 if ok,err:=c.completeProbe(ctx,job,false,0,time.Now());err!=nil||!ok{t.Fatal(ok,err)}
 next,count,err:=r.publish(ctx,save,sig)
 if err!=nil||count!=0||next==sig{t.Fatal(next,count,err)}
 rows,err=ReadCatalogNodes(base,control,"failed","",0)
 if err!=nil||len(rows)!=1||rows[0].Alive||len(rows[0].Quality)!=0{t.Fatal(rows,err)}
}

// Opt-in storage scale test, using synthetic SQL rows rather than remote
// servers. No external connections, credentials or live subscription data.
func TestCatalogScale(t *testing.T){
 if os.Getenv("PROXY_LAB_CATALOG_SCALE")!="1"{t.Skip("set PROXY_LAB_CATALOG_SCALE=1")}
 ctx:=context.Background()
 base:=t.TempDir()
 control:=&LabControl{NetworkID:"scale",SourceRefreshMinutes:180,Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1}}
 store,err:=openLabStore(base,control,"test")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 c,err:=openLabCatalog(store,control)
 if err!=nil{t.Fatal(err)}
 start:=time.Now()
 now:=time.Now().Unix()
 for i:=0;i<10;i++{
  if _,err=c.db.Exec("INSERT INTO catalog_sources(id,scope,url,status,last_success) VALUES(?,?,?,'ok',?)",i+1,c.scope,fmt.Sprintf("synthetic-%d",i),now);err!=nil{t.Fatal(err)}
 }
 for lo:=1;lo<=1000000;lo+=10000{
  hi:=lo+9999
  tx,err:=c.db.Begin()
  if err!=nil{t.Fatal(err)}
  _,err=tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(?) UNION ALL SELECT x+1 FROM n WHERE x<?)
   INSERT INTO catalog_configs(id,hash,config) SELECT x,CAST(printf('%032d',x) AS BLOB),'{"server":"example.org","type":"ss","port":443}' FROM n`,lo,hi)
  if err==nil{_,err=tx.Exec("INSERT INTO catalog_memberships(source_id,config_id,name) SELECT s.id,k.id,'' FROM catalog_sources s CROSS JOIN catalog_configs k WHERE k.id BETWEEN ? AND ?",lo,hi)}
  if err!=nil{tx.Rollback();t.Fatal(err)}
  if err=tx.Commit();err!=nil{t.Fatal(err)}
 }
 var count int
 if err=c.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&count);err!=nil||count!=10000000{t.Fatal(count,err)}
 for i:=0;i<245;i++{if _,err=c.seedJobs(ctx,4096);err!=nil{t.Fatal(err)}}
 if err=c.db.QueryRow("SELECT count(*) FROM catalog_jobs").Scan(&count);err!=nil||count!=1000000{t.Fatal(count,err)}
 t.Logf("10M memberships + 1M jobs built in %s",time.Since(start))
 start=time.Now()
 for i:=0;i<100;i++{
  j,err:=c.claimJob(ctx,false,catalogNew,time.Now())
  if err!=nil||j==nil{t.Fatal(j,err)}
  if ok,err:=c.completeProbe(ctx,j,false,0,time.Now());err!=nil||!ok{t.Fatal(ok,err)}
 }
 var m runtime.MemStats
 runtime.ReadMemStats(&m)
 var bytes int64
 for _,name:=range []string{"lab.sqlite","lab.sqlite-wal"}{if st,err:=os.Stat(filepath.Join(base,name));err==nil{bytes+=st.Size()}}
 t.Logf("100 claim/complete operations: %s; DB+WAL=%d bytes; Go heap=%d bytes, Sys=%d bytes",time.Since(start),bytes,m.HeapAlloc,m.Sys)
}
