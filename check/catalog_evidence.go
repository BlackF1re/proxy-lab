package check

import (
 "context"
 "database/sql"
 "net/http"
 "os"
 "sync"
 "time"

 "github.com/BlackF1re/proxy-lab/config"
 proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

type catalogControlSample struct{
 until time.Time
 ok bool
}
type catalogHealth struct{
 mu sync.Mutex
 samples map[string]catalogControlSample
}

// A negative result is attributable only if the same test works on the
// control path. Cache both outcomes to avoid amplifying an endpoint outage.
func(h *catalogHealth) check(ctx context.Context,key string,ttl time.Duration,test func(*http.Client)bool)bool{
 h.mu.Lock()
 defer h.mu.Unlock()
 if ctx.Err()!=nil{return false}
 if v,ok:=h.samples[key];ok&&time.Now().Before(v.until){return v.ok}
 transport:=&http.Transport{Proxy:nil,DisableKeepAlives:true,TLSHandshakeTimeout:8*time.Second,DialContext:(proxyutils.LabPublicDialer{Timeout:8*time.Second,MihomoDNS:true}).DialContext}
 defer transport.CloseIdleConnections()
 client:=&http.Client{Transport:transport,Timeout:8*time.Second}
 ok:=test(client)
 if ctx.Err()!=nil{return false}
 if h.samples==nil{h.samples=make(map[string]catalogControlSample)}
 if len(h.samples)>64{clear(h.samples)}
 h.samples[key]=catalogControlSample{until:time.Now().Add(ttl),ok:ok}
 return ok
}

func(h *catalogHealth) availability(ctx context.Context)bool{
 primary:=config.GlobalConfig.AliveTestUrl
 targets:=[]string{primary}
 if primary==config.DefaultAliveTestURL{targets=append(targets,qualityAvailabilityFallback)}
 for _,target:=range targets{
  if !h.check(ctx,"204:"+target,30*time.Second,func(c *http.Client)bool{return quality204(c,target,ctx)==nil}){return false}
 }
 // Optional additional control path.
 if target:=os.Getenv("PROXY_LAB_HEALTH_URL");target!=""{
  return h.check(ctx,"health:"+target,30*time.Second,func(c *http.Client)bool{
   resp,err:=qualityRequest(c,target,8*time.Second,ctx)
   if err!=nil{return false}
   defer resp.Body.Close()
   return resp.StatusCode>=200&&resp.StatusCode<300
  })
 }
 return true
}

func(h *catalogHealth) quality(ctx context.Context,q *qualitySettings,o qualityOutcome)bool{
 timeout:=time.Duration(q.TimeoutSeconds)*time.Second
 switch o.stage{
 case "content_failed":
  // A missing/corrupt control resource cannot be blamed on the proxy.
  for _,result:=range o.targets{
   if result.OK{continue}
   found:=false
   for _,t:=range q.Targets{
    if t.URL!=result.URL{continue}
    found=true
    if !h.check(ctx,"content:"+t.URL,2*time.Minute,func(c *http.Client)bool{return qualityContent(c,t,timeout,ctx)==nil}){return false}
   }
   if !found{return false}
  }
  return len(o.targets)>0
 case "stability_failed","latency_failed":
  return h.availability(ctx)
 case "speed_small_failed","slow_small":
  return h.speed(ctx,q.SmallURL,q.SmallMiB,q.SmallMinMbps,timeout)
 case "speed_large_failed","slow","confirmation_failed","slow_confirmation":
  target,size:=q.LargeURL,q.LargeMiB
  if o.stage=="confirmation_failed"||o.stage=="slow_confirmation"{
   if q.ConfirmMiB>q.LargeMiB&&sizedQualityURL(target,q.ConfirmMiB)!=target{size=q.ConfirmMiB;target=sizedQualityURL(target,size)}
  }
  return h.speed(ctx,target,size,q.MinMbps,timeout)
 case "secondary_speed_failed","slow_secondary":
  return h.speed(ctx,q.SecondaryURL,q.LargeMiB,q.MinMbps,timeout)
 default:
  return false
 }
}

func(h *catalogHealth) speed(ctx context.Context,target string,mib int,minimum float64,timeout time.Duration)bool{
 // This runs under the same exclusive speed slot as the proxy test.
 // A marginal direct baseline is not strong evidence of remote slowness.
 return h.check(ctx,"speed:"+target,2*time.Minute,func(c *http.Client)bool{
  m,err:=qualitySpeedDetailed(c,target,int64(mib)<<20,timeout,ctx)
  return err==nil&&m.BodyMbps>=minimum*1.15
 })
}

// Established nodes require two independent failed availability checks.
// The first suspicion does not renew evidence, add a failed rolling sample,
// or change publication eligibility. Unknown nodes use the normal backoff.
func(c *labCatalog) confirmProbeFailure(ctx context.Context,j *catalogJob,now time.Time)(bool,error){
 if j.class!=catalogAlive{return false,nil}
 tx,err:=c.db.BeginTx(ctx,nil)
 if err!=nil{return false,err}
 defer tx.Rollback()
 if err=c.checkLock(ctx,tx);err!=nil{return false,err}
 scope:=c.jobScope()
 var checked int64
 err=tx.QueryRowContext(ctx,"SELECT checked FROM catalog_suspicions WHERE scope=? AND config_id=?",scope,j.id).Scan(&checked)
 if err!=nil&&err!=sql.ErrNoRows{return false,err}
 if err==nil&&now.Unix()-checked<=int64(c.probeFreshness()/time.Second){return false,nil}
 result,err:=tx.ExecContext(ctx,"UPDATE catalog_jobs SET next_probe=?,probe_lease='',probe_until=0 WHERE scope=? AND config_id=? AND probe_lease=? AND probe_until>?",now.Add(time.Minute).Unix(),scope,j.id,j.token,now.Unix())
 if err!=nil{return false,err}
 n,err:=result.RowsAffected()
 if err!=nil||n!=1{return false,err}
 if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_suspicions VALUES(?,?,?) ON CONFLICT(scope,config_id) DO UPDATE SET checked=excluded.checked",scope,j.id,now.Unix());err!=nil{return false,err}
 return true,tx.Commit()
}
