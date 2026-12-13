package save

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/config"
)

func TestSaveLabQualityUsesSelectedPool(t *testing.T) {
	dir:=t.TempDir()
	oldDir,oldPath:=config.GlobalConfig.OutputDir,ResultsPath
	t.Cleanup(func(){config.GlobalConfig.OutputDir=oldDir;ResultsPath=oldPath})
	config.GlobalConfig.OutputDir=filepath.Join(dir,"out")
	ResultsPath=func()string{return filepath.Join(dir,"results.json")}
	all:=[]byte("proxies: []\n")
	pub:=[]byte("version: 1\npreferred: []\nproxies: []\n")
	if e:=os.WriteFile(filepath.Join(dir,"quality.yaml"),all,0600);e!=nil{t.Fatal(e)}
	if e:=os.WriteFile(filepath.Join(dir,"quality-publication.yaml"),pub,0600);e!=nil{t.Fatal(e)}
	if e:=os.MkdirAll(config.GlobalConfig.OutputDir,0700);e!=nil{t.Fatal(e)}
	if e:=os.WriteFile(filepath.Join(config.GlobalConfig.OutputDir,"all.yaml"),[]byte("old pool"),0600);e!=nil{t.Fatal(e)}
	count,e:=SaveLabQuality(dir,[]check.Result{{Proxy:map[string]any{"server":"example.com","type":"vless"},ExportEligible:false}})
	if e!=nil||count!=0{t.Fatalf("%d %v",count,e)}
	for name,want:=range map[string][]byte{"all.yaml":all,"publication.yaml":pub}{
		b,e:=os.ReadFile(filepath.Join(config.GlobalConfig.OutputDir,name));if e!=nil||string(b)!=string(want){t.Fatalf("%s: %s %v",name,b,e)}
	}
	b,e:=os.ReadFile(ResultsPath());if e!=nil{t.Fatal(e)}
	var s ResultsSnapshot
	if e=json.Unmarshal(b,&s);e!=nil||len(s.Nodes)!=0||!s.SpeedTest{t.Fatalf("%+v %v",s,e)}
}
