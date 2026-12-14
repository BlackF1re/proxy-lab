package check
import("testing";"math")
func TestCatalogAutoResourceSizing(t *testing.T){
 t.Setenv("PROXY_LAB_LOW_MEMORY","")
 for _,x:=range []struct{mem int64;workers int}{{96<<20,16},{256<<20,32},{1024<<20,128}}{
  n,_,_,_:=catalogWorkerCeilings(x.mem);if n!=x.workers{t.Fatal(x,n)}
 }
 if n:=catalogSoftEnvelope(math.MaxInt64,96<<20);n!=64<<20{t.Fatal(n)}
 if n:=catalogSoftEnvelope(40<<20,96<<20);n!=40<<20{t.Fatal(n)}
}
