package check
import "testing"
func TestEgressMerge(t *testing.T){
 v,_,s:=combineEgress([]egressObservation{{IP:"1.1.1.1",Country:"DE",Provider:"ip.sb"},{IP:"1.1.1.1",Country:"SE"}});if v.Country!="DE"||s!="country_conflict"{t.Fatalf("%+v %s",v,s)}
 v,_,s=combineEgress([]egressObservation{{},{IP:"1.1.1.1",Country:"DE"}});if v.Country!="DE"||s!="unverified"{t.Fatalf("%+v %s",v,s)}
 v,_,s=combineEgress([]egressObservation{{IP:"1.1.1.1"},{IP:"8.8.8.8",Country:"FI"}});if v.IP!="8.8.8.8"||v.Country!="FI"||s!="different"{t.Fatalf("%+v %s",v,s)}
}
