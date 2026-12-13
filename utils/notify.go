package utils

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
)

// NotifyRequest 定义发送通知的请求结构
type NotifyRequest struct {
	URLs  string `json:"urls"`  // 通知目标的 URL（如 mailto://、discord://）
	Body  string `json:"body"`  // 通知内容
	Title string `json:"title"` // 通知标题（可选）
}

// Notify 发送通知
func Notify(request NotifyRequest) error {
	// 构建请求体
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("Build request body: %w", err)
	}

	// 发送请求
	resp, err := http.Post(config.GlobalConfig.AppriseApiServer, "application/json", bytes.NewBuffer(body))
	if err != nil {
		return fmt.Errorf("Send request: %w", err)
	}
	defer resp.Body.Close()

	// 检查响应状态码
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("Notification failed: HTTP %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

func SendNotify(length int) {
	if config.GlobalConfig.AppriseApiServer == "" {
		return
	} else if len(config.GlobalConfig.RecipientUrl) == 0 {
		slog.Error("No notification destination configured")
		return
	}

	for _, url := range config.GlobalConfig.RecipientUrl {
		request := NotifyRequest{
			URLs: url,
			Body: fmt.Sprintf("Available nodes: %d\nTime: %s",
				length,
				GetCurrentTime()),
			Title: config.GlobalConfig.NotifyTitle,
		}
		var err error
		for i := 0; i < config.GlobalConfig.SubUrlsReTry; i++ {
			err = Notify(request)
			if err == nil {
				slog.Info(fmt.Sprintf("%s notification sent", strings.SplitN(url, "://", 2)[0]))
				break
			}
		}
		if err != nil {
			slog.Error(fmt.Sprintf("%s notification failed: %v", strings.SplitN(url, "://", 2)[0], err))
		}
	}
}

func GetCurrentTime() string {
	return time.Now().Format("2006-01-02 15:04:05")
}
