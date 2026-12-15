package check

import (
 "context"
 "testing"
 "time"
)

func TestCatalogSuspectDoesNotRenewOrDiscard(t *testing.T){
 ctx:=context.Background()
 control:=&LabControl{NetworkID:"suspect",IntervalMinutes:5,FailureRetryMinutes:5,FailureMaxMinutes:60,SourceRefreshMinutes:180,Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1}}
 store,err:=openLabStore(t.TempDir(),control,"test")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 c,err:=openLabCatalog(store,control)
 if err!=nil{t.Fatal(err)}
 now:=time.Now().Truncate(time.Second)
 if err=c.record(ctx,"source","ok",[]map[string]any{{"server":"example.org","type":"ss"}},now);err!=nil{t.Fatal(err)}
 j,err:=c.claimJob(ctx,false,catalogNew,now)
 if err!=nil||j==nil{t.Fatal(j,err)}
 if deferred,err:=c.confirmProbeFailure(ctx,j,now,"timeout");err!=nil||!deferred{t.Fatal(deferred,err)}
 now=now.Add(time.Minute)
 j,err=c.claimJob(ctx,false,catalogNew,now)
 if err!=nil||j==nil||!j.suspected{t.Fatal(j,err)}
 if deferred,err:=c.confirmProbeFailure(ctx,j,now,"timeout");err!=nil||deferred{t.Fatal(deferred,err)}
 if _,err=c.completeProbe(ctx,j,true,time.Millisecond,now);err!=nil{t.Fatal(err)}
 q,err:=c.claimJob(ctx,true,0,now)
 if err!=nil||q==nil{t.Fatal(q,err)}
 if _,err=c.completeQuality(ctx,q,Result{Proxy:q.node,QualityPassed:true},qualityOutcome{stage:"passed",large:20},now);err!=nil{t.Fatal(err)}
 first,err:=c.pool(ctx,now,10)
 if err!=nil||len(first)!=1{t.Fatal(first,err)}
 now=now.Add(5*time.Minute)
 j,err=c.claimJob(ctx,false,catalogAlive,now)
 if err!=nil||j==nil{t.Fatal(j,err)}
 if deferred,err:=c.confirmProbeFailure(ctx,j,now,"timeout");err!=nil||!deferred{t.Fatal(deferred,err)}
 pool,err:=c.pool(ctx,now,10)
 if err!=nil||len(pool)!=1||pool[0].Expires!=first[0].Expires{t.Fatal(pool,err)}
 now=now.Add(time.Minute)
 j,err=c.claimJob(ctx,false,catalogAlive,now)
 if err!=nil||j==nil{t.Fatal(j,err)}
 if deferred,err:=c.confirmProbeFailure(ctx,j,now,"timeout");err!=nil||deferred{t.Fatal(deferred,err)}
 if _,err=c.completeProbe(ctx,j,false,0,now);err!=nil{t.Fatal(err)}
 if pool,err=c.pool(ctx,now,10);err!=nil||len(pool)!=0{t.Fatal(pool,err)}
}
