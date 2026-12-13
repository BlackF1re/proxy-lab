package check

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTransferSpeedSeparatesHeaderWait(t *testing.T) {
	s:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		time.Sleep(100*time.Millisecond)
		w.Header().Set("Content-Length","1024")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		time.Sleep(30*time.Millisecond)
		_,_=w.Write(make([]byte,1024))
	}));defer s.Close()
	m,e:=qualitySpeedDetailed(s.Client(),s.URL,1024,time.Second)
	if e!=nil || m.HeaderMS<80 || m.BodyMbps<=m.TotalMbps {t.Fatalf("measurement: %+v %v",m,e)}
	ctx,cancel:=context.WithCancel(context.Background());cancel()
	if _,e=qualitySpeedDetailed(s.Client(),s.URL,1024,time.Second,ctx);e==nil{t.Fatal("canceled request succeeded")}
}
func TestNonProxyTypeRejected(t *testing.T){
	if isRemoteLabProxy(map[string]any{"type":"direct","server":"example.com"}){t.Fatal("direct adapter accepted")}
	if !isRemoteLabProxy(map[string]any{"type":"vless","server":"example.com"}){t.Fatal("remote proxy rejected")}
}
func TestQualityRetryUsesActualAttempts(t *testing.T){
	c:=&LabControl{NetworkID:"quality-retry"};if e:=ValidateLabControl(c);e!=nil{t.Fatal(e)}
	dir:=t.TempDir();now:=time.Now().Truncate(time.Second)
	for i,stage:=range []string{"slow","quality_deferred","slow"}{
		s,e:=openLabStore(dir,c,string(rune('a'+i)));if e!=nil{t.Fatal(e)}
		at:=now.Add(time.Duration(i)*time.Minute)
		if e=s.probe("id",map[string]any{"server":"example.com"},"",at);e!=nil{t.Fatal(e)}
		if e=s.quality("id",qualityOutcome{stage:stage});e!=nil{t.Fatal(e)}
		s.close()
	}
	s,e:=openLabStore(dir,c,"next");if e!=nil{t.Fatal(e)};defer s.close()
	if due,e:=s.qualityDue("id",now.Add(40*time.Minute),30,360);e!=nil||due{t.Fatalf("expected backoff: %v %v",due,e)}
	if due,e:=s.qualityDue("id",now.Add(63*time.Minute),30,360);e!=nil||!due{t.Fatalf("expected retry: %v %v",due,e)}
}
