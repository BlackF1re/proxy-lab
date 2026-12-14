package app

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"
)

// initConfigPath 初始化配置文件路径
func (app *App) initConfigPath() error {
	if app.configPath == "" {
		execPath := utils.GetExecutablePath()
		configDir := filepath.Join(execPath, "config")

		if err := os.MkdirAll(configDir, 0755); err != nil {
			return fmt.Errorf("Create config directory: %w", err)
		}

		app.configPath = filepath.Join(configDir, "config.yaml")
	}
	return nil
}

// loadConfig 加载配置文件
func (app *App) loadConfig() error {
	yamlFile, err := os.ReadFile(app.configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return app.createDefaultConfig()
		}
		return fmt.Errorf("Cannot read configuration: %w", err)
	}

	if err := yaml.Unmarshal(yamlFile, config.GlobalConfig); err != nil {
		return fmt.Errorf("Invalid configuration: %w", err)
	}

	// On routers, managed volatile publication must not write through an
	// old output-dir preference into a small system overlay.
	if dir:=os.Getenv("PROXY_LAB_OUTPUT_DIR");dir!=""{config.GlobalConfig.OutputDir=dir}
	// This distribution does not include Node.js or Sub-Store.
	config.GlobalConfig.SubStorePort = ""

	slog.Info("Configuration loaded")
	return nil
}

// createDefaultConfig 创建默认配置文件
func (app *App) createDefaultConfig() error {
	slog.Info("Creating default configuration")

	if err := os.WriteFile(app.configPath, []byte(config.DefaultConfigTemplate), 0600); err != nil {
		return fmt.Errorf("Write default configuration: %w", err)
	}

	slog.Info("Default configuration created")
	slog.Info(fmt.Sprintf("Edit configuration: %s", app.configPath))
	os.Exit(0)
	return nil
}

// initConfigWatcher 初始化配置文件监听
func (app *App) initConfigWatcher() error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("Create file watcher: %w", err)
	}

	app.watcher = watcher

	// 防抖定时器，防止vscode等软件先临时创建文件在覆盖，会产生两次write事件
	var debounceTimer *time.Timer
	go func() {
		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				if absPath, _ := filepath.Abs(app.configPath); event.Name != absPath {
					continue
				}
				// 兼容容器外修改
				if event.Op&(fsnotify.Write|fsnotify.Create) != 0 {
					// 如果定时器存在，重置它
					if debounceTimer != nil {
						debounceTimer.Stop()
					}

					// 创建新的定时器，延迟100ms执行
					debounceTimer = time.AfterFunc(100*time.Millisecond, func() {
						slog.Info("Configuration changed; reloading")
						oldCronExpr := config.GlobalConfig.CronExpression
						oldInterval := app.interval

						if err := app.loadConfig(); err != nil {
							slog.Error(fmt.Sprintf("Reload configuration: %v", err))
							return
						}

						// 检查cron表达式或检测间隔是否变化
						if oldCronExpr != config.GlobalConfig.CronExpression ||
							oldInterval != config.GlobalConfig.CheckInterval {

							app.interval = func() int {
								if config.GlobalConfig.CheckInterval <= 0 {
									return 1
								}
								return config.GlobalConfig.CheckInterval
							}()
							slog.Warn("Schedule changed; updating timer")

							// 使用setTimer方法重新设置定时器
							app.setTimer()
						}
					})
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				slog.Error(fmt.Sprintf("Configuration watcher: %v", err))
			}
		}
	}()

	// 开始监听配置文件目录
	if err := watcher.Add(filepath.Dir(app.configPath)); err != nil {
		return fmt.Errorf("Watch configuration: %w", err)
	}

	slog.Info("Configuration watcher started")
	return nil
}
