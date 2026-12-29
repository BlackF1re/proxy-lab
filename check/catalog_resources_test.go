package check

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCatalogLockExcludesSecondWriter(t *testing.T){
	ctx:=context.Background()
	dir:=t.TempDir()
	control:=&LabControl{NetworkID:"lock"}
	a,err:=openLabStore(dir,control,"a")
	if err!=nil{t.Fatal(err)}
	defer a.close()
	b,err:=openLabStore(dir,control,"b")
	if err!=nil{t.Fatal(err)}
	defer b.close()
	ca,err:=openLabCatalog(a,control)
	if err!=nil{t.Fatal(err)}
	cb,err:=openLabCatalog(b,control)
	if err!=nil{t.Fatal(err)}
	_,stop,err:=ca.lock(ctx)
	if err!=nil{t.Fatal(err)}
	if _,release,err:=cb.lock(ctx);!errors.Is(err,errCatalogBusy){if release!=nil{release()};stop();t.Fatal(err)}
	stop()
	_,stop,err=cb.lock(ctx)
	if err!=nil{t.Fatal(err)}
	stop()
}
func TestQualityBudgetOverride(t *testing.T){
 q:=&qualitySettings{SmallMiB:1,LargeMiB:5,ConfirmMiB:12}
 t.Setenv("PROXY_LAB_QUALITY_MIB_PER_HOUR","")
 b,err:=newCatalogQualityBudget(q)
 if err!=nil||b.limitMiB!=0{t.Fatal("default",err)}
 t.Setenv("PROXY_LAB_QUALITY_MIB_PER_HOUR","512")
 for _,n:=range []int64{-1,1,1048577}{
  if _,err:=configuredQualityBudget(q,&n);err==nil{t.Fatal(n)}
 }
 var zero int64
 b,err=configuredQualityBudget(q,&zero)
 if err!=nil||b.limitMiB!=0{t.Fatal(err)}
 for i:=0;i<1000;i++{if !b.reserve(b.last){t.Fatal(i)}}
 limit:=int64(100)
 b,err=configuredQualityBudget(q,&limit)
 if err!=nil||!b.reserve(b.last)||b.reserve(b.last){t.Fatal("override",err)}
}

func TestCatalogQualityBudget(t *testing.T){
	t.Setenv("PROXY_LAB_QUALITY_MIB_PER_HOUR","100")
	q:=&qualitySettings{SmallMiB:1,LargeMiB:5,ConfirmMiB:12}
	b,err:=newCatalogQualityBudget(q)
	if err!=nil{t.Fatal(err)}
	now:=b.last
	if !b.reserve(now)||b.reserve(now){t.Fatal("admission not bounded")}
	b.refund()
	if !b.reserve(now){t.Fatal("refund lost")}
	b.refundSpeed()
	if b.tokens!=b.speedCost||b.reserve(now){t.Fatal("unused speed allowance was not refunded independently")}
	if !b.reserve(now.Add(time.Hour)){t.Fatal("budget did not refill")}
}
