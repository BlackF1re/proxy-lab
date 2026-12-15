package app

import(
 "net/http"
 "net/http/httptest"
 "os"
 "path/filepath"
 "fmt"
 "time"
 "strings"
 "testing"
 "github.com/gin-gonic/gin"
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

func TestLocalShareFreshProfiles(t *testing.T){
 root:=t.TempDir();t.Setenv("PROXY_LAB_ENGINE","catalog");t.Setenv("PROXY_LAB_PUBLICATION_DIR",root)
 t.Setenv("SUB_CHECK_CONTROL_FILE",filepath.Join(root,"control.json"));t.Setenv("SUB_CHECK_QUALITY_FILE","")
 if err:=os.WriteFile(filepath.Join(root,"control.json"),[]byte("{\"protocols\":[\"ss\"]}"),0600);err!=nil{t.Fatal(err)}
 dir:=filepath.Join(root,"run-20261215-000000-catalog-test");if err:=os.Mkdir(dir,0700);err!=nil{t.Fatal(err)}
 now:=time.Now().Unix()
 manifest:=fmt.Sprintf(`{"version":2,"engine":"catalog","proxies":[{"name":"expired","type":"ss"},{"name":"fresh","type":"ss"},{"name":"excluded","type":"vless"}],"profiles":{"global":[0,1,2],"preferred":[1],"custom":[1]},"expires_at":[%d,%d,%d]}`,now-1,now+60,now+60)
 if err:=os.WriteFile(filepath.Join(dir,"quality-managed.json"),[]byte(manifest),0600);err!=nil{t.Fatal(err)}
 router:=gin.New();(&App{}).installCatalogSubscriptions(router);token:=strings.Repeat("b",64)
 h:=localShareHandler(token,router)
 for _,path:=range []string{"all.yaml","sub/profiles/preferred.yaml","sub/profiles/custom.yaml"}{
  req:=httptest.NewRequest("GET","/"+token+"/"+path,nil);req.RemoteAddr="192.168.2.3:12345"
  w:=httptest.NewRecorder();h.ServeHTTP(w,req)
  if w.Code!=200||!strings.Contains(w.Body.String(),"fresh")||strings.Contains(w.Body.String(),"expired")||strings.Contains(w.Body.String(),"excluded"){t.Fatalf("%s: %d %s",path,w.Code,w.Body.String())}
 }
}
