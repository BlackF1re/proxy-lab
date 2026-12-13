package app
import("net/http/httptest";"testing")
func TestLocalBrowserRequest(t *testing.T){
 for _,x:=range []struct{bind,host,peer,site,origin,forward string;ok bool}{
 {"127.0.0.1:18299","127.0.0.1:18299","127.0.0.1:9999","same-origin","","",true},
 {"127.0.0.1:18299","localhost:18299","127.0.0.1:9999","same-origin","http://localhost:18299","",true},
 {"0.0.0.0:18299","127.0.0.1:18299","127.0.0.1:9999","same-origin","","",false},
 {"127.0.0.1:18299","evil.example:18299","127.0.0.1:9999","same-origin","","",false},
 {"127.0.0.1:18299","127.0.0.1:18299","192.168.1.2:9999","same-origin","","",false},
 {"127.0.0.1:18299","127.0.0.1:18299","127.0.0.1:9999","cross-site","","",false},
 {"127.0.0.1:18299","127.0.0.1:18299","127.0.0.1:9999","same-origin","http://evil.example","",false},
 {"127.0.0.1:18299","127.0.0.1:18299","127.0.0.1:9999","same-origin","","192.168.1.2",false},
 }{r:=httptest.NewRequest("GET","http://"+x.host+"/api/lab/stats",nil);r.RemoteAddr=x.peer;r.Header.Set("X-Proxy-Lab-Local","1");r.Header.Set("Sec-Fetch-Site",x.site);r.Header.Set("Origin",x.origin);r.Header.Set("X-Forwarded-For",x.forward);if got:=localBrowserRequest(r,x.bind);got!=x.ok{t.Fatalf("%+v got %t",x,got)}}
}
