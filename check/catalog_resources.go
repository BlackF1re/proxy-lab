package check

import (
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"
)

type catalogResource struct{total,idle uint64}

func catalogQualityInterval()(time.Duration,error){
	value:=os.Getenv("PROXY_LAB_QUALITY_REFRESH_MINUTES")
	if value==""{return 6*time.Hour,nil}
	n,err:=strconv.Atoi(value)
	if err!=nil||n<15||n>480{return 0,fmt.Errorf("invalid PROXY_LAB_QUALITY_REFRESH_MINUTES (15..480)")}
	return time.Duration(n)*time.Minute,nil
}

// The budget reserves conservative configured quality payload sizes before
// launching a check, rather than throttling the actual speed measurement.
type catalogQualityBudget struct{
	mu sync.Mutex
	limitMiB int64
	cost float64
	tokens float64
	last time.Time
}
func newCatalogQualityBudget(q *qualitySettings)(*catalogQualityBudget,error){
	var limit int64
	if lowMemoryProfile(){limit=2048}
	if value:=os.Getenv("PROXY_LAB_QUALITY_MIB_PER_HOUR");value!=""{
		n,err:=strconv.ParseInt(value,10,64)
		if err!=nil||n<0||n>1048576{return nil,fmt.Errorf("invalid PROXY_LAB_QUALITY_MIB_PER_HOUR")}
		limit=n
	}
	cost:=q.SmallMiB+q.LargeMiB+q.ConfirmMiB+2*len(q.Targets)+2
	if q.SecondaryURL!=""{cost+=q.LargeMiB}
	if limit>0&&int64(cost)>limit{return nil,fmt.Errorf("quality traffic budget must cover one quality check")}
	return &catalogQualityBudget{limitMiB:limit,cost:float64(cost),tokens:float64(cost),last:time.Now()},nil
}
func(b *catalogQualityBudget)reserve(now time.Time)bool{
	if b.limitMiB==0{return true}
	b.mu.Lock()
	defer b.mu.Unlock()
	elapsed:=max(0,now.Sub(b.last).Seconds())
	b.tokens=min(float64(b.limitMiB),b.tokens+elapsed*float64(b.limitMiB)/3600)
	b.last=now
	if b.tokens<b.cost{return false}
	b.tokens-=b.cost
	return true
}
func(b *catalogQualityBudget)refund(){
	if b.limitMiB==0{return}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens=min(float64(b.limitMiB),b.tokens+b.cost)
}
