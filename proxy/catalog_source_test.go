package proxies

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestCatalogSourceSnapshots(t *testing.T) {
	var requested []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		requested = append(requested,r.URL.Path)
		switch r.URL.Path {
		case "/fail": w.WriteHeader(http.StatusNotFound)
		case "/empty": _,_ = w.Write([]byte("proxies: []"))
		case "/malformed": _,_ = w.Write([]byte("proxies: [123]"))
		default: _,_ = w.Write([]byte("proxies: [{name: a, server: example.org, type: ss}]"))
		}
	}))
	defer server.Close()
	original := *config.GlobalConfig
	defer func(){ *config.GlobalConfig = original }()
	config.GlobalConfig.DNS.Enable=false
	config.GlobalConfig.NodeType=nil
	ctx := WithLabSources(context.Background(),[]string{server.URL+"/skip",server.URL+"/ok",server.URL+"/empty",server.URL+"/fail",server.URL+"/malformed",server.URL+"/same"},1)
	ctx = WithLabSourceFilter(ctx,func(url string)(bool,error){return url!=server.URL+"/skip",nil})
	ctx = WithLabSourceFingerprint(ctx,func(url,hash string)(bool,error){return url==server.URL+"/same",nil})
	var statuses []string
	ctx = WithLabSourceSnapshot(ctx,func(url,status string,nodes []map[string]any,hash string)error{
		statuses=append(statuses,status)
		if status=="unchanged" && (len(nodes)!=0 || len(hash)!=64) { t.Error("unchanged snapshot was decoded") }
		return nil
	})
	if err := GetProxies(ctx,func([]map[string]any)error{return nil}); err != nil {t.Fatal(err)}
	if want:=[]string{"ok","empty","http_404","invalid_catalog_snapshot","unchanged"}; !reflect.DeepEqual(statuses,want){t.Fatalf("got %v want %v",statuses,want)}
	if want:=[]string{"/ok","/empty","/fail","/malformed","/same"}; !reflect.DeepEqual(requested,want){t.Fatalf("got %v want %v",requested,want)}
}
