package check

import (
 "context"
 "database/sql"
 "fmt"
 "testing"
 "time"
 proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

func TestStorageBoundedSnapshotKeepsOldMembership(t *testing.T){
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 t.Setenv("PROXY_LAB_CATALOG_MAX_MIB","8")
 t.Setenv("PROXY_LAB_WRITE_BATCH_MS","0")
 control:=&LabControl{NetworkID:"test",SourceRefreshMinutes:5,SourceRetryMinutes:5,SourceRetryMaxMinutes:60,FailureRetryMinutes:5,FailureMaxMinutes:60}
 s,e:=openLabStore(t.TempDir(),control,"test");if e!=nil{t.Fatal(e)};defer s.close()
 c,e:=openLabCatalog(s,control);if e!=nil{t.Fatal(e)}
 now:=time.Now()
 old:=map[string]any{"type":"ss","server":"old.example"}
 if e=c.record(context.Background(),"a","ok",[]map[string]any{old},now);e!=nil{t.Fatal(e)}
 maxRows,_:=catalogSnapshotBudget()
 nodes:=make([]map[string]any,0,maxRows+2)
 for i:=range maxRows+2{nodes=append(nodes,map[string]any{"type":"ss","server":fmt.Sprintf("new-%d.example",i)})}
 if e=c.record(context.Background(),"a","ok",nodes,now.Add(time.Minute));e!=nil{t.Fatal(e)}
 var status string;var n int
 if e=s.db.QueryRow("SELECT status FROM catalog_sources WHERE url='a'").Scan(&status);e!=nil||status!="partial"{t.Fatal(status,e)}
 if e=s.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&n);e!=nil||n>maxRows+1||n<2{t.Fatal(n,e)}
 if e=s.db.QueryRow("SELECT count(*) FROM catalog_configs WHERE json_extract(config,'$.server')='old.example'").Scan(&n);e!=nil||n!=1{t.Fatal(n,e)}
}

func TestStorageObservationWindow(t *testing.T){
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 db,e:=sql.Open(labSQLiteDriver,":memory:");if e!=nil{t.Fatal(e)};defer db.Close()
 tx,e:=db.Begin();if e!=nil{t.Fatal(e)};defer tx.Rollback()
 if e=initCatalogJobs(tx);e!=nil{t.Fatal(e)}
 for i:=range 10{if e=writeCatalogObservation(context.Background(),tx,"a",1,int64(i),0,true,"ok",1,nil);e!=nil{t.Fatal(e)}}
 var n int;if e=tx.QueryRow("SELECT count(*) FROM catalog_observations").Scan(&n);e!=nil||n!=3{t.Fatal(n,e)}
}

func TestStorageSourceWindowAdvances(t *testing.T){
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 t.Setenv("PROXY_LAB_CATALOG_MAX_MIB","8")
 t.Setenv("PROXY_LAB_WRITE_BATCH_MS","0")
 control:=&LabControl{NetworkID:"test",SourceRefreshMinutes:5,SourceRetryMinutes:5,SourceRetryMaxMinutes:60,FailureRetryMinutes:5,FailureMaxMinutes:60}
 s,e:=openLabStore(t.TempDir(),control,"test");if e!=nil{t.Fatal(e)};defer s.close()
 c,e:=openLabCatalog(s,control);if e!=nil{t.Fatal(e)}
 rows,_:=catalogSnapshotBudget()
 nodes:=make([]map[string]any,0,rows+5)
 for i:=range rows+5{nodes=append(nodes,map[string]any{"type":"ss","server":fmt.Sprintf("node-%d.example",i)})}
 now:=time.Now()
 if e=c.record(context.Background(),"source","ok",nodes,now);e!=nil{t.Fatal(e)}
 var offset int
 if e=s.db.QueryRow("SELECT next_offset FROM catalog_source_cursor").Scan(&offset);e!=nil||offset!=rows{t.Fatal(offset,e)}
 if e=c.recordVersion(context.Background(),"source","ok",nodes,now.Add(time.Minute),proxyutils.LabSourceVersion{Windowed:true,Offset:offset});e!=nil{t.Fatal(e)}
 var n int
 if e=s.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&n);e!=nil||n!=rows+5{t.Fatal(n,e)}
 if e=s.db.QueryRow("SELECT count(*) FROM catalog_source_cursor").Scan(&n);e!=nil||n!=0{t.Fatal(n,e)}
}
