package check

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/BlackF1re/proxy-lab/utils"

)

type catalogManifest struct{
	Version int `json:"version"`
	CheckedAt int64 `json:"checked_at"`
	Proxies []map[string]any `json:"proxies"`
	Profiles map[string][]int `json:"profiles"`
	Engine string `json:"engine"`
	ExpiresAt []int64 `json:"expires_at"`
	ConfigIDs []string `json:"config_ids,omitempty"`
}

func buildCatalogManifest(q *qualitySettings,pool []catalogPoolResult,now time.Time)(catalogManifest,[]Result){
	m:=catalogManifest{Version:2,CheckedAt:now.Unix(),Engine:"catalog",Proxies:make([]map[string]any,0,len(pool)),Profiles:map[string][]int{"global":{},"preferred":{}},ExpiresAt:make([]int64,0,len(pool))}
	results:=make([]Result,0,len(pool))
	// Compute IDs once before sorting, since the ID hashes the configuration.
	type namedResult struct {
		id string
		item catalogPoolResult
	}
	ordered:=make([]namedResult,0,len(pool))
	for _,item:=range pool{
		if item.Expires>now.Unix(){
			ordered=append(ordered,namedResult{id:proxyutils.ConfigID(item.Result.Proxy),item:item})
		}
	}
	sort.Slice(ordered,func(i,j int)bool{return ordered[i].id<ordered[j].id})
	counts:=map[string]int{}
    share:=make([]int,0,len(pool))
    filtered:=false
	used:=map[string]bool{}
	scores:=make([]rollingScore,0,len(pool))
	for _,entry:=range ordered{
		item:=entry.item
		r:=item.Result
		id:=entry.id
		p:=make(map[string]any,len(r.Proxy))
		for k,v:=range r.Proxy{if k!="sub_url"&&k!="sub_tag"{p[k]=v}}
		name:=renderLabName(q.NameTemplate,r,id,float64(r.Speed)*8*1024/1e6,counts,used)
		p["name"]=name
		r.LabName=name
		r.ExportEligible=true
		_,configHash,configErr:=catalogConfig(r.Proxy)
		if configErr!=nil{continue}
		i:=len(m.Proxies)
		m.Proxies=append(m.Proxies,p)
		m.ExpiresAt=append(m.ExpiresAt,item.Expires)
		m.ConfigIDs=append(m.ConfigIDs,fmt.Sprintf("%x",configHash[:]))
		m.Profiles["global"]=append(m.Profiles["global"],i)
        if item.ShareFailed{filtered=true}else{share=append(share,i)}
		if containsString(q.PreferredCountries,strings.ToUpper(r.Country))&&publicEgress(r.IP){m.Profiles["preferred"]=append(m.Profiles["preferred"],i)}
		scores=append(scores,item.Score)
		results=append(results,r)
	}
	for _,profile:=range q.Profiles{
		indexes:=make([]int,0)
		for i,r:=range results{if r.QualityPassed&&profile.matches(r,scores[i].Median){indexes=append(indexes,i)}}
		if profile.Top>0{
			sort.SliceStable(indexes,func(i,j int)bool{
				a,b:=indexes[i],indexes[j]
				x,y:=scores[a],scores[b]
				if x.Median!=y.Median{return x.Median>y.Median}
				if x.Passes*y.Samples!=y.Passes*x.Samples{return x.Passes*y.Samples>y.Passes*x.Samples}
				return results[a].Latency<results[b].Latency
			})
			indexes=indexes[:min(len(indexes),profile.Top)]
		}
		m.Profiles[profile.Name]=indexes
	}
	if filtered{m.Profiles["_share_verified"]=share}
    return m,results
}

func(r *catalogRuntime) publish(ctx context.Context,saveGeneration func(string,[]Result)(int,error),previous string)(string,int,error){
	now:=time.Now().UTC()
	base:=CatalogPublicationBase(r.base)
	if err:=os.MkdirAll(base,0700);err!=nil{return previous,0,err}
	pool,err:=r.catalog.publicationPool(ctx,now)
	if err!=nil{return previous,0,err}
	oldest,expiry:=int64(0),now.Add(time.Minute).Unix()
    for _,item:=range pool{
        if oldest==0||item.Checked<oldest{oldest=item.Checked}
        expiry=min(expiry,item.Expires)
    }
    r.oldestCheck.Store(oldest)
    r.nextExpiry.Store(expiry)
    m,results:=buildCatalogManifest(r.catalog.control.Quality,pool,now)
	// Never wipe the previous installation solely because the new catalog
	// has not found its first passing node. After a catalog generation exists,
	// an empty pool is authoritative and must remove expired configurations.
	if len(results)==0 && previous=="" && !hasCatalogGeneration(base){
		return previous,0,nil
	}
	m.CheckedAt=0
	raw,err:=json.Marshal(m)
	if err!=nil{return previous,0,err}
	signature:=fmt.Sprintf("%x",sha256.Sum256(raw))
	// An unchanged (including empty) pool still needs an occasional fresh
	// envelope for a newly connected or recovered publisher. Per-node expiry
	// stays tied to probe evidence and is never extended by this heartbeat.
	if signature==previous && now.Sub(time.Unix(r.lastPublication.Load(),0))<6*time.Hour{return previous,len(results),nil}
	m.CheckedAt=now.Unix()
	raw,err=json.Marshal(m)
	if err!=nil{return previous,0,err}
	if len(raw)>32<<20{return previous,0,fmt.Errorf("catalog manifest exceeds size limit")}
	stage,err:=os.MkdirTemp(base,".catalog-publication-")
	if err!=nil{return previous,0,err}
	defer os.RemoveAll(stage)
	write:=func(name string,b []byte)error{return utils.WriteFileAtomic(filepath.Join(stage,name),b)}
	// JSON is valid YAML 1.2 and is already used by the subscription handler.
	// Encode each proxy once and reuse its bytes across overlapping profiles.
	encoded:=make([]json.RawMessage,len(m.Proxies))
	for i,p:=range m.Proxies{
		encoded[i],err=json.Marshal(p)
		if err!=nil{return previous,0,err}
	}
	all,err:=json.Marshal(map[string]any{"proxies":encoded})
	if err!=nil{return previous,0,err}
	pub,err:=json.Marshal(map[string]any{"version":1,"checked-at":now,"proxies":encoded,"preferred":m.Profiles["preferred"]})
	if err!=nil{return previous,0,err}
	if err=write("quality.yaml",all);err!=nil{return previous,0,err}
	if err=write("quality-publication.yaml",pub);err!=nil{return previous,0,err}
	if err=write("quality-managed.json",raw);err!=nil{return previous,0,err}
	qualityPassed:=0
	for _,result:=range results{if result.QualityPassed{qualityPassed++}}
	qstatus,err:=json.Marshal(map[string]any{"complete":true,"exported":len(results),"quality_passed":qualityPassed,"engine":"catalog"})
	if err!=nil{return previous,0,err}
	if err=write("quality-status.json",qstatus);err!=nil{return previous,0,err}
	for name,indexes:=range m.Profiles{
		b:=all
		if name!="global" {
			nodes:=make([]json.RawMessage,0,len(indexes))
			for _,i:=range indexes{nodes=append(nodes,encoded[i])}
			b,err=json.Marshal(map[string]any{"proxies":nodes})
			if err!=nil{return previous,0,err}
		}
		if err=write(filepath.Join("profiles",name+".yaml"),b);err!=nil{return previous,0,err}
	}
	status,err:=json.Marshal(map[string]any{"state":"complete","engine":"catalog","started":now,"finished":now,"unique":len(results),"alive":len(results),"sources":0})
	if err!=nil{return previous,0,err}
	if err=write("status.json",status);err!=nil{return previous,0,err}
	if err=ctx.Err();err!=nil{return previous,0,err}
	// The existing saver atomically replaces each individual local file.
	// The canonical managed generation becomes visible only after all writes.
	count,err:=saveGeneration(stage,results)
	if err!=nil{return previous,0,err}
	token,err:=catalogToken()
	if err!=nil{return previous,0,err}
	dest:=filepath.Join(base,"run-"+now.Format("20060102-150405")+"-catalog-"+token[:8])
	if err=os.Rename(stage,dest);err!=nil{return previous,0,err}
	pruneCatalogGenerations(base,3)
	r.lastPublication.Store(now.Unix())
	return signature,count,nil
}

func catalogGenerationNames(base string)[]string{
	entries,err:=os.ReadDir(base)
	if err!=nil{return nil}
	var out []string
	for _,entry:=range entries{
		name:=entry.Name()
		if entry.IsDir()&&strings.HasPrefix(name,"run-")&&strings.Contains(name,"-catalog-"){out=append(out,name)}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}
func hasCatalogGeneration(base string)bool{return len(catalogGenerationNames(base))>0}
func cleanCatalogPublicationStages(base string){
 entries,err:=os.ReadDir(base);if err!=nil{return}
 for _,e:=range entries{if e.IsDir()&&strings.HasPrefix(e.Name(),".catalog-publication-"){_ = os.RemoveAll(filepath.Join(base,e.Name()))}}
}
func pruneCatalogGenerations(base string,keep int){
	names:=catalogGenerationNames(base)
	if len(names)<=keep{return}
	for _,name:=range names[keep:]{_ = os.RemoveAll(filepath.Join(base,name))}
}

func CatalogPublicationBase(base string)string{
 if CatalogEngineEnabled(){if p:=os.Getenv("PROXY_LAB_PUBLICATION_DIR");p!=""{return p}}
 return base
}
