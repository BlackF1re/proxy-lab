package app

import(
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
)
func TestLocalShareAuthorization(t *testing.T){
 token:=strings.Repeat("a",64)
 next:=http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  if r.URL.Path!="/all.yaml"&&r.URL.Path!="/sub/profiles/preferred.yaml"{t.Errorf("unexpected path %q",r.URL.Path)}
  w.WriteHeader(200)
 })
 h:=localShareHandler(token,next)
 for _,tc:=range []struct{peer,path,method string;want int}{
  {"192.168.1.2:1234","/"+token+"/all.yaml","GET",200},
  {"192.168.2.2:1234","/"+token+"/all.yaml","GET",200},
  {"100.85.2.1:1234","/"+token+"/sub/profiles/preferred.yaml","GET",200},
  {"[fd7a:115c:a1e0::1]:1234","/"+token+"/all.yaml","HEAD",200},
  {"[::ffff:192.168.2.3]:1234","/"+token+"/all.yaml","GET",200},
  {"203.0.113.1:1234","/"+token+"/all.yaml","GET",404},
  {"192.168.1.2:1234","/wrong/all.yaml","GET",404},
  {"192.168.1.2:1234","/"+token+"/api/lab/settings","GET",404},
  {"192.168.1.2:1234","/"+token+"/admin","GET",404},
  {"192.168.1.2:1234","/"+token+"/all.yaml","POST",404},
 }{
  req:=httptest.NewRequest(tc.method,tc.path,nil);req.RemoteAddr=tc.peer
  req.Header.Set("X-Forwarded-For","192.168.1.3")
  w:=httptest.NewRecorder();h.ServeHTTP(w,req)
  if w.Code!=tc.want{t.Errorf("%s %s: got %d want %d",tc.peer,tc.path,w.Code,tc.want)}
 }
}
