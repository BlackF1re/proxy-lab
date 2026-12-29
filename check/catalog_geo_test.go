package check

import (
 "context"
 "fmt"
 "net/http"
 "testing"
 "time"
)

func TestGeoQueueAndLateResult(t *testing.T){
 ctx:=context.Background()
 control:=&LabControl{NetworkID:"geo",IntervalMinutes:15,FailureRetryMinutes:5,FailureMaxMinutes:60,SourceRefreshMinutes:180,Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1}}
 store,err:=openLabStore(t.TempDir(),control,"test")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 c,err:=openLabCatalog(store,control)
 if err!=nil{t.Fatal(err)}
 now:=time.Now().Truncate(time.Second)
 var nodes []map[string]any
 for i:=0;i<45;i++{nodes=append(nodes,map[string]any{"type":"ss","cipher":"aes-128-gcm","password":"fixture","port":443,"server":fmt.Sprintf("node%d.example.org",i)})}
 if err=c.record(ctx,"source","ok",nodes,now);err!=nil{t.Fatal(err)}
 r:=&catalogRuntime{catalog:c}
 jobs,err:=r.claimBatch(ctx,45,now)
 if err!=nil||len(jobs)!=45{t.Fatal(err,len(jobs))}
 finish:=func(j *catalogJob,when time.Time){
  t.Helper()
  ok,e:=c.completeProbe(ctx,j,true,time.Millisecond,when)
  if e!=nil||!ok{t.Fatal(ok,e)}
 }
 for _,j:=range jobs{finish(j,now)}
 tasks,total,err:=c.geoBatch(ctx,now,4)
 if err!=nil||total!=45||len(tasks)!=4{t.Fatal(total,len(tasks),err)}
 task:=tasks[0]
 client:=task.client()
 if client==nil{t.Fatal("Mihomo rejected stored geo task")}
 client.Close()
 repeat:=func(v egressObservation,seconds int){
  t.Helper()
  when:=now.Add(time.Duration(seconds)*time.Second)
  if _,e:=c.db.Exec("UPDATE catalog_jobs SET next_probe=0 WHERE config_id=?",task.id);e!=nil{t.Fatal(e)}
  j,e:=c.claimJob(ctx,false,catalogAlive,when)
  if e!=nil||j==nil||j.id!=task.id{t.Fatal(e)}
  j.shareFailed=true
  j.egress=v
  finish(j,when)
 }
 repeat(egressObservation{},5)
 v:=egressObservation{IP:"8.8.8.8",Country:"FI"}
 if ok,e:=c.saveGeo(ctx,task,v,now.Unix()+6);e!=nil||!ok{t.Fatal(ok,e)}
 repeat(egressObservation{},10)
 pool,e:=c.publicationPool(ctx,now.Add(11*time.Second))
 if e!=nil||len(pool)!=45||pool[0].Result.Country!="FI"||!pool[0].ShareFailed{t.Fatal(e,len(pool))}
 pool,e=c.publicationPool(ctx,now.Add(13*time.Minute))
 if e!=nil||len(pool)!=45||pool[0].Result.Country!=""{t.Fatal("expired",e,len(pool))}
 repeat(egressObservation{IP:"1.1.1.1"},20)
 if ok,e:=c.saveGeo(ctx,task,v,now.Unix()+21);e!=nil||ok{t.Fatal("old exit accepted",e)}
 pool,e=c.publicationPool(ctx,now.Add(22*time.Second))
 if e!=nil||pool[0].Result.Country!=""||pool[0].Result.IP!="1.1.1.1"{t.Fatal("changed IP",e)}
 if ok,e:=c.saveGeo(ctx,tasks[1],egressObservation{},now.Unix()+22);e!=nil||!ok{t.Fatal(e)}
 _,total,e=c.geoBatch(ctx,now.Add(23*time.Second),4)
 if e!=nil||total!=44{t.Fatal("retry delay",total,e)}
 _,total,e=c.geoBatch(ctx,now.Add(70*time.Second),4)
 if e!=nil||total!=45{t.Fatal("lost retry",total,e)}
}

func TestGeoParallelFallback(t *testing.T){
 ctx,cancel:=context.WithTimeout(context.Background(),time.Second)
 defer cancel()
 v,why:=lookupGeo(ctx,nil,"",func(ctx context.Context,_ *http.Client,p string)egressObservation{
  if p=="ifconfig.co"{return egressObservation{IP:"8.8.8.8",Country:"FI"}}
  <-ctx.Done()
  return egressObservation{}
 })
 if why!=""||v.Country!="FI"{t.Fatal(why,v)}
}
func TestGeoClientFromCanonicalConfig(t *testing.T) {
 for _,node:=range []map[string]any{
  {"type":"socks5"},
  {"type":"trojan","password":"fixture"},
  {"type":"vless","uuid":"9b013823-0b92-4a63-a5e9-9558b5a77c74","tls":true},
 }{
  node["server"]="example.org"
  node["port"]=443
  node["name"]="original"
  raw,hash,err:=catalogConfig(node)
  if err!=nil{t.Fatal(err)}
  task:=geoTask{id:42,raw:raw}
  client:=task.client()
  if client==nil{t.Fatalf("cannot create %s client",node["type"])}
  client.Close()
  var restored map[string]any
  if err:=decodeClientNode(raw,42,"",&restored);err!=nil||restored["name"]!="catalog-42"{t.Fatal("missing runtime name",err)}
  if _,again,err:=catalogConfig(restored);err!=nil||again!=hash{t.Fatal("runtime name changed identity",err)}
 }
 for _,raw:=range []string{"null","[","{}"}{
  if client:=(geoTask{raw:[]byte(raw)}).client();client!=nil{client.Close();t.Fatal("invalid node accepted")}
 }
}
