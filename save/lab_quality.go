package save

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/save/method"
)

// SaveLabQuality uses the exact selected pool from the completed quality
// report. An empty completed pool replaces stale local subscriptions.
func SaveLabQuality(dir string,results []check.Result)(int,error){
	all,e:=os.ReadFile(filepath.Join(dir,"quality.yaml"))
	if e!=nil{return 0,e}
	pub,e:=os.ReadFile(filepath.Join(dir,"quality-publication.yaml"))
	if e!=nil{return 0,e}
	nodes:=make([]NodeRecord,0)
	for _,r:=range results{
		if !r.ExportEligible {continue}
		nodes=append(nodes,newNodeRecord(r,check.NameParts{Base:r.LabName}))
	}
	if len(all)==0||len(pub)==0{return 0,fmt.Errorf("empty quality report file")}
	if e=method.SaveToLocal(all,"all.yaml");e!=nil{return 0,e}
	if e=method.SaveToLocal(pub,"publication.yaml");e!=nil{return 0,e}
	if e=saveResultsSnapshot(nodes,true);e!=nil{return 0,e}
	return len(nodes),nil
}
