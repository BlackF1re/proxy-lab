package check
import (
 "context"
 "io"
 "net/http"
 "strings"
 "testing"
)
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

type probeEgressTransport map[string]string

func (transport probeEgressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
 body, found := transport[req.URL.Host]
 status := http.StatusOK
 if !found {
  status = http.StatusForbidden
 }
 return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestProbeEgressFallback(t *testing.T) {
 transport := probeEgressTransport{
  "cp.cloudflare.com": "ip=1.1.1.1\nloc=XX\n",
  "api64.ipify.org": `{"ip":"8.8.8.8"}`,
  "ifconfig.co": `{"ip":"9.9.9.9","country_iso":"NL"}`,
 }
 client := &http.Client{Transport: transport}
 got := observeProbeEgress(context.Background(), client)
 if got.IP != "9.9.9.9" || got.Country != "NL" {
  t.Fatalf("expected the complete fallback observation, got %+v", got)
 }
}
