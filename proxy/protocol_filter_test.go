package proxies
import("context";"testing")
func TestProtocolSelection(t *testing.T){
 selected:=[]string{"vless","hy2","https"}
 ctx:=WithProtocolPolicy(context.Background(),&selected)
 for _,p:=range []string{"vless","hysteria2","hy2","http","https"}{if !ProtocolAllowed(ctx,map[string]any{"type":p}){t.Fatal(p)}}
 for _,p:=range []string{"ss","socks4","direct","reject","unknown",""}{if ProtocolAllowed(ctx,map[string]any{"type":p}){t.Fatal(p)}}
 none:=[]string{}
 if ProtocolAllowed(WithProtocolPolicy(ctx,&none),map[string]any{"type":"vless"}){t.Fatal("empty selection accepted")}
 n:=map[string]any{"type":"https"};NormalizeProtocol(n)
 if n["type"]!="http"||n["tls"]!=true{t.Fatal(n)}
}
