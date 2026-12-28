package proxies

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	u "net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/metacubex/mihomo/common/convert"
	"github.com/metacubex/mihomo/component/resolver"
	"gopkg.in/yaml.v3"
)

// Limit the decompressed size before parsing an untrusted subscription or source list.
const maxSubscriptionBytes = 4 * 1024 * 1024

var ErrSourcesDeferred = errors.New("all sources are awaiting retry")

var errSubscriptionTooLarge = errors.New("размер подписки превышает 4 МиБ")

// The pinned URI converter inserts a random WebSocket User-Agent for these
// protocols. YAML input can carry explicit headers and bypasses this step.
func normalizeConvertedURI(proxy map[string]any) {
	switch proxy["type"] {
	case "vless", "vmess", "trojan":
		options, _ := proxy["ws-opts"].(map[string]any)
		headers, _ := options["headers"].(map[string]any)
		if _, ok := headers["User-Agent"]; ok {
			headers["User-Agent"] = "Mozilla/5.0"
		}
	}
}

type subEntry struct {
	url    string
	source string
}

func GetProxies(ctx context.Context, consume func([]map[string]any) error, audits ...func(string, string, int)) error {

	// 解析本地与远程订阅清单
	subUrls, localNum, remoteNum := resolveLabSubUrls(ctx)
	if filter, ok := ctx.Value(labSourceFilterKey{}).(func(string) (bool, error)); ok {
		selected := subUrls[:0]
		for _, entry := range subUrls {
			if err := ctx.Err(); err != nil {
				return err
			}
			due, err := filter(utils.WarpUrl(entry.url))
			if err != nil {
				return err
			}
			if due {
				selected = append(selected, entry)
			}
		}
		// An empty due set is a normal idle state, not an acquisition failure.
		if len(subUrls) > 0 && len(selected) == 0 {
			recordLabSourceCount(ctx, 0)
			return nil
		}
		subUrls = selected
	}
	recordLabSourceCount(ctx, len(subUrls))
	slog.Info("Subscription source count", "local", localNum, "remote", remoteNum, "total", len(subUrls))

	if _,ok:=ctx.Value(protocolPolicyKey{}).(protocolPolicy);!ok{ctx=WithProtocolPolicy(ctx,nil)}

	parsed := make([]bool, len(subUrls))
	deferredSources := make([]bool, len(subUrls))
	cache := labSourceCache(ctx)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var spoolDir string
	if base,ok:=ctx.Value(labSourceSpoolKey{}).(string);ok&&base!=""{
		var err error
		spoolDir,err=os.MkdirTemp(base,".catalog-source-")
		if err!=nil{return err}
		defer os.RemoveAll(spoolDir)
	}
	client := newSubscriptionClient(ctx)
	defer client.CloseIdleConnections()
	load := func(i int) (nodes []map[string]any, cacheErr error, status string, version LabSourceVersion) {
		url := utils.WarpUrl(subUrls[i].url)
		status = "invalid_format"
		rawCount := 0
		var data []byte
		var err error
		cached, deferred, attempted := false, false, false
		unchanged, malformed := false, false
		partial := false
		_, catalogSnapshot := ctx.Value(labSourceSnapshotKey{}).(func(string, string, []map[string]any, LabSourceVersion) error)
		defer func() {
			if parsed[i] {
				status = "ok"
				if len(nodes) == 0 && version.Count==0 {
					status = "empty"
				}
			}
			if cached && parsed[i] && len(nodes) > 0 {
				status = "cached"
			}
			if unchanged {
				status = "unchanged"
			}
			if malformed && catalogSnapshot {
				status = "invalid_catalog_snapshot"
			}
			if partial{
				status="partial"
				if len(nodes)==0&&version.Count==0&&!version.Windowed{status="invalid_catalog_snapshot"}
			}
			if cache != nil && ctx.Err() == nil && (attempted || (cached && !parsed[i])) {
				started := time.Now()
				if recordErr := cache.Record(url, data, status); cacheErr == nil {
					cacheErr = recordErr
				}
				recordSourceTiming(ctx, SourceCacheWrite, started)
			}
			for _, audit := range audits {
				audit(url, status, rawCount)
			}
		}()
		if e := validateSourceTransport(ctx, url); e != nil {
			status = "source_policy_blocked"
			return
		}
		if cache != nil {
			started := time.Now()
			data, deferred, err = cache.Lookup(url)
			recordSourceTiming(ctx, SourceCacheLookup, started)
			if err != nil {
				cacheErr = err
				status = "cache_error"
				return
			}
			if deferred {
				deferredSources[i] = true
				status = "deferred_source_failure"
				return
			}
			cached = data != nil
		}
		if !cached {
			attempted = true
			if lookup,ok:=ctx.Value(labSourceValidatorsKey{}).(func(string)(LabSourceVersion,error));ok{
				var previous LabSourceVersion
				previous,err=lookup(url)
				if err!=nil{cacheErr=err;return}
				downloadCtx:=ctx
                if lookup,ok:=ctx.Value(labSourceWindowKey{}).(func(string)(LabSourceWindow,error));ok&&spoolDir!=""&&catalogSnapshot&&cache==nil{
                    w,e:=lookup(url);if e!=nil{cacheErr=e;return}
                    downloadCtx=context.WithValue(ctx,streamKey{},&streamInput{dir:spoolDir,window:w})
                }
                data,err=downloadSubscriptionVersion(downloadCtx,client,url,config.GlobalConfig.SubUrlsGetUA,max(1,config.GlobalConfig.SubUrlsReTry),previous,&version)
				if err==nil && version.Spool!=""{
                    parsed[i]=true;partial=true;rawCount=version.Count
                    return
                }
                if errors.Is(err,errSubscriptionNotModified){
					unchanged=true
					parsed[i]=true
					return
				}
			}else{
				data, err = downloadSubscription(ctx, client, url, config.GlobalConfig.SubUrlsGetUA, max(1, config.GlobalConfig.SubUrlsReTry))
			}
		}
		if err != nil {
			reason := "download_failed"
			var statusErr subscriptionHTTPError
			if errors.As(err, &statusErr) {
				switch httpStatus := int(statusErr); httpStatus {
				case 404, 410, 429:
					reason = fmt.Sprintf("http_%d", httpStatus)
				}
			} else if errors.Is(err, context.DeadlineExceeded) {
				reason = "download_timeout"
			}
			if errors.Is(err, errHTTPSourceDisabled) || errors.Is(err, errSourceRedirect) || errors.Is(err, errLabPrivate) {
				reason = "source_policy_blocked"
			}
			if errors.Is(err, errSubscriptionTooLarge) {
				reason = "size_limit"
			}
			status = reason
			slog.Warn("Не удалось загрузить подписку", "source_index", i+1, "reason", reason)
			return
		}

		// Only opt-in catalog acquisition may skip decoding. Its digest is
		// committed with the source snapshot, never with a failed download.
		if match, ok := ctx.Value(labSourceFingerprintKey{}).(func(string, string) (bool, error)); ok && !cached {
			h := sha256.Sum256(data)
			version.Hash = hex.EncodeToString(h[:])
			unchanged, err = match(url, version.Hash)
			if err != nil {
				cacheErr = err
				status = "catalog_lookup_error"
				return
			}
			if unchanged {
				parsed[i] = true
				return
			}
		}
		var window *LabSourceWindow
		if lookup,ok:=ctx.Value(labSourceWindowKey{}).(func(string)(LabSourceWindow,error));ok&&!cached{
			w,e:=lookup(url);if e!=nil{cacheErr=e;return}
			window=&w
			version.Windowed,version.Offset=true,w.Offset
		}
		if spoolDir!=""&&!cached{
			start:=time.Now()
			path,count,incomplete,handled,err:=spoolCatalogSource(ctx,spoolDir,data,window)
			if err!=nil{cacheErr=err;return}
			if handled{
				recordSourceTiming(ctx,SourceDecode,start)
				version.Spool,version.Count=path,count
				if window!=nil{version.NextOffset=window.NextOffset}
				rawCount=count
				partial=incomplete
				parsed[i]=true
				return
			}
			// Complex YAML requires a full document parser (aliases and
			// dual-representation Reality included). Bound that fallback on
			// the router instead of risking an OOM and losing the service.
			if len(data)>1<<20{
				status="resource_limit"
				return
			}
		}
		var tag string
		if d, err := u.Parse(url); err == nil {
			tag = d.Fragment
		}

		var local []map[string]any

		var con map[string]any
		decodeStarted := time.Now()
		err = yaml.Unmarshal(data, &con)
		if err != nil {
			proxyList, err := convert.ConvertsV2Ray(data)
			recordSourceTiming(ctx, SourceDecode, decodeStarted)
			if err != nil {
				slog.Warn("Не удалось разобрать подписку", "source_index", i+1, "reason", "invalid_format")
				return
			}
			parsed[i] = true
			rawCount = len(proxyList)
			slog.Debug("Подписка разобрана", "source_index", i+1, "count", len(proxyList))
			local = make([]map[string]any, 0, len(proxyList))
			for _, proxy := range proxyList {
				if !ProtocolAllowed(ctx,proxy){continue}
				NormalizeProtocol(proxy)
				normalizeConvertedURI(proxy)
				enableEncryptedReality(proxy)

				// 为每个节点添加订阅链接来源信息和备注
				proxy["sub_url"] = url
				if tag != "" {
					proxy["sub_tag"] = tag
				}
				local = append(local, proxy)
			}
			nodes = local
			return
		}
		recordSourceTiming(ctx, SourceDecode, decodeStarted)

		proxyInterface, ok := con["proxies"]
		if !ok || proxyInterface == nil {
			slog.Warn("В подписке отсутствует список прокси", "source_index", i+1)
			return
		}

		proxyList, ok := proxyInterface.([]any)
		if !ok {
			return
		}
		if !cached && config.GlobalConfig.SubUrlsGetUA == config.DefaultSubscriptionUserAgent &&
			needsRealitySubscriptionVariant(proxyList) {
			// The second representation can change independently of the first.
			// Never mark a dual-variant snapshot reusable by primary hash alone.
			version.Hash,version.ETag,version.LastModified="","",""
			variant, err := downloadSubscription(ctx, client, url, realitySubscriptionUserAgent, 1)
			if err == nil && enrichRealitySubscription(proxyList, variant) && cache != nil {
				if enriched, err := yaml.Marshal(con); err == nil && len(enriched) <= subscriptionByteLimit() {
					data = enriched
				}
			}
		}
		parsed[i] = true
		rawCount = len(proxyList)
		slog.Debug("Подписка разобрана", "source_index", i+1, "count", len(proxyList))
		local = make([]map[string]any, 0, len(proxyList))
		for _, proxy := range proxyList {
			if proxyMap, ok := proxy.(map[string]any); ok {
				if !ProtocolAllowed(ctx,proxyMap){continue}
				NormalizeProtocol(proxyMap)
				enableEncryptedReality(proxyMap)
				if t, ok := proxyMap["type"].(string); ok {
					// 虽然支持mihomo支持下划线，但是这里为了规范，还是改成横杠
					// todo: 不知道后边还有没有这类问题
					switch t {
					case "hysteria2", "hy2":
						if _, ok := proxyMap["obfs_password"]; ok {
							proxyMap["obfs-password"] = proxyMap["obfs_password"]
							delete(proxyMap, "obfs_password")
						}
					}
				}
				// 为每个节点添加订阅链接来源信息和备注
				proxyMap["sub_url"] = url
				if tag != "" {
					proxyMap["sub_tag"] = tag
				}
				local = append(local, proxyMap)
			} else {
				malformed = true
			}
		}
		nodes = local
		return
	}

	concurrency := labFetchConcurrency(ctx, config.GlobalConfig.SubUrlsConcurrent)
	if concurrency <= 0 {
		concurrency = 2
	}
	concurrency = min(concurrency, len(subUrls))

	type sourceResult struct {
		index int
		nodes []map[string]any
		err   error
		status string
		version LabSourceVersion
	}
	// Bound parsed results waiting for earlier URLs, while keeping workers busy.
	window := min(2*concurrency, len(subUrls))
	snapshot, catalogMode := ctx.Value(labSourceSnapshotKey{}).(func(string, string, []map[string]any, LabSourceVersion) error)
	if catalogMode {
		// A catalog snapshot commits independently. Never hold large parsed
		// results behind a slow earlier download. Low-memory mode has only
		// one outstanding response, including the committing snapshot.
		window=concurrency
		if os.Getenv("PROXY_LAB_LOW_MEMORY")=="1"{window=min(1,len(subUrls));concurrency=window}
	}
	jobs := make(chan int, window)
	results := make(chan sourceResult, concurrency)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		close(jobs)
		workers.Wait()
	}()
	for range concurrency {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				nodes, err, status, version := load(index)
				select {
				case results <- sourceResult{index, nodes, err, status, version}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	for index := range window {
		jobs <- index
	}
	pending := make(map[int]sourceResult, window)
	next := 0
	for next < len(subUrls) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-results:
			if result.err != nil {
				return fmt.Errorf("source cache: %w", result.err)
			}
			if catalogMode{
				if err:=ctx.Err();err!=nil{return err}
				if err:=snapshot(utils.WarpUrl(subUrls[result.index].url),result.status,result.nodes,result.version);err!=nil{return err}
				if len(result.nodes)>0{if err:=consume(result.nodes);err!=nil{return err}}
				if next+window<len(subUrls){jobs<-next+window}
				next++
				continue
			}
			pending[result.index] = result
		}
		for {
			result, ready := pending[next]
			if !ready {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if snapshot, ok := ctx.Value(labSourceSnapshotKey{}).(func(string, string, []map[string]any, LabSourceVersion) error); ok {
				if err := snapshot(utils.WarpUrl(subUrls[next].url), result.status, result.nodes, result.version); err != nil {
					return err
				}
			}
			if len(result.nodes) > 0 {
				if err := consume(result.nodes); err != nil {
					return err
				}
			}
			delete(pending, next)
			if next+window < len(subUrls) {
				jobs <- next + window
			}
			next++
		}
	}
	if len(subUrls) == 0 && len(config.GlobalConfig.SubUrlsRemote) > 0 {
		return errors.New("удалённые списки не дали ни одного источника")
	}
	if len(subUrls) > 0 && !slices.Contains(deferredSources, false) {
		return ErrSourcesDeferred
	}
	if len(subUrls) > 0 && !slices.Contains(parsed, true) {
		return errors.New("ни одна подписка не разобрана")
	}
	return ctx.Err()
}

// from 3k
// resolveSubUrls 合并本地与远程订阅清单并去重
func resolveSubUrls(ctx context.Context) ([]subEntry, int, int) {
	// 计数
	var localNum, remoteNum int
	localNum = len(config.GlobalConfig.SubUrls)

	entries := make([]subEntry, 0, len(config.GlobalConfig.SubUrls))
	// 本地配置
	for _, u := range config.GlobalConfig.SubUrls {
		entries = append(entries, subEntry{url: u, source: "local config"})
	}

	// 远程清单
	if len(config.GlobalConfig.SubUrlsRemote) != 0 {
		for _, d := range config.GlobalConfig.SubUrlsRemote {
			if remote, err := fetchRemoteSubUrls(ctx, utils.WarpUrl(d)); err != nil {
				slog.Warn("Не удалось загрузить удалённый список источников")
			} else {
				remoteNum += len(remote)
				for _, u := range remote {
					entries = append(entries, subEntry{url: u, source: d})
				}
			}
		}
	}

	// 规范化与去重
	seen := make(map[string]struct{}, len(entries))
	out := make([]subEntry, 0, len(entries))
	for _, e := range entries {
		s := strings.TrimSpace(e.url)
		if s == "" || strings.HasPrefix(s, "#") { // 跳过空行与注释
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, subEntry{url: s, source: e.source})
	}
	return out, localNum, remoteNum
}

// fetchRemoteSubUrls 从远程地址读取订阅URL清单
// 支持两种格式：
// 1) 纯文本，按换行分隔，支持以 # 开头的注释与空行
// 2) YAML/JSON 的字符串数组
func fetchRemoteSubUrls(ctx context.Context, listURL string) ([]string, error) {
	if listURL == "" {
		return nil, errors.New("empty list url")
	}
	data, err := getSubscription(ctx, listURL)
	if err != nil {
		return nil, err
	}

	// 优先尝试解析为字符串数组（YAML/JSON兼容）
	var arr []string
	if err := yaml.Unmarshal(data, &arr); err == nil && len(arr) > 0 {
		return arr, nil
	}

	// 回退为按行解析
	res := make([]string, 0, 16)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		res = append(res, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

// 订阅链接中获取数据
func GetDateFromSubs(subUrl string) ([]byte, error) {
	return getSubscription(context.Background(), subUrl)
}

func getSubscription(ctx context.Context, subUrl string) ([]byte, error) {
	return fetchSubscription(ctx, subUrl, config.GlobalConfig.SubUrlsGetUA, max(1, config.GlobalConfig.SubUrlsReTry))
}

func subscriptionByteLimit() int {
	if os.Getenv("SUB_CHECK_AUDIT_DIR") != "" && os.Getenv("PROXY_LAB_LOW_MEMORY") != "1" {
		return 32 * 1024 * 1024
	}
	return maxSubscriptionBytes
}

func fetchSubscription(ctx context.Context, subUrl, userAgent string, maxRetries int) ([]byte, error) {
	client := newSubscriptionClient(ctx)
	defer client.CloseIdleConnections()
	return downloadSubscription(ctx, client, subUrl, userAgent, maxRetries)
}

func newSubscriptionClient(ctx context.Context) *http.Client {
	// 超时时间
	timeout := config.GlobalConfig.SubUrlsTimeout
	if timeout == 0 {
		timeout = 10
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	// Route DNS through the configured mihomo resolver so subscription domains aren't leaked to system DNS.
	// Only when user enabled custom DNS — keeps default behavior unchanged for existing users.
	if _, managed := ctx.Value(labSourceTransportKey{}).(bool); managed && !LabTrustedNetwork() {
		transport.Proxy = nil
		transport.DialContext = (LabPublicDialer{Timeout: time.Duration(timeout) * time.Second, MihomoDNS: config.GlobalConfig.DNS.Enable}).DialContext
	} else if config.GlobalConfig.DNS.Enable {
		transport.DialContext = newMihomoDialer(time.Duration(timeout) * time.Second)
	}
	return &http.Client{
		Timeout:       time.Duration(timeout) * time.Second,
		Transport:     transport,
		CheckRedirect: sourceRedirectPolicy(ctx),
	}

}

type subscriptionHTTPError int

func (status subscriptionHTTPError) Error() string { return fmt.Sprintf("HTTP status: %d", status) }

var errSubscriptionNotModified=errors.New("subscription not modified")

func downloadSubscription(ctx context.Context, client *http.Client, subUrl, userAgent string, maxRetries int) ([]byte, error) {
	return downloadSubscriptionVersion(ctx,client,subUrl,userAgent,maxRetries,LabSourceVersion{},nil)
}

func downloadSubscriptionVersion(ctx context.Context, client *http.Client, subUrl, userAgent string, maxRetries int, previous LabSourceVersion, version *LabSourceVersion) ([]byte,error){
	defer recordSourceTiming(ctx, SourceDownload, time.Now())
	if err := validateSourceTransport(ctx, subUrl); err != nil {
		return nil, err
	}
	retryInterval := config.GlobalConfig.SubUrlsRetryInterval
	if retryInterval == 0 {
		retryInterval = 1
	}
	limit := subscriptionByteLimit()
	var lastErr error

	for i := range maxRetries {
		if i > 0 {
			timer := time.NewTimer(time.Duration(retryInterval) * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, subUrl, nil)
		if err != nil {
			lastErr = err
			continue
		}

		if userAgent == "random" {
			req.Header.Set("User-Agent", convert.RandUserAgent())
		} else {
			req.Header.Set("User-Agent", userAgent)
		}

		if version!=nil && userAgent!="random" && previous.Hash!=""{
			if previous.ETag!=""{req.Header.Set("If-None-Match",previous.ETag)}
			if previous.LastModified!=""{req.Header.Set("If-Modified-Since",previous.LastModified)}
		}
		resp, err := client.Do(req)
		if err != nil {
			if errors.Is(err, errHTTPSourceDisabled) || errors.Is(err, errSourceRedirect) || errors.Is(err, errLabPrivate) {
				return nil, err
			}
			lastErr = err
			continue
		}
		sameURL:=resp.Request!=nil && resp.Request.URL.String()==req.URL.String()
		if resp.StatusCode==http.StatusNotModified && version!=nil && sameURL &&
			(req.Header.Get("If-None-Match")!=""||req.Header.Get("If-Modified-Since")!=""){
			resp.Body.Close()
			*version=previous
			if tag:=safeValidator(resp.Header.Get("ETag"));tag!=""{version.ETag=tag}
			if stamp:=safeValidator(resp.Header.Get("Last-Modified"));stamp!=""{version.LastModified=stamp}
			return nil,errSubscriptionNotModified
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			lastErr = subscriptionHTTPError(resp.StatusCode)
			// Missing or rate-limited sources are retried on a later cycle.
			if resp.StatusCode == 404 || resp.StatusCode == 410 || resp.StatusCode == 429 {
				return nil, lastErr
			}
			continue
		}

		if input,ok:=ctx.Value(streamKey{}).(*streamInput);ok && version!=nil && (resp.ContentLength<0 || resp.ContentLength>1<<20){
            body,e:=input.read(ctx,resp.Body,version)
            resp.Body.Close()
            return body,e
        }
        if resp.ContentLength > int64(limit) {
			resp.Body.Close()
			return nil, errSubscriptionTooLarge
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
		recordLabSourceBytes(ctx, len(body))
		resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("Read response: %w", err)
			continue
		}
		if len(body) > limit {
			return nil, errSubscriptionTooLarge
		}
		if version!=nil{
			*version=LabSourceVersion{}
			if sameURL && userAgent!="random" && !strings.Contains(resp.Header.Get("Vary"),"*"){
				version.ETag=safeValidator(resp.Header.Get("ETag"))
				version.LastModified=safeValidator(resp.Header.Get("Last-Modified"))
			}
		}
		return body, nil
	}

	return nil, fmt.Errorf("Failed after %d attempts: %w", maxRetries, lastErr)
}

func safeValidator(v string)string{
	if len(v)>2048||strings.ContainsAny(v,"\r\n\x00"){return ""}
	return v
}

// newMihomoDialer returns a DialContext that resolves via mihomo's global resolver
// (DoH when configured) then dials the resulting IP directly, avoiding the OS DNS path.
// dialTimeout is shared with the request-level timeout from SubUrlsTimeout.
func newMihomoDialer(dialTimeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		// If addr is already an IP, skip resolution.
		if ip := net.ParseIP(host); ip != nil {
			return d.DialContext(ctx, network, addr)
		}
		ips, err := resolver.LookupIP(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no ip for %s", host)
		}
		// Try each IP in turn, returning on the first successful connection.
		var dialErr error
		for _, ip := range ips {
			conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			dialErr = err
		}
		return nil, fmt.Errorf("dial %s: %w", host, dialErr)
	}
}
