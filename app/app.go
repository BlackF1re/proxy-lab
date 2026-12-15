package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/app/monitor"
	"github.com/BlackF1re/proxy-lab/assets"
	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/BlackF1re/proxy-lab/save"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/fsnotify/fsnotify"
	"github.com/robfig/cron/v3"
)

// App 结构体用于管理应用程序状态
type App struct {
	configPath string
	interval   int
	watcher    *fsnotify.Watcher
	checkChan  chan struct{} // 触发检测的通道
	checking   atomic.Bool   // 检测状态标志
	ticker     *time.Ticker
	done       chan struct{} // 用于结束ticker goroutine的信号
	cron       *cron.Cron    // crontab调度器
	version    string
	labMu sync.Mutex
	labCancel context.CancelFunc
	labPaused atomic.Bool
	shuttingDown atomic.Bool
	labError atomic.Pointer[string]
	localShare localShareState
	vpsDelivery vpsDeliveryState
}

// New 创建新的应用实例
func New(version string) *App {
	configPath := flag.String("f", "", "Path to configuration file")
	flag.Parse()

	return &App{
		configPath: *configPath,
		checkChan:  make(chan struct{}),
		done:       make(chan struct{}),
		version:    version,
	}
}

// Initialize 初始化应用程序
func (app *App) Initialize() error {
	return app.initialize(false)
}

// InitializeCatalog loads configuration and DNS without opening service ports.
func (app *App) InitializeCatalog() error {
	return app.initialize(true)
}

func (app *App) initialize(catalogOnly bool) error {
	// 初始化配置文件路径
	if err := app.initConfigPath(); err != nil {
		return fmt.Errorf("Cannot initialize config path: %w", err)
	}
	// Results snapshot and export cache live beside the config file.
	utils.SetCacheDir(app.configPath)
	if err := app.initStandalone(); err != nil {
		return err
	}

	// 加载配置文件
	if err := app.loadConfig(); err != nil {
		return fmt.Errorf("Cannot load configuration: %w", err)
	}

	// 初始化 DNS resolver（必须在任何 proxy 连接之前，影响 mihomo 全局 resolver）
	if err := initResolver(); err != nil {
		return fmt.Errorf("DNS initialization failed: %w", err)
	}

	// 初始化配置文件监听

	// 从配置文件中读取代理，设置代理
	if config.GlobalConfig.Proxy != "" {
		os.Setenv("HTTP_PROXY", config.GlobalConfig.Proxy)
		os.Setenv("HTTPS_PROXY", config.GlobalConfig.Proxy)
	}

	if catalogOnly {
		return nil
	}

	app.interval = func() int {
		if config.GlobalConfig.CheckInterval <= 0 {
			return 1
		}
		return config.GlobalConfig.CheckInterval
	}()

	if err := validateStandaloneListen(config.GlobalConfig.ListenPort); err != nil {
		return err
	}
	if config.GlobalConfig.ListenPort != "" {
		if err := app.initHttpServer(); err != nil {
			return fmt.Errorf("Cannot initialize HTTP server: %w", err)
		}
	}

	if config.GlobalConfig.SubStorePort != "" {
		go assets.RunSubStoreService()
		// 求等吗得，日志会按预期顺序输出
		time.Sleep(500 * time.Millisecond)
	}

	// 启动内存监控
	monitor.StartMemoryMonitor()

	// 设置信号处理器
	utils.SetupSignalHandler(check.RequestCancel)
	return nil
}

// Run 运行应用程序主循环
func (app *App) Run() {
	defer func() {
		if app.watcher != nil {
			app.watcher.Close()
		}
		if app.ticker != nil {
			app.ticker.Stop()
		}
		if app.cron != nil {
			app.cron.Stop()
		}
	}()

	if os.Getenv("SUB_CHECK_AUDIT_DIR") != "" {
		app.runLab()
		return
	}
	// 设置初始定时器模式
	app.setTimer()

	// 仅在cron表达式为空时，首次启动立即执行检测
	if config.GlobalConfig.CronExpression != "" {
		slog.Warn("Cron schedule enabled; no immediate startup run")
	} else {
		app.triggerCheck()
	}

	// 在主循环中处理手动触发
	for range app.checkChan {
		go app.triggerCheck()
	}
}

// setTimer 根据配置设置定时器
func (app *App) setTimer() {
	// 停止现有定时器
	if app.ticker != nil {
		// 应该先发送停止信号，防止被=nil后panic
		close(app.done)                // 发送停止信号
		app.done = make(chan struct{}) // 创建新通道
		app.ticker.Stop()
		app.ticker = nil
	}

	// 停止现有cron
	if app.cron != nil {
		app.cron.Stop()
		app.cron = nil
	}

	// 检查是否设置了cron表达式
	if config.GlobalConfig.CronExpression != "" {
		slog.Info(fmt.Sprintf("Cron expression: %s", config.GlobalConfig.CronExpression))
		app.cron = cron.New()
		_, err := app.cron.AddFunc(config.GlobalConfig.CronExpression, func() {
			app.triggerCheck()
		})
		if err != nil {
			slog.Error(fmt.Sprintf("Invalid cron expression '%s': %v; using check interval",
				config.GlobalConfig.CronExpression, err))
			// 使用间隔时间
			app.useIntervalTimer()
		} else {
			app.cron.Start()
		}
	} else {
		// 使用间隔时间
		app.useIntervalTimer()
	}
}

// useIntervalTimer 使用间隔时间模式运行
func (app *App) useIntervalTimer() {
	// 初始化定时器
	app.ticker = time.NewTicker(time.Duration(app.interval) * time.Minute)
	done := app.done
	// 启动一个goroutine监听定时器事件
	go func() {
		for {
			select {
			case <-app.ticker.C:
				app.triggerCheck()
			case <-done:
				return // 收到停止信号，退出goroutine
			}
		}
	}()
}

// TriggerCheck 供外部调用的触发检测方法
func (app *App) TriggerCheck() {
	select {
	case app.checkChan <- struct{}{}:
		slog.Info("Manual check requested")
	default:
		slog.Warn("Check already running")
	}
}

// triggerCheck 内部检测方法
func (app *App) triggerCheck() {
	// 如果已经在检测中，直接返回
	if !app.checking.CompareAndSwap(false, true) {
		slog.Warn("Check already running")
		return
	}
	app.runClaimedCheck(context.Background())
}

func (app *App) runClaimedCheck(ctx context.Context) {
	defer func() {
		app.labMu.Lock()
		defer app.labMu.Unlock()
		if app.labCancel!=nil {app.labCancel();app.labCancel=nil}
		if os.Getenv("SUB_CHECK_AUDIT_DIR") != "" {labFinished.Store(time.Now().Unix())}
		if app.labPaused.Load() { saveLabPause() }
		if path := labRunInFlightFile(); path != "" && (!check.CatalogEngineEnabled() || app.labPaused.Load()) {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				slog.Warn("Could not clear active checker run", "error", err)
			}
		}
		app.checking.Store(false)
	}()
	if check.CatalogEngineEnabled() && os.Getenv("SUB_CHECK_AUDIT_DIR")!="" {
		err:=check.RunLabCatalog(ctx,save.SaveLabQuality)
		outcome := uint64(3)
		if err != nil && !errors.Is(err, context.Canceled) {
			outcome = 2
		}
		check.FinishLabProgress(0, outcome)
		if err!=nil && !errors.Is(err,context.Canceled){
			message:=err.Error()
			if len(message)>500{message=message[:500]}
			app.labError.Store(&message)
			slog.Error("Catalog engine stopped","error",err)
		}
		return
	}
	run := save.BeginRun()
	run.Stats = &check.RoundStats{}
	nodeCount, err := app.checkProxies(ctx,run.Stats)
	if err == nil {
		if cleanupErr := check.FinishLabCheckpoint(run.Stats.AuditDir); cleanupErr != nil {
			slog.Warn("Could not clean up saved check queue", "error", cleanupErr)
		}
	}
	run.Finish(nodeCount, err)
	if os.Getenv("SUB_CHECK_AUDIT_DIR")!="" {outcome:=uint64(1);if err!=nil{outcome=2;if errors.Is(err,context.Canceled)||errors.Is(err,check.ErrNoCandidatesDue)||errors.Is(err,proxyutils.ErrSourcesDeferred){outcome=3}};check.FinishLabProgress(nodeCount,outcome)}
	if err != nil {
		if errors.Is(err,context.Canceled) || errors.Is(err,check.ErrNoCandidatesDue) || errors.Is(err,proxyutils.ErrSourcesDeferred) {
			slog.Info("Check stopped or no work currently due")
		} else {
			message:=err.Error()
			if len(message)>500 {message=message[:500]}
			app.labError.Store(&message)
			slog.Error("Проверка завершилась ошибкой", "error", err)
		}
	}

	// Проверка завершена后显示下次检查时间
	if app.ticker != nil {
		// 使用间隔时间模式
		app.ticker.Reset(time.Duration(app.interval) * time.Minute)
		nextCheck := time.Now().Add(time.Duration(app.interval) * time.Minute)
		slog.Info(fmt.Sprintf("Следующая проверка в %s", nextCheck.Format("2006-01-02 15:04:05")))
	} else if app.cron != nil {
		// 使用cron模式
		entries := app.cron.Entries()
		if len(entries) > 0 {
			nextTime := entries[0].Next
			slog.Info(fmt.Sprintf("Следующая проверка в %s", nextTime.Format("2006-01-02 15:04:05")))
		}
	}
	debug.FreeOSMemory()
}

// checkProxies 执行代理检测
func (app *App) checkProxies(ctx context.Context,stats *check.RoundStats) (int, error) {
	slog.Info("Подготовка к проверке узлов", "progress", config.GlobalConfig.PrintProgress)

	// 加载历史可用节点到待测队列
	if os.Getenv("SUB_CHECK_AUDIT_DIR")=="" && config.GlobalConfig.KeepDays > 0 {
		if hp := save.LoadHistoryProxies(); len(hp) > 0 {
			config.GlobalProxies = append(config.GlobalProxies, hp...)
		}
	}

	results, err := check.CheckContext(ctx,stats)
	if err != nil {
		return 0, fmt.Errorf("проверка узлов: %w", err)
	}
	slog.Info("Проверка завершена")
	if err:=ctx.Err();err!=nil{return 0,err}
	if stats.QualityDir!="" {
		// The quality report has already applied all thresholds and history.
		// Do not overwrite its naming/Preferred policy using the legacy saver.
		count,err:=save.SaveLabQuality(stats.QualityDir,results)
		if err!=nil{return 0,err}
		utils.SendNotify(count)
		return count,nil
	}
	if err := save.SaveConfig(results); err != nil {
		return 0, err
	}
	utils.SendNotify(len(results))
	utils.UpdateSubs()

	// 执行回调脚本
	utils.ExecuteCallback(len(results))

	return len(results), nil
}

// Shutdown prevents new scheduled/manual work and drains the active run.
// procd's hard timeout remains a final safeguard for a stuck device.
func(app *App) Shutdown(ctx context.Context)error{
 app.labMu.Lock()
 app.shuttingDown.Store(true)
 if app.labCancel!=nil{app.labCancel()}
 app.labMu.Unlock()
 app.stopLocalSharing()
 ticker:=time.NewTicker(50*time.Millisecond)
 defer ticker.Stop()
 for app.checking.Load(){select{case <-ctx.Done():return ctx.Err();case <-ticker.C:}}
 return nil
}
