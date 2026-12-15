package check
import("fmt";"os";"path/filepath";"testing")
func TestStorageCompressedLargeSettings(t *testing.T){
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 path:=filepath.Join(t.TempDir(),"lab-control.json.gz")
 urls:=make([]string,3708)
 for i:=range urls{urls[i]=fmt.Sprintf("https://example.com/public/subscriptions/collection/region/version/item-%08d/complete.yaml",i)}
 p:=[]string{"ss","http"}
 c:=&LabControl{Sources:&urls,Protocols:&p,NetworkID:"test"}
 b,e:=EncodeLabControl(c,path);if e!=nil||len(b)>256<<10{t.Fatal(len(b),e)}
 if e=os.WriteFile(path,b,0600);e!=nil{t.Fatal(e)}
 t.Setenv("SUB_CHECK_CONTROL_FILE",path)
 loaded,e:=ReadLabControl();if e!=nil||loaded.Sources==nil||len(*loaded.Sources)!=3708||loaded.Protocols==nil||len(*loaded.Protocols)!=2{t.Fatal(e)}
}
