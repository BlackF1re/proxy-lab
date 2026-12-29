package check

import (
 "context"
 "encoding/json"
 "io"
 "net/http"
 "net/netip"
 "strings"
 "time"
)

type egressObservation struct { IP, Country, ASN, Provider string }

func normalizeEgress(v egressObservation) egressObservation {
 ip,e:=netip.ParseAddr(strings.TrimSpace(v.IP))
 if e!=nil || ip.Zone()!="" || !publicEgress(ip.Unmap().String()) {return egressObservation{}}
 v.IP=ip.Unmap().String()
 v.Country=strings.ToUpper(strings.TrimSpace(v.Country))
 if len(v.Country)!=2 || (v.Country=="XX"||v.Country=="ZZ") || v.Country[0]<'A' || v.Country[0]>'Z' || v.Country[1]<'A' || v.Country[1]>'Z' {v.Country=""}
 v.ASN=strings.Trim(v.ASN,"\" ")
 if v.ASN=="null" || v.ASN=="0" {v.ASN=""}
 if v.ASN!=""&&!strings.HasPrefix(v.ASN,"AS"){v.ASN="AS"+v.ASN}
 return v
}
func readEgress(ctx context.Context,c *http.Client,provider string) egressObservation {
 endpoint:=map[string]string{"www-trace":"https://www.cloudflare.com/cdn-cgi/trace","ipwho":"https://ipwho.is/","ipinfo":"https://ipinfo.io/json","ip.sb":"https://api.ip.sb/geoip","ifconfig.co":"https://ifconfig.co/json","cloudflare":"https://cp.cloudflare.com/cdn-cgi/trace","ipify":"https://api64.ipify.org?format=json"}[provider]
 return readEgressURL(ctx,c,provider,endpoint)
}
func readEgressURL(ctx context.Context,c *http.Client,provider,endpoint string)(observed egressObservation){
 stats,_:=ctx.Value(geoMetricsKey{}).(*geoStats)
 var failure error
 var rejected bool
 if stats!=nil {defer func(){
  if ctx.Err()!=nil||observed.IP!=""{return}
  switch{
  case rejected:stats.requestHTTP.Add(1)
  case failure==nil:stats.requestInvalid.Add(1)
  case qualityError(failure)=="timeout":stats.requestTimeout.Add(1)
  default:stats.requestIO.Add(1)
  }
 }()}
 timeout:=3*time.Second
 if provider=="www-trace"||provider=="ipwho"||provider=="ipinfo"{timeout=7*time.Second}
 resp,e:=qualityRequest(c,endpoint,timeout,ctx)
 if e!=nil{failure=e;return egressObservation{}}
 defer resp.Body.Close()
 if resp.StatusCode!=200{rejected=true;return egressObservation{}}
 b,e:=io.ReadAll(io.LimitReader(resp.Body,65537))
 if e!=nil||len(b)>65536{failure=e;return egressObservation{}}
 v:=egressObservation{Provider:provider}
 if provider=="cloudflare" || provider=="www-trace" {
  for _,line:=range strings.Split(string(b),"\n"){k,x,_:=strings.Cut(line,"=");switch k{case "ip":v.IP=x;case "loc":v.Country=x}}
 }else{
  var x struct{Success *bool `json:"success"`;Code string `json:"country"`;IP string `json:"ip"`;Country string `json:"country_code"`;ISO string `json:"country_iso"`;ASN json.RawMessage `json:"asn"`}
  if json.Unmarshal(b,&x)!=nil||x.Success!=nil&&!*x.Success{return egressObservation{}}
  v.IP=x.IP;v.Country=x.Country;if provider=="ipinfo"{v.Country=x.Code};if v.Country==""{v.Country=x.ISO};v.ASN=string(x.ASN)
 }
 return normalizeEgress(v)
}
// A fast trace covers the common case. Run independent fallback requests
// through the same proxy, with one shared deadline for the entire lookup.
func observeProbeEgress(ctx context.Context, c *http.Client) egressObservation {
 if ctx == nil {ctx = context.Background()}
 ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
 defer cancel()

 first, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
 primary := readEgress(first, c, "cloudflare")
 stop()
 if primary.Country != "" || ctx.Err() != nil {return primary}

 providers := []string{"ip.sb", "ifconfig.co", "ipify"}
 observations := make(chan egressObservation, len(providers))
 for _, provider := range providers {
  go func(provider string) {observations <- readEgress(ctx, c, provider)}(provider)
 }
 for range providers {
  select {
  case observed := <-observations:
   if observed.Country != "" {return observed}
   if primary.IP == "" && observed.IP != "" {primary = observed}
  case <-ctx.Done():
   return primary
  }
 }
 return primary
}

// Prefer a complete observation from a fixed provider order. Merge metadata
// only for identical observed IPs. A missing observation is not a mismatch.
func combineEgress(obs []egressObservation)(primary egressObservation,otherIP,state string){
 state="unverified"
 for _,v:=range obs{
  if v.IP==""{continue}
  if primary.IP==""{primary=v;continue}
  if v.IP!=primary.IP{otherIP=v.IP;state="different";continue}
  if otherIP==""{otherIP=v.IP;if state!="different"{state="match"}}
  if primary.Country==""&&v.Country!=""{primary.Country=v.Country;primary.Provider=v.Provider}
  if primary.ASN==""{primary.ASN=v.ASN}
  if v.Country!=""&&primary.Country!=""&&v.Country!=primary.Country&&state!="different"{state="country_conflict"}
 }
 // If the first endpoint yielded IP only, prefer an entire valid observation
 // with a country; never attach a country to a different IP.
 if primary.Country==""{for _,v:=range obs{if v.IP!=""&&v.Country!=""{otherIP=primary.IP;primary=v;state="different";break}}}
 if primary.IP==""{state="unknown"}
 return
}
func resolveEgress(ctx context.Context,c *http.Client)(egressObservation,string,string){
 if ctx==nil{ctx=context.Background()}
 ctx,cancel:=context.WithTimeout(ctx,14*time.Second);defer cancel()
 var obs []egressObservation
 for _,p:=range []string{"ip.sb","cloudflare","ifconfig.co"}{
  if ctx.Err()!=nil{break}
  obs=append(obs,readEgress(ctx,c,p))
  v,_,state:=combineEgress(obs)
  if v.IP!=""&&v.Country!=""&&v.ASN!=""&&state=="match"{break}
 }
 v,other,state:=combineEgress(obs)
 if v.IP==""&&ctx.Err()==nil{
  obs=append(obs,readEgress(ctx,c,"ipify"))
  v,other,state=combineEgress(obs)
 }
 if v.IP!=""&&v.Country==""&&ctx.Err()==nil{
  x:=readEgressURL(ctx,c,"ip.sb","https://api.ip.sb/geoip/"+v.IP)
  if x.IP==v.IP&&x.Country!=""{v.Country=x.Country;v.Provider=x.Provider;if v.ASN==""{v.ASN=x.ASN}}
 }
 return v,other,state
}

// Share current-round metadata across identical observed egress IPs.
func reconcileEgress(results []Result){
 type choice struct{country,provider,asn string;rank int;conflict bool}
 best:=map[string]choice{}
 for _,r:=range results{
  if r.IP==""||r.Country==""{continue}
  rank:=map[string]int{"ip.sb":3,"cloudflare":2,"ifconfig.co":1}[r.EgressProvider]
  x,ok:=best[r.IP];conflict:=x.conflict||(ok&&x.country!=r.Country)
  if !ok||rank>x.rank||(rank==x.rank&&r.Country<x.country){x=choice{country:r.Country,provider:r.EgressProvider,asn:r.EgressASN,rank:rank}}
  if x.asn==""{x.asn=r.EgressASN};x.conflict=conflict;best[r.IP]=x
 }
 for i:=range results{
  r:=&results[i];x,ok:=best[r.IP];if !ok{continue}
  if x.conflict&&r.EgressState!="different"{r.EgressState="country_conflict"}
  r.Country=x.country;r.EgressProvider=x.provider
  if r.EgressASN==""{r.EgressASN=x.asn}
 }
}
