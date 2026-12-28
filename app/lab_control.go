package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/gin-gonic/gin"
)

func (app *App) installLabRoutes(router *gin.Engine, api *gin.RouterGroup) error {
	if os.Getenv("SUB_CHECK_AUDIT_DIR") == "" {
		return nil
	}
	if os.Getenv("SUB_CHECK_CONTROL_FILE") == "" {
		path, e := filepath.Abs(filepath.Join(filepath.Dir(app.configPath), "lab-control.json"))
		if e != nil {
			return e
		}
		if e = os.Setenv("SUB_CHECK_CONTROL_FILE", path); e != nil {
			return e
		}
	}
	router.GET("/admin/flags.svg",func(c *gin.Context){
		b,e:=configFS.ReadFile("static/flags.svg");if e!=nil{c.Status(404);return}
		c.Header("Content-Security-Policy","default-src 'none'; img-src data:; style-src 'unsafe-inline'")
		c.Header("Cache-Control","public, max-age=86400")
		c.Data(200,"image/svg+xml",b)
	})
	router.GET("/admin/lab", func(c *gin.Context) {
		lang:=c.Query("lang")
		if lang=="en"||lang=="ru"{
			c.SetSameSite(http.SameSiteLaxMode)
			c.SetCookie("proxy_lab_lang",lang,31536000,"/admin","",c.Request.TLS!=nil,true)
		}else if saved,e:=c.Cookie("proxy_lab_lang");e==nil&&saved=="ru"{lang="ru"}else{lang="en"}
		name := "static/lab.en.html"
		if lang == "ru" {
			name = "static/lab.html"
		}
		b, e := configFS.ReadFile(name)
		if e != nil {
			c.Status(500)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		c.Data(200, "text/html; charset=utf-8", b)
	})
	for _, script := range []string{"lab-vps.js", "lab-view.js", "lab-nodes.js"} {
		router.GET("/admin/"+script, func(c *gin.Context) {
			b, e := configFS.ReadFile("static/" + script)
			if e != nil {
				c.Status(500)
				return
			}
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Content-Type-Options", "nosniff")
			c.Data(200, "text/javascript; charset=utf-8", b)
		})
	}
	api.GET("/lab/settings", app.getLabSettings)
	api.POST("/lab/settings", app.putLabSettings)
	api.GET("/lab/stats", app.getLabStats)
	api.GET("/lab/report",app.downloadLabReport)
	api.GET("/lab/nodes", app.getLabNodes)
	api.GET("/lab/selection", app.getNodeSelection)
	api.POST("/lab/selection", app.updateNodeSelection)
	api.GET("/lab/node-share", app.getNodeShare)
	api.GET("/lab/node-history", app.getLabNodeHistory)
	api.GET("/lab/database", app.getLabDatabase)
	api.GET("/lab/sources", app.getLabSources)
	api.GET("/lab/catalog", func(c *gin.Context) {
		b, e := configFS.ReadFile("static/public-sources.txt")
		if e != nil { c.Status(500); return }
		c.Header("Cache-Control", "no-store")
		c.JSON(200, gin.H{"text": string(b)})
	})
	api.POST("/lab/publish", app.publishLab)
	app.installVPSRoutes(api)
	return nil
}
func (app *App) getLabSettings(c *gin.Context) {
	x, e := check.ReadLabControl()
	if e != nil {
		c.JSON(400, gin.H{"error": e.Error()})
		return
	}
	inherited := x.Sources == nil
	if inherited {
		v := append([]string{}, config.GlobalConfig.SubUrls...)
		x.Sources = &v
	}
	if x.InputMode == "" {
		x.InputMode = "subscriptions"
		if os.Getenv("SUB_CHECK_LOCAL_INPUT") != "" {
			x.InputMode = "local"
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"local_share": app.localSharingStatus(x), "settings": x, "protocols_available":proxyutils.AvailableProtocols(),"protocols_effective":proxyutils.EffectiveProtocols(x.Protocols),"catalog_engine":check.CatalogEngineEnabled(),"cpu_ceiling":check.CatalogCPUCeiling(), "local_available": os.Getenv("SUB_CHECK_LOCAL_INPUT") != "", "inherited_sources": inherited, "remote_catalogs": len(config.GlobalConfig.SubUrlsRemote), "password_available": os.Getenv("SUB_CHECK_PUBLISH_PASSWORD") != ""})
}
func (app *App) putLabSettings(c *gin.Context) {
	limit:=check.LabControlByteLimit()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	data, e := io.ReadAll(c.Request.Body)
	if e != nil {
		c.JSON(400, gin.H{"error": uiMessage(c,"Invalid request size","Некорректный размер запроса")})
		return
	}
	x, e := check.ParseLabControl(data)
	if e != nil {
		c.JSON(400, gin.H{"error": e.Error()})
		return
	}
	if x.InputMode == "local" && os.Getenv("SUB_CHECK_LOCAL_INPUT") == "" {
		c.JSON(400, gin.H{"error": uiMessage(c,"Local input was not configured at startup","Локальный вход не задан при запуске")})
		return
	}
	if x.Quality != nil && config.GlobalConfig.SaveMethod != "local" {
		c.JSON(400, gin.H{"error": uiMessage(c,"Proxy Lab requires save-method: local","В лаборатории нужен save-method: local")})
		return
	}
	if check.CatalogEngineEnabled() && (x.InputMode=="local" || x.Quality==nil || x.ForceFull || x.IntervalMinutes>480) {
		c.JSON(400,gin.H{"error":uiMessage(c,"Catalog requires subscriptions, quality enabled, full rounds disabled and interval <= 480 minutes","Каталогу нужны подписки, включённое качество, отключённые полные прогоны и интервал до 480 минут")});return
	}
	if x.LocalShare {
		if !check.CatalogEngineEnabled(){c.JSON(400,gin.H{"error":"Local sharing requires the catalog engine"});return}
		previous, _ := check.ReadLabControl()
		if previous!=nil && previous.LocalShare && previous.LocalShareToken!="" {x.LocalShareToken=previous.LocalShareToken} else {
			x.LocalShareToken,e=randomVPSValue(32);if e!=nil{c.JSON(500,gin.H{"error":"Cannot generate subscription token"});return}
		}
	}else{x.LocalShareToken=""}
	path:=os.Getenv("SUB_CHECK_CONTROL_FILE")
	b, e := check.EncodeLabControl(x,path)
	if e != nil {
		c.JSON(400,gin.H{"error":e.Error()})
		return
	}
	if e = utils.WritePreference(path, b); e != nil {
		c.JSON(500, gin.H{"error": uiMessage(c,"Could not save settings","Не удалось сохранить настройки")})
		return
	}
	app.reconcileLocalSharing()
	c.JSON(200, gin.H{"message": uiMessage(c,"Settings saved","Настройки сохранены"), "settings": x})
}
func readLabJSON(path string) (json.RawMessage, bool) {
	f, e := os.Open(path)
	if e != nil {
		return nil, false
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, (2<<20)+1))
	return json.RawMessage(b), e == nil && len(b) <= 2<<20 && json.Valid(b)
}
func (app *App) getLabStats(c *gin.Context) {
	base := os.Getenv("SUB_CHECK_AUDIT_DIR")
	dirs, e := os.ReadDir(check.CatalogPublicationBase(base))
	if e != nil && !os.IsNotExist(e) {
		c.JSON(500, gin.H{"error": uiMessage(c,"Could not read reports","Не удалось прочитать отчёты")})
		return
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Name() > dirs[j].Name() })
	runs := make([]gin.H, 0, 30)
	for _, d := range dirs {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), "run-") {
			continue
		}
		p := filepath.Join(check.CatalogPublicationBase(base), d.Name())
		status, ok := readLabJSON(filepath.Join(p, "status.json"))
		if !ok {
			continue
		}
		q, _ := readLabJSON(filepath.Join(p, "quality-status.json"))
		runs = append(runs, gin.H{"id": d.Name(), "status": status, "quality": q})
		if len(runs) >= 30 {
			break
		}
	}
	c.Header("Cache-Control", "no-store")
	state, detail, next := app.labState()
	live := check.LabProgress()
	if !app.checking.Load() && live["started"] == 0 && app.labPaused.Load() {
		if body, err := os.ReadFile(labPauseFile()); err == nil {
			var paused map[string]uint64
			if json.Unmarshal(body, &paused) == nil && paused["started"] != 0 {
				live = paused
			}
		}
	}
	if !app.checking.Load() && live["started"] == 0 && len(runs) > 0 {
		var previous struct {
			Progress map[string]uint64
			State string
			Finished time.Time
		}
		var quality struct{ Exported uint64 }
		status := runs[0]["status"].(json.RawMessage)
		if json.Unmarshal(status, &previous) == nil && previous.Progress != nil {
			live = previous.Progress
			if !previous.Finished.IsZero() { live["finished"] = uint64(previous.Finished.Unix()) }
			live["outcome"] = 2
			if previous.State == "complete" { live["outcome"] = 1 }
			_ = json.Unmarshal(runs[0]["quality"].(json.RawMessage), &quality)
			live["exported"] = quality.Exported
		}
	}
	catalog,_:=readLabJSON(check.CatalogStatusPath(base))
	if !check.CatalogEngineEnabled(){catalog=nil}
	c.JSON(200, gin.H{"checking": app.checking.Load(), "live": live, "runs": runs, "next_run": next, "state":state,"state_detail":detail,"paused":app.labPaused.Load(),"catalog":catalog,"catalog_engine":check.CatalogEngineEnabled()})
}
func safeLabRun(s string) bool {
	if !strings.HasPrefix(s, "run-") || len(s) > 100 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
func (app *App) publishLab(c *gin.Context) {
	if check.CatalogEngineEnabled(){
		c.JSON(409,gin.H{"error":uiMessage(c,"Use the managed VPS publisher for catalog expiry support","Используй управляемую VPS-публикацию с поддержкой срока действия узлов")})
		return
	}
	var req struct {
		Run     string `json:"run"`
		Confirm bool   `json:"confirm"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if c.ShouldBindJSON(&req) != nil || !req.Confirm || !safeLabRun(req.Run) {
		c.JSON(400, gin.H{"error": uiMessage(c,"Explicit confirmation and a run ID are required","Нужно явное подтверждение и идентификатор прогона")})
		return
	}
	if app.checking.Load() {
		c.JSON(409, gin.H{"error": uiMessage(c,"The current run must finish before publishing","Дождись завершения текущего прогона")})
		return
	}
	settings, e := check.ReadLabControl()
	if e != nil || settings.PublishURL == "" {
		c.JSON(400, gin.H{"error": uiMessage(c,"Publisher URL is not configured","Не задан адрес публикации")})
		return
	}
	pw := os.Getenv("SUB_CHECK_PUBLISH_PASSWORD")
	if pw == "" {
		c.JSON(400, gin.H{"error": uiMessage(c,"SUB_CHECK_PUBLISH_PASSWORD is not configured","Не задан SUB_CHECK_PUBLISH_PASSWORD")})
		return
	}
	dir := filepath.Join(os.Getenv("SUB_CHECK_AUDIT_DIR"), req.Run)
	raw, ok := readLabJSON(filepath.Join(dir, "quality-status.json"))
	var q struct {
		Complete bool `json:"complete"`
		Passed   int  `json:"quality_passed"`
		Exported *int `json:"exported"`
	}
	if !ok || json.Unmarshal(raw, &q) != nil || !q.Complete || (q.Exported!=nil&&*q.Exported<1) || (q.Exported==nil&&q.Passed<1) {
		c.JSON(409, gin.H{"error": uiMessage(c,"An empty or incomplete pool cannot be published","Публикация пустого или неполного пула запрещена")})
		return
	}
	status, ok := readLabJSON(filepath.Join(dir, "status.json"))
	var s struct {
		Finished time.Time `json:"finished"`
		State string `json:"state"`
	}
	if !ok || json.Unmarshal(status, &s) != nil || s.State!="complete" || s.Finished.IsZero() || time.Since(s.Finished) > 24*time.Hour || s.Finished.After(time.Now().Add(time.Minute)) {
		c.JSON(409, gin.H{"error": uiMessage(c,"Run is outdated or incomplete","Прогон устарел или не завершён")})
		return
	}
	f, e := os.Open(filepath.Join(dir, "quality-publication.yaml"))
	if e != nil {
		c.Status(404)
		return
	}
	defer f.Close()
	body, e := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	if e != nil || len(body) == 0 || len(body) > 16<<20 {
		c.JSON(400, gin.H{"error": uiMessage(c,"Invalid manifest size","Некорректный размер манифеста")})
		return
	}
	r, e := http.NewRequestWithContext(c.Request.Context(), http.MethodPut, settings.PublishURL+"publication.yaml", bytes.NewReader(body))
	if e != nil {
		c.Status(400)
		return
	}
	r.SetBasicAuth(settings.PublishUser, pw)
	r.Header.Set("Content-Type", "application/yaml")
	client := &http.Client{Transport: &http.Transport{}, Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, e := client.Do(r)
	if e != nil {
		c.JSON(502, gin.H{"error": uiMessage(c,"Could not reach publisher","Не удалось связаться с издателем")})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 {
		c.JSON(502, gin.H{"error": fmt.Sprintf(uiMessage(c,"Publisher returned HTTP %d","Издатель вернул HTTP %d"), resp.StatusCode)})
		return
	}
	c.JSON(200, gin.H{"message": uiMessage(c,"Publisher confirmed Global/Preferred","VPS подтвердил публикацию Global/Preferred"), "nodes": publishedCount(q.Passed, q.Exported)})
}

func readLabCSV(path string) ([][]string, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if info.Size() > 32<<20 {
		return nil, fmt.Errorf("source report too large")
	}
	r := csv.NewReader(io.LimitReader(f, 32<<20))
	return r.ReadAll()
}
func labInt(s string) int { v, _ := strconv.Atoi(s); return v }
func (app *App) getLabSources(c *gin.Context) {
	id := c.Query("run")
	if !safeLabRun(id) {
		c.Status(400)
		return
	}
	dir := filepath.Join(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")), id)
	rows, e := readLabCSV(filepath.Join(dir, "sources.csv"))
	if e != nil || len(rows) == 0 || len(rows[0]) < 12 {
		c.JSON(404, gin.H{"error": uiMessage(c,"Source report unavailable","Отчёт источников недоступен")})
		return
	}
	quality := map[string][2]int{}
	if qr, e := readLabCSV(filepath.Join(dir, "quality-sources.csv")); e == nil && len(qr) > 0 && len(qr[0]) >= 3 {
		for _, r := range qr[1:] {
			if len(r) >= 3 {
				quality[r[0]] = [2]int{labInt(r[1]), labInt(r[2])}
			}
		}
	}
	type entry struct {
		URL              string `json:"url"`
		Status           string `json:"status"`
		Unique           int    `json:"unique"`
		Checked          int    `json:"checked"`
		Alive            int    `json:"alive"`
		Quality          *int   `json:"quality"`
		ExclusiveQuality *int   `json:"exclusive_quality"`
	}
	out := make([]entry, 0)
	query := strings.ToLower(strings.TrimSpace(c.Query("q")))
	for _, r := range rows[1:] {
		if len(r) < 12 || !strings.Contains(strings.ToLower(r[1]), query) {
			continue
		}
		x := entry{URL: r[1], Status: r[2], Unique: labInt(r[4]), Checked: labInt(r[5]), Alive: labInt(r[6])}
		if v, ok := quality[r[0]]; ok {
			a, b := v[0], v[1]
			x.Quality = &a
			x.ExclusiveQuality = &b
		}
		out = append(out, x)
	}
	sortKey:=c.Query("sort");desc:=c.Query("dir")=="desc"
	compareInt:=func(a,b int)int{if a<b{return -1};if a>b{return 1};return 0}
	value:=func(p *int)int{if p==nil{return -1};return *p}
	sort.SliceStable(out,func(i,j int)bool{
		x,y:=out[i],out[j];n:=0
		switch sortKey{
		case "url":n=strings.Compare(x.URL,y.URL)
		case "status":n=strings.Compare(x.Status,y.Status)
		case "unique":n=compareInt(x.Unique,y.Unique)
		case "checked":n=compareInt(x.Checked,y.Checked)
		case "alive":n=compareInt(x.Alive,y.Alive)
		case "quality":n=compareInt(value(x.Quality),value(y.Quality))
		case "exclusive":n=compareInt(value(x.ExclusiveQuality),value(y.ExclusiveQuality))
		default:
			if n=compareInt(value(y.Quality),value(x.Quality));n!=0{return n<0}
			if x.Alive!=y.Alive{return x.Alive>y.Alive}
			return x.URL<y.URL
		}
		if n==0{return x.URL<y.URL};if desc{return n>0};return n<0
	})
	total := len(out)
	offset,_:=strconv.Atoi(c.Query("offset"));if offset<0{offset=0};if offset>len(out){offset=len(out)}
	out=out[offset:min(offset+200,len(out))]
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"total": total, "rows": out})
}

var labNext atomic.Int64
var labFinished atomic.Int64

// Lab mode has a single scheduler. Do not also start the legacy cron/ticker.
// Claim the run before returning to HTTP, so two concurrent start requests
// cannot both be accepted. Stop cancels even during source acquisition.
func (app *App) startLabCheck(manual bool) bool {
	app.labMu.Lock()
	defer app.labMu.Unlock()
	if !check.StorageAvailable(){msg:="Selected storage is unavailable; reconnect and restart service";app.labError.Store(&msg);return false}
	if app.shuttingDown.Load()||(!manual && app.labPaused.Load()) || !app.checking.CompareAndSwap(false,true) {return false}
	if manual {
		app.labPaused.Store(false)
		if path := labPauseFile(); path != "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.Warn("Could not clear checker pause on disk", "error", err)
			}
		}
	}
	app.labError.Store(nil)
	labNext.Store(0)
	if path := labRunInFlightFile(); path != "" {
		if err := utils.WritePreference(path, []byte("active\n")); err != nil {
			slog.Warn("Could not save active checker run", "error", err)
		}
	}
	ctx,cancel:=context.WithCancel(context.Background())
	app.labCancel=cancel
	go app.runClaimedCheck(ctx)
	return true
}
func (app *App) stopLabCheck() {
	app.labMu.Lock()
	defer app.labMu.Unlock()
	app.labPaused.Store(true)
	saveLabPause()
	labNext.Store(0)
	if app.labCancel!=nil {app.labCancel()}
}
func labPauseFile() string {
	return labStateFile("paused")
}
func labRunInFlightFile() string {
	return labStateFile("check-active")
}
func labStateFile(name string) string {
	base := os.Getenv("SUB_CHECK_AUDIT_DIR")
	if check.CatalogEngineEnabled(){if path:=os.Getenv("SUB_CHECK_CONTROL_FILE");path!=""{base=filepath.Dir(path)}}
	if base == "" { return "" }
	return filepath.Join(base, name)
}
func saveLabPause() {
	if path := labPauseFile(); path != "" {
		body, _ := json.Marshal(check.LabProgress())
		if err := utils.WriteFileAtomic(path, body); err != nil {
			slog.Warn("Could not save checker pause on disk", "error", err)
		}
	}
}
func (app *App) labState() (string,string,int64) {
	if app.checking.Load() {if app.labPaused.Load(){return "processing","stopping",0};return "processing","",0}
	c,e:=check.ReadLabControl()
	if e!=nil {return "alert",e.Error(),0}
	next:=int64(0)
	if (c.Continuous || catalogRunRequested()) && !app.labPaused.Load() {next=labNext.Load();if next==0 {next=time.Now().Unix()}}
	if msg:=app.labError.Load();msg!=nil {return "alert",*msg,next}
	if next>0 {return "awaiting","",next}
	if app.labPaused.Load(){return "armed","paused",0}
	return "armed","",0
}
func catalogRunRequested() bool {
	if !check.CatalogEngineEnabled(){return false}
	_,err:=os.Stat(labRunInFlightFile());return err==nil
}

func (app *App) runLab() {
	_, err := os.Stat(labPauseFile())
	app.labPaused.Store(err == nil)
	_, interrupted := os.Stat(labRunInFlightFile())
	if (interrupted == nil || check.HasPendingLabRun()) && !app.labPaused.Load() {
		app.startLabCheck(false)
	}
	go app.runVPSPublisher()
	app.reconcileLocalSharing()
	lastSharingCheck:=time.Now()
	ticker:=time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-app.checkChan:
			app.startLabCheck(true)
		case <-ticker.C:
			if time.Since(lastSharingCheck)>=10*time.Second{app.reconcileLocalSharing();lastSharingCheck=time.Now()}
			if !check.StorageAvailable(){
				app.labMu.Lock()
				if app.labCancel!=nil{app.labCancel()}
				app.labMu.Unlock()
				msg:="Selected storage is unavailable; reconnect and restart service"
				app.labError.Store(&msg)
				labNext.Store(0)
				continue
			}
			if app.labPaused.Load()||app.checking.Load()||app.shuttingDown.Load(){labNext.Store(0);continue}
			c,e:=check.ReadLabControl()
			if e!=nil || (!c.Continuous && !catalogRunRequested()) {
				labNext.Store(0)
				continue
			}
			last:=labFinished.Load()
			next:=time.Now().Unix()
			if last>0 {next=last+int64(c.IntervalMinutes)*60;if check.CatalogEngineEnabled(){next=last+60}}
			labNext.Store(next)
			if time.Now().Unix()>=next {app.startLabCheck(false)}
		}
	}
}
func (app *App) getLabDatabase(c *gin.Context) {
	s, e := check.ReadLabControl()
	if e != nil {
		c.JSON(400, gin.H{"error": uiMessage(c,"Settings unavailable","Настройки недоступны")})
		return
	}
	x, e := check.ReadLabDBStats(os.Getenv("SUB_CHECK_AUDIT_DIR"), s)
	if e != nil {
		c.JSON(503, gin.H{"error": uiMessage(c,"Database busy or unavailable","База занята или недоступна")})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, x)
}
func (app *App) getLabNodes(c *gin.Context) {
	s, e := check.ReadLabControl()
	if e != nil {
		c.JSON(400, gin.H{"error": uiMessage(c,"Settings unavailable","Настройки недоступны")})
		return
	}
	offset, _ := strconv.Atoi(c.Query("offset"))
	rows, e := check.ReadLabNodes(c.Request.Context(), os.Getenv("SUB_CHECK_AUDIT_DIR"), s, c.Query("filter"), c.Query("q"), offset, c.Query("sort"),c.Query("dir"))
	if e != nil {
		c.JSON(503, gin.H{"error": uiMessage(c,"Could not read node database","Не удалось прочитать базу узлов")})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"rows": rows})
}

func (app *App) getLabNodeHistory(c *gin.Context) {
	s, e := check.ReadLabControl()
	if e != nil {
		c.JSON(400, gin.H{"error": uiMessage(c,"Settings unavailable","Настройки недоступны")})
		return
	}
	h, e := check.ReadLabNodeHistory(os.Getenv("SUB_CHECK_AUDIT_DIR"), s, c.Query("id"))
	if e != nil {
		c.JSON(400, gin.H{"error": uiMessage(c,"Node history unavailable","История узла недоступна")})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, h)
}

var reportStreaming atomic.Bool

func (app *App) downloadLabReport(c *gin.Context) {
	id := c.Query("run")
	if !safeLabRun(id) {
		c.Status(http.StatusBadRequest)
		return
	}
	dir := filepath.Join(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")), id)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		c.Status(http.StatusNotFound)
		return
	}
	if !reportStreaming.CompareAndSwap(false, true) {
		c.Header("Retry-After", "5")
		c.JSON(429, gin.H{"error": uiMessage(c, "Report download in progress", "Уже идёт скачивание отчёта")})
		return
	}
	defer reportStreaming.Store(false)
	names := []string{"status.json", "quality-status.json", "sources.csv", "quality-sources.csv", "nodes.csv", "quality.csv", "memberships.csv"}
	var files []*os.File
	for _, name := range names {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) && name != "status.json" {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			c.Status(http.StatusNotFound)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		defer f.Close()
		files = append(files, f)
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", "attachment; filename="+strconv.Quote(id+".zip"))
	w := zip.NewWriter(c.Writer)
	for _, f := range files {
		entry, err := w.Create(filepath.Base(f.Name()))
		if err == nil {
			_, err = io.Copy(entry, f)
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if err := w.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
}
