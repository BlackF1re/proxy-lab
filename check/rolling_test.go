package check
import ("testing";"time")
func TestRollingQuality(t *testing.T){
 c:=&LabControl{NetworkID:"rolling",FailureRetryMinutes:60,FailureMaxMinutes:120}
 dir:=t.TempDir();now:=time.Now()
 for i,stage:=range []string{"passed","passed","slow"}{
  s,e:=openLabStore(dir,c,string(rune('a'+i)));if e!=nil{t.Fatal(e)}
  if e=s.probe("node",map[string]any{"server":"example.com"},"",now.Add(time.Duration(i)*time.Second));e!=nil{t.Fatal(e)}
  if e=s.quality("node",qualityOutcome{stage:stage,large:float64(30-10*i)});e!=nil{t.Fatal(e)}
  if i==2{q,e:=s.rolling("node",3);if e!=nil||q.Samples!=3||q.Passes!=2||q.Median!=20{t.Fatalf("%+v %v",q,e)}}
  s.close()
 }
}
func TestLowMemoryLimits(t *testing.T){
 t.Setenv("PROXY_LAB_LOW_MEMORY","1")
 c:=&LabControl{};if e:=ValidateLabControl(c);e!=nil{t.Fatal(e)}
 if c.AliveWorkers!=4||c.ContentWorkers!=2||c.SpeedWorkers!=1||c.FetchWorkers!=1{t.Fatalf("%+v",c)}
 c.AliveWorkers=32;if ValidateLabControl(c)==nil{t.Fatal("oversized worker pool accepted")}
}
