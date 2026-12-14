package proxies
import("context";"fmt";"os";"strings";"testing")
func TestStorageSpoolWindow(t *testing.T){
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 var b strings.Builder
 b.WriteString("proxies:\n")
 for i:=range 10{fmt.Fprintf(&b,"  - {name: n%d, type: ss, server: n%d.example, port: 443}\n",i,i)}
 selected:=[]string{"ss"}
 ctx:=WithProtocolPolicy(context.Background(),&selected)
 w:=&LabSourceWindow{Offset:3,MaxRows:4,MaxBytes:4096}
 path,n,partial,handled,e:=spoolCatalogSource(ctx,t.TempDir(),[]byte(b.String()),w)
 if e!=nil||!partial||!handled||n!=4||w.NextOffset!=7{t.Fatal(n,partial,handled,w,e)}
 raw,e:=os.ReadFile(path);if e!=nil{t.Fatal(e)}
 if !strings.Contains(string(raw),"n3.example")||!strings.Contains(string(raw),"n6.example")||strings.Contains(string(raw),"n7.example"){t.Fatal("wrong window")}
}
