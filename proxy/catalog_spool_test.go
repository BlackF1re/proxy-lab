package proxies

import (
 "context"
 "encoding/base64"
 "encoding/json"
 "os"
 "testing"

 "github.com/BlackF1re/proxy-lab/config"
)

func TestCatalogSpoolYAML(t *testing.T){
 original:=*config.GlobalConfig
 defer func(){*config.GlobalConfig=original}()
 config.GlobalConfig.NodeType=nil
 data:=[]byte("proxies:\n  - name: one\n    type: ss\n    server: example.org\n    port: 443\n  - {name: two, type: ss, server: example.net, port: 8443}\n")
 path,count,partial,handled,err:=spoolCatalogSource(context.Background(),t.TempDir(),data)
 if err!=nil||!handled||partial||count!=2{t.Fatal(count,partial,handled,err)}
 f,err:=os.Open(path)
 if err!=nil{t.Fatal(err)}
 defer f.Close()
 dec:=json.NewDecoder(f)
 for _,server:=range []string{"example.org","example.net"}{
  var node map[string]any
  if err=dec.Decode(&node);err!=nil||node["server"]!=server{t.Fatal(node,err)}
 }
 _,_,_,handled,err=spoolCatalogSource(context.Background(),t.TempDir(),[]byte("proxies:\n - &a {name: a, server: example.org, type: ss}\n - *a\n"))
 if err!=nil||handled{t.Fatal("cross-item anchor must fall back",handled,err)}
}

func TestCatalogSpoolPartialURI(t *testing.T){
 original:=*config.GlobalConfig
 defer func(){*config.GlobalConfig=original}()
 config.GlobalConfig.NodeType=nil
 link:="ss://"+base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:password"))+"@example.org:443#test"
 data:=[]byte(base64.StdEncoding.EncodeToString([]byte(link+"\nnot-a-proxy\n")))
 _,count,partial,handled,err:=spoolCatalogSource(context.Background(),t.TempDir(),data)
 if err!=nil||!handled||!partial||count!=1{t.Fatal(count,partial,handled,err)}
}
