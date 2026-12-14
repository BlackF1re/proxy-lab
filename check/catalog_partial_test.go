package check

import (
 "context"
 "testing"
 "time"
)

func TestCatalogPartialSnapshotDoesNotRenewMissingMembers(t *testing.T){
 ctx:=context.Background()
 control:=&LabControl{NetworkID:"partial",IntervalMinutes:5,SourceRefreshMinutes:180,Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1}}
 store,err:=openLabStore(t.TempDir(),control,"test")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 c,err:=openLabCatalog(store,control)
 if err!=nil{t.Fatal(err)}
 now:=time.Now().Truncate(time.Second)
 a:=map[string]any{"server":"a.example","type":"ss"}
 b:=map[string]any{"server":"b.example","type":"ss"}
 if err=c.record(ctx,"source","ok",[]map[string]any{a},now);err!=nil{t.Fatal(err)}
 later:=now.Add(8*24*time.Hour)
 if err=c.record(ctx,"source","partial",[]map[string]any{b},later);err!=nil{t.Fatal(err)}
 var count int
 if err=store.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&count);err!=nil||count!=2{t.Fatal(count,err)}
 job,err:=c.claimJob(ctx,false,catalogNew,later)
 if err!=nil||job==nil||job.node["server"]!="b.example"{t.Fatal(job,err)}
 if err=c.maintain(ctx,later.Add(23*24*time.Hour));err!=nil{t.Fatal(err)}
 if err=store.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&count);err!=nil||count!=1{t.Fatal(count,err)}
 if err=c.record(ctx,"source","ok",[]map[string]any{b},later.Add(23*24*time.Hour));err!=nil{t.Fatal(err)}
 if err=store.db.QueryRow("SELECT count(*) FROM catalog_partial_seen").Scan(&count);err!=nil||count!=0{t.Fatal(count,err)}
}
