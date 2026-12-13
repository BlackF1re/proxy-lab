package proxies
import("context";"errors";"net/http";"net/http/httptest";"testing";"github.com/BlackF1re/proxy-lab/config")
func TestLabHTTPSourceTransport(t *testing.T){
 t.Setenv("SUB_CHECK_TRUST_PRIVATE_NETWORK","1")
 c:=config.GlobalConfig
 oldRetry,oldDNS:=c.SubUrlsReTry,c.DNS.Enable
 c.SubUrlsReTry,c.DNS.Enable=1,false
 defer func(){c.SubUrlsReTry,c.DNS.Enable=oldRetry,oldDNS}()
 hits:=0
 srv:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){hits++;w.Write([]byte("proxies: []"))}))
 defer srv.Close()
 if _,e:=getSubscription(WithLabSourceTransport(context.Background(),false),srv.URL);!errors.Is(e,errHTTPSourceDisabled)||hits!=0{t.Fatalf("disabled request: %v hits=%d",e,hits)}
 if b,e:=getSubscription(WithLabSourceTransport(context.Background(),true),srv.URL);e!=nil||string(b)!="proxies: []"||hits!=1{t.Fatalf("enabled request: %s %v hits=%d",b,e,hits)}
 ctx:=WithLabSourceTransport(context.Background(),true)
 httpsReq,_:=http.NewRequest("GET","https://example.com/sub",nil)
 httpReq,_:=http.NewRequest("GET","http://example.com/sub",nil)
 if e:=sourceRedirectPolicy(ctx)(httpReq,[]*http.Request{httpsReq});!errors.Is(e,errSourceRedirect){t.Fatalf("downgrade allowed: %v",e)}
 if e:=sourceRedirectPolicy(ctx)(httpsReq,[]*http.Request{httpReq});e!=nil{t.Fatal(e)}
}
