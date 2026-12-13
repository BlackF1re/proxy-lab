package save

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/export"
	"github.com/BlackF1re/proxy-lab/save/method"
	"github.com/BlackF1re/proxy-lab/utils"
	"gopkg.in/yaml.v3"
)

// SaveFunc 定义保存方法的函数签名
type SaveFunc func(data []byte, filename string) error

// SaveConfig 保存检查结果到本地，并可选保存到远程存储。
//
// 执行顺序很关键:
//  1. 先把 results 序列化保存到 history(此时 proxy["name"] 仍是原始名,
//     history 文件天然干净,keep-days 下次加载时不会累积标签)
//  2. 然后原地 mutate 每个 result.Proxy["name"] 为最终展示名
//     (调 check.RenderName 生成 base + 媒体标签 + 速度标签 + sub_tag)
//  3. 最后用 mutate 过的 results 序列化成 all.yaml、mihomo.yaml、base64.txt
//     并写本地 / 远程 / SubStore
//
// 隐式契约: SaveConfig 调用后 results 视为已消费,调用方不应再读
// results[i].Proxy["name"](那已经是展示名,不是原始名)。
func SaveConfig(results []check.Result) error {
	// 0 节点是常见的合理结果(如全部超时或全部被 filter 过滤),
	// 此时所有下游序列化都会失败,统一在入口短路并以 Warn 记录,避免多余的 Error 日志
	if len(results) == 0 {
		slog.Warn("No nodes to save this run")
		if err := saveResultsSnapshot(nil); err != nil {
			return err
		}
		if err:=method.SaveToLocal([]byte("proxies: []\n"),"all.yaml");err!=nil{return err}
		return savePublication([]byte("proxies: []\n"), nil)
	}

	// ① 先写 history,此时 proxy["name"] 仍是原始值,history yaml 天然干净
	if config.GlobalConfig.KeepDays > 0 {
		historyYamlData, err := marshalProxies(results)
		if err != nil {
			slog.Error(fmt.Sprintf("Encode history snapshot: %v", err))
		} else {
			SaveHistory(historyYamlData)
		}
	}

	// ② 原地 mutate:把每个 proxy 的 name 改成最终展示名
	// Also collect structured records for the results page.
	nodes := make([]NodeRecord, 0, len(results))
	for i := range results {
		if results[i].Proxy == nil {
			continue
		}
		parts := check.RenderNameParts(results[i], true)
		results[i].Proxy["name"] = parts.String()
		nodes = append(nodes, newNodeRecord(results[i], parts))
	}
	// ③ 用 mutate 过的 results 序列化,给 all.yaml / 远程 / SubStore 复用
	allYamlData, err := marshalProxies(results)
	if err != nil {
		return fmt.Errorf("сформировать all.yaml: %w", err)
	}

	// 保存 all.yaml 到本地
	if err := method.SaveToLocal(allYamlData, "all.yaml"); err != nil {
		return fmt.Errorf("сохранить all.yaml: %w", err)
	}
	if err := saveResultsSnapshot(nodes); err != nil {
		return err
	}
	if err := savePublication(allYamlData, results); err != nil {
		return err
	}

	// 更新 SubStore 并获取衍生文件(mihomo.yaml / base64.txt)
	var mihomoData, base64Data []byte
	if config.GlobalConfig.SubStorePort != "" {
		// Rebuild exports only once sub-store holds this round's nodes.
		if err := utils.UpdateSubStore(allYamlData); err == nil {
			export.RoundComplete()
		}
		mihomoData = fetchSubStoreData(
			fmt.Sprintf("%s/api/file/%s", utils.BaseURL, utils.MihomoName),
			"mihomo.yaml",
		)
		base64Data = fetchSubStoreData(
			fmt.Sprintf("%s/download/%s?target=V2Ray", utils.BaseURL, utils.SubName),
			"base64.txt",
		)
	}

	// 保存衍生文件到本地
	saveIfNotEmpty(method.SaveToLocal, mihomoData, "mihomo.yaml")
	saveIfNotEmpty(method.SaveToLocal, base64Data, "base64.txt")

	// 保存所有文件到远程(如果配置了远程保存方式)
	if config.GlobalConfig.SaveMethod == "local" {
		return nil
	}
	if config.GlobalConfig.SaveMethod == "webdav" {
		return nil // publication.yaml already contains both subscriptions for this round.
	}
	remoteSaver, err := newRemoteSaver()
	if err != nil {
		slog.Error(fmt.Sprintf("Initialize remote storage (%s): %v", config.GlobalConfig.SaveMethod, err))
		return nil
	}
	saveIfNotEmpty(remoteSaver, allYamlData, "all.yaml")
	saveIfNotEmpty(remoteSaver, mihomoData, "mihomo.yaml")
	saveIfNotEmpty(remoteSaver, base64Data, "base64.txt")
	return nil
}

// marshalProxies 从检查结果中提取代理并序列化为 YAML
func marshalProxies(results []check.Result) ([]byte, error) {
	proxies := make([]map[string]any, 0, len(results))
	for _, result := range results {
		proxies = append(proxies, result.Proxy)
	}
	if len(proxies) == 0 {
		return nil, fmt.Errorf("No available proxies")
	}
	return yaml.Marshal(map[string]any{"proxies": proxies})
}

// fetchSubStoreData 从 SubStore API 获取数据
func fetchSubStoreData(url, name string) []byte {
	resp, err := http.Get(url)
	if err != nil {
		slog.Error(fmt.Sprintf("Request %s failed: %v", name, err))
		return nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		slog.Error(fmt.Sprintf("Read %s failed: %v", name, err))
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		slog.Error(fmt.Sprintf("Fetch %s failed: HTTP %d: %s", name, resp.StatusCode, body))
		return nil
	}
	return body
}

// saveIfNotEmpty 当数据非空时执行保存
func saveIfNotEmpty(saver SaveFunc, data []byte, filename string) {
	if len(data) == 0 {
		return
	}
	if err := saver(data, filename); err != nil {
		slog.Error(fmt.Sprintf("Save %s to %s failed: %v", filename, config.GlobalConfig.SaveMethod, err))
	}
}

// newRemoteSaver 根据配置创建远程保存方法
func newRemoteSaver() (SaveFunc, error) {
	switch config.GlobalConfig.SaveMethod {
	case "r2":
		if err := method.ValiR2Config(); err != nil {
			return nil, fmt.Errorf("Incomplete R2 configuration: %w", err)
		}
		return method.UploadToR2Storage, nil
	case "gist":
		if err := method.ValiGistConfig(); err != nil {
			return nil, fmt.Errorf("Incomplete Gist configuration: %w", err)
		}
		return method.UploadToGist, nil
	case "webdav":
		if err := method.ValiWebDAVConfig(); err != nil {
			return nil, fmt.Errorf("Incomplete WebDAV configuration: %w", err)
		}
		return method.UploadToWebDAV, nil
	case "s3":
		if err := method.ValiS3Config(); err != nil {
			return nil, fmt.Errorf("Incomplete S3 configuration: %w", err)
		}
		return method.UploadToS3, nil
	default:
		return nil, fmt.Errorf("Unknown storage method: %s", config.GlobalConfig.SaveMethod)
	}
}
