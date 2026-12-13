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
 if len(v.Country)!=2 || v.Country=="XX" || v.Country[0]<'A' || v.Country[0]>'Z' || v.Country[1]<'A' || v.Country[1]>'Z' {v.Country=""}
 v.ASN=strings.Trim(v.ASN,"\" ")
 if v.ASN=="null" || v.ASN=="0" {v.ASN=""}
 if v.ASN!=""&&!strings.HasPrefix(v.ASN,"AS"){v.ASN="AS"+v.ASN}
 return v
}
func readEgress(ctx context.Context,c *http.Client,provider string) egressObservation {
 endpoint:=map[string]string{"ip.sb":"https://api.ip.sb/geoip","ifconfig.co":"https://ifconfig.co/json","cloudflare":"https://cp.cloudflare.com/cdn-cgi/trace"}[provider]
 resp,e:=qualityRequest(c,endpoint,4*time.Second,ctx)
 if e!=nil{return egressObservation{}}
 defer resp.Body.Close()
 if resp.StatusCode!=200{return egressObservation{}}
 b,e:=io.ReadAll(io.LimitReader(resp.Body,65537))
 if e!=nil||len(b)>65536{return egressObservation{}}
 v:=egressObservation{Provider:provider}
 if provider=="cloudflare" {
  for _,line:=range strings.Split(string(b),"\n"){k,x,_:=strings.Cut(line,"=");switch k{case "ip":v.IP=x;case "loc":v.Country=x}}
 }else{
  var x struct{IP string `json:"ip"`;Country string `json:"country_code"`;ISO string `json:"country_iso"`;ASN json.RawMessage `json:"asn"`}
  if json.Unmarshal(b,&x)!=nil{return egressObservation{}}
  v.IP=x.IP;v.Country=x.Country;if v.Country==""{v.Country=x.ISO};v.ASN=string(x.ASN)
 }
 return normalizeEgress(v)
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
 ctx,cancel:=context.WithTimeout(ctx,9*time.Second);defer cancel()
 var obs []egressObservation
 for _,p:=range []string{"ip.sb","cloudflare","ifconfig.co"}{
  if ctx.Err()!=nil{break}
  obs=append(obs,readEgress(ctx,c,p))
  v,_,state:=combineEgress(obs)
  if v.IP!=""&&v.Country!=""&&v.ASN!=""&&state=="match"{break}
 }
 return combineEgress(obs)
}
