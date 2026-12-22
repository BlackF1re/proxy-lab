package app

import (
 "crypto/subtle"
 "errors"
 "fmt"
 "net"
 "net/http"
 "net/netip"
 "sort"
 "strconv"
 "strings"
 "sync"
 "time"

 "github.com/BlackF1re/proxy-lab/check"
 "github.com/gin-gonic/gin"
)

// A separate listener has no administrative, static-file or proxy routes.
// Authorization uses the real socket peer plus an independent random URL
// token. Never write token-bearing request paths to access logs.
type localShareState struct {
 mu sync.Mutex
 server *http.Server
 port int
 token string
 failure string
}
type localShareLink struct {
 Profile string `json:"profile"`
 URL string `json:"url"`
}
type localShareStatus struct {
 Active bool `json:"active"`
 Error string `json:"error,omitempty"`
 Links []localShareLink `json:"links"`
}
var sharedAddressSpace=netip.MustParsePrefix("100.64.0.0/10")
func localSharePeer(addr netip.Addr) bool {
 addr=addr.Unmap()
 return addr.IsValid() && (addr.IsLoopback() || addr.IsPrivate() || sharedAddressSpace.Contains(addr))
}

func localShareHandler(token string, next http.Handler) http.Handler {
 // Limit concurrent manifest reads and response serialization on routers.
 slots:=make(chan struct{},2)
 return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  w.Header().Set("Cache-Control","no-store")
  w.Header().Set("Referrer-Policy","no-referrer")
  w.Header().Set("X-Content-Type-Options","nosniff")
  host,_,err:=net.SplitHostPort(r.RemoteAddr)
  addr,parseErr:=netip.ParseAddr(host)
  if err!=nil||parseErr!=nil||!localSharePeer(addr)||token==""{
   http.NotFound(w,r);return
  }
  path:=strings.TrimPrefix(r.URL.Path,"/")
  supplied,rest,ok:=strings.Cut(path,"/")
  if !ok||subtle.ConstantTimeCompare([]byte(supplied),[]byte(token))!=1 ||
     (r.Method!=http.MethodGet && r.Method!=http.MethodHead) || r.URL.RawPath!="" {
   http.NotFound(w,r);return
  }
  if rest!="sub/all.txt" && rest!="all.yaml" && !(strings.HasPrefix(rest,"sub/profiles/") && strings.HasSuffix(rest,".yaml") && !strings.Contains(strings.TrimPrefix(rest,"sub/profiles/"),"/")){
   http.NotFound(w,r);return
  }
  select{case slots<-struct{}{}:defer func(){<-slots}();default:w.Header().Set("Retry-After","3");http.Error(w,"Busy",http.StatusServiceUnavailable);return}
  copy:=r.Clone(r.Context())
  copy.URL.Path="/"+rest
  copy.RequestURI=copy.URL.RequestURI()
  next.ServeHTTP(w,copy)
 })
}

func (app *App) closeLocalSharingLocked(){
 s:=&app.localShare
 if s.server!=nil{old:=s.server;s.server=nil;_ = old.Close()}
 s.port,s.token=0,""
}
func(app *App) stopLocalSharing(){
 s:=&app.localShare;s.mu.Lock();defer s.mu.Unlock()
 app.closeLocalSharingLocked()
}
func(app *App) reconcileLocalSharing(){
 s:=&app.localShare;s.mu.Lock();defer s.mu.Unlock()
 c,err:=check.ReadLabControl()
 if app.shuttingDown.Load()||!check.CatalogEngineEnabled()||err!=nil||!c.LocalShare||c.LocalShareToken==""{
  app.closeLocalSharingLocked()
  s.failure=""
  if err!=nil{s.failure="Invalid settings"}
  return
 }
 if s.server!=nil&&s.port==c.LocalSharePort&&s.token==c.LocalShareToken{return}
 app.closeLocalSharingLocked()
 listener,err:=net.Listen("tcp",":"+strconv.Itoa(c.LocalSharePort))
 if err!=nil{s.failure=fmt.Sprintf("Cannot bind subscription port %d",c.LocalSharePort);return}
 router:=gin.New()
 app.installCatalogSubscriptions(router)
 server:=&http.Server{Handler:localShareHandler(c.LocalShareToken,router),ReadHeaderTimeout:5*time.Second,ReadTimeout:10*time.Second,WriteTimeout:30*time.Second,IdleTimeout:20*time.Second,MaxHeaderBytes:8192}
 s.server,s.port,s.token,s.failure=server,c.LocalSharePort,c.LocalShareToken,""
 go func(){
  err:=server.Serve(listener)
  s.mu.Lock();defer s.mu.Unlock()
  if s.server==server{app.closeLocalSharingLocked();if err!=nil&&!errors.Is(err,http.ErrServerClosed){s.failure="Subscription listener stopped"}}
 }()
}

func(app *App) localSharingStatus(c *check.LabControl) localShareStatus{
 s:=&app.localShare;s.mu.Lock();defer s.mu.Unlock()
 out:=localShareStatus{Active:s.server!=nil&&c.LocalShare&&s.token==c.LocalShareToken&&s.port==c.LocalSharePort,Error:s.failure,Links:[]localShareLink{}}
 if !out.Active{return out}
 addrs,_:=net.InterfaceAddrs()
 hosts:=map[string]bool{}
 for _,a:=range addrs{
  p,err:=netip.ParsePrefix(a.String());if err!=nil{continue}
  ip:=p.Addr().Unmap()
  if localSharePeer(ip)&&!ip.IsLoopback(){hosts[ip.String()]=true}
 }
 sorted:=make([]string,0,len(hosts))
 for host:=range hosts{sorted=append(sorted,host)}
 sort.Strings(sorted)
 for _,host:=range sorted{
  base:="http://"+net.JoinHostPort(host,strconv.Itoa(s.port))+"/"+s.token
  out.Links=append(out.Links,localShareLink{"Happ / HomeProxy",base+"/sub/all.txt"},localShareLink{"global",base+"/all.yaml"},localShareLink{"preferred",base+"/sub/profiles/preferred.yaml"})
		out.Links=append(out.Links,localShareLink{"selected",base+"/sub/profiles/selected.yaml"})
  if c.Quality!=nil{for _,p:=range c.Quality.Profiles{out.Links=append(out.Links,localShareLink{p.Name,base+"/sub/profiles/"+p.Name+".yaml"})}}
 }
 return out
}
