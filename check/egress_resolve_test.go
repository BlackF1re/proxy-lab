package check
import "testing"
func TestEgressMerge(t *testing.T){
 v,_,s:=combineEgress([]egressObservation{{IP:"1.1.1.1",Country:"DE",Provider:"ip.sb"},{IP:"1.1.1.1",Country:"SE"}});if v.Country!="DE"||s!="country_conflict"{t.Fatalf("%+v %s",v,s)}
 v,_,s=combineEgress([]egressObservation{{},{IP:"1.1.1.1",Country:"DE"}});if v.Country!="DE"||s!="unverified"{t.Fatalf("%+v %s",v,s)}
 v,_,s=combineEgress([]egressObservation{{IP:"1.1.1.1"},{IP:"8.8.8.8",Country:"FI"}});if v.IP!="8.8.8.8"||v.Country!="FI"||s!="different"{t.Fatalf("%+v %s",v,s)}
}

func TestEgressReconcile(t *testing.T){
 rows:=[]Result{{IP:"1.1.1.1",Country:"SE",EgressProvider:"cloudflare"},{IP:"1.1.1.1",Country:"DE",EgressProvider:"ip.sb",EgressASN:"AS1"},{IP:"1.1.1.1"},{IP:"8.8.8.8"}}
 reconcileEgress(rows)
 for i:=0;i<3;i++{if rows[i].Country!="DE"||rows[i].EgressASN!="AS1"||rows[i].EgressState!="country_conflict"{t.Fatalf("%+v",rows[i])}}
 if rows[3].Country!=""{t.Fatal("assigned country to unrelated IP")}
}
