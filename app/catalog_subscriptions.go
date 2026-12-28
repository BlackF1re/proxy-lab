package app

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/BlackF1re/proxy-lab/check"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

// Catalog generations carry individual expiry timestamps. Do not serve
// legacy static files from a paused, crashed, or not-yet-initialized engine.
func (app *App) installCatalogSubscriptions(router *gin.Engine){
	serve:=func(c *gin.Context,profile string){
		var selectedIDs []string
		if profile=="selected" {
			var selectionErr error
			selectedIDs,selectionErr=app.readSelectedNodeIDs()
			if selectionErr!=nil{c.JSON(503,gin.H{"error":"Selected node list is unavailable"});return}
		}
		if c.Request.URL.Path=="/sub/all.txt"{profile="_share_verified"}
        nodes,err:=readFreshCatalogProfile(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")),profile,time.Now().Unix(),selectedIDs)
		if err!=nil{c.JSON(503,gin.H{"error":"No valid catalog generation"});return}
		if nodes==nil{c.Status(404);return}
		control,err:=check.ReadLabControl()
		if err!=nil{c.JSON(503,gin.H{"error":"Invalid protocol policy"});return}
		ctx:=proxyutils.WithProtocolPolicy(c.Request.Context(),control.Protocols)
		selected:=nodes[:0]
		for _,n:=range nodes{if proxyutils.ProtocolAllowed(ctx,n){selected=append(selected,n)}}
		nodes=selected
		c.Header("Cache-Control","no-store")
		if c.Request.URL.Path == "/sub/all.txt" {
			writeShareSubscription(c.Writer, nodes)
			return
		}
		c.Header("Content-Type","application/yaml; charset=utf-8")
		c.JSON(200,gin.H{"proxies":nodes}) // JSON is valid YAML 1.2.
	}
	all:=func(c *gin.Context){serve(c,"global")}
	router.GET("/all.yaml",all)
	router.HEAD("/all.yaml",all)
	sub:=func(c *gin.Context){
		path:=c.Param("path")
		switch path{
		case "/all.txt", "/all.yaml":serve(c,"global")
		case "/publication.yaml":serve(c,"global")
		case "/selected.yaml":serve(c,"selected")
		default:
			if strings.HasPrefix(path,"/profiles/")&&strings.HasSuffix(path,".yaml"){
				serve(c,strings.TrimSuffix(strings.TrimPrefix(path,"/profiles/"),".yaml"))
				return
			}
			c.Status(http.StatusNotFound)
		}
	}
	router.GET("/sub/*path",sub)
	router.HEAD("/sub/*path",sub)
}


func readFreshCatalogConfigIDs(base string, now int64) (map[string]struct{}, error) {
	entries, err := os.ReadDir(base)
	if err != nil { return nil, err }
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
	for _, entry := range entries {
		if !entry.IsDir() || !safeLabRun(entry.Name()) || !strings.Contains(entry.Name(), "-catalog-") { continue }
		path := filepath.Join(base, entry.Name(), "quality-managed.json")
		raw, err := os.ReadFile(path)
		if err != nil { return nil, err }
		if len(raw) == 0 || len(raw) > 32<<20 { return nil, io.ErrUnexpectedEOF }
		var manifest struct {
			Version int `json:"version"`
			Engine string `json:"engine"`
			Proxies []json.RawMessage `json:"proxies"`
			ConfigIDs []string `json:"config_ids"`
			ExpiresAt []int64 `json:"expires_at"`
		}
		if json.Unmarshal(raw, &manifest) != nil || manifest.Version != 2 || manifest.Engine != "catalog" ||
			len(manifest.ConfigIDs) != len(manifest.Proxies) || len(manifest.ExpiresAt) != len(manifest.Proxies) {
			return nil, io.ErrUnexpectedEOF
		}
		ids := make(map[string]struct{}, len(manifest.ConfigIDs))
		for i, id := range manifest.ConfigIDs {
			if manifest.ExpiresAt[i] > now { ids[strings.ToLower(id)] = struct{}{} }
		}
		return ids, nil
	}
	return nil, os.ErrNotExist
}

func readFreshCatalogProfile(base,profile string,now int64,selected ...[]string)([]map[string]any,error){
	entries,err:=os.ReadDir(base)
	if err!=nil{return nil,err}
	sort.Slice(entries,func(i,j int)bool{return entries[i].Name()>entries[j].Name()})
	for _,entry:=range entries{
		if !entry.IsDir()||!safeLabRun(entry.Name())||!strings.Contains(entry.Name(),"-catalog-"){continue}
		path:=filepath.Join(base,entry.Name(),"quality-managed.json")
		f,err:=os.Open(path)
		if err!=nil{return nil,err}
		b,err:=io.ReadAll(io.LimitReader(f,(32<<20)+1))
		f.Close()
		if err!=nil||len(b)>32<<20{return nil,io.ErrUnexpectedEOF}
		var m struct{
			Version int `json:"version"`
			Engine string `json:"engine"`
			Proxies []map[string]any `json:"proxies"`
			Profiles map[string][]int `json:"profiles"`
			Expires []int64 `json:"expires_at"`
			ConfigIDs []string `json:"config_ids"`
		}
		if json.Unmarshal(b,&m)!=nil||m.Version!=2||m.Engine!="catalog"||len(m.Expires)!=len(m.Proxies){return nil,io.ErrUnexpectedEOF}
		if profile=="selected"{
			if len(selected)==0||len(selected[0])==0{return []map[string]any{},nil}
			// Older catalog generations have no stable index; keep the\n\t\t\t// selected subscription valid but empty until the next generation.\n\t\t\tif len(m.ConfigIDs)!=len(m.Proxies){return []map[string]any{},nil}
			wanted:=make(map[string]struct{},len(selected[0]))
			for _,id:=range selected[0]{wanted[strings.ToLower(id)]=struct{}{}}
			nodes:=make([]map[string]any,0,min(len(wanted),len(m.Proxies)))
			for i,id:=range m.ConfigIDs{
				if _,ok:=wanted[strings.ToLower(id)];ok&&m.Expires[i]>now{nodes=append(nodes,m.Proxies[i])}
			}
			return nodes,nil
		}
		indexes,ok:=m.Profiles[profile]
        if !ok&&profile=="_share_verified"{indexes,ok=m.Profiles["global"]}
		if !ok{return nil,nil}
		nodes:=make([]map[string]any,0,len(indexes))
		for _,i:=range indexes{
			if i<0||i>=len(m.Proxies){return nil,io.ErrUnexpectedEOF}
			if m.Expires[i]>now{nodes=append(nodes,m.Proxies[i])}
		}
		return nodes,nil
	}
	return nil,os.ErrNotExist
}
