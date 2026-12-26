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
