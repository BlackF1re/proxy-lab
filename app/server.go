package app

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/export"
	"github.com/BlackF1re/proxy-lab/save"
	"github.com/BlackF1re/proxy-lab/save/method"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/gin-gonic/gin"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

// initHttpServer 初始化HTTP服务器
func (app *App) initHttpServer() error {
	gin.SetMode(gin.ReleaseMode)
	// Route gin's access log and panic stacks into their own temp file
	// (same directory as the app log but a separate file). Keeps stdout
	// clean for the CLI progress renderer and keeps the web UI's log
	// viewer free of HTTP request noise. gin.Default() snapshots
	// DefaultWriter / DefaultErrorWriter at call time, so assign first.
	gin.DefaultWriter = GinFileLogger
	gin.DefaultErrorWriter = GinFileLogger

	// Bind synchronously. A busy port is a startup error, not a successful
	// initialization followed by a hidden retry loop.
	listener, err := net.Listen("tcp", config.GlobalConfig.ListenPort)
	if err != nil {
		return fmt.Errorf("cannot listen on %s (stop the other instance or change listen-port): %w", config.GlobalConfig.ListenPort, err)
	}
	router, err := app.newRouter()
	if err != nil {
		_ = listener.Close()
		return err
	}

	address := "http://" + listener.Addr().String()
	slog.Info("HTTP server started", "address", address)
	if config.GlobalConfig.EnableWebUI {
		slog.Info("Web console ready", "url", address+"/admin")
		// Never send the credential to slog, the web log viewer, redirected
		// stdout, or OpenWrt/procd service logs.
		if err := printConsoleAccess(os.Stdout, address, config.GlobalConfig.APIKey, term.IsTerminal(int(os.Stdout.Fd()))); err != nil {
			slog.Warn("Cannot display console credentials; read api-key from your configuration")
		}
	}
	go func() {
		if err := http.Serve(listener, router); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("HTTP server stopped unexpectedly", "error", err)
		}
	}()
	return nil
}

// printConsoleAccess writes credentials only to an explicitly interactive terminal.
func printConsoleAccess(w io.Writer, address, key string, interactive bool) error {
	if !interactive {
		return nil
	}
	_, err := fmt.Fprintf(w, "\nWeb console: %s/admin\nAPI token: %s\nKeep this token private.\n\n", address, key)
	return err
}

// newRouter registers all routes. It is split from listening so tests can catch
// gin route conflicts, which panic at registration.
func (app *App) newRouter() (*gin.Engine, error) {
	router := gin.Default()

	saver, err := method.NewLocalSaver()
	if err != nil {
		return nil, fmt.Errorf("Cannot resolve output directory: %w", err)
	}

	// 静态文件路由 - 订阅服务相关，始终启用
	// 最初不应该不带路径，现在保持兼容
	if check.CatalogEngineEnabled(){
		app.installCatalogSubscriptions(router)
	}else{
	router.StaticFile("/all.yaml", saver.OutputPath+"/all.yaml")
	router.StaticFile("/all.txt", saver.OutputPath+"/all.txt")
	router.StaticFile("/base64.txt", saver.OutputPath+"/base64.txt")
	router.StaticFile("/mihomo.yaml", saver.OutputPath+"/mihomo.yaml")
	router.StaticFile("/ACL4SSR_Online_Full.yaml", saver.OutputPath+"/ACL4SSR_Online_Full.yaml")
	// CM佬用的布丁狗
	router.StaticFile("/bdg.yaml", saver.OutputPath+"/bdg.yaml")

	router.Static("/sub/", saver.OutputPath)
	}

	// Public export: serves only files generated from the admin page, never converts.
	// Not under /sub/, which would conflict with the static route above.
	router.GET("/export/:target", app.exportHandler)

	// pprof 路由，空闲时不消耗性能
	// Profiling is not exposed by the standalone UI.

	// 根据配置决定是否启用Web控制面板
	if config.GlobalConfig.EnableWebUI {
		if config.GlobalConfig.APIKey == "" {
			if apiKey := os.Getenv("API_KEY"); apiKey != "" {
				config.GlobalConfig.APIKey = apiKey
			} else {
				return nil, fmt.Errorf("Set api-key or API_KEY for the web interface")
			}
		}
		slog.Info("Web console enabled", "path", "/admin")

		// API路由
		api := router.Group("/api")
		api.Use(app.authMiddleware(config.GlobalConfig.APIKey,config.GlobalConfig.ListenPort)) // 添加认证中间件
		{
			// 配置相关API
			api.GET("/config", app.getConfig)
			// Legacy config mutation is disabled.

			// 状态相关API
			api.GET("/status", app.getStatus)
			api.POST("/trigger-check", app.triggerCheckHandler)
			api.POST("/force-close", app.forceCloseHandler)
			// Версия相关API
			api.GET("/version", app.getVersion)

			// 日志相关API
			api.GET("/logs", app.getLogs)

			// Results and export API
			api.GET("/results", app.getResults)
			api.GET("/export", app.getExportStatus)
			api.POST("/export/:target", app.generateExport)
			api.DELETE("/export/:target", app.disableExport)
		}

		if err := app.installLabRoutes(router, api); err != nil {
			return nil, err
		}

		router.GET("/", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/admin/lab") })
		router.GET("/admin", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/admin/lab") })
		router.GET("/admin/results", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/admin/lab") })
	} else {
		slog.Info("Web console disabled")
	}

	return router, nil
}

// exportHandler serves a generated export. It is public and never triggers a conversion.
func (app *App) exportHandler(c *gin.Context) {
	if check.CatalogEngineEnabled(){
		c.String(http.StatusServiceUnavailable,"Catalog mode serves freshness-filtered YAML subscriptions; static exports are disabled")
		return
	}
	id := c.Param("target")
	if t, ok := export.Lookup(id); !ok || t.Preset {
		c.String(http.StatusNotFound, export.ErrUnknownTarget.Error())
		return
	}
	served, err := export.Default().Open(id)
	if err != nil {
		if errors.Is(err, export.ErrNotGenerated) {
			c.String(http.StatusNotFound, err.Error())
			return
		}
		slog.Error(fmt.Sprintf("Read export %s failed: %v", id, err))
		c.String(http.StatusInternalServerError, "Read export failed")
		return
	}
	defer served.File.Close()
	c.Header("Content-Type", served.ContentType)
	c.Header("Cache-Control", "no-cache")
	http.ServeContent(c.Writer, c.Request, "", served.ModTime, served.File)
}

// getResults returns the latest round snapshot.
func (app *App) getResults(c *gin.Context) {
	data, err := os.ReadFile(save.ResultsPath())
	if errors.Is(err, fs.ErrNotExist) {
		c.JSON(http.StatusOK, gin.H{"nodes": []any{}})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf(uiMessage(c,"Read results: %v","Ошибка чтения результатов: %v"), err)})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/json; charset=utf-8", data)
}

// getExportStatus returns the state of every export target.
func (app *App) getExportStatus(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"enabled": export.Enabled(),
		"targets": export.Default().Statuses(),
	})
}

// generateExport starts converting a target in the background and keeps it
// rebuilt after each round. The client polls /api/export for the outcome.
func (app *App) generateExport(c *gin.Context) {
	id := c.Param("target")
	t, ok := export.Lookup(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": export.ErrUnknownTarget.Error()})
		return
	}
	if t.Preset {
		c.JSON(http.StatusBadRequest, gin.H{"error": export.ErrPreset.Error()})
		return
	}
	if !export.Enabled() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": uiMessage(c,"This export requires embedded Sub-Store","Для этого экспорта требуется встроенный Sub-Store")})
		return
	}

	status, err := export.Default().Generate(id)
	var cooldown *export.CooldownError
	switch {
	case err == nil:
		c.JSON(http.StatusAccepted, status)
	case errors.As(err, &cooldown):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": err.Error(), "status": status})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error(), "status": status})
	}
}

// disableExport stops rebuilding a target and removes its files; its public link then returns 404.
func (app *App) disableExport(c *gin.Context) {
	id := c.Param("target")
	t, ok := export.Lookup(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": export.ErrUnknownTarget.Error()})
		return
	}
	if t.Preset {
		c.JSON(http.StatusBadRequest, gin.H{"error": uiMessage(c,"This format is refreshed automatically after each run","Этот формат автоматически обновляется после каждого цикла")})
		return
	}

	status, err := export.Default().Disable(id)
	if err != nil {
		slog.Warn(fmt.Sprintf("Disable export %s failed: %v", id, err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error(), "status": status})
		return
	}
	c.JSON(http.StatusOK, status)
}

// authMiddleware API认证中间件
func (app *App) authMiddleware(key string, binds ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		apiKey := c.GetHeader("X-API-Key")
		if (key=="" || subtle.ConstantTimeCompare([]byte(apiKey), []byte(key)) != 1) && !(len(binds)>0 && localBrowserRequest(c.Request,binds[0])) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": uiMessage(c,"Invalid API key","Неверный ключ API")})
			return
		}
		c.Next()
	}
}

// getConfig 获取配置文件内容
func (app *App) getConfig(c *gin.Context) {
	configData, err := os.ReadFile(app.configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf(uiMessage(c,"Read configuration: %v","Ошибка чтения конфигурации: %v"), err)})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"content": string(configData),
	})
}

// updateConfig 更新配置文件内容
func (app *App) updateConfig(c *gin.Context) {
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{c.Request.Body=http.MaxBytesReader(c.Writer,c.Request.Body,512<<10)}
	var req struct {
		Content string `json:"content"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": uiMessage(c,"Invalid request format","Некорректный формат запроса")})
		return
	}
	// 验证YAML格式
	var yamlData map[string]any
	if err := yaml.Unmarshal([]byte(req.Content), &yamlData); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf(uiMessage(c,"Invalid YAML: %v","Некорректный YAML: %v"), err)})
		return
	}

	// 写入新配置
	if err := utils.WritePreference(app.configPath, []byte(req.Content)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf(uiMessage(c,"Save configuration: %v","Ошибка сохранения конфигурации: %v"), err)})
		return
	}

	// 配置文件监听器会自动重新加载配置
	c.JSON(http.StatusOK, gin.H{"message": uiMessage(c,"Configuration updated","Конфигурация обновлена")})
}

// getStatus 获取应用状态
func (app *App) getStatus(c *gin.Context) {
	phaseResults := make(map[string]*check.PhaseResult, 3)
	for i := 1; i <= 3; i++ {
		phaseResults[fmt.Sprintf("%d", i)] = check.GetPhaseResult(i)
	}
	// Pipeline stages run concurrently, so a single `phase` value is no
	// longer expressive enough. Emit a flat pipeline snapshot alongside
	// the legacy fields; the admin UI renders from `pipeline` when present
	// and falls back to `phase` / `progress` / `available` otherwise.
	pipeline := gin.H{
		"total":      check.ProxyCount.Load(),
		"aliveDone":  check.Progress.Load(),
		"alivePass":  check.Available.Load(),
		"mediaDone":  check.MediaDone.Load(),
		"filterPass": check.FilterPassed.Load(),
		"speedDone":  check.SpeedDone.Load(),
		"speedPass":  check.SpeedOk.Load(),
	}
	lastRun, _ := save.ReadRunStatus()
	if lastRun.State == "running" && !app.checking.Load() {
		lastRun.State = "interrupted"
	}
	c.JSON(http.StatusOK, gin.H{
		"checking":     app.checking.Load(),
		"proxyCount":   check.ProxyCount.Load(),
		"available":    check.Available.Load(),
		"progress":     check.Progress.Load(),
		"phase":        check.Phase.Load(),
		"phaseResults": phaseResults,
		"pipeline":     pipeline,
		"hasSpeedTest": config.GlobalConfig.SpeedTestUrl != "",
		"lastRun":      lastRun,
	})
}

// triggerCheckHandler 手动触发检测
func (app *App) triggerCheckHandler(c *gin.Context) {
	if os.Getenv("SUB_CHECK_AUDIT_DIR")!="" {
		if !app.startLabCheck(true) {c.JSON(http.StatusConflict,gin.H{"error":uiMessage(c,"A check is already active","Проверка уже выполняется")});return}
	} else {app.TriggerCheck()}
	c.JSON(http.StatusOK, gin.H{"message": uiMessage(c,"Check started","Проверка запущена")})
}

// forceCloseHandler 强制关闭
func (app *App) forceCloseHandler(c *gin.Context) {
	if os.Getenv("SUB_CHECK_AUDIT_DIR")!="" {app.stopLabCheck()} else {check.RequestCancel()}
	c.JSON(http.StatusOK, gin.H{"message": uiMessage(c,"Stop requested; automatic cycles paused","Запрошена остановка; автоматические циклы приостановлены")})
}

// getLogs 获取最近日志
func (app *App) getLogs(c *gin.Context) {
	// 简单实现，从日志文件读取最后xx行
	logPath := TempLog()

	if _, err := os.Stat(logPath); os.IsNotExist(err) {
		c.JSON(http.StatusOK, gin.H{"logs": []string{}})
		return
	}
	lines, err := ReadLastNLines(logPath, 100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf(uiMessage(c,"Read log: %v","Ошибка чтения журнала: %v"), err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{"logs": lines})
}

// getLogs 获取最近日志
func (app *App) getVersion(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"version": app.version})
}

// ReadLastNLines returns up to n trailing lines of filePath in file order.
// Reads the file backwards in chunks so the scan cost is O(n) instead of
// O(file size) — important because lumberjack lets the log reach 10MB and
// the admin UI polls /api/logs every 10 seconds.
func ReadLastNLines(filePath string, n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if size == 0 {
		return nil, nil
	}

	// Walk backwards, stopping once we have strictly more than n newlines
	// in hand: that guarantees the buffer contains all of the last n
	// complete lines plus at least one partial/boundary line before them,
	// which the final slice discards.
	const chunkSize int64 = 8192
	var buf []byte
	off := size
	for off > 0 {
		readSize := chunkSize
		if off < readSize {
			readSize = off
		}
		off -= readSize

		tmp := make([]byte, readSize)
		if _, err := f.ReadAt(tmp, off); err != nil && err != io.EOF {
			return nil, err
		}
		buf = append(tmp, buf...)

		if int64(bytes.Count(buf, []byte{'\n'})) > int64(n) {
			break
		}
	}

	// Drop trailing newline(s) so Split doesn't produce a spurious empty
	// last element (logs always terminate lines with \n).
	buf = bytes.TrimRight(buf, "\n")
	if len(buf) == 0 {
		return nil, nil
	}

	lines := strings.Split(string(buf), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	// Strip CR for CRLF-terminated logs (bufio.Scanner did this implicitly).
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, "\r")
	}
	return lines, nil
}

func GenerateSimpleKey() string {
	return fmt.Sprintf("%06d", time.Now().UnixNano()%1000000)
}
