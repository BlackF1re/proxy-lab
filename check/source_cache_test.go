package check

import (
	"testing"
	"time"
)

func TestSourceCacheRefreshAndRetry(t *testing.T) {
	c:=&LabControl{NetworkID:"source-cache",SourceRefreshMinutes:60}
	if e:=ValidateLabControl(c);e!=nil{t.Fatal(e)}
	dir:=t.TempDir()
	s,e:=openLabStore(dir,c,"run-1");if e!=nil{t.Fatal(e)}
	cache:=&sourceCache{s,c};now:=time.Now().Truncate(time.Second);u:="https://example.com/list"
	if e=cache.record(u,[]byte("private subscription"),"ok",now);e!=nil{t.Fatal(e)}
	s.close()
	s,e=openLabStore(dir,c,"run-2");if e!=nil{t.Fatal(e)};defer s.close();cache.store=s
	if b,d,e:=cache.lookup(u,now.Add(time.Minute));e!=nil||d||string(b)!="private subscription"{t.Fatalf("cache miss: %v %v %v",len(b),d,e)}
	if b,d,e:=cache.lookup(u,now.Add(time.Hour));e!=nil||d||b!=nil{t.Fatal("expired snapshot reused")}
	if e=cache.record(u,nil,"download_failed",now.Add(time.Hour));e!=nil{t.Fatal(e)}
	if b,d,e:=cache.lookup(u,now.Add(61*time.Minute));e!=nil||!d||b!=nil{t.Fatal("failed source not deferred or stale payload reused")}
	if _,d,e:=cache.lookup(u,now.Add(76*time.Minute));e!=nil||d{t.Fatal("failed source never retried")}
	if e=cache.record(u,nil,"http_404",now.Add(76*time.Minute));e!=nil{t.Fatal(e)}
	if _,d,_:=cache.lookup(u,now.Add(92*time.Minute));!d{t.Fatal("source retry delay did not increase")}
	c.ForceFull=true
	if b,d,e:=cache.lookup(u,now.Add(92*time.Minute));e!=nil||d||b!=nil{t.Fatal("full run did not override cache")}
}
