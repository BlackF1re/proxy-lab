import os, re, pathlib, shutil, json
P=pathlib.Path
def edit(name,fn):
 p=P(name); s=p.read_text(); p.write_text(fn(s),encoding="utf-8")
def need(s,a,b):
 if a not in s: raise RuntimeError("missing anchor: "+a[:160])
 return s.replace(a,b,1)
for p in P(".").rglob("*.go"):
 if p.is_file():
  p.write_text(p.read_text().replace("github.com/beck-8/subs-check","github.com/BlackF1re/proxy-lab"),encoding="utf-8")
edit("go.mod",lambda s:s.replace("module github.com/beck-8/subs-check","module github.com/BlackF1re/proxy-lab"))
# All old web assets and templates are removed, not merely hidden.
page=P("app/static/lab.html").read_text()
shutil.rmtree("app/static")
shutil.rmtree("app/templates")
P("app/static").mkdir()
page=page.replace('<html lang="ru">','<html lang="ru">').replace('<span id="headerState"','<span class="row"><a href="/admin/lab?lang=en" lang="en">EN</a> · <a href="/admin/lab?lang=ru" lang="ru">RU</a></span><span id="headerState"')
P("app/static/lab.html").write_text(page)
translations=json.loads(P("tools/ui-translations.json").read_text())
en=page.replace('<html lang="ru">','<html lang="en">').replace('"ru-RU"','"en-US"')
for a,b in sorted(translations.items(),key=lambda x:-len(x[0])):en=en.replace(a,b)
P("app/static/lab.en.html").write_text(en)
edit("app/embed.go",lambda s:s.replace("templates/* static/*","static/*"))
def server(s):
 s=s.replace('"html/template"\n','').replace('"github.com/gin-contrib/pprof"\n','')
 s=s.replace('pprof.Register(router)','// Profiling is not exposed by the standalone UI.')
 start=s.index('// 设置模板加载')
 end=s.index('// API路由',start)
 s=s[:start]+s[end:]
 start=s.index('// 配置页面',s.index('app.installLabRoutes'))
 end=s.index('\n\t} else {',start)
 s=s[:start]+'''router.GET("/", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/admin/lab") })
        router.GET("/admin", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/admin/lab") })
        router.GET("/admin/results", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/admin/lab") })'''+s[end:]
 # Config is managed through the dedicated validated settings API.
 s=s.replace('api.POST("/config", app.updateConfig)','// Legacy config mutation is disabled.')
 return s
edit("app/server.go",server)
edit("app/lab_control.go",lambda s:need(s,'b,e:=configFS.ReadFile("static/lab.html")','name:="static/lab.en.html";if c.Query("lang")=="ru"{name="static/lab.html"};b,e:=configFS.ReadFile(name)'))
# The default UI is English. Keep the historical path and environment names for migration.
edit("app/app.go",lambda s:need(s,'utils.SetCacheDir(app.configPath)','utils.SetCacheDir(app.configPath)\n\tif err:=app.initStandalone();err!=nil{return err}').replace('"配置文件路径"','"Path to configuration file"'))
# The old YAML watcher changes globals mid-round. Standalone uses saved settings per round.
edit("app/app.go",lambda s:re.sub(r'if err := app\.initConfigWatcher\(\); err != nil \{.*?\n\t\}', '',s,count=1,flags=re.S).replace('app.watcher.Close()','if app.watcher!=nil {app.watcher.Close()}'))
def cfg(s):
 s=s.replace('[]byte(config.DefaultConfigTemplate), 0644','[]byte(config.DefaultConfigTemplate), 0600')
 return s
edit("app/config.go",cfg)
edit("init.go",lambda s:re.sub(r'\n\tfmt\.Println\("==================== WARNING.*?\n\tfmt\.Println\("=================================================="\)\n','\n',s,flags=re.S).replace('\n\t"fmt"',''))
edit("main.go",lambda s:s.replace("当前版本:","Proxy Lab version:").replace("初始化失败:","Initialization failed:"))
edit("config/config.go",lambda s:s.replace('ListenPort:         ":8199"','ListenPort:         "127.0.0.1:18299"').replace('http://gstatic.com/generate_204','https://cp.cloudflare.com/generate_204').replace('🔔 节点状态更新','Proxy status'))
edit("check/lab_store.go",lambda s:s.replace('_ "modernc.org/sqlite"','').replace('sql.Open("sqlite",','sql.Open(labSQLiteDriver,'))
# Headless is the sole product. No embedded Node.js or old application assets.
for p in P("assets").glob("assets_*.go"):
 if p.name!="assets_default.go": p.unlink()
edit("assets/assets_default.go",lambda s:re.sub(r'^//go:build[^\n]*\n\n','',s))
# The old tests asserted the old page, which is now intentionally absent.
def tests(s):
 s=s.replace('config.GlobalConfig.EnableWebUI = true','t.Setenv("SUB_CHECK_AUDIT_DIR",t.TempDir())\n\tt.Setenv("SUB_CHECK_CONTROL_FILE",filepath.Join(t.TempDir(),"control.json"))\n\tconfig.GlobalConfig.EnableWebUI = true')
 start=s.index('func TestRouter_ResultsPage(');end=s.index('func TestRouter_ResultsAPI',start)
 return s[:start]+'''func TestRouter_StandalonePage(t *testing.T) {
 router := newTestRouter(t)
 w := doRequest(router,http.MethodGet,"/admin",false)
 if w.Code!=http.StatusTemporaryRedirect {t.Fatalf("redirect: %d",w.Code)}
 for _,lang:=range []string{"en","ru"} {
  w=doRequest(router,http.MethodGet,"/admin/lab?lang="+lang,false)
  if w.Code!=http.StatusOK || !strings.Contains(w.Body.String(),"BLACKFIRE"){t.Fatalf("panel %s: %d",lang,w.Code)}
 }
 if w=doRequest(router,http.MethodGet,"/api/lab/settings",false);w.Code!=http.StatusUnauthorized {t.Fatal("settings exposed")}
}
'''+s[end:]
edit("app/router_test.go",tests)
# Translate important inherited diagnostics; retain technical details and format verbs.
translations={
"配置文件读取成功":"Configuration loaded","配置文件监听已启动":"Configuration watcher started",
"HTTP服务器启动":"HTTP server started","HTTP服务器启动失败，正在重启中":"HTTP server startup failed; retrying",
"启用Web控制面板":"Web console enabled","Web控制面板已禁用":"Web console disabled",
"无效的API密钥":"Invalid API key","订阅链接数量":"Subscription source count","本地":"local","远程":"remote","总计":"total",
"开始检测节点":"Checking candidates","当前参数":"Active parameters","启动流水线":"Pipeline started",
"已打乱节点测试顺序，输出仍保持订阅原序":"Candidate order shuffled; output order preserved",
"测活":"Availability","媒体":"Content","测速":"Speed","存活":"Alive","通过":"Passed",
"检测完成":"Check completed","手动触发检测":"Manual check requested","已有检测正在进行，忽略本次触发":"Check already running",
"已有检测正在进行，跳过本次检测":"Check already running","开始准备检测代理":"Preparing candidates",
"进度展示":"progress","检查间隔":"Check interval","配置文件路径":"Config file path","初始化 DNS 失败":"DNS initialization failed",
"读取配置文件失败":"Cannot read configuration","解析配置文件失败":"Invalid configuration","加载配置文件失败":"Cannot load configuration",
"初始化配置文件路径失败":"Cannot initialize config path","初始化HTTP服务器失败":"Cannot initialize HTTP server",
"检测代理失败":"Proxy check failed","获取http监听目录失败":"Cannot resolve output directory",
"已触发检测":"Check requested","已强制关闭":"Cancellation requested","读取检测结果失败":"Cannot read results",
"读取日志失败":"Cannot read logs","节点状态更新":"Proxy status","获取程序路径失败":"Cannot locate executable",
"未启用 sub-store（sub-store-port 为空），无法导出订阅":"Sub-Store export is disabled",
}
for p in list(P("app").rglob("*.go"))+list(P("check").rglob("*.go"))+list(P("proxy").rglob("*.go"))+list(P("save").rglob("*.go"))+list(P("utils").rglob("*.go")):
 s=p.read_text()
 if not p.name.endswith("_test.go"):
  # Replace in literal strings only; preserve upstream comments and notices.
  s=re.sub(r'"(?:\\.|[^"\\\n])*"',lambda m:replace_literals(m.group(0),translations),s) if False else s
  def tr(m):
   v=m.group(0)
   for a,b in sorted(translations.items(),key=lambda x:-len(x[0])):v=v.replace(a,b)
   return v
  s=re.sub(r'"(?:\\.|[^"\\\n])*"',tr,s)
  p.write_text(s)
# The imported original publisher is a separate optional component.
