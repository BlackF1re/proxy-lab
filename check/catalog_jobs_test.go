package check

import (
	"context"
	"testing"
	"time"
)

func TestCatalogJobLifecycle(t *testing.T){
	ctx:=context.Background()
	control:=&LabControl{NetworkID:"jobs",IntervalMinutes:15,FailureRetryMinutes:5,FailureMaxMinutes:60,QualityRetryMinutes:5,QualityRetryMaxMinutes:60,SourceRefreshMinutes:180,SourceRetryMinutes:15,SourceRetryMaxMinutes:60,Quality:&qualitySettings{QualityWindow:2,QualityMinPasses:2}}
	store,err:=openLabStore(t.TempDir(),control,"test")
	if err!=nil{t.Fatal(err)}
	defer store.close()
	c,err:=openLabCatalog(store,control)
	if err!=nil{t.Fatal(err)}
	now:=time.Now().Truncate(time.Second)
	node:=map[string]any{"server":"example.org","type":"ss","port":443,"name":"test"}
	if err=c.record(ctx,"source","ok",[]map[string]any{node},now);err!=nil{t.Fatal(err)}
	j,err:=c.claimJob(ctx,false,catalogNew,now)
	if err!=nil||j==nil{t.Fatal(j,err)}
	if other,err:=c.claimJob(ctx,false,catalogNew,now);err!=nil||other!=nil{t.Fatal("double lease",other,err)}
	reclaimed,err:=c.claimJob(ctx,false,catalogNew,now.Add(catalogLease+time.Second))
	if err!=nil||reclaimed==nil{t.Fatal(reclaimed,err)}
	now=now.Add(catalogLease+time.Second)
	if ok,err:=c.completeProbe(ctx,j,true,time.Millisecond,now);err!=nil||ok{t.Fatal("stale completion",ok,err)}
	if ok,err:=c.completeProbe(ctx,reclaimed,true,20*time.Millisecond,now);err!=nil||!ok{t.Fatal(ok,err)}
	q,err:=c.claimJob(ctx,true,catalogAlive,now)
	if err!=nil||q==nil{t.Fatal(q,err)}
	result:=Result{Proxy:q.node,QualityPassed:true,Latency:q.latency}
	if ok,err:=c.completeQuality(ctx,q,result,qualityOutcome{stage:"passed",large:25},now);err!=nil||!ok{t.Fatal(ok,err)}
	if pool,err:=c.pool(ctx,now,10);err!=nil||len(pool)!=0{t.Fatal("rolling threshold",len(pool),err)}
	now=now.Add(15*time.Minute)
	j,err=c.claimJob(ctx,false,catalogAlive,now)
	if err!=nil||j==nil{t.Fatal(j,err)}
	if ok,err:=c.completeProbe(ctx,j,true,20*time.Millisecond,now);err!=nil||!ok{t.Fatal(ok,err)}
	q,err=c.claimJob(ctx,true,catalogAlive,now)
	if err!=nil||q==nil{t.Fatal(q,err)}
	if ok,err:=c.completeQuality(ctx,q,result,qualityOutcome{stage:"passed",large:35},now);err!=nil||!ok{t.Fatal(ok,err)}
	if pool,err:=c.pool(ctx,now,10);err!=nil||len(pool)!=1||pool[0].Score.Median!=30{t.Fatal("pool",pool,err)}
	now=now.Add(15*time.Minute)
	j,err=c.claimJob(ctx,false,catalogAlive,now)
	if err!=nil||j==nil{t.Fatal(j,err)}
	if ok,err:=c.completeProbe(ctx,j,false,0,now);err!=nil||!ok{t.Fatal(ok,err)}
	if pool,err:=c.pool(ctx,now,10);err!=nil||len(pool)!=0{t.Fatal("failed node published",pool,err)}
	if other,err:=c.claimJob(ctx,false,catalogFailed,now);err!=nil||other!=nil{t.Fatal("retry too early",other,err)}
	if err:=c.record(ctx,"source","empty",nil,now);err!=nil{t.Fatal(err)}
	if other,err:=c.claimJob(ctx,false,catalogFailed,now.Add(time.Hour));err!=nil||other!=nil{t.Fatal("orphan scheduled",other,err)}
}

func TestCatalogJobSeedAfterPolicyChange(t *testing.T){
	ctx:=context.Background()
	control:=&LabControl{NetworkID:"seed",Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1},SourceRefreshMinutes:180}
	store,err:=openLabStore(t.TempDir(),control,"test")
	if err!=nil{t.Fatal(err)}
	defer store.close()
	c,err:=openLabCatalog(store,control)
	if err!=nil{t.Fatal(err)}
	now:=time.Now()
	if err=c.record(ctx,"source","ok",[]map[string]any{{"server":"example.org","type":"ss"}},now);err!=nil{t.Fatal(err)}
	old:=c.jobScope()
	control.Quality.MinMbps=42
	if c.jobScope()==old{t.Fatal("policy did not change")}
	if n,err:=c.seedJobs(ctx,1);err!=nil||n!=1{t.Fatal(n,err)}
	if n,err:=c.seedJobs(ctx,1);err!=nil||n!=0{t.Fatal(n,err)}
	if j,err:=c.claimJob(ctx,false,catalogNew,now);err!=nil||j==nil{t.Fatal(j,err)}
}
