package app

import (
 "net"
 "net/http"
 "net/netip"
 "strings"
)
func loopbackLiteral(host string)bool{
 a,e:=netip.ParseAddr(host);return e==nil&&a.Unmap().IsLoopback()
}
// Local browser access requires an explicit loopback listener, actual socket
// peer, a loopback Host with matching port, and same-origin fetch metadata.
// Forwarding headers are deliberately not trusted. Non-browser clients
// continue using X-API-Key; no token is disclosed by this path.
func localBrowserRequest(r *http.Request,bind string)bool{
 bh,bp,e:=net.SplitHostPort(bind);if e!=nil||!loopbackLiteral(bh)||bp=="0"{return false}
 rh,_,e:=net.SplitHostPort(r.RemoteAddr);if e!=nil||!loopbackLiteral(rh){return false}
 host,port,e:=net.SplitHostPort(r.Host);if e!=nil||port!=bp||(!loopbackLiteral(host)&&!strings.EqualFold(host,"localhost")){return false}
 if r.Header.Get("X-Proxy-Lab-Local")!="1"||r.Header.Get("Sec-Fetch-Site")!="same-origin"{return false}
 if o:=r.Header.Get("Origin");o!=""&&o!="http://"+r.Host&&o!="https://"+r.Host{return false}
 for _,k:=range []string{"Forwarded","X-Forwarded-For","X-Forwarded-Host","X-Forwarded-Proto"}{if r.Header.Get(k)!=""{return false}}
 return true
}
