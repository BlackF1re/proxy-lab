package check

import (
	"context"
	"testing"
	"time"
)

func TestCatalogOrphanRetentionAndTombstone(t *testing.T){
	ctx:=context.Background()
	control:=&LabControl{NetworkID:"gc",IntervalMinutes:15,FailureRetryMinutes:5,FailureMaxMinutes:60,SourceRefreshMinutes:180,Quality:&qualitySettings{QualityWindow:1,QualityMinPasses:1}}
	store,err:=openLabStore(t.TempDir(),control,"test")
	if err!=nil{t.Fatal(err)}
	defer store.close()
	c,err:=openLabCatalog(store,control)
	if err!=nil{t.Fatal(err)}
	now:=time.Now().Truncate(time.Second)
	node:=map[string]any{"server":"example.org","type":"ss"}
	if err=c.record(ctx,"a","ok",[]map[string]any{node},now);err!=nil{t.Fatal(err)}
	job,err:=c.claimJob(ctx,false,catalogNew,now)
	if err!=nil||job==nil{t.Fatal(job,err)}
	if _,err=c.completeProbe(ctx,job,false,0,now);err!=nil{t.Fatal(err)}
	if err=c.record(ctx,"a","empty",nil,now);err!=nil{t.Fatal(err)}
	if err=c.maintain(ctx,now.Add(6*24*time.Hour));err!=nil{t.Fatal(err)}
	count:=func(table string,want int){
		t.Helper()
		var n int
		if err:=store.db.QueryRow("SELECT count(*) FROM "+table).Scan(&n);err!=nil||n!=want{t.Fatalf("%s count %d want %d err %v",table,n,want,err)}
	}
	count("catalog_configs",1)
	later:=now.Add(8*24*time.Hour)
	if err=c.maintain(ctx,later);err!=nil{t.Fatal(err)}
	count("catalog_configs",0)
	count("catalog_tombstones",1)
	if err=c.record(ctx,"a","ok",[]map[string]any{node},later);err!=nil{t.Fatal(err)}
	count("catalog_configs",1)
	if j,err:=c.claimJob(ctx,false,catalogNew,later);err!=nil||j!=nil{t.Fatal("tombstone retry not respected",j,err)}
	if j,err:=c.claimJob(ctx,false,catalogFailed,later.Add(25*time.Hour));err!=nil||j==nil{t.Fatal(j,err)}
}
