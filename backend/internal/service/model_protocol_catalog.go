package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

// 上游模型目录中的协议能力。部分聚合平台在 {Chat Completions 基址}/models
// 的每个模型上给出 supported_endpoints，例如：
//
//	{"id":"deepseek/deepseek-v4-flash","supported_endpoints":["/chat/completions","/responses"]}
//	{"id":"claude-sonnet-4-6","supported_endpoints":["/messages"]}
//
// 按模型分流时据此判断模型是否支持入站协议：支持就同协议直通，省去一次协议转换
// （见 modelProtocolSet）。
//
// 缓存范围：所有目录均按账号身份和规范化 URL 隔离，包括官方默认地址；未持久化账号
// （account == nil || account.ID <= 0）按凭据指纹隔离，绝不共享 account=0。目录可能随
// Key、租户或请求头不同，鉴权失败的刷新退避也不能影响其他账号或同账号的其他地址
// （见 modelProtocolCatalogKey）。
//
// 刷新在后台进行：过期时继续使用旧目录并单飞后台刷新，失败保留旧目录与该键退避。
// 目录从未加载成功时，首批请求最多等待 modelProtocolCatalogFirstLoadWait，各请求
// 共用本轮刷新开始时的绝对截止时间，后加入者仅等剩余时间，并响应调用方 context
// 取消（取消立即释放等待但不取消后台刷新）。超时后同一轮刷新中的后续请求立即回落
// 内置规则，失败退避期内不再等待。
//
// 内存治理：目录条目受有界容量（modelProtocolCatalogMaxEntries）与空闲回收窗口
// （modelProtocolCatalogIdleTTL）约束；回收时跳过正在刷新的 entry，并优先保留仍处
// 失败退避期内的条目，确保单飞与退避语义不被破坏。

const (
	modelProtocolCatalogTTL           = 30 * time.Minute
	modelProtocolCatalogRetryBackoff  = 5 * time.Minute
	modelProtocolCatalogTimeout       = 15 * time.Second
	modelProtocolCatalogFirstLoadWait = 2 * time.Second
	modelProtocolCatalogMaxBodyBytes  = 2 << 20
	modelProtocolCatalogMaxEntries    = 512
	modelProtocolCatalogIdleTTL       = 2 * time.Hour
)

type modelProtocolCatalogEntry struct {
	// models 以小写模型 ID 为键，值为上游声明的协议（保持上游顺序）。
	models       map[string][]string
	fetchedAt    time.Time
	retryAt      time.Time
	lastAccessAt time.Time
	refreshing   bool
	// done 在进行中的刷新结束时关闭。
	done chan struct{}
	// firstLoadDeadline 是本轮冷启动刷新共享的绝对等待截止时间。
	firstLoadDeadline time.Time
}

type modelProtocolCatalog struct {
	mu      sync.Mutex
	entries map[string]*modelProtocolCatalogEntry
	// maxEntries 覆盖默认的 modelProtocolCatalogMaxEntries（<=0 使用默认值，供测试覆盖）。
	maxEntries int
}

// upstreamModelProtocols 是全进程共享的模型协议目录（按「账号身份 + 规范化 URL」隔离条目）。
var upstreamModelProtocols modelProtocolCatalog

func (c *modelProtocolCatalog) capacityLimit() int {
	if c.maxEntries > 0 {
		return c.maxEntries
	}
	return modelProtocolCatalogMaxEntries
}

// entryLocked 获取或创建 key 对应的条目；插入新键前先执行空闲回收与硬容量淘汰。
// 若所有现存条目均在 refreshing 导致无可淘汰项，返回 nil 以守住 maxEntries 硬上限。
func (c *modelProtocolCatalog) entryLocked(key string, now time.Time) *modelProtocolCatalogEntry {
	if c.entries == nil {
		c.entries = make(map[string]*modelProtocolCatalogEntry)
	}
	if entry := c.entries[key]; entry != nil {
		entry.lastAccessAt = now
		c.evictIdleLocked(now, key)
		return entry
	}
	if !c.ensureCapacityForInsertLocked(now) {
		return nil
	}
	entry := &modelProtocolCatalogEntry{lastAccessAt: now}
	c.entries[key] = entry
	return entry
}

// evictIdleLocked 清理超期空闲且不在刷新、不在失败退避期内的条目。
func (c *modelProtocolCatalog) evictIdleLocked(now time.Time, keepKey string) {
	for key, entry := range c.entries {
		if key == keepKey || entry.refreshing || now.Before(entry.retryAt) {
			continue
		}
		if !entry.lastAccessAt.IsZero() && now.Sub(entry.lastAccessAt) >= modelProtocolCatalogIdleTTL {
			delete(c.entries, key)
		}
	}
}

// ensureCapacityForInsertLocked 在插入新键前确保 len(c.entries) < capacityLimit()：
// 先做空闲回收，再按 LRU 优先淘汰非退避条目、其次淘汰最旧退避条目，始终跳过 refreshing 条目。
// 若所有条目均处于 refreshing 导致无法腾出槽位，返回 false，调用方不得突破硬上限。
func (c *modelProtocolCatalog) ensureCapacityForInsertLocked(now time.Time) bool {
	c.evictIdleLocked(now, "")
	limit := c.capacityLimit()
	for len(c.entries) >= limit {
		evictKey := ""
		var evictTime time.Time
		for _, allowBackoff := range []bool{false, true} {
			for key, entry := range c.entries {
				if entry.refreshing {
					continue
				}
				if !allowBackoff && now.Before(entry.retryAt) {
					continue
				}
				if evictKey == "" || entry.lastAccessAt.Before(evictTime) {
					evictKey = key
					evictTime = entry.lastAccessAt
				}
			}
			if evictKey != "" {
				break
			}
		}
		if evictKey == "" {
			return false
		}
		delete(c.entries, evictKey)
	}
	return true
}

// lookup 返回 key 目录中 model 支持的协议；目录尚未就绪、缓存已满且全员刷新中或模型
// 不在目录中时返回 nil（平滑回退默认路由，绝不突破硬容量上限）。
// 目录缺失或过期、且不在刷新中也不在失败退避期时，异步调用 refresh（由其调用 store）；
// 目录从未加载成功且刷新进行中时，只等待本轮冷启动窗口的剩余时间。
func (c *modelProtocolCatalog) lookup(ctx context.Context, key, model string, now time.Time, refresh func()) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entryLocked(key, now)
	if entry == nil {
		return nil
	}
	stale := entry.models == nil || now.Sub(entry.fetchedAt) >= modelProtocolCatalogTTL
	if stale && !entry.refreshing && !now.Before(entry.retryAt) && refresh != nil {
		entry.refreshing = true
		entry.done = make(chan struct{})
		if entry.models == nil {
			entry.firstLoadDeadline = now.Add(modelProtocolCatalogFirstLoadWait)
		}
		go refresh()
	}
	if entry.models == nil && entry.refreshing && now.Before(entry.firstLoadDeadline) {
		done := entry.done
		deadline := entry.firstLoadDeadline
		c.mu.Unlock()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-done:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
		c.mu.Lock()
	}
	if entry.models == nil || ctx.Err() != nil {
		return nil
	}
	return entry.models[strings.ToLower(strings.TrimSpace(model))]
}

// store 写入一次刷新的结果；失败时保留旧目录并进入该键的退避期。
func (c *modelProtocolCatalog) store(key string, models map[string][]string, err error, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entryLocked(key, now)
	if entry == nil {
		return
	}
	entry.refreshing = false
	if entry.done != nil {
		close(entry.done)
		entry.done = nil
	}
	if err != nil {
		entry.retryAt = now.Add(modelProtocolCatalogRetryBackoff)
		return
	}
	entry.models = models
	entry.fetchedAt = now
	entry.retryAt = time.Time{}
}

// modelEndpointProtocol 把 supported_endpoints 中的端点路径映射为上游协议。
func modelEndpointProtocol(endpoint string) string {
	endpoint = strings.ToLower(strings.TrimRight(strings.TrimSpace(endpoint), "/"))
	switch {
	case strings.HasSuffix(endpoint, "/chat/completions"):
		return APIProtocolChatCompletions
	case strings.HasSuffix(endpoint, "/responses"):
		return APIProtocolResponses
	case strings.HasSuffix(endpoint, "/messages"):
		return APIProtocolAnthropic
	default:
		return ""
	}
}

// parseModelProtocolCatalog 解析 /models 响应；没有任何模型带可识别的 supported_endpoints
// 时返回错误（上游不提供该字段，或是中转站的普通 /models）。
func parseModelProtocolCatalog(body []byte) (map[string][]string, error) {
	entries, err := extractUpstreamModelRawEntries(body)
	if err != nil {
		return nil, err
	}
	models := make(map[string][]string)
	for _, raw := range entries {
		id := strings.ToLower(strings.TrimSpace(gjson.GetBytes(raw, "id").String()))
		if id == "" {
			continue
		}
		var protocols []string
		for _, endpoint := range gjson.GetBytes(raw, "supported_endpoints").Array() {
			protocol := modelEndpointProtocol(endpoint.String())
			if protocol != "" && !slices.Contains(protocols, protocol) {
				protocols = append(protocols, protocol)
			}
		}
		if len(protocols) > 0 {
			models[id] = protocols
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("model list has no supported_endpoints")
	}
	return models, nil
}

// modelCatalogProtocols 返回上游模型目录中 model 支持的协议；平台不提供目录、账号固定了
// 上游协议或目录尚未就绪时返回 nil。
func (s *OpenAIGatewayService) modelCatalogProtocols(ctx context.Context, account *Account, model string) []string {
	if s == nil || s.httpUpstream == nil || strings.TrimSpace(model) == "" || !account.routesByModel() {
		return nil
	}
	if profile := account.providerProfile(); profile == nil || !profile.ModelCatalog {
		return nil
	}
	if account.GetAPIProtocol() != APIProtocolAdaptive {
		return nil
	}
	base := strings.TrimSpace(account.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	if base == "" {
		return nil
	}
	targetURL := buildOpenAIModelsURL(base)
	key := modelProtocolCatalogKey(account, targetURL)
	headers := modelProtocolCatalogHeaders(account, targetURL)
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	accountID, concurrency := account.ID, account.Concurrency
	return upstreamModelProtocols.lookup(ctx, key, model, time.Now(), func() {
		refreshCtx, cancel := context.WithTimeout(context.Background(), modelProtocolCatalogTimeout)
		defer cancel()
		models, err := s.fetchModelProtocolCatalog(refreshCtx, targetURL, headers, proxyURL, accountID, concurrency)
		if err != nil {
			slog.Warn("model_protocol_catalog_refresh_failed", "account_id", accountID, "url", targetURL, "error", err)
		} else {
			slog.Info("model_protocol_catalog_refreshed", "account_id", accountID, "url", targetURL, "models", len(models))
		}
		upstreamModelProtocols.store(key, models, err, time.Now())
	})
}

// normalizeModelProtocolCatalogURL 规范化目录请求 URL（小写 scheme/host、去除默认端口与尾斜杠），
// 保证同一上游地址的等价写法命中同一隔离键，不同地址严格分离。
func normalizeModelProtocolCatalogURL(rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return trimmed
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port != "" && ((parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80")) {
		port = ""
	}
	if port != "" {
		if strings.Contains(host, ":") {
			parsed.Host = "[" + host + "]:" + port
		} else {
			parsed.Host = host + ":" + port
		}
	} else {
		if strings.Contains(host, ":") {
			parsed.Host = "[" + host + "]"
		} else {
			parsed.Host = host
		}
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.Fragment = ""
	return parsed.String()
}

// ephemeralAccountCatalogFingerprint 为未持久化账号（ID <= 0）计算确定性凭据指纹，
// 确保不同未保存凭据/请求头/代理不会共享 account=0 的目录缓存与失败退避。
func ephemeralAccountCatalogFingerprint(account *Account) string {
	if account == nil {
		return "nil"
	}
	h := sha256.New()
	writePart := func(label, value string) {
		_, _ = io.WriteString(h, label)
		_, _ = io.WriteString(h, "=")
		_, _ = io.WriteString(h, value)
		_, _ = io.WriteString(h, "\x00")
	}
	writePart("platform", account.Platform)
	writePart("mode", account.providerAccountMode())
	writePart("key", account.GetOpenAIProtocolAPIKey())
	if account.ProxyID != nil && account.Proxy != nil {
		writePart("proxy", account.Proxy.URL())
	}
	overrides := account.GetHeaderOverrides()
	if len(overrides) > 0 {
		names := make([]string, 0, len(overrides))
		for name := range overrides {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			writePart("hdr:"+name, overrides[name])
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// modelProtocolCatalogKey 按「账号身份 + 规范化 URL」隔离目录及刷新退避，
// 绝不按协议共享，避免一个账号的目录或鉴权失败影响同地址的其他账号，
// 也避免同账号在不同地址间互相污染；未持久化账号（ID <= 0）按凭据指纹隔离。
func modelProtocolCatalogKey(account *Account, rawURL string) string {
	normalized := normalizeModelProtocolCatalogURL(rawURL)
	if account != nil && account.ID > 0 {
		return fmt.Sprintf("%s#account=%d", normalized, account.ID)
	}
	return fmt.Sprintf("%s#ephemeral=%s", normalized, ephemeralAccountCatalogFingerprint(account))
}

// applyMultiProtocolCatalogUserAgent 为有官方 UA 约定的多协议目录端点写入默认 UA。
// 调用方会在之后应用账号请求头覆写，账号覆写始终拥有最终决定权。
func applyMultiProtocolCatalogUserAgent(account *Account, targetURL string, headers http.Header) {
	if headers == nil {
		return
	}
	applyOpenCodeUpstreamUserAgent(account, targetURL, headers)
	if !isOfficialCommandCodeHost(targetURL) {
		return
	}
	userAgent := strings.TrimSpace(CodexCanonicalUserAgent())
	if userAgent == "" {
		return
	}
	for key := range headers {
		if strings.EqualFold(key, "User-Agent") {
			delete(headers, key)
		}
	}
	headers.Set("User-Agent", userAgent)
}

// modelProtocolCatalogHeaders 构造目录请求头，账号请求头覆写始终优先于默认头。
// 在请求时构造，后台刷新不再读取账号对象。
func modelProtocolCatalogHeaders(account *Account, targetURL string) http.Header {
	headers := http.Header{}
	headers.Set("Accept", "application/json")
	if apiKey := strings.TrimSpace(account.GetOpenAIProtocolAPIKey()); apiKey != "" {
		headers.Set("Authorization", "Bearer "+apiKey)
	}
	applyMultiProtocolCatalogUserAgent(account, targetURL, headers)
	account.ApplyHeaderOverrides(headers)
	return headers
}

func (s *OpenAIGatewayService) fetchModelProtocolCatalog(ctx context.Context, targetURL string, headers http.Header, proxyURL string, accountID int64, concurrency int) (map[string][]string, error) {
	validatedURL, err := s.validateUpstreamBaseURL(targetURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, validatedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header = headers.Clone()
	resp, err := s.httpUpstream.Do(req, proxyURL, accountID, max(concurrency, 1))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("model list returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, modelProtocolCatalogMaxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > modelProtocolCatalogMaxBodyBytes {
		return nil, fmt.Errorf("model list exceeds %d bytes", modelProtocolCatalogMaxBodyBytes)
	}
	return parseModelProtocolCatalog(body)
}

// lookupCached 仅读取已缓存的模型协议，不触发网络刷新也不阻塞等待。
func (c *modelProtocolCatalog) lookupCached(key, model string, now time.Time) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, false
	}
	entry := c.entries[key]
	if entry == nil || entry.models == nil {
		return nil, false
	}
	entry.lastAccessAt = now
	return entry.models[strings.ToLower(strings.TrimSpace(model))], true
}

// cachedModelIDs 仅读取已缓存目录中的模型 ID（升序），不触发网络刷新也不阻塞等待。
func (c *modelProtocolCatalog) cachedModelIDs(key string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil
	}
	entry := c.entries[key]
	if entry == nil || len(entry.models) == 0 {
		return nil
	}
	ids := make([]string, 0, len(entry.models))
	for id := range entry.models {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			ids = append(ids, trimmed)
		}
	}
	sort.Strings(ids)
	return ids
}

// cachedCatalogModelIDsForAccount 读取该账号已缓存的上游协议目录模型 ID（零网络调用）。
func cachedCatalogModelIDsForAccount(account *Account) []string {
	if account == nil {
		return nil
	}
	profile := account.providerProfile()
	if profile == nil || !profile.ModelCatalog {
		return nil
	}
	base := strings.TrimSpace(account.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	if base == "" {
		return nil
	}
	return upstreamModelProtocols.cachedModelIDs(modelProtocolCatalogKey(account, buildOpenAIModelsURL(base)))
}

// resolveUpstreamProtocolFor 是网关入口使用的 resolveUpstreamProtocol：按模型分流且平台
// 提供模型目录时，带上目录中该模型支持的协议；若账号 protocol_rules 已命中该模型则跳过目录请求。
func (s *OpenAIGatewayService) resolveUpstreamProtocolFor(ctx context.Context, account *Account, inbound, model string) string {
	if account != nil && account.routesByModel() {
		if rules, configured, err := account.parseConfiguredProtocolRules(); configured && err == nil {
			if _, matched := matchProtocolRuleSet(model, rules); matched {
				return resolveUpstreamProtocol(account, inbound, model, nil)
			}
		}
	}
	return resolveUpstreamProtocol(account, inbound, model, s.modelCatalogProtocols(ctx, account, model))
}

const coldCatalogPreviousResponseIDMessage = "previous_response_id is not supported when model protocol catalog is uninitialized; send the complete conversation in input or configure api_protocol/protocol_rules explicitly"

// resolveUpstreamProtocolForRequest 在 resolveUpstreamProtocolFor 基础上保护携带
// previous_response_id 的请求：当需要依赖模型目录判定且缓存未命中（冷缓存）时，
// 只要账号未显式固定 api_protocol=responses 且未显式命中 protocol_rules，
// 严禁发起冷启动 /models 网络探测并直接拒绝，确保严格 0 次上游调用。
func (s *OpenAIGatewayService) resolveUpstreamProtocolForRequest(ctx context.Context, account *Account, inbound, model string, body []byte) (string, error) {
	if strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) == "" || account == nil || !account.routesByModel() {
		return s.resolveUpstreamProtocolFor(ctx, account, inbound, model), nil
	}
	if !account.providerSupportsProtocol(APIProtocolResponses) {
		return resolveUpstreamProtocol(account, inbound, model, nil), nil
	}
	if account.GetAPIProtocol() != APIProtocolAdaptive {
		return resolveUpstreamProtocol(account, inbound, model, nil), nil
	}
	if rules, configured, err := account.parseConfiguredProtocolRules(); configured && err == nil {
		if _, matched := matchProtocolRuleSet(model, rules); matched {
			return resolveUpstreamProtocol(account, inbound, model, nil), nil
		}
	}
	if profile := account.providerProfile(); profile != nil && profile.ModelCatalog {
		base := strings.TrimSpace(account.GetCNProtocolBaseURL(APIProtocolChatCompletions))
		if base != "" {
			key := modelProtocolCatalogKey(account, buildOpenAIModelsURL(base))
			if cached, ok := upstreamModelProtocols.lookupCached(key, model, time.Now()); ok {
				return resolveUpstreamProtocol(account, inbound, model, cached), nil
			}
		}
		// 冷缓存且无显式固定 api_protocol=responses 或 protocol_rules 命中：
		// 严禁回落联网拉取 /models；静态为 Anthropic 仍交由原生桥拒绝，其余直接拒绝以保证 0 次上游调用。
		if staticProto := resolveUpstreamProtocol(account, inbound, model, nil); staticProto == APIProtocolAnthropic {
			return staticProto, nil
		}
		return "", errors.New(coldCatalogPreviousResponseIDMessage)
	}
	return resolveUpstreamProtocol(account, inbound, model, nil), nil
}
