package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogSubscriptionExpiry(t *testing.T){
	dir:=t.TempDir()
	run:=filepath.Join(dir,"run-20261214-000000-catalog-test")
	if err:=os.Mkdir(run,0700);err!=nil{t.Fatal(err)}
	body:=[]byte(`{"version":2,"engine":"catalog","proxies":[{"name":"old"},{"name":"fresh"}],"profiles":{"global":[0,1],"preferred":[0]},"expires_at":[100,200]}`)
	if err:=os.WriteFile(filepath.Join(run,"quality-managed.json"),body,0600);err!=nil{t.Fatal(err)}
	nodes,err:=readFreshCatalogProfile(dir,"global",150)
	if err!=nil||len(nodes)!=1||nodes[0]["name"]!="fresh"{t.Fatal(nodes,err)}
	nodes,err=readFreshCatalogProfile(dir,"preferred",150)
	if err!=nil||nodes==nil||len(nodes)!=0{t.Fatal(nodes,err)}
	nodes,err=readFreshCatalogProfile(dir,"missing",150)
	if err!=nil||nodes!=nil{t.Fatal(nodes,err)}
}

func TestCatalogSelectedSubscriptionExpiry(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run-20261214-000000-catalog-selected")
	if err := os.Mkdir(run, 0700); err != nil { t.Fatal(err) }
	oldID := strings.Repeat("a", 64)
	freshID := strings.Repeat("b", 64)
	body := []byte(`{"version":2,"engine":"catalog","proxies":[{"name":"old"},{"name":"fresh"}],"profiles":{"global":[0,1],"preferred":[]},"expires_at":[100,200],"config_ids":["`+oldID+`"," `+freshID+`"]}`)
	// The IDs stored beside the exported configurations are stable catalog
	// hashes, so selected profiles survive ordering/name changes.
	body = []byte(strings.ReplaceAll(string(body), " ", ""))
	if err := os.WriteFile(filepath.Join(run, "quality-managed.json"), body, 0600); err != nil { t.Fatal(err) }
	nodes, err := readFreshCatalogProfile(dir, "selected", 150, []string{oldID, freshID})
	if err != nil || len(nodes) != 1 || nodes[0]["name"] != "fresh" { t.Fatal(nodes, err) }
	nodes, err = readFreshCatalogProfile(dir, "selected", 150, []string{oldID})
	if err != nil || nodes == nil || len(nodes) != 0 { t.Fatal(nodes, err) }
}

func TestReadFreshCatalogConfigIDs(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run-20261214-000000-catalog-index")
	if err := os.Mkdir(run, 0700); err != nil { t.Fatal(err) }
	oldID, freshID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	body := []byte(`{"version":2,"engine":"catalog","proxies":[{"name":"old"},{"name":"fresh"}],"profiles":{"global":[0,1],"preferred":[]},"expires_at":[100,200],"config_ids":["`+oldID+`","`+freshID+`"]}`)
	if err := os.WriteFile(filepath.Join(run, "quality-managed.json"), body, 0600); err != nil { t.Fatal(err) }
	ids, err := readFreshCatalogConfigIDs(dir, 150)
	if err != nil { t.Fatal(err) }
	if _, ok := ids[oldID]; ok { t.Fatal("expired node was marked selectable") }
	if _, ok := ids[freshID]; !ok { t.Fatal("fresh quality node is missing") }
}
