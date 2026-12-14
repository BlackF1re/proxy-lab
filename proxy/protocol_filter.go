package proxies

import (
 "context"
 "slices"
 "strings"

 "github.com/BlackF1re/proxy-lab/config"
)

// Connection types accepted by the pinned Mihomo outbound parser. Routing
// actions (direct/reject/dns/rematch) are not remote proxy configurations.
// SOCKS4 is present in public lists but is not an implemented outbound.
var outboundProtocols=[]string{"ss","ssr","vmess","vless","trojan","hysteria","hysteria2","tuic","http","socks5","snell","wireguard","ssh","mieru","anytls","shadowquic","gost-relay","sudoku","masque","trusttunnel","openvpn","tailscale","zerotier","easytier"}

func AvailableProtocols()[]string{
 out:=make([]string,0,len(outboundProtocols))
 for _,p:=range outboundProtocols{if SupportsBuildProtocol(p){out=append(out,p)}}
 return out
}
func CanonicalProtocol(p string)string{
 p=strings.ToLower(strings.TrimSpace(p))
 switch p{case "hy2":return "hysteria2";case "https":return "http"}
 return p
}
func KnownProtocol(p string)bool{return slices.Contains(outboundProtocols,CanonicalProtocol(p))}
type protocolPolicyKey struct{}
type protocolPolicy struct{allowed []string}
func EffectiveProtocols(selected *[]string)[]string{
 available:=AvailableProtocols()
 if selected==nil&&len(config.GlobalConfig.NodeType)==0{return available}
 wanted:=config.GlobalConfig.NodeType
 if selected!=nil{wanted=*selected}
 allowed:=make([]string,0,len(wanted))
 for _,p:=range wanted{p=CanonicalProtocol(p);if slices.Contains(available,p)&&!slices.Contains(allowed,p){allowed=append(allowed,p)}}
 return allowed
}
func WithProtocolPolicy(ctx context.Context,selected *[]string)context.Context{
 return context.WithValue(ctx,protocolPolicyKey{},protocolPolicy{EffectiveProtocols(selected)})
}
func ProtocolAllowed(ctx context.Context,node map[string]any)bool{
 raw,ok:=node["type"].(string)
 if !ok{return false}
 name:=CanonicalProtocol(raw)
 p,ok:=ctx.Value(protocolPolicyKey{}).(protocolPolicy)
 if ok{return slices.Contains(p.allowed,name)}
 if !KnownProtocol(name)||!SupportsBuildProtocol(name){return false}
 if len(config.GlobalConfig.NodeType)==0{return true}
 for _,x:=range config.GlobalConfig.NodeType{if CanonicalProtocol(x)==name{return true}}
 return false
}
// Normalize only aliases with the same semantics. HTTPS denotes HTTP over TLS.
func NormalizeProtocol(node map[string]any){
 raw,ok:=node["type"].(string);if !ok{return}
 if strings.EqualFold(strings.TrimSpace(raw),"https"){node["tls"]=true}
 node["type"]=CanonicalProtocol(raw)
}
