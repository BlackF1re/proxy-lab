package check

import (
 "context"
 "database/sql"
 "net/http"
 "net"
 "os"
 "strings"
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
 pending map[string]chan struct{}
 catalog *labCatalog
}

// A negative result is attributable only if the same test works on the
// control path. Cache both outcomes to avoid amplifying an endpoint outage.
func(h *catalogHealth) check(ctx context.Context,key string,ttl time.Duration,exclude string,test func(*http.Client)bool)bool{
 for {
  if ctx.Err()!=nil{return false}
  h.mu.Lock()
  if v,ok:=h.samples[key];ok&&time.Now().Before(v.until){h.mu.Unlock();return v.ok}
  if wait,ok:=h.pending[key];ok{
   h.mu.Unlock()
   select{case <-ctx.Done():return false;case <-wait:continue}
  }
  if h.pending==nil{h.pending=make(map[string]chan struct{})}
  wait:=make(chan struct{})
  h.pending[key]=wait
  h.mu.Unlock()
  ok:=h.control(ctx,exclude,test)
  h.mu.Lock()
  if ctx.Err()==nil{
   if h.samples==nil{h.samples=make(map[string]catalogControlSample)}
   if len(h.samples)>64{clear(h.samples)}
   h.samples[key]=catalogControlSample{until:time.Now().Add(ttl),ok:ok}
  }
  delete(h.pending,key)
  close(wait)
  h.mu.Unlock()
  return ok&&ctx.Err()==nil
 }
}

func(h *catalogHealth) control(ctx context.Context,exclude string,test func(*http.Client)bool)bool{
 timeout:=max(8*time.Second,time.Duration(config.GlobalConfig.Timeout)*time.Millisecond)
 transport:=&http.Transport{Proxy:nil,DisableKeepAlives:true,TLSHandshakeTimeout:timeout,DialContext:(proxyutils.LabPublicDialer{Timeout:timeout,MihomoDNS:true}).DialContext}
 // The explicit trusted-network mode is also used by isolated integration fixtures.
 if proxyutils.LabTrustedNetwork(){transport.DialContext=(&net.Dialer{Timeout:timeout}).DialContext}
 defer transport.CloseIdleConnections()
 if test(&http.Client{Transport:transport,Timeout:timeout}){return true}
 if h.catalog==nil||ctx.Err()!=nil{return false}
 // A directly inaccessible control target can still be working. Use
 // independently verified fresh reference nodes, never the candidate itself.
 pool,err:=h.catalog.pool(ctx,time.Now(),8)
 if err!=nil{return false}
 attempts:=0
 for _,item:=range pool{
  node:=item.Result.Proxy
  if strings.EqualFold(auditField(node["server"]),exclude){continue}
  if ctx.Err()!=nil||attempts>=2{break}
  attempts++
  client:=createClientWithTimeout(node,true,timeout)
  if client==nil{continue}
  ok:=test(client.Client)
  client.Close()
  if ok{return true}
 }
 return false
}

func(j *catalogJob) probeTimeout()time.Duration{
 base:=max(time.Second,time.Duration(config.GlobalConfig.Timeout)*time.Millisecond)
 timeout:=max(base,j.timeout)
 if j.failures>0||j.suspected{timeout=max(timeout,min(30*time.Second,2*base))}
 return timeout
}

func(h *catalogHealth) availability(ctx context.Context,exclude string)bool{
 primary:=config.GlobalConfig.AliveTestUrl
 targets:=[]string{primary}
 if primary==config.DefaultAliveTestURL{targets=append(targets,qualityAvailabilityFallback)}
 for _,target:=range targets{
  if !h.check(ctx,"204:"+target,30*time.Second,exclude,func(c *http.Client)bool{return quality204(c,target,ctx)==nil}){return false}
 }
 // Optional additional control path.
 if target:=os.Getenv("PROXY_LAB_HEALTH_URL");target!=""{
  return h.check(ctx,"health:"+target,30*time.Second,exclude,func(c *http.Client)bool{
   resp,err:=qualityRequest(c,target,8*time.Second,ctx)
   if err!=nil{return false}
   defer resp.Body.Close()
   return resp.StatusCode>=200&&resp.StatusCode<300
  })
 }
 return true
}

func(h *catalogHealth) quality(ctx context.Context,q *qualitySettings,o qualityOutcome,exclude string)bool{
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
    if !h.check(ctx,"content:"+t.URL,2*time.Minute,exclude,func(c *http.Client)bool{return qualityContent(c,t,timeout,ctx)==nil}){return false}
   }
   if !found{return false}
  }
  return len(o.targets)>0
 case "stability_failed":
  if proxyutils.LabTrustedNetwork()&&h.catalog!=nil&&h.catalog.control.NetworkID=="isolated-router-bench"{return h.availability(ctx,exclude)}
  return h.check(ctx,"catalog-pages",30*time.Second,exclude,func(c *http.Client)bool{
   _,ok:=verifyWebMode(ctx,c,catalogPages(),true,min(timeout,6*time.Second),true)
   return ok
  })
 case "latency_failed":
  return h.availability(ctx,exclude)
 case "speed_small_failed","slow_small":
  return h.speed(ctx,q.SmallURL,q.SmallMiB,q.SmallMinMbps,timeout,exclude,o.speedFallback)
 case "speed_large_failed","slow","confirmation_failed","slow_confirmation":
  target,size:=q.LargeURL,q.LargeMiB
  if o.stage=="confirmation_failed"||o.stage=="slow_confirmation"{
   if q.ConfirmMiB>q.LargeMiB&&sizedQualityURL(target,q.ConfirmMiB)!=target{size=q.ConfirmMiB;target=sizedQualityURL(target,size)}
  }
  return h.speed(ctx,target,size,q.MinMbps,timeout,exclude,o.speedFallback)
 case "secondary_speed_failed","slow_secondary":
  return h.speed(ctx,q.SecondaryURL,q.LargeMiB,q.MinMbps,timeout,exclude,"")
 default:
  return false
 }
}

func(h *catalogHealth) speed(ctx context.Context,target string,mib int,minimum float64,timeout time.Duration,exclude,fallback string)bool{
 // A configured local traffic cap can itself make the target unreachable.
 if capMiB:=config.GlobalConfig.TotalSpeedLimit;capMiB>0&&float64(capMiB)*8*1024*1024/1e6<minimum*1.15{return false}
 // This runs under the same exclusive speed slot as the proxy test.
 // A marginal direct baseline is not strong evidence of remote slowness.
 key:="speed:"+target
 if fallback!=""{key="range:"+target}
 return h.check(ctx,key,2*time.Minute,exclude,func(c *http.Client)bool{
  session,closeIdle:=speedSession(c)
  defer closeIdle()
  var m speedDetails
  var err error
  if fallback!=""{
   a:=sourceAudit{ctx:ctx,catalogWeb:true}
   m,err=a.measureSpeed(session,target,int64(mib)<<20,timeout,&qualityOutcome{speedFallback:fallback})
  }else{
   m,err=qualitySpeedDetailed(session,target,int64(mib)<<20,timeout,ctx)
  }
  return err==nil&&m.BodyMbps>=minimum*1.15
 })
}

// Established nodes require two independent failed availability checks.
// The first suspicion does not renew evidence, add a failed rolling sample,
// or change publication eligibility. Retry transient first-contact failures
// with the longer suspicion timeout before applying cold-node backoff.
func(c *labCatalog) confirmProbeFailure(ctx context.Context,j *catalogJob,now time.Time,reason string)(bool,error){
 // The batch already read the suspicion under the lease. A never-live
 // retry cannot expire, and completeProbe validates the lease again.
 if j.class==catalogNew&&j.suspected{return false,nil}
 transient:=reason=="web_unconfirmed"||reason=="timeout"||reason=="connection_reset"||reason=="eof"||reason=="dns"
 if j.class!=catalogAlive && !(j.class==catalogNew && transient){return false,nil}
 return storageWrite(c.batch,c.db,ctx,func(tx *sql.Tx)(bool,error){
 var err error
 if err=c.checkLock(ctx,tx);err!=nil{return false,err}
 scope:=c.jobScope()
 var checked int64
 err=tx.QueryRowContext(ctx,"SELECT checked FROM catalog_suspicions WHERE scope=? AND config_id=?",scope,j.id).Scan(&checked)
 if err!=nil&&err!=sql.ErrNoRows{return false,err}
 // A large new-node queue can delay the second check beyond the live-node
 // freshness window. The first failure still counts for a never-live node.
 if err==nil&&(j.class==catalogNew||now.Unix()-checked<=int64(c.probeFreshness()/time.Second)){return false,nil}
 result,err:=tx.ExecContext(ctx,"UPDATE catalog_jobs SET next_probe=?,probe_lease='',probe_until=0 WHERE scope=? AND config_id=? AND probe_lease=? AND probe_until>?",now.Add(time.Minute).Unix(),scope,j.id,j.token,now.Unix())
 if err!=nil{return false,err}
 n,err:=result.RowsAffected()
 if err!=nil||n!=1{return false,err}
 if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_suspicions VALUES(?,?,?) ON CONFLICT(scope,config_id) DO UPDATE SET checked=excluded.checked",scope,j.id,now.Unix());err!=nil{return false,err}
 return true,nil
 })
}
