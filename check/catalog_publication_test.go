package check

import (
	"testing"
	"time"
)

func TestCatalogManifestProfilesAndExpiry(t *testing.T){
	now:=time.Unix(1700000000,0)
	q:=&qualitySettings{NameTemplate:"{country}_{index}",PreferredCountries:[]string{"FI"},Profiles:[]labProfile{{Name:"fast",MinMbps:20,Top:1}}}
	mk:=func(server string,expires int64,mbps float64)catalogPoolResult{return catalogPoolResult{Result:Result{Proxy:map[string]any{"server":server,"type":"ss","port":443,"sub_url":"secret","name":"old"},QualityPassed:true,Country:"FI",IP:"8.8.8.8"},Score:rollingScore{Samples:1,Passes:1,Median:mbps},Expires:expires}}
	m,results:=buildCatalogManifest(q,[]catalogPoolResult{mk("a.example",now.Unix()+30,30),mk("b.example",now.Unix()+60,60),mk("c.example",now.Unix(),99)},now)
	if len(m.Proxies)!=2||len(results)!=2||len(m.Profiles["preferred"])!=2||len(m.Profiles["fast"])!=1{t.Fatal(m,results)}
	if m.Proxies[m.Profiles["fast"][0]]["server"]!="b.example"{t.Fatal("ranking",m)}
	for _,node:=range m.Proxies{if node["sub_url"]!=nil{t.Fatal("source credential leaked")}}
}

func TestCatalogProfilesSeparateEgressFromSpeed(t *testing.T) {
	now := time.Unix(1700000000, 0)
	q := &qualitySettings{PreferredCountries: []string{"FI"}, Profiles: []labProfile{{Name: "fast", MinMbps: 20}}}
	item := catalogPoolResult{Result: Result{Proxy: map[string]any{"server": "test.example", "type": "ss", "port": 443}, Country: "FI", IP: "8.8.8.8"}, Expires: now.Unix() + 60}
	manifest, results := buildCatalogManifest(q, []catalogPoolResult{item}, now)
	if len(manifest.Profiles["global"]) != 1 || len(manifest.Profiles["preferred"]) != 1 ||
		len(manifest.Profiles["fast"]) != 0 || !results[0].ExportEligible || results[0].QualityPassed {
		t.Fatal(manifest, results)
	}
}
