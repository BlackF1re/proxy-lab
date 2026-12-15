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
		nodes,err:=readFreshCatalogProfile(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")),profile,time.Now().Unix())
		if err!=nil{c.JSON(503,gin.H{"error":"No valid catalog generation"});return}
		if nodes==nil{c.Status(404);return}
		control,err:=check.ReadLabControl()
		if err!=nil{c.JSON(503,gin.H{"error":"Invalid protocol policy"});return}
		ctx:=proxyutils.WithProtocolPolicy(c.Request.Context(),control.Protocols)
		selected:=nodes[:0]
		for _,n:=range nodes{if proxyutils.ProtocolAllowed(ctx,n){selected=append(selected,n)}}
		nodes=selected
		c.Header("Cache-Control","no-store")
		c.Header("Content-Type","application/yaml; charset=utf-8")
		c.JSON(200,gin.H{"proxies":nodes}) // JSON is valid YAML 1.2.
	}
	all:=func(c *gin.Context){serve(c,"global")}
	router.GET("/all.yaml",all)
	router.HEAD("/all.yaml",all)
	sub:=func(c *gin.Context){
		path:=c.Param("path")
		switch path{
		case "/all.yaml":serve(c,"global")
		case "/publication.yaml":serve(c,"global")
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

func readFreshCatalogProfile(base,profile string,now int64)([]map[string]any,error){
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
		}
		if json.Unmarshal(b,&m)!=nil||m.Version!=2||m.Engine!="catalog"||len(m.Expires)!=len(m.Proxies){return nil,io.ErrUnexpectedEOF}
		indexes,ok:=m.Profiles[profile]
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
