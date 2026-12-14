package check

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

func TestCatalogSnapshots(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	control := &LabControl{NetworkID:"catalog-test",SourceRefreshMinutes:180,SourceRetryMinutes:15,SourceRetryMaxMinutes:60}
	store, err := openLabStore(base,control,"test")
	if err != nil { t.Fatal(err) }
	catalog, err := openLabCatalog(store,control)
	if err != nil { store.close(); t.Fatal(err) }
	a := map[string]any{"server":"example.com","type":"vless","name":"first","sub_url":"a"}
	b := map[string]any{"server":"example.net","type":"ss","name":"second"}
	a2 := map[string]any{"server":"example.com","type":"vless","name":"other","sub_url":"b"}
	_, hash, err := catalogConfig(a)
	if err != nil || hex.EncodeToString(hash[:]) != proxyutils.ConfigID(a) { t.Fatal("identity mismatch",err) }
	now := time.Unix(1700000000,0)
	record := func(url,status string,nodes ...map[string]any) {
		t.Helper()
		if err := catalog.record(ctx,url,status,nodes,now); err != nil { t.Fatal(err) }
	}
	count := func(table string,want int) {
		t.Helper()
		var n int
		if err := catalog.db.QueryRow("SELECT count(*) FROM "+table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: count=%d want=%d err=%v",table,n,want,err)
		}
	}
	record("a","ok",a,a,b)
	record("b","ok",a2)
	count("catalog_configs",2)
	count("catalog_memberships",3)
	record("a","download_failed")
	count("catalog_memberships",3)
	due, err := catalog.due(ctx,"a",now.Add(14*time.Minute))
	if err != nil || due { t.Fatal("retry too early",due,err) }
	due, err = catalog.due(ctx,"a",now.Add(15*time.Minute))
	if err != nil || !due { t.Fatal("retry not due",due,err) }
	record("a","ok",map[string]any{"name":"broken"})
	count("catalog_memberships",3)
	record("a","empty")
	count("catalog_memberships",1)
	count("catalog_configs",2) // Orphans are retained for future history/GC.
	store.close()
	store, err = openLabStore(base,control,"test-restart")
	if err != nil { t.Fatal(err) }
	defer store.close()
	catalog, err = openLabCatalog(store,control)
	if err != nil { t.Fatal(err) }
	count("catalog_memberships",1)
	count("catalog_configs",2)
	due, err = catalog.due(ctx,"a",now.Add(179*time.Minute))
	if err != nil || due { t.Fatal("refresh schedule lost",due,err) }
	control.ForceFull = true
	due, err = catalog.due(ctx,"a",now)
	if err != nil || !due { t.Fatal("force refresh ignored",due,err) }
}

func TestCatalogCancelledSnapshot(t *testing.T) {
	control := &LabControl{NetworkID:"catalog-cancel",SourceRefreshMinutes:180,SourceRetryMinutes:15,SourceRetryMaxMinutes:60}
	store, err := openLabStore(t.TempDir(),control,"test")
	if err != nil { t.Fatal(err) }
	defer store.close()
	catalog, err := openLabCatalog(store,control)
	if err != nil { t.Fatal(err) }
	now := time.Now()
	node := map[string]any{"server":"example.org","type":"ss"}
	if err := catalog.record(context.Background(),"a","ok",[]map[string]any{node},now); err != nil { t.Fatal(err) }
	ctx,cancel := context.WithCancel(context.Background())
	cancel()
	if err := catalog.record(ctx,"a","empty",nil,now); err == nil { t.Fatal("cancelled snapshot committed") }
	var n int
	if err := store.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&n); err != nil || n != 1 { t.Fatal(n,err) }
}


func TestCatalogBodyVersion(t *testing.T) {
	ctx := context.Background()
	control := &LabControl{NetworkID:"catalog-version",SourceRefreshMinutes:180,SourceRetryMinutes:15,SourceRetryMaxMinutes:60}
	store, err := openLabStore(t.TempDir(),control,"test")
	if err != nil { t.Fatal(err) }
	defer store.close()
	catalog, err := openLabCatalog(store,control)
	if err != nil { t.Fatal(err) }
	now := time.Now()
	hash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	node := map[string]any{"server":"example.org","type":"ss"}
	if err := catalog.record(ctx,"a","ok",[]map[string]any{node},now,hash); err != nil { t.Fatal(err) }
	if err := catalog.record(ctx,"a","download_failed",nil,now.Add(time.Minute)); err != nil { t.Fatal(err) }
	match, err := catalog.matchesBody(ctx,"a",hash)
	if err != nil || !match { t.Fatal(match,err) }
	if err := catalog.record(ctx,"a","unchanged",nil,now.Add(16*time.Minute),hash); err != nil { t.Fatal(err) }
	var n int
	if err := store.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&n); err != nil || n != 1 { t.Fatal(n,err) }
	if err := catalog.record(ctx,"a","unchanged",nil,now,"wrong"); err == nil { t.Fatal("unverified unchanged snapshot") }
	if err := catalog.record(ctx,"a","ok",[]map[string]any{node},now); err != nil { t.Fatal(err) }
	match, err = catalog.matchesBody(ctx,"a",hash)
	if err != nil || match { t.Fatal("stale digest",match,err) }
}


func TestCatalogValidatorsCommitWithSnapshot(t *testing.T){
	ctx:=context.Background()
	control:=&LabControl{NetworkID:"validators",SourceRefreshMinutes:180,SourceRetryMinutes:15,SourceRetryMaxMinutes:60}
	store,err:=openLabStore(t.TempDir(),control,"test")
	if err!=nil{t.Fatal(err)}
	defer store.close()
	c,err:=openLabCatalog(store,control)
	if err!=nil{t.Fatal(err)}
	now:=time.Now()
	v:=proxyutils.LabSourceVersion{Hash:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",ETag:`"v1"`}
	node:=map[string]any{"server":"example.org","type":"ss"}
	if err:=c.recordVersion(ctx,"a","ok",[]map[string]any{node},now,v);err!=nil{t.Fatal(err)}
	if err:=c.recordVersion(ctx,"a","download_failed",nil,now,proxyutils.LabSourceVersion{ETag:"bad"});err!=nil{t.Fatal(err)}
	got,err:=c.validators(ctx,"a")
	if err!=nil||got!=v{t.Fatal(got,err)}
	if err:=c.recordVersion(ctx,"a","unchanged",nil,now,v);err!=nil{t.Fatal(err)}
	var n int
	if err:=store.db.QueryRow("SELECT count(*) FROM catalog_memberships").Scan(&n);err!=nil||n!=1{t.Fatal(n,err)}
}

func TestCatalogAdaptiveSourceRefresh(t *testing.T){
 ctx:=context.Background()
 control:=&LabControl{NetworkID:"cadence",SourceRefreshMinutes:60,SourceRetryMinutes:15,SourceRetryMaxMinutes:60}
 store,err:=openLabStore(t.TempDir(),control,"test")
 if err!=nil{t.Fatal(err)}
 defer store.close()
 c,err:=openLabCatalog(store,control)
 if err!=nil{t.Fatal(err)}
 now:=time.Now()
 hash:="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
 node:=map[string]any{"server":"example.org","type":"ss"}
 if err=c.record(ctx,"a","ok",[]map[string]any{node},now,hash);err!=nil{t.Fatal(err)}
 for i:=0;i<3;i++{now=now.Add(time.Hour);if err=c.record(ctx,"a","unchanged",nil,now,hash);err!=nil{t.Fatal(err)}}
 if due,err:=c.due(ctx,"a",now.Add(time.Hour));err!=nil||due{t.Fatal("unchanged cadence not reduced",due,err)}
 if due,err:=c.due(ctx,"a",now.Add(2*time.Hour));err!=nil||!due{t.Fatal(due,err)}
 if err=c.record(ctx,"a","ok",[]map[string]any{node},now);err!=nil{t.Fatal(err)}
 if due,err:=c.due(ctx,"a",now.Add(time.Hour));err!=nil||!due{t.Fatal("change did not restore cadence",due,err)}
}
