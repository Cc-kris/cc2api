package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/platform/liveattestation"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/cespare/xxhash/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	// ChatGPT internal API for OAuth accounts
	chatgptCodexURL = "https://chatgpt.com/backend-api/codex/responses"
	// OpenAI Platform API for API Key accounts (fallback)
	openaiPlatformAPIURL            = "https://api.openai.com/v1/responses"
	openaiPlatformAPIInputTokensURL = "https://api.openai.com/v1/responses/input_tokens"
	openaiStickySessionTTL          = time.Hour // 粘性会话TTL
	// 与真实 Codex CLI 的 User-Agent 结构对齐：
	// {originator}/{version} ({OS} {OS_version}; {arch}) {terminal}
	// 该后缀是 UA 形态的唯一定义处，buildCodexCLIUserAgent 按运行时版本号复用它。
	codexCLIUserAgentSuffix = " (Ubuntu 22.4.0; x86_64) xterm-256color"
	// codexCLIUserAgent 是编译期兜底 UA；运行时优先使用由后台设置拼出的规范 UA。
	// 版本段必须来自 codexCLIVersion：UA 与 version 头是同一个版本声明的两个出口。
	codexCLIUserAgent = openai.CodexDefaultOriginator + "/" + codexCLIVersion + codexCLIUserAgentSuffix
	// codex_cli_only 拒绝时单个请求头日志长度上限（字符）
	codexCLIOnlyHeaderValueMaxBytes = 256

	// OpenAIParsedRequestBodyKey 缓存 handler 侧已解析的请求体，避免重复解析。
	OpenAIParsedRequestBodyKey = "openai_parsed_request_body"
	// OpenAI WS Mode 失败后的重连次数上限（不含首次尝试）。
	// 与 Codex 客户端保持一致：失败后最多重连 5 次。
	openAIWSReconnectRetryLimit = 5
	// OpenAI WS Mode 重连退避默认值（可由配置覆盖）。
	openAIWSRetryBackoffInitialDefault = 120 * time.Millisecond
	openAIWSRetryBackoffMaxDefault     = 2 * time.Second
	openAIWSRetryJitterRatioDefault    = 0.2
	openAICompactSessionSeedKey        = "openai_compact_session_seed"
	// codexCLIVersion 是网关对上游声明的 Codex 客户端内置基线版本（上游 8e92c892b 为 0.146.0），
	// 同时供 codexCLIUserAgent 与 version 头使用。
	codexCLIVersion = "0.146.0"
	// Codex 限额快照仅用于后台展示/诊断，不需要每个成功请求都立即落库。
	openAICodexSnapshotPersistMinInterval = 30 * time.Second
)

// OpenAI allowed headers whitelist (for non-passthrough).
var openaiAllowedHeaders = map[string]bool{
	"accept-language":       true,
	"content-type":          true,
	"conversation_id":       true,
	"user-agent":            true,
	"originator":            true,
	"session_id":            true,
	"x-codex-beta-features": true,
	"x-codex-turn-state":    true,
	"x-codex-turn-metadata": true,
	responsesLiteHeaderKey:  true,
}

// OpenAI passthrough allowed headers whitelist.
// 透传模式下仅放行这些低风险请求头，避免将非标准/环境噪声头传给上游触发风控。
var openaiPassthroughAllowedHeaders = map[string]bool{
	"accept":                true,
	"accept-language":       true,
	"content-type":          true,
	"conversation_id":       true,
	"openai-beta":           true,
	"user-agent":            true,
	"originator":            true,
	"session_id":            true,
	"x-codex-beta-features": true,
	"x-codex-turn-state":    true,
	"x-codex-turn-metadata": true,
	responsesLiteHeaderKey:  true,
}

// codex_cli_only 拒绝时记录的请求头白名单（仅用于诊断日志，不参与上游透传）
var codexCLIOnlyDebugHeaderWhitelist = []string{
	"User-Agent",
	"Content-Type",
	"Accept",
	"Accept-Language",
	"OpenAI-Beta",
	"Originator",
	"Session_ID",
	"Conversation_ID",
	"X-Request-ID",
	"X-Client-Request-ID",
	"X-Forwarded-For",
	"X-Real-IP",
}

// OpenAICodexUsageSnapshot represents Codex API usage limits from response headers
type OpenAICodexUsageSnapshot struct {
	PrimaryUsedPercent          *float64 `json:"primary_used_percent,omitempty"`
	PrimaryResetAfterSeconds    *int     `json:"primary_reset_after_seconds,omitempty"`
	PrimaryWindowMinutes        *int     `json:"primary_window_minutes,omitempty"`
	SecondaryUsedPercent        *float64 `json:"secondary_used_percent,omitempty"`
	SecondaryResetAfterSeconds  *int     `json:"secondary_reset_after_seconds,omitempty"`
	SecondaryWindowMinutes      *int     `json:"secondary_window_minutes,omitempty"`
	PrimaryOverSecondaryPercent *float64 `json:"primary_over_secondary_percent,omitempty"`
	UpdatedAt                   string   `json:"updated_at,omitempty"`
}

// NormalizedCodexLimits contains normalized 5h/7d rate limit data
type NormalizedCodexLimits struct {
	Used5hPercent   *float64
	Reset5hSeconds  *int
	Window5hMinutes *int
	Used7dPercent   *float64
	Reset7dSeconds  *int
	Window7dMinutes *int
}

// Normalize converts primary/secondary fields to canonical 5h/7d fields.
// Strategy: Compare window_minutes to determine which is 5h vs 7d.
// Returns nil if snapshot is nil or has no useful data.
func (s *OpenAICodexUsageSnapshot) Normalize() *NormalizedCodexLimits {
	if s == nil {
		return nil
	}

	result := &NormalizedCodexLimits{}

	primaryMins := 0
	secondaryMins := 0
	hasPrimaryWindow := false
	hasSecondaryWindow := false

	if s.PrimaryWindowMinutes != nil {
		primaryMins = *s.PrimaryWindowMinutes
		hasPrimaryWindow = true
	}
	if s.SecondaryWindowMinutes != nil {
		secondaryMins = *s.SecondaryWindowMinutes
		hasSecondaryWindow = true
	}

	// Determine mapping based on window_minutes
	use5hFromPrimary := false
	use7dFromPrimary := false

	if hasPrimaryWindow && hasSecondaryWindow {
		// Both known: smaller window is 5h, larger is 7d
		if primaryMins < secondaryMins {
			use5hFromPrimary = true
		} else {
			use7dFromPrimary = true
		}
	} else if hasPrimaryWindow {
		// Only primary known: classify by threshold (<=360 min = 6h -> 5h window)
		if primaryMins <= 360 {
			use5hFromPrimary = true
		} else {
			use7dFromPrimary = true
		}
	} else if hasSecondaryWindow {
		// Only secondary known: classify by threshold
		if secondaryMins <= 360 {
			// 5h from secondary, so primary (if any data) is 7d
			use7dFromPrimary = true
		} else {
			// 7d from secondary, so primary (if any data) is 5h
			use5hFromPrimary = true
		}
	} else {
		// No window_minutes: fall back to legacy assumption (primary=7d, secondary=5h)
		use7dFromPrimary = true
	}

	// Assign values
	if use5hFromPrimary {
		result.Used5hPercent = s.PrimaryUsedPercent
		result.Reset5hSeconds = s.PrimaryResetAfterSeconds
		result.Window5hMinutes = s.PrimaryWindowMinutes
		result.Used7dPercent = s.SecondaryUsedPercent
		result.Reset7dSeconds = s.SecondaryResetAfterSeconds
		result.Window7dMinutes = s.SecondaryWindowMinutes
	} else if use7dFromPrimary {
		result.Used7dPercent = s.PrimaryUsedPercent
		result.Reset7dSeconds = s.PrimaryResetAfterSeconds
		result.Window7dMinutes = s.PrimaryWindowMinutes
		result.Used5hPercent = s.SecondaryUsedPercent
		result.Reset5hSeconds = s.SecondaryResetAfterSeconds
		result.Window5hMinutes = s.SecondaryWindowMinutes
	}

	return result
}

func (s *OpenAIGatewayService) SetSemanticCacheWriter(writer *SemanticCacheAsyncWriter) {
	s.semanticCacheWriter = writer
}

func (s *OpenAIGatewayService) EnqueueSemanticCacheWrite(req SemanticCacheWriteRequest) bool {
	if s == nil || s.semanticCacheWriter == nil {
		return false
	}
	return s.semanticCacheWriter.Enqueue(req)
}

func (s *OpenAIGatewayService) ProbeSemanticCacheCandidate(ctx context.Context, req SemanticCacheLookupRequest) *SemanticCacheLookupResult {
	if s == nil || s.semanticCacheWriter == nil {
		return nil
	}
	return s.semanticCacheWriter.Probe(ctx, req)
}

// OpenAIUsage represents OpenAI API response usage
type OpenAIUsage struct {
	InputTokens              int `json:"input_tokens"`
	ImageInputTokens         int `json:"image_input_tokens,omitempty"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	ImageOutputTokens        int `json:"image_output_tokens,omitempty"`
	ImageCacheReadTokens     int `json:"image_cache_read_tokens,omitempty"`
	// ResponseServiceTier is the processing tier declared by the response body or
	// terminal event ("priority" / "default" / "flex" / "scale"); "" when absent.
	ResponseServiceTier string `json:"-"`
}

// hasObservedTokens 报告 OpenAI 流式过程中是否已观测到任何上游计量的 token。
func (u *OpenAIUsage) hasObservedTokens() bool {
	if u == nil {
		return false
	}
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.CacheCreationInputTokens > 0 ||
		u.CacheReadInputTokens > 0 || u.ImageInputTokens > 0 || u.ImageOutputTokens > 0 ||
		u.ImageCacheReadTokens > 0
}

// HasObservedBillableUsage reports whether the forward result observed any
// billable token, image, or auxiliary usage (e.g. before a mid-stream read or
// truncation error).
func (r *OpenAIForwardResult) HasObservedBillableUsage() bool {
	if r == nil {
		return false
	}
	return r.Usage.hasObservedTokens() || r.ImageCount > 0 || len(r.AuxiliaryUsages) > 0
}

// claudeUsageFromOpenAIUsage 把 OpenAI 用量换算成 Claude 口径（input 不含缓存读），
// 与 RecordUsage 里 actualInputTokens 的口径一致，用于财务上游尝试记录。
func claudeUsageFromOpenAIUsage(u *OpenAIUsage) *ClaudeUsage {
	if u == nil {
		return nil
	}
	input := u.InputTokens - u.CacheReadInputTokens
	if input < 0 {
		input = 0
	}
	return &ClaudeUsage{
		InputTokens:              input,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
		ImageOutputTokens:        u.ImageOutputTokens,
	}
}

// attachObservedOpenAIUsage 把 OpenAI Responses 续写中断时的已观测用量挂到错误上（无观测 token 时不挂）。
func attachObservedOpenAIUsage(foErr *UpstreamFailoverError, usage *OpenAIUsage, model, upstreamModel string) {
	if foErr == nil || !usage.hasObservedTokens() {
		return
	}
	snapshot := *usage
	foErr.ObservedOpenAIUsage = &snapshot
	foErr.ObservedUsage = claudeUsageFromOpenAIUsage(&snapshot)
	foErr.ObservedModel = model
	foErr.ObservedUpstreamModel = upstreamModel
}

// ObservedOpenAIForwardResult 把 OpenAI Responses 续写中断错误上的已观测用量构造成 OpenAIForwardResult，
// 仅供 handler 在「续写耗尽且已向客户端输出过内容」时按最后一个有用量的尝试收费。
func (e *UpstreamFailoverError) ObservedOpenAIForwardResult() *OpenAIForwardResult {
	if e == nil || !e.ObservedOpenAIUsage.hasObservedTokens() {
		return nil
	}
	model := strings.TrimSpace(e.ObservedModel)
	upstreamModel := strings.TrimSpace(e.ObservedUpstreamModel)
	if model == "" {
		model = upstreamModel
	}
	return &OpenAIForwardResult{
		Usage:         *e.ObservedOpenAIUsage,
		Model:         model,
		UpstreamModel: upstreamModel,
		Stream:        true,
	}
}

type OpenAIAuxiliaryUsage struct {
	Model string
	Usage OpenAIUsage
}

const actualOpenAIUpstreamEndpointKey = "actual_openai_upstream_endpoint"

func SetActualOpenAIUpstreamEndpoint(c *gin.Context, endpoint string) {
	if c != nil && strings.TrimSpace(endpoint) != "" {
		c.Set(actualOpenAIUpstreamEndpointKey, strings.TrimSpace(endpoint))
	}
}

func GetActualOpenAIUpstreamEndpoint(c *gin.Context) string {
	if c == nil {
		return ""
	}
	value, exists := c.Get(actualOpenAIUpstreamEndpointKey)
	if !exists {
		return ""
	}
	endpoint, _ := value.(string)
	return strings.TrimSpace(endpoint)
}

// ClearActualOpenAIUpstreamEndpoint drops the endpoint recorded by a previous
// forwarding attempt. The handler reuses one Gin context across account
// failover attempts, so every attempt must start with no leftover value.
func ClearActualOpenAIUpstreamEndpoint(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(actualOpenAIUpstreamEndpointKey, "")
}

// OpenAIForwardResult represents the result of forwarding
type OpenAIForwardResult struct {
	GrokNativeSearchCount int
	RequestID             string
	// ForcedBillingRequestID 是入口在服务端生成/绑定的结算事件 ID（如 web_search:<uuid>）。
	// 用量任务以独立 context 执行，请求 context 不可用，因此由 handler 在提交前带上；
	// 记账时优先于 client/local context 与普通上游 ID（V06-T33 AC95）。
	ForcedBillingRequestID string
	ResponseID             string
	Usage                  OpenAIUsage
	RequestStartedAt       time.Time // Per-turn start time for WebSocket channel pricing.
	Model                  string    // 原始模型（用于响应和日志显示）
	// BillingModel is the model used for cost calculation.
	// When non-empty, CalculateCost uses this instead of Model.
	// This is set by the Anthropic Messages conversion path where
	// the mapped upstream model differs from the client-facing model.
	BillingModel string
	// UpstreamModel is the actual model sent to the upstream provider after mapping.
	// Empty when no mapping was applied (requested model was used as-is).
	UpstreamModel    string
	UpstreamEndpoint string
	// UpstreamResponseModel is captured from the raw successful upstream
	// response before any client-facing rewrite or protocol conversion.
	UpstreamResponseModel         string
	UpstreamResponseModelConflict bool
	// ServiceTier records the OpenAI Responses API service tier requested by the
	// client, e.g. "priority" / "flex". Nil means the request did not specify a
	// recognized tier. Usage recording lowers it to UpstreamResponseServiceTier
	// when the upstream reports a cheaper tier (see ResolveBillingServiceTier).
	ServiceTier *string
	// UpstreamResponseServiceTier is the tier the upstream reports having used;
	// "" when not declared. When empty, RecordUsage falls back to the tier
	// observed while parsing usage (Usage.ResponseServiceTier).
	UpstreamResponseServiceTier string
	// ReasoningEffort is extracted from request body (reasoning.effort) or derived from model suffix.
	// Stored for usage records display; nil means not provided / not applicable.
	ReasoningEffort        *string
	Stream                 bool
	OpenAIWSMode           bool
	ClientDisconnect       bool
	UpstreamTerminalEvent  string
	UpstreamBillingPayload []byte
	ResponseHeaders        http.Header
	// V03-R11 用量审计（只读，不参与计费）
	RequestedReasoningEffort *string
	// UpstreamHeaders 是直接上游的响应头快照，记账时按账户配置解析 upstream_request_id；WS 轮次为空。
	UpstreamHeaders       http.Header
	Duration              time.Duration
	FirstTokenMs          *int
	ImageCount            int
	ImageEndpoint         bool // Dedicated image endpoint; per-image billing applies only to this path.
	DuplicateSuppressed   bool
	ImageSize             string
	ImageInputSize        string
	ImageOutputSize       string
	ImageOutputSizes      []string
	ImageSizeSource       string
	ImageSizeBreakdown    map[string]int
	VideoCount            int
	VideoResolution       string
	VideoDurationSeconds  int
	WebSearchCalls        int
	AudioUsage            *AudioUsage
	AuxiliaryUsages       []OpenAIAuxiliaryUsage
	GrokMediaResponseBody []byte
	GrokMediaStatusCode   int
	GrokMediaBuffered     bool
	grokVideoCompletedAt  time.Time

	wsReplayInput       []json.RawMessage
	wsReplayInputExists bool
}

// SucceededForScheduling reports whether the forward attempt reached a genuine
// validated completion so model-scoped transient failure streaks are only
// cleared on true success (V12-R107).
//
// - nil result or ClientDisconnect always returns false.
// - Streamed attempts (Stream || OpenAIWSMode) use positive completion semantics:
//   only validated completion terminals (response.completed, response.done,
//   [DONE], valid non-error Chat finish_reason, Anthropic message_stop, or
//   image *.completed) return true; empty/unknown/failed/incomplete/cancelled
//   terminals return false.
// - Non-streaming genuine HTTP 2xx completions (with !ClientDisconnect) return
//   true unless an explicit non-success terminal event was recorded.
func (r *OpenAIForwardResult) SucceededForScheduling() bool {
	if r == nil || r.ClientDisconnect {
		return false
	}
	terminal := strings.ToLower(strings.TrimSpace(r.UpstreamTerminalEvent))
	if r.Stream || r.OpenAIWSMode {
		return isOpenAISchedulerSuccessTerminalEvent(terminal)
	}
	if terminal == "" {
		return true
	}
	return isOpenAISchedulerSuccessTerminalEvent(terminal)
}

func isOpenAISchedulerSuccessTerminalEvent(terminal string) bool {
	switch terminal {
	case "response.completed",
		"response.done",
		"[done]",
		"message_stop",
		"image_generation.completed",
		"image_edit.completed",
		"stop",
		"length",
		"tool_calls",
		"function_call",
		"content_filter",
		"finish_reason:stop",
		"finish_reason:length",
		"finish_reason:tool_calls",
		"finish_reason:function_call",
		"finish_reason:content_filter":
		return true
	default:
		return false
	}
}

type OpenAIWSRetryMetricsSnapshot struct {
	RetryAttemptsTotal            int64 `json:"retry_attempts_total"`
	RetryBackoffMsTotal           int64 `json:"retry_backoff_ms_total"`
	RetryExhaustedTotal           int64 `json:"retry_exhausted_total"`
	NonRetryableFastFallbackTotal int64 `json:"non_retryable_fast_fallback_total"`
}

type OpenAICompatibilityFallbackMetricsSnapshot struct {
	SessionHashLegacyReadFallbackTotal int64   `json:"session_hash_legacy_read_fallback_total"`
	SessionHashLegacyReadFallbackHit   int64   `json:"session_hash_legacy_read_fallback_hit"`
	SessionHashLegacyDualWriteTotal    int64   `json:"session_hash_legacy_dual_write_total"`
	SessionHashLegacyReadHitRate       float64 `json:"session_hash_legacy_read_hit_rate"`

	MetadataLegacyFallbackIsMaxTokensOneHaikuTotal int64 `json:"metadata_legacy_fallback_is_max_tokens_one_haiku_total"`
	MetadataLegacyFallbackThinkingEnabledTotal     int64 `json:"metadata_legacy_fallback_thinking_enabled_total"`
	MetadataLegacyFallbackPrefetchedStickyAccount  int64 `json:"metadata_legacy_fallback_prefetched_sticky_account_total"`
	MetadataLegacyFallbackPrefetchedStickyGroup    int64 `json:"metadata_legacy_fallback_prefetched_sticky_group_total"`
	MetadataLegacyFallbackSingleAccountRetryTotal  int64 `json:"metadata_legacy_fallback_single_account_retry_total"`
	MetadataLegacyFallbackAccountSwitchCountTotal  int64 `json:"metadata_legacy_fallback_account_switch_count_total"`
	MetadataLegacyFallbackTotal                    int64 `json:"metadata_legacy_fallback_total"`
}

type openAIWSRetryMetrics struct {
	retryAttempts            atomic.Int64
	retryBackoffMs           atomic.Int64
	retryExhausted           atomic.Int64
	nonRetryableFastFallback atomic.Int64
}

type accountWriteThrottle struct {
	minInterval time.Duration
	mu          sync.Mutex
	lastByID    map[int64]time.Time
}

func newAccountWriteThrottle(minInterval time.Duration) *accountWriteThrottle {
	return &accountWriteThrottle{
		minInterval: minInterval,
		lastByID:    make(map[int64]time.Time),
	}
}

func (t *accountWriteThrottle) Allow(id int64, now time.Time) bool {
	if t == nil || id <= 0 || t.minInterval <= 0 {
		return true
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	if last, ok := t.lastByID[id]; ok && now.Sub(last) < t.minInterval {
		return false
	}
	t.lastByID[id] = now

	if len(t.lastByID) > 4096 {
		cutoff := now.Add(-4 * t.minInterval)
		for accountID, writtenAt := range t.lastByID {
			if writtenAt.Before(cutoff) {
				delete(t.lastByID, accountID)
			}
		}
	}

	return true
}

var defaultOpenAICodexSnapshotPersistThrottle = newAccountWriteThrottle(openAICodexSnapshotPersistMinInterval)

// ErrNoAvailableCompactAccounts indicates the request needs /responses/compact
// support but no compatible account is available.
var ErrNoAvailableCompactAccounts = errors.New("no available OpenAI accounts support /responses/compact")

// OpenAIGatewayService handles OpenAI API gateway operations
type OpenAIGatewayService struct {
	grokFreeQuota         grokFreeQuotaGate
	accountRepo           AccountRepository
	compositeResolver     *CompositeRouteResolver
	usageLogRepo          UsageLogRepository
	usageBillingRepo      UsageBillingRepository
	userRepo              UserRepository
	userSubRepo           UserSubscriptionRepository
	cache                 GatewayCache
	cfg                   *config.Config
	codexDetector         CodexClientRestrictionDetector
	schedulerSnapshot     *SchedulerSnapshotService
	concurrencyService    *ConcurrencyService
	billingService        *BillingService
	rateLimitService      *RateLimitService
	billingCacheService   *BillingCacheService
	userGroupRateResolver *userGroupRateResolver
	httpUpstream          HTTPUpstream
	codexImageDownloader  func(context.Context, string) ([]byte, error)
	deferredService       *DeferredService
	openAITokenProvider   *OpenAITokenProvider
	grokTokenProvider     *GrokTokenProvider
	toolCorrector         *CodexToolCorrector
	openaiWSResolver      OpenAIWSProtocolResolver
	resolver              *ModelPricingResolver
	channelService        *ChannelService
	balanceNotifyService  *BalanceNotifyService
	webSearchSearcher     webSearchSearcher
	settingService        *SettingService
	userPlatformQuotaRepo UserPlatformQuotaRepository
	idempotencyRepo       IdempotencyRepository
	cnQuotaService        *CNProviderQuotaService
	gatewayTelemetry      GatewayTelemetryRecorder
	liveAttestation       liveattestation.Provider
	liveAttestationCipher SecretEncryptor

	openaiWSPoolOnce              sync.Once
	openaiWSStateStoreOnce        sync.Once
	agentIdentityTaskMu           sync.Mutex
	openaiSchedulerOnce           sync.Once
	openaiWSPassthroughDialerOnce sync.Once
	openaiWSPool                  *openAIWSConnPool
	openaiWSPoolHTTPClient        *http.Client
	openaiWSStateStore            OpenAIWSStateStore
	openaiScheduler               OpenAIAccountScheduler
	codexModelsManifestCache      codexModelsManifestCache
	openaiWSPassthroughDialer     openAIWSClientDialer
	openaiAccountStats            *openAIAccountRuntimeStats
	openaiModelTransient          *openAIAccountModelTransientState
	openaiModelTransientOnce      sync.Once

	openaiWSFallbackUntil               sync.Map // key: int64(accountID), value: time.Time
	openaiHTTPRetryOnce                 sync.Map // key: int64(accountID), value: struct{}; prevents recursive stream reconnect retry
	openaiAccountRuntimeBlockUntil      sync.Map // key: int64(accountID), value: time.Time
	openaiTeamRuntimeBlockUntil         sync.Map // key: chatgpt_account_id, value: time.Time
	openaiAccountRuntimeBlockLocks      sync.Map // key: int64(accountID), value: *sync.Mutex
	openaiAccountRuntimeBlockGeneration sync.Map // key: int64(accountID), value: uint64
	openaiAccountRuntimeBlockSequence   atomic.Uint64
	grokCredentialMutationLocks         sync.Map // key: int64(accountID), value: *oauthRefreshLocalLock
	openaiOAuth429WindowStartUnixNano   atomic.Int64
	openaiOAuth429WindowCount           atomic.Int64
	// openaiOAuth429RetryStartedAt tracks the start of the bounded same-account
	// retry window for non-shadow OpenAI OAuth/SetupToken 429s.
	openaiOAuth429RetryStartedAt sync.Map // key: int64(accountID), value: time.Time
	// 代理断流熔断（V02-T06）：按 proxy_id 隔离，进程内、有上限、重启清空。
	openaiProxyStreamCircuitOnce   sync.Once
	openaiProxyStreamCircuit       *openAIProxyStreamCircuit
	openaiProxyStreamFailOpenLogAt atomic.Int64
	// V04：Codex turn-state 来源登记与 WS 会话抢占登记。
	openaiCodexTurnStateOrigins         sync.Map
	openaiCodexTurnStateWrites          atomic.Uint64
	openaiWSSessionPreemptions          openAIWSSessionPreemptRegistry
	openaiWSRetryMetrics                openAIWSRetryMetrics
	responseHeaderFilter                *responseheaders.CompiledHeaderFilter
	codexSnapshotThrottle               *accountWriteThrottle
	openaiCompatSessionResponses        sessionMemoryCache
	openaiCompatAnthropicDigestSessions sessionMemoryCache
	localResponseCacheStatsOnce         sync.Once
	localResponseCacheStatsQueue        chan string
	localResponseCacheMinuteStatsOnce   sync.Once
	localResponseCacheMinuteStatsQueue  chan LocalResponseCacheMinuteStatEvent
	semanticCacheWriter                 *SemanticCacheAsyncWriter
}

func (s *OpenAIGatewayService) SetCompositeRouteResolver(resolver *CompositeRouteResolver) {
	if s != nil {
		s.compositeResolver = resolver
	}
}

func (s *OpenAIGatewayService) SetCNProviderQuotaService(quota *CNProviderQuotaService) {
	if s != nil {
		s.cnQuotaService = quota
	}
}

// SetGatewayTelemetryRecorder wires passive monitor aggregation without
// changing the OpenAI service constructor dependency graph.
func (s *OpenAIGatewayService) SetGatewayTelemetryRecorder(recorder GatewayTelemetryRecorder) {
	if s != nil {
		s.gatewayTelemetry = recorder
	}
}

// IsOpenAIRemoteCompactionV2Enabled exposes the V2 runtime switch to gateway
// handlers while keeping setting-store access inside the service layer.
func (s *OpenAIGatewayService) IsOpenAIRemoteCompactionV2Enabled(ctx context.Context) bool {
	if s == nil || s.settingService == nil {
		return true
	}
	return s.settingService.IsOpenAIRemoteCompactionV2Enabled(ctx)
}

// IsOpenAITeamLinkedResolverEnabled exposes the Team rollback switch to the
// gateway handler without coupling handlers to the settings repository.
func (s *OpenAIGatewayService) IsOpenAITeamLinkedResolverEnabled(ctx context.Context) bool {
	if s == nil || s.settingService == nil {
		return true
	}
	return s.settingService.IsOpenAITeamLinkedResolverEnabled(ctx)
}

// NewOpenAIGatewayService creates a new OpenAIGatewayService
// NewOpenAIGatewayService 使用默认的 WS 直连建连器（不注入 HTTP 客户端）。
func NewOpenAIGatewayService(
	accountRepo AccountRepository,
	usageLogRepo UsageLogRepository,
	usageBillingRepo UsageBillingRepository,
	userRepo UserRepository,
	userSubRepo UserSubscriptionRepository,
	userGroupRateRepo UserGroupRateRepository,
	cache GatewayCache,
	cfg *config.Config,
	schedulerSnapshot *SchedulerSnapshotService,
	concurrencyService *ConcurrencyService,
	billingService *BillingService,
	rateLimitService *RateLimitService,
	billingCacheService *BillingCacheService,
	httpUpstream HTTPUpstream,
	deferredService *DeferredService,
	openAITokenProvider *OpenAITokenProvider,
	resolver *ModelPricingResolver,
	channelService *ChannelService,
	balanceNotifyService *BalanceNotifyService,
	settingService *SettingService,
	userPlatformQuotaRepo UserPlatformQuotaRepository,
	idempotencyRepo IdempotencyRepository,
) *OpenAIGatewayService {
	return NewOpenAIGatewayServiceWithWSHTTPClient(
		accountRepo, usageLogRepo, usageBillingRepo, userRepo, userSubRepo, userGroupRateRepo,
		cache, cfg, schedulerSnapshot, concurrencyService, billingService, rateLimitService,
		billingCacheService, httpUpstream, deferredService, openAITokenProvider, resolver,
		channelService, balanceNotifyService, settingService, userPlatformQuotaRepo, idempotencyRepo,
		nil,
	)
}

// NewOpenAIGatewayServiceWithWSHTTPClient 与 NewOpenAIGatewayService 相同，但允许为连接池和透传的
// 直连 WebSocket 上游建连注入 *http.Client（例如测试用的内存传输）。nil 等同默认行为。
// 有代理的账号仍使用代理专用客户端，不受该参数影响。
func NewOpenAIGatewayServiceWithWSHTTPClient(
	accountRepo AccountRepository,
	usageLogRepo UsageLogRepository,
	usageBillingRepo UsageBillingRepository,
	userRepo UserRepository,
	userSubRepo UserSubscriptionRepository,
	userGroupRateRepo UserGroupRateRepository,
	cache GatewayCache,
	cfg *config.Config,
	schedulerSnapshot *SchedulerSnapshotService,
	concurrencyService *ConcurrencyService,
	billingService *BillingService,
	rateLimitService *RateLimitService,
	billingCacheService *BillingCacheService,
	httpUpstream HTTPUpstream,
	deferredService *DeferredService,
	openAITokenProvider *OpenAITokenProvider,
	resolver *ModelPricingResolver,
	channelService *ChannelService,
	balanceNotifyService *BalanceNotifyService,
	settingService *SettingService,
	userPlatformQuotaRepo UserPlatformQuotaRepository,
	idempotencyRepo IdempotencyRepository,
	wsHTTPClient *http.Client,
) *OpenAIGatewayService {
	// enforceCodexIdentityHeaders 是 HTTP / 透传 / WS / 探针等出站路径共用的纯函数收口点，
	// 拿不到配置，故在此发布进程级开关快照。配置取反义，零值即「强制统一出口开启」。
	if cfg != nil {
		SetCodexIdentityEnforcementEnabled(!cfg.Gateway.DisableCodexIdentityEnforcement)
	}
	svc := &OpenAIGatewayService{
		accountRepo:         accountRepo,
		usageLogRepo:        usageLogRepo,
		usageBillingRepo:    usageBillingRepo,
		userRepo:            userRepo,
		userSubRepo:         userSubRepo,
		cache:               cache,
		cfg:                 cfg,
		codexDetector:       NewOpenAICodexClientRestrictionDetector(cfg),
		schedulerSnapshot:   schedulerSnapshot,
		concurrencyService:  concurrencyService,
		billingService:      billingService,
		rateLimitService:    rateLimitService,
		billingCacheService: billingCacheService,
		userGroupRateResolver: newUserGroupRateResolver(
			userGroupRateRepo,
			nil,
			resolveUserGroupRateCacheTTL(cfg),
			nil,
			"service.openai_gateway",
		),
		httpUpstream:          httpUpstream,
		deferredService:       deferredService,
		openAITokenProvider:   openAITokenProvider,
		toolCorrector:         NewCodexToolCorrector(),
		openaiWSResolver:      NewOpenAIWSProtocolResolver(cfg),
		resolver:              resolver,
		channelService:        channelService,
		balanceNotifyService:  balanceNotifyService,
		settingService:        settingService,
		userPlatformQuotaRepo: userPlatformQuotaRepo,
		idempotencyRepo:       idempotencyRepo,
		liveAttestation:       liveattestation.NewProvider(),
		liveAttestationCipher: newLiveAttestationCipher(cfg),
		responseHeaderFilter:  compileResponseHeaderFilter(cfg),
		codexSnapshotThrottle: newAccountWriteThrottle(openAICodexSnapshotPersistMinInterval),
		openaiModelTransient:  newOpenAIAccountModelTransientState(openAIModelTransientDefaultMax),
	}
	if rateLimitService != nil {
		rateLimitService.SetAccountRuntimeBlocker(svc)
	}
	if openAITokenProvider != nil {
		openAITokenProvider.SetAccountRuntimeBlocker(svc)
	}
	if wsHTTPClient != nil {
		svc.openaiWSPoolHTTPClient = wsHTTPClient
		svc.openaiWSPassthroughDialer = newOpenAIWSClientDialerWithHTTPClient(wsHTTPClient)
	}
	svc.logOpenAIWSModeBootstrap()
	return svc
}

func (s *OpenAIGatewayService) SetGrokTokenProvider(provider *GrokTokenProvider) {
	if s != nil {
		s.grokTokenProvider = provider
	}
}

func (s *OpenAIGatewayService) ResolveOpenAIPlatformFallbackModel(ctx context.Context) string {
	if s == nil || s.settingService == nil {
		return OpenAIDefaultFallbackModel()
	}
	if model := strings.TrimSpace(s.settingService.GetFallbackModel(ctx, PlatformOpenAI)); model != "" {
		return model
	}
	return OpenAIDefaultFallbackModel()
}

func OpenAIDefaultFallbackModel() string {
	return "gpt-4o"
}

// ResolveChannelMapping 解析渠道级模型映射（代理到 ChannelService）
func (s *OpenAIGatewayService) ResolveChannelMapping(ctx context.Context, groupID int64, model string) ChannelMappingResult {
	if s.channelService == nil {
		return ChannelMappingResult{MappedModel: model}
	}
	return s.channelService.ResolveChannelMapping(ctx, groupID, model)
}

// IsModelRestricted 检查模型是否被渠道限制（代理到 ChannelService）
func (s *OpenAIGatewayService) IsModelRestricted(ctx context.Context, groupID int64, model string) bool {
	if s.channelService == nil {
		return false
	}
	return s.channelService.IsModelRestricted(ctx, groupID, model)
}

// ResolveChannelMappingAndRestrict 解析渠道映射。
// 模型限制检查已移至调度阶段，restricted 始终返回 false。
func (s *OpenAIGatewayService) ResolveChannelMappingAndRestrict(ctx context.Context, groupID *int64, model string) (ChannelMappingResult, bool) {
	mapping := ChannelMappingResult{MappedModel: model}
	var restricted bool
	if s.channelService != nil {
		mapping, restricted = s.channelService.ResolveChannelMappingAndRestrict(ctx, groupID, model)
	}
	return applyCompositeChannelMapping(ctx, groupID, model, mapping), restricted
}

// ResolveCodexImageGenerationRoute returns the channel-owned bridge decision
// and mapping from one cache snapshot. Account and global settings are not
// routing inputs: ordinary groups and accounts must never gain this route.
func (s *OpenAIGatewayService) ResolveCodexImageGenerationRoute(ctx context.Context, groupID *int64, model string) CodexImageGenerationRoute {
	route := CodexImageGenerationRoute{Mapping: ChannelMappingResult{MappedModel: model}}
	if s != nil && s.channelService != nil {
		route = s.channelService.ResolveCodexImageGenerationRoute(ctx, groupID, model)
	}
	route.Mapping = applyCompositeChannelMapping(ctx, groupID, model, route.Mapping)
	return route
}

// ResolveCodexModelsManifestGroupID routes image bridge model discovery through
// the configured text orchestrator group.
func (s *OpenAIGatewayService) ResolveCodexModelsManifestGroupID(ctx context.Context, groupID *int64) (*int64, error) {
	if s == nil || s.channelService == nil {
		return groupID, nil
	}
	return s.channelService.ResolveCodexModelsManifestGroupID(ctx, groupID)
}

func (s *OpenAIGatewayService) IsCodexImageGenerationBridgeGroup(ctx context.Context, groupID *int64) (bool, error) {
	if s == nil || s.channelService == nil {
		return false, nil
	}
	return s.channelService.IsCodexImageGenerationBridgeGroup(ctx, groupID)
}

func (s *OpenAIGatewayService) checkChannelPricingRestriction(ctx context.Context, groupID *int64, requestedModel string) bool {
	if groupID == nil || s.channelService == nil || requestedModel == "" {
		return false
	}
	mapping := s.channelService.ResolveChannelMapping(ctx, *groupID, requestedModel)
	billingModel := billingModelForRestriction(mapping.BillingModelSource, requestedModel, mapping.MappedModel)
	if billingModel == "" {
		return false
	}
	return s.channelService.IsModelRestricted(ctx, *groupID, billingModel)
}

func (s *OpenAIGatewayService) isUpstreamModelRestrictedByChannel(ctx context.Context, groupID int64, account *Account, requestedModel string, requireCompact bool) bool {
	if s.channelService == nil {
		return false
	}
	if forwardModel, ok := openAIForwardModelFromContext(ctx); ok {
		requestedModel = forwardModel.model
		requireCompact = forwardModel.useCompactModelMapping
	}
	upstreamModel := resolveOpenAIAccountUpstreamModelForRequest(account, requestedModel, requireCompact)
	if upstreamModel == "" {
		return false
	}
	return s.channelService.IsModelRestricted(ctx, groupID, upstreamModel)
}

func (s *OpenAIGatewayService) needsUpstreamChannelRestrictionCheck(ctx context.Context, groupID *int64) bool {
	if groupID == nil || s.channelService == nil {
		return false
	}
	ch, err := s.channelService.GetChannelForGroup(ctx, *groupID)
	if err != nil {
		slog.Warn("failed to check openai channel upstream restriction", "group_id", *groupID, "error", err)
		return false
	}
	if ch == nil || !ch.RestrictModels {
		return false
	}
	return ch.BillingModelSource == BillingModelSourceUpstream
}

// ReplaceModelInBody 替换请求体中的 JSON model 字段（通用 gjson/sjson 实现）。
func (s *OpenAIGatewayService) ReplaceModelInBody(body []byte, newModel string) []byte {
	return ReplaceModelInBody(body, newModel)
}

func (s *OpenAIGatewayService) getCodexSnapshotThrottle() *accountWriteThrottle {
	if s != nil && s.codexSnapshotThrottle != nil {
		return s.codexSnapshotThrottle
	}
	return defaultOpenAICodexSnapshotPersistThrottle
}

func (s *OpenAIGatewayService) billingDeps() *billingDeps {
	return &billingDeps{
		accountRepo:           s.accountRepo,
		userRepo:              s.userRepo,
		userSubRepo:           s.userSubRepo,
		billingCacheService:   s.billingCacheService,
		deferredService:       s.deferredService,
		balanceNotifyService:  s.balanceNotifyService,
		userPlatformQuotaRepo: s.userPlatformQuotaRepo,
	}
}

// CloseOpenAIWSPool 关闭 OpenAI WebSocket 连接池、后台 worker 和会话缓存清理 timer。
// 应在应用优雅关闭时调用。
func (s *OpenAIGatewayService) CloseOpenAIWSPool() {
	if s == nil {
		return
	}
	s.openaiCompatSessionResponses.Close()
	s.openaiCompatAnthropicDigestSessions.Close()
	if s.openaiWSPool != nil {
		s.openaiWSPool.Close()
	}
}

func (s *OpenAIGatewayService) logOpenAIWSModeBootstrap() {
	if s == nil || s.cfg == nil {
		return
	}
	wsCfg := s.cfg.Gateway.OpenAIWS
	logOpenAIWSModeInfo(
		"bootstrap enabled=%v oauth_enabled=%v apikey_enabled=%v force_http=%v responses_websockets_v2=%v responses_websockets=%v payload_log_sample_rate=%.3f event_flush_batch_size=%d event_flush_interval_ms=%d prewarm_cooldown_ms=%d retry_backoff_initial_ms=%d retry_backoff_max_ms=%d retry_jitter_ratio=%.3f retry_total_budget_ms=%d ws_read_limit_bytes=%d",
		wsCfg.Enabled,
		wsCfg.OAuthEnabled,
		wsCfg.APIKeyEnabled,
		wsCfg.ForceHTTP,
		wsCfg.ResponsesWebsocketsV2,
		wsCfg.ResponsesWebsockets,
		wsCfg.PayloadLogSampleRate,
		wsCfg.EventFlushBatchSize,
		wsCfg.EventFlushIntervalMS,
		wsCfg.PrewarmCooldownMS,
		wsCfg.RetryBackoffInitialMS,
		wsCfg.RetryBackoffMaxMS,
		wsCfg.RetryJitterRatio,
		wsCfg.RetryTotalBudgetMS,
		openAIWSMessageReadLimitBytes,
	)
}

func (s *OpenAIGatewayService) getCodexClientRestrictionDetector() CodexClientRestrictionDetector {
	if s != nil && s.codexDetector != nil {
		return s.codexDetector
	}
	var cfg *config.Config
	if s != nil {
		cfg = s.cfg
	}
	return NewOpenAICodexClientRestrictionDetector(cfg)
}

func (s *OpenAIGatewayService) getOpenAIWSProtocolResolver() OpenAIWSProtocolResolver {
	if s != nil && s.openaiWSResolver != nil {
		return s.openaiWSResolver
	}
	var cfg *config.Config
	if s != nil {
		cfg = s.cfg
	}
	return NewOpenAIWSProtocolResolver(cfg)
}

// ResolveOpenAIWSProtocol returns the effective upstream transport for an
// account. Handlers use the same decision as the scheduler and forwarder so a
// downstream WebSocket does not force a Chat Completions-only upstream onto a
// Responses WebSocket path.
func (s *OpenAIGatewayService) ResolveOpenAIWSProtocol(account *Account) OpenAIWSProtocolDecision {
	return s.getOpenAIWSProtocolResolver().Resolve(account)
}

func classifyOpenAIWSReconnectReason(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	var fallbackErr *openAIWSFallbackError
	if !errors.As(err, &fallbackErr) || fallbackErr == nil {
		return "", false
	}
	reason := strings.TrimSpace(fallbackErr.Reason)
	if reason == "" {
		return "", false
	}

	baseReason := strings.TrimPrefix(reason, "prewarm_")

	switch baseReason {
	case "policy_violation",
		"message_too_big",
		"upgrade_required",
		"ws_unsupported",
		"auth_failed",
		"invalid_encrypted_content",
		"previous_response_not_found":
		return reason, false
	}

	switch baseReason {
	case "read_event",
		"write_request",
		"write",
		"acquire_timeout",
		"acquire_conn",
		"conn_queue_full",
		"dial_failed",
		"upstream_5xx",
		"event_error",
		"error_event",
		"upstream_error_event",
		"ws_connection_limit_reached",
		"missing_final_response":
		return reason, true
	default:
		return reason, false
	}
}

func resolveOpenAIWSFallbackErrorResponse(err error) (statusCode int, errType string, clientMessage string, upstreamMessage string, ok bool) {
	if err == nil {
		return 0, "", "", "", false
	}
	var fallbackErr *openAIWSFallbackError
	if !errors.As(err, &fallbackErr) || fallbackErr == nil {
		return 0, "", "", "", false
	}

	reason := strings.TrimSpace(fallbackErr.Reason)
	reason = strings.TrimPrefix(reason, "prewarm_")
	if reason == "" {
		return 0, "", "", "", false
	}

	var dialErr *openAIWSDialError
	if fallbackErr.Err != nil && errors.As(fallbackErr.Err, &dialErr) && dialErr != nil {
		if dialErr.StatusCode > 0 {
			statusCode = dialErr.StatusCode
		}
		if dialErr.Err != nil {
			upstreamMessage = sanitizeUpstreamErrorMessage(strings.TrimSpace(dialErr.Err.Error()))
		}
	}

	switch reason {
	case "invalid_encrypted_content":
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		errType = "invalid_request_error"
		if upstreamMessage == "" {
			upstreamMessage = "encrypted content could not be verified"
		}
	case "previous_response_not_found":
		if statusCode == 0 {
			statusCode = http.StatusBadRequest
		}
		errType = "invalid_request_error"
		if upstreamMessage == "" {
			upstreamMessage = "previous response not found"
		}
	case "upgrade_required", "ws_unsupported", "dial_failed", "upstream_4xx":
		return 0, "", "", "", false
	case "auth_failed":
		if statusCode == 0 {
			statusCode = http.StatusUnauthorized
		}
	case "upstream_rate_limited":
		if statusCode == 0 {
			statusCode = http.StatusTooManyRequests
		}
	default:
		if statusCode == 0 {
			return 0, "", "", "", false
		}
	}

	if upstreamMessage == "" && fallbackErr.Err != nil {
		upstreamMessage = sanitizeUpstreamErrorMessage(strings.TrimSpace(fallbackErr.Err.Error()))
	}
	if upstreamMessage == "" {
		switch reason {
		case "upgrade_required":
			upstreamMessage = "upstream websocket upgrade required"
		case "ws_unsupported":
			upstreamMessage = "upstream websocket not supported"
		case "auth_failed":
			upstreamMessage = "upstream authentication failed"
		case "upstream_rate_limited":
			upstreamMessage = "upstream rate limit exceeded, please retry later"
		default:
			upstreamMessage = "Upstream request failed"
		}
	}

	if errType == "" {
		if statusCode == http.StatusTooManyRequests {
			errType = "rate_limit_error"
		} else {
			errType = "upstream_error"
		}
	}
	clientMessage = upstreamMessage
	return statusCode, errType, clientMessage, upstreamMessage, true
}

func (s *OpenAIGatewayService) writeOpenAIWSFallbackErrorResponse(c *gin.Context, account *Account, wsErr error) bool {
	if c == nil || c.Writer == nil || c.Writer.Written() {
		return false
	}
	statusCode, errType, clientMessage, upstreamMessage, ok := resolveOpenAIWSFallbackErrorResponse(wsErr)
	if !ok {
		return false
	}
	if strings.TrimSpace(clientMessage) == "" {
		clientMessage = "Upstream request failed"
	}
	if strings.TrimSpace(upstreamMessage) == "" {
		upstreamMessage = clientMessage
	}

	setOpsUpstreamError(c, statusCode, upstreamMessage, "")
	if account != nil {
		wsProxyID, wsProxyName := opsUpstreamWSProxyAttribution(account)
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			ProxyID:            wsProxyID,
			ProxyName:          wsProxyName,
			UpstreamStatusCode: statusCode,
			Kind:               "ws_error",
			Message:            upstreamMessage,
		})
	}
	writeOpenAIJSONResponse(c, statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": clientMessage,
		},
	})
	return true
}

func (s *OpenAIGatewayService) openAIWSRetryBackoff(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}

	initial := openAIWSRetryBackoffInitialDefault
	maxBackoff := openAIWSRetryBackoffMaxDefault
	jitterRatio := openAIWSRetryJitterRatioDefault
	if s != nil && s.cfg != nil {
		wsCfg := s.cfg.Gateway.OpenAIWS
		if wsCfg.RetryBackoffInitialMS > 0 {
			initial = time.Duration(wsCfg.RetryBackoffInitialMS) * time.Millisecond
		}
		if wsCfg.RetryBackoffMaxMS > 0 {
			maxBackoff = time.Duration(wsCfg.RetryBackoffMaxMS) * time.Millisecond
		}
		if wsCfg.RetryJitterRatio >= 0 {
			jitterRatio = wsCfg.RetryJitterRatio
		}
	}
	if initial <= 0 {
		return 0
	}
	if maxBackoff <= 0 {
		maxBackoff = initial
	}
	if maxBackoff < initial {
		maxBackoff = initial
	}
	if jitterRatio < 0 {
		jitterRatio = 0
	}
	if jitterRatio > 1 {
		jitterRatio = 1
	}

	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	backoff := initial
	if shift > 0 {
		backoff = initial * time.Duration(1<<shift)
	}
	if backoff > maxBackoff {
		backoff = maxBackoff
	}
	if jitterRatio <= 0 {
		return backoff
	}
	jitter := time.Duration(float64(backoff) * jitterRatio)
	if jitter <= 0 {
		return backoff
	}
	delta := time.Duration(rand.Int63n(int64(jitter)*2+1)) - jitter
	withJitter := backoff + delta
	if withJitter < 0 {
		return 0
	}
	return withJitter
}

func (s *OpenAIGatewayService) openAIWSRetryTotalBudget() time.Duration {
	if s != nil && s.cfg != nil {
		ms := s.cfg.Gateway.OpenAIWS.RetryTotalBudgetMS
		if ms <= 0 {
			return 0
		}
		return time.Duration(ms) * time.Millisecond
	}
	return 0
}

func (s *OpenAIGatewayService) recordOpenAIWSRetryAttempt(backoff time.Duration) {
	if s == nil {
		return
	}
	s.openaiWSRetryMetrics.retryAttempts.Add(1)
	if backoff > 0 {
		s.openaiWSRetryMetrics.retryBackoffMs.Add(backoff.Milliseconds())
	}
}

func (s *OpenAIGatewayService) recordOpenAIWSRetryExhausted() {
	if s == nil {
		return
	}
	s.openaiWSRetryMetrics.retryExhausted.Add(1)
}

func (s *OpenAIGatewayService) recordOpenAIWSNonRetryableFastFallback() {
	if s == nil {
		return
	}
	s.openaiWSRetryMetrics.nonRetryableFastFallback.Add(1)
}

func (s *OpenAIGatewayService) SnapshotOpenAIWSRetryMetrics() OpenAIWSRetryMetricsSnapshot {
	if s == nil {
		return OpenAIWSRetryMetricsSnapshot{}
	}
	return OpenAIWSRetryMetricsSnapshot{
		RetryAttemptsTotal:            s.openaiWSRetryMetrics.retryAttempts.Load(),
		RetryBackoffMsTotal:           s.openaiWSRetryMetrics.retryBackoffMs.Load(),
		RetryExhaustedTotal:           s.openaiWSRetryMetrics.retryExhausted.Load(),
		NonRetryableFastFallbackTotal: s.openaiWSRetryMetrics.nonRetryableFastFallback.Load(),
	}
}

func SnapshotOpenAICompatibilityFallbackMetrics() OpenAICompatibilityFallbackMetricsSnapshot {
	legacyReadFallbackTotal, legacyReadFallbackHit, legacyDualWriteTotal := openAIStickyCompatStats()
	isMaxTokensOneHaiku, thinkingEnabled, prefetchedStickyAccount, prefetchedStickyGroup, singleAccountRetry, accountSwitchCount := RequestMetadataFallbackStats()

	readHitRate := float64(0)
	if legacyReadFallbackTotal > 0 {
		readHitRate = float64(legacyReadFallbackHit) / float64(legacyReadFallbackTotal)
	}
	metadataFallbackTotal := isMaxTokensOneHaiku + thinkingEnabled + prefetchedStickyAccount + prefetchedStickyGroup + singleAccountRetry + accountSwitchCount

	return OpenAICompatibilityFallbackMetricsSnapshot{
		SessionHashLegacyReadFallbackTotal: legacyReadFallbackTotal,
		SessionHashLegacyReadFallbackHit:   legacyReadFallbackHit,
		SessionHashLegacyDualWriteTotal:    legacyDualWriteTotal,
		SessionHashLegacyReadHitRate:       readHitRate,

		MetadataLegacyFallbackIsMaxTokensOneHaikuTotal: isMaxTokensOneHaiku,
		MetadataLegacyFallbackThinkingEnabledTotal:     thinkingEnabled,
		MetadataLegacyFallbackPrefetchedStickyAccount:  prefetchedStickyAccount,
		MetadataLegacyFallbackPrefetchedStickyGroup:    prefetchedStickyGroup,
		MetadataLegacyFallbackSingleAccountRetryTotal:  singleAccountRetry,
		MetadataLegacyFallbackAccountSwitchCountTotal:  accountSwitchCount,
		MetadataLegacyFallbackTotal:                    metadataFallbackTotal,
	}
}

func (s *OpenAIGatewayService) detectCodexClientRestriction(c *gin.Context, account *Account) CodexClientRestrictionDetectionResult {
	return s.getCodexClientRestrictionDetector().Detect(c, account)
}

func getAPIKeyIDFromContext(c *gin.Context) int64 {
	if c == nil {
		return 0
	}
	v, exists := c.Get("api_key")
	if !exists {
		return 0
	}
	apiKey, ok := v.(*APIKey)
	if !ok || apiKey == nil {
		return 0
	}
	return apiKey.ID
}

// isolateOpenAISessionID 将 apiKeyID 混入 session 标识符，
// 确保不同 API Key 的用户即使使用相同的原始 session_id/conversation_id，
// 到达上游的标识符也不同，防止跨用户会话碰撞。
func isolateOpenAISessionID(apiKeyID int64, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	h := xxhash.New()
	_, _ = fmt.Fprintf(h, "k%d:", apiKeyID)
	_, _ = h.WriteString(raw)
	return fmt.Sprintf("%016x", h.Sum64())
}

func logCodexCLIOnlyDetection(ctx context.Context, c *gin.Context, account *Account, apiKeyID int64, result CodexClientRestrictionDetectionResult, body []byte) {
	if !result.Enabled {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	accountID := int64(0)
	if account != nil {
		accountID = account.ID
	}
	fields := []zap.Field{
		zap.String("component", "service.openai_gateway"),
		zap.Int64("account_id", accountID),
		zap.Bool("codex_cli_only_enabled", result.Enabled),
		zap.Bool("codex_official_client_match", result.Matched),
		zap.String("reject_reason", result.Reason),
	}
	if apiKeyID > 0 {
		fields = append(fields, zap.Int64("api_key_id", apiKeyID))
	}
	if !result.Matched {
		fields = appendCodexCLIOnlyRejectedRequestFields(fields, c, body)
	}
	log := logger.FromContext(ctx).With(fields...)
	if result.Matched {
		return
	}
	log.Warn("OpenAI codex_cli_only 拒绝非官方客户端请求")
}

func appendCodexCLIOnlyRejectedRequestFields(fields []zap.Field, c *gin.Context, body []byte) []zap.Field {
	if c == nil || c.Request == nil {
		return fields
	}

	req := c.Request
	requestModel, requestStream, promptCacheKey := extractOpenAIRequestMetaFromBody(body)
	clientIP := ""
	if binding := SessionBindingFromContext(req.Context()); binding != nil && strings.TrimSpace(binding.IP) != "" {
		clientIP = binding.IP
	} else {
		clientIP = ip.GetSecurityClientIP(c, false)
	}
	fields = append(fields,
		zap.String("request_method", strings.TrimSpace(req.Method)),
		zap.String("request_path", strings.TrimSpace(req.URL.Path)),
		zap.String("request_query", strings.TrimSpace(req.URL.RawQuery)),
		zap.String("request_host", strings.TrimSpace(req.Host)),
		zap.String("request_client_ip", strings.TrimSpace(clientIP)),
		zap.String("request_remote_addr", strings.TrimSpace(req.RemoteAddr)),
		zap.String("request_user_agent", strings.TrimSpace(req.Header.Get("User-Agent"))),
		zap.String("request_content_type", strings.TrimSpace(req.Header.Get("Content-Type"))),
		zap.Int64("request_content_length", req.ContentLength),
		zap.Bool("request_stream", requestStream),
	)
	if requestModel != "" {
		fields = append(fields, zap.String("request_model", requestModel))
	}
	if promptCacheKey != "" {
		fields = append(fields, zap.String("request_prompt_cache_key_sha256", hashSensitiveValueForLog(promptCacheKey)))
	}

	if headers := snapshotCodexCLIOnlyHeaders(req.Header); len(headers) > 0 {
		fields = append(fields, zap.Any("request_headers", headers))
	}
	fields = append(fields, zap.Int("request_body_size", len(body)))
	return fields
}

func snapshotCodexCLIOnlyHeaders(header http.Header) map[string]string {
	if len(header) == 0 {
		return nil
	}
	result := make(map[string]string, len(codexCLIOnlyDebugHeaderWhitelist))
	for _, key := range codexCLIOnlyDebugHeaderWhitelist {
		value := strings.TrimSpace(header.Get(key))
		if value == "" {
			continue
		}
		result[strings.ToLower(key)] = truncateString(value, codexCLIOnlyHeaderValueMaxBytes)
	}
	return result
}

func hashSensitiveValueForLog(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

func logOpenAIInstructionsRequiredDebug(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	upstreamStatusCode int,
	upstreamMsg string,
	requestBody []byte,
	upstreamBody []byte,
) {
	msg := strings.TrimSpace(upstreamMsg)
	if !isOpenAIInstructionsRequiredError(upstreamStatusCode, msg, upstreamBody) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	accountID := int64(0)
	accountName := ""
	if account != nil {
		accountID = account.ID
		accountName = strings.TrimSpace(account.Name)
	}

	userAgent := ""
	originator := ""
	if c != nil {
		userAgent = strings.TrimSpace(c.GetHeader("User-Agent"))
		originator = strings.TrimSpace(c.GetHeader("originator"))
	}

	fields := []zap.Field{
		zap.String("component", "service.openai_gateway"),
		zap.Int64("account_id", accountID),
		zap.String("account_name", accountName),
		zap.Int("upstream_status_code", upstreamStatusCode),
		zap.String("upstream_error_message", msg),
		zap.String("request_user_agent", userAgent),
		zap.Bool("codex_official_client_match", openai.IsCodexOfficialClientByHeaders(userAgent, originator)),
	}
	fields = appendCodexCLIOnlyRejectedRequestFields(fields, c, requestBody)

	logger.FromContext(ctx).With(fields...).Warn("OpenAI 上游返回 Instructions are required，已记录请求详情用于排查")
}

func isOpenAIInstructionsRequiredError(upstreamStatusCode int, upstreamMsg string, upstreamBody []byte) bool {
	if upstreamStatusCode != http.StatusBadRequest {
		return false
	}

	hasInstructionRequired := func(text string) bool {
		lower := strings.ToLower(strings.TrimSpace(text))
		if lower == "" {
			return false
		}
		if strings.Contains(lower, "instructions are required") {
			return true
		}
		if strings.Contains(lower, "required parameter: 'instructions'") {
			return true
		}
		if strings.Contains(lower, "required parameter: instructions") {
			return true
		}
		if strings.Contains(lower, "missing required parameter") && strings.Contains(lower, "instructions") {
			return true
		}
		return strings.Contains(lower, "instruction") && strings.Contains(lower, "required")
	}

	if hasInstructionRequired(upstreamMsg) {
		return true
	}
	if len(upstreamBody) == 0 {
		return false
	}

	errMsg := gjson.GetBytes(upstreamBody, "error.message").String()
	errMsgLower := strings.ToLower(strings.TrimSpace(errMsg))
	errCode := strings.ToLower(strings.TrimSpace(gjson.GetBytes(upstreamBody, "error.code").String()))
	errParam := strings.ToLower(strings.TrimSpace(gjson.GetBytes(upstreamBody, "error.param").String()))
	errType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(upstreamBody, "error.type").String()))

	if errParam == "instructions" {
		return true
	}
	if hasInstructionRequired(errMsg) {
		return true
	}
	if strings.Contains(errCode, "missing_required_parameter") && strings.Contains(errMsgLower, "instructions") {
		return true
	}
	if strings.Contains(errType, "invalid_request") && strings.Contains(errMsgLower, "instructions") && strings.Contains(errMsgLower, "required") {
		return true
	}

	return false
}

func isOpenAITransientProcessingError(upstreamStatusCode int, upstreamMsg string, upstreamBody []byte) bool {
	if upstreamStatusCode != http.StatusBadRequest {
		return false
	}

	match := func(text string) bool {
		lower := strings.ToLower(strings.TrimSpace(text))
		if lower == "" {
			return false
		}
		if strings.Contains(lower, "an error occurred while processing your request") {
			return true
		}
		if strings.Contains(lower, "selected model is at capacity") {
			return true
		}
		return strings.Contains(lower, "you can retry your request") &&
			strings.Contains(lower, "help.openai.com") &&
			strings.Contains(lower, "request id")
	}

	if !gjson.ValidBytes(upstreamBody) {
		return match(upstreamMsg) || match(string(upstreamBody))
	}

	// Structured errors can echo request content. Match only explicit string
	// fields, not the entire body or a formatted object from the caller.
	for _, path := range []string{"error.message", "response.error.message", "message", "detail"} {
		field := gjson.GetBytes(upstreamBody, path)
		if field.Type != gjson.String {
			continue
		}
		message := field.Str
		// Some providers wrap another error envelope in error.message.
		if inner := strings.TrimSpace(message); path == "error.message" && strings.HasPrefix(inner, "{") && gjson.Valid(inner) {
			wrapped := gjson.Get(inner, "error.message")
			if wrapped.Type != gjson.String {
				continue
			}
			message = wrapped.Str
		}
		if match(message) {
			return true
		}
	}
	return false
}

func explicitOpenAIHeaderSessionID(c *gin.Context) string {
	if c == nil {
		return ""
	}
	for _, header := range []string{
		// Codex 客户端发 session-id（连字符，上游 8e60d5747）。只用于粘性和
		// prompt_cache_key，出站白名单不放行它，出站只写隔离后的 session_id。
		"session-id",
		"session_id",
		"conversation_id",
		openCodeSessionAffinityHeader,
		openCodeSessionIDHeader,
		openCodeNativeSessionHeader,
		codeBuddyConversationHeader,
	} {
		if sessionID := strings.TrimSpace(c.GetHeader(header)); sessionID != "" {
			return sessionID
		}
	}
	return ""
}

func explicitOpenAIRequestSessionID(c *gin.Context, body []byte) string {
	if c == nil {
		return ""
	}
	sessionID := explicitOpenAIHeaderSessionID(c)
	if sessionID == "" && isGrokRequestContext(c) {
		sessionID = strings.TrimSpace(c.GetHeader(grokConversationIDHeader))
	}
	if sessionID == "" && len(body) > 0 {
		sessionID = strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String())
	}
	return sessionID
}

func extractOpenAIResponseIDFromJSONBytes(body []byte) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	if id := strings.TrimSpace(gjson.GetBytes(body, "id").String()); id != "" {
		return id
	}
	return strings.TrimSpace(gjson.GetBytes(body, "response.id").String())
}

// ExtractSessionID extracts the raw session ID from headers or body without hashing.
// Used by ForwardAsAnthropic to pass as prompt_cache_key for upstream cache.
func (s *OpenAIGatewayService) ExtractSessionID(c *gin.Context, body []byte) string {
	return explicitOpenAIRequestSessionID(c, body)
}

// GenerateExplicitSessionHash generates a sticky-session hash only from explicit
// client session signals. It intentionally skips content-derived fallback and is
// used by stateless endpoints such as /v1/images.
func (s *OpenAIGatewayService) GenerateExplicitSessionHash(c *gin.Context, body []byte) string {
	sessionID := explicitOpenAIRequestSessionID(c, body)
	if sessionID == "" {
		return ""
	}

	currentHash, legacyHash := deriveOpenAISessionHashes(sessionID)
	attachOpenAILegacySessionHashToGin(c, legacyHash)
	return currentHash
}

// GenerateGrokMediaSessionHash takes the already parsed model so JSON and
// multipart media requests share the same model-scoped affinity.
func (s *OpenAIGatewayService) GenerateGrokMediaSessionHash(c *gin.Context, body []byte, requestedModel string) string {
	seed := grokStickyAffinitySeed(explicitOpenAIRequestSessionID(c, body), requestedModel)
	if seed == "" {
		return ""
	}
	currentHash, legacyHash := deriveOpenAISessionHashes(seed)
	attachOpenAILegacySessionHashToGin(c, legacyHash)
	return currentHash
}

// GenerateSessionHash generates a sticky-session hash for OpenAI requests.
//
// Priority:
//  1. Header: session-id / session_id
//  2. Header: conversation_id
//  3. Body:   prompt_cache_key (opencode)
//  4. Body:   content-based fallback (model + system + tools + first user message)
func (s *OpenAIGatewayService) GenerateSessionHash(c *gin.Context, body []byte) string {
	if c == nil {
		return ""
	}

	sessionID := explicitOpenAIRequestSessionID(c, body)
	if sessionID == "" && len(body) > 0 {
		sessionID = deriveOpenAIContentSessionSeed(body)
	}
	if sessionID == "" {
		return ""
	}
	if isGrokRequestContext(c) {
		sessionID = grokStickyAffinitySeed(sessionID, gjson.GetBytes(body, "model").String())
	}

	currentHash, legacyHash := deriveOpenAISessionHashes(sessionID)
	attachOpenAILegacySessionHashToGin(c, legacyHash)
	return currentHash
}

// GenerateHTTPStableSessionHash builds the sticky routing key for HTTP
// OpenAI-compatible requests. Explicit client session signals retain their
// existing semantics. When a client omits those signals, route by its stable
// prompt prefix instead of the first user turn so later turns stay on the
// upstream account that owns the prompt cache. If no reusable prefix exists
// (for example, a client sends only the current user turn), fall back to a
// deterministic API-key/model affinity key rather than hashing request
// content, which would create a new sticky account on every turn.
//
// The API key and model are included only for this compatibility fallback:
// they prevent unrelated tenants or model families from sharing a route while
// leaving legacy explicit-session bindings untouched.
func (s *OpenAIGatewayService) GenerateHTTPStableSessionHash(c *gin.Context, body []byte) string {
	if c == nil {
		return ""
	}
	if explicitOpenAIRequestSessionID(c, body) != "" {
		return s.GenerateSessionHash(c, body)
	}

	stablePrefix := deriveOpenAIStablePrefixSessionSeed(body)
	apiKeyID := getAPIKeyIDFromContext(c)
	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if stablePrefix == "" {
		// Authenticated HTTP requests always carry an API key. Do not create a
		// shared anonymous affinity bucket when the middleware context is absent.
		if apiKeyID <= 0 {
			return ""
		}
		stablePrefix = "fallback"
	}

	seed := fmt.Sprintf("openai_http_responses_cache_affinity:v2:key=%d:model=%s:%s", apiKeyID, model, stablePrefix)
	currentHash, legacyHash := deriveOpenAISessionHashes(seed)
	attachOpenAILegacySessionHashToGin(c, legacyHash)
	return currentHash
}

// GenerateHTTPResponsesSessionHash is kept as a compatibility wrapper for
// callers and tests that use the original Responses-specific name.
func (s *OpenAIGatewayService) GenerateHTTPResponsesSessionHash(c *gin.Context, body []byte) string {
	return s.GenerateHTTPStableSessionHash(c, body)
}

// GenerateSessionHashWithFallback 先按常规信号生成会话哈希；
// 当未携带 session_id/conversation_id/prompt_cache_key 时，使用 fallbackSeed 生成稳定哈希。
// 该方法用于 WS ingress，避免会话信号缺失时发生跨账号漂移。
func (s *OpenAIGatewayService) GenerateSessionHashWithFallback(c *gin.Context, body []byte, fallbackSeed string) string {
	sessionHash := s.GenerateSessionHash(c, body)
	if sessionHash != "" {
		return sessionHash
	}

	seed := strings.TrimSpace(fallbackSeed)
	if seed == "" {
		return ""
	}
	if isGrokRequestContext(c) {
		seed = grokStickyAffinitySeed(seed, gjson.GetBytes(body, "model").String())
	}

	currentHash, legacyHash := deriveOpenAISessionHashes(seed)
	attachOpenAILegacySessionHashToGin(c, legacyHash)
	return currentHash
}

func resolveOpenAIUpstreamOriginator(c *gin.Context, isOfficialClient bool) string {
	if c != nil {
		if originator := strings.TrimSpace(c.GetHeader("originator")); originator != "" {
			return originator
		}
	}
	if isOfficialClient {
		return openai.CodexDefaultOriginator
	}
	return "opencode"
}

// BindStickySession sets session -> account binding with standard TTL.
func (s *OpenAIGatewayService) BindStickySession(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if sessionHash == "" || accountID <= 0 || preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return nil
	}
	ttl := openaiStickySessionTTL
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds > 0 {
		ttl = time.Duration(s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds) * time.Second
	}
	return s.setStickySessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
}

// SelectAccount selects an OpenAI account with sticky session support
func (s *OpenAIGatewayService) SelectAccount(ctx context.Context, groupID *int64, sessionHash string) (*Account, error) {
	return s.SelectAccountForModel(ctx, groupID, sessionHash, "")
}

// SelectAccountForModel selects an account supporting the requested model
func (s *OpenAIGatewayService) SelectAccountForModel(ctx context.Context, groupID *int64, sessionHash string, requestedModel string) (*Account, error) {
	return s.SelectAccountForModelWithExclusions(ctx, groupID, sessionHash, requestedModel, nil)
}

// SelectAccountForModelWithExclusions selects an account supporting the requested model while excluding specified accounts.
// SelectAccountForModelWithExclusions 选择支持指定模型的账号，同时排除指定的账号。
func (s *OpenAIGatewayService) SelectAccountForModelWithExclusions(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*Account, error) {
	return s.selectAccountForModelWithExclusions(s.withOpenAIQuotaAutoPauseContext(ctx), OpenAIAccountScheduleRequest{GroupID: groupID, SessionHash: sessionHash, RequestedModel: requestedModel, ExcludedIDs: excludedIDs}, nil)
}

// noAvailableOpenAISelectionError builds the standard "no account available" error
// while preserving the compact-specific error when applicable.
func noAvailableOpenAISelectionError(requestedModel string, compactBlocked bool) error {
	if compactBlocked {
		return ErrNoAvailableCompactAccounts
	}
	message := "no available OpenAI accounts"
	if requestedModel != "" {
		message = fmt.Sprintf("no available OpenAI accounts supporting model: %s", requestedModel)
	}
	return openAINoAvailableSelectionError{message: message}
}

// openAINoAvailableSelectionError 保持原错误文案，同时能被 errors.Is(err, ErrNoAvailableAccounts)
// 识别（上游 openai_gateway_scheduling.go:323-333）。代理断流熔断的 fail-open 靠它判断
// 「本轮是因为没号才失败」（V02-T06）。
type openAINoAvailableSelectionError struct {
	message string
}

func (e openAINoAvailableSelectionError) Error() string {
	return e.message
}

func (e openAINoAvailableSelectionError) Unwrap() error {
	return ErrNoAvailableAccounts
}

// openAICompactSupportTier classifies an OpenAI account by compact capability.
// 0 = explicitly unsupported, 1 = unknown / not yet probed, 2 = explicitly supported.
func openAICompactSupportTier(account *Account) int {
	if account == nil || !account.IsOpenAI() {
		return 0
	}
	supported, known := account.OpenAICompactSupportKnown()
	if !known {
		return 1
	}
	if supported {
		return 2
	}
	return 0
}

// isOpenAIAccountEligibleForRequest centralises the schedulable / OpenAI / model /
// compact-support checks used during account selection.
func isOpenAIAccountEligibleForRequest(account *Account, requestedModel string, requireCompact bool) bool {
	return isOpenAIAccountEligibleForRequestWithContext(context.Background(), account, requestedModel, requireCompact)
}

func isOpenAIAccountEligibleForRequestWithContext(ctx context.Context, account *Account, requestedModel string, requireCompact bool) bool {
	if account == nil || !account.IsSchedulable() || !account.IsOpenAI() || openAIRequestModelRateLimitedWithContext(ctx, account, requestedModel, requireCompact) {
		return false
	}
	if paused, reason := shouldAutoPauseOpenAIAccountByQuota(ctx, account); paused {
		logOpenAIAccountAutoPausedByQuota(ctx, account, reason)
		return false
	}
	// compact 调用点传 requireCompact，退役判定按 compact 映射后的真实上游模型算（V02-T18）。
	if requestedModel != "" && !supportsOpenAIRequestModel(account, requestedModel, requireCompact) {
		return false
	}
	if requireCompact && openAICompactSupportTier(account) == 0 {
		return false
	}
	return true
}

func logOpenAIAccountAutoPausedByQuota(ctx context.Context, account *Account, reason openAIQuotaAutoPauseDecision) {
	if account == nil || !slog.Default().Enabled(ctx, slog.LevelDebug) {
		return
	}
	slog.Debug("account_auto_paused_by_quota",
		"account_id", account.ID,
		"window", reason.window,
		"threshold", reason.threshold,
		"utilization", reason.utilization,
		"reason", reason.reason,
	)
}

func shouldAutoPauseOpenAIAccountByQuota(ctx context.Context, account *Account) (bool, openAIQuotaAutoPauseDecision) {
	if account == nil || !account.IsOpenAI() {
		return false, openAIQuotaAutoPauseDecision{}
	}
	now := time.Now()
	disabled5h := resolveAccountExtraBool(account.Extra, "auto_pause_5h_disabled")
	disabled7d := resolveAccountExtraBool(account.Extra, "auto_pause_7d_disabled")
	threshold5h, threshold7d := resolveOpenAIQuotaAutoPauseThresholds(ctx, account)

	// 自动用卡有独立阈值：达到消费阈值时先退出调度；仅达到普通暂停阈值时，
	// 只有新鲜状态明确存在可用卡才继续放行到消费阈值。
	if config := ResolveOpenAIAutoResetCreditConfig(account); config.Enabled {
		utilization5h, has5h := resolveOpenAIQuotaUtilization(account.Extra, "5h", now)
		utilization7d, has7d := resolveOpenAIQuotaUtilization(account.Extra, "7d", now)
		if has5h && utilization5h >= config.Threshold5h {
			notifyOpenAIAutoResetFromScheduler(account.ID)
			return true, openAIQuotaAutoPauseDecision{window: "5h", threshold: config.Threshold5h, utilization: utilization5h, reason: "quota_auto_reset_pending_5h"}
		}
		if has7d && utilization7d >= config.Threshold7d {
			notifyOpenAIAutoResetFromScheduler(account.ID)
			return true, openAIQuotaAutoPauseDecision{window: "7d", threshold: config.Threshold7d, utilization: utilization7d, reason: "quota_auto_reset_pending_7d"}
		}
		pauseReached5h := !disabled5h && threshold5h > 0 && has5h && utilization5h >= threshold5h
		pauseReached7d := !disabled7d && threshold7d > 0 && has7d && utilization7d >= threshold7d
		if pauseReached5h || pauseReached7d {
			state := openAIAutoResetStateFromExtra(account.Extra)
			if state != nil && state.Status == OpenAIAutoResetStatusAvailable && state.AvailableCount > 0 && !openAIAutoResetStateStale(state, now) {
				return false, openAIQuotaAutoPauseDecision{}
			}
			notifyOpenAIAutoResetFromScheduler(account.ID)
			if pauseReached5h {
				return true, openAIQuotaAutoPauseDecision{window: "5h", threshold: threshold5h, utilization: utilization5h, reason: "quota_auto_reset_credit_check_5h"}
			}
			return true, openAIQuotaAutoPauseDecision{window: "7d", threshold: threshold7d, utilization: utilization7d, reason: "quota_auto_reset_credit_check_7d"}
		}
	}

	if !disabled5h && threshold5h > 0 {
		if utilization, ok := resolveOpenAIQuotaUtilization(account.Extra, "5h", now); ok && utilization >= threshold5h {
			return true, openAIQuotaAutoPauseDecision{window: "5h", threshold: threshold5h, utilization: utilization, reason: "quota_auto_paused_5h"}
		}
	}
	if !disabled7d && threshold7d > 0 {
		if utilization, ok := resolveOpenAIQuotaUtilization(account.Extra, "7d", now); ok && utilization >= threshold7d {
			return true, openAIQuotaAutoPauseDecision{window: "7d", threshold: threshold7d, utilization: utilization, reason: "quota_auto_paused_7d"}
		}
	}
	return false, openAIQuotaAutoPauseDecision{}
}

func resolveOpenAIQuotaAutoPauseThresholds(ctx context.Context, account *Account) (float64, float64) {
	threshold5h, _ := resolveAccountExtraNumber(account.Extra, "auto_pause_5h_threshold")
	threshold7d, _ := resolveAccountExtraNumber(account.Extra, "auto_pause_7d_threshold")
	threshold5h = clamp01(threshold5h)
	threshold7d = clamp01(threshold7d)
	if threshold5h > 0 && threshold7d > 0 {
		return threshold5h, threshold7d
	}
	settings := openAIQuotaAutoPauseSettingsFromContext(ctx)
	if threshold5h <= 0 {
		threshold5h = clamp01(settings.DefaultThreshold5h)
	}
	if threshold7d <= 0 {
		threshold7d = clamp01(settings.DefaultThreshold7d)
	}
	return threshold5h, threshold7d
}

type openAIQuotaAutoPauseCtxKey struct{}

func withOpenAIQuotaAutoPauseSettings(ctx context.Context, settings OpsOpenAIAccountQuotaAutoPauseSettings) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIQuotaAutoPauseCtxKey{}, settings)
}

func openAIQuotaAutoPauseSettingsFromContext(ctx context.Context) OpsOpenAIAccountQuotaAutoPauseSettings {
	if ctx == nil {
		return OpsOpenAIAccountQuotaAutoPauseSettings{}
	}
	settings, _ := ctx.Value(openAIQuotaAutoPauseCtxKey{}).(OpsOpenAIAccountQuotaAutoPauseSettings)
	return settings
}

func (s *OpenAIGatewayService) withOpenAIQuotaAutoPauseContext(ctx context.Context) context.Context {
	if s == nil || s.settingService == nil {
		return ctx
	}
	if ctx != nil {
		if _, exists := ctx.Value(openAIQuotaAutoPauseCtxKey{}).(OpsOpenAIAccountQuotaAutoPauseSettings); exists {
			return ctx
		}
	}
	return withOpenAIQuotaAutoPauseSettings(ctx, s.settingService.GetOpenAIQuotaAutoPauseSettings(ctx))
}

// prioritizeOpenAICompactAccounts re-orders a slice so that accounts with known
// compact support are tried first, followed by unknown, then explicitly unsupported.
// The relative order within each tier is preserved.
func prioritizeOpenAICompactAccounts(accounts []*Account) []*Account {
	if len(accounts) == 0 {
		return nil
	}
	supported := make([]*Account, 0, len(accounts))
	unknown := make([]*Account, 0, len(accounts))
	unsupported := make([]*Account, 0, len(accounts))
	for _, account := range accounts {
		switch openAICompactSupportTier(account) {
		case 2:
			supported = append(supported, account)
		case 1:
			unknown = append(unknown, account)
		default:
			unsupported = append(unsupported, account)
		}
	}
	out := make([]*Account, 0, len(accounts))
	out = append(out, supported...)
	out = append(out, unknown...)
	out = append(out, unsupported...)
	return out
}

// resolveOpenAIAccountUpstreamModelForRequest resolves the upstream model that
// would be sent for a given request, honouring compact-only mappings when the
// caller is on the /responses/compact path.
// resolveOpenAIAccountUpstreamModelForRequest 算出该账号真实出站的上游模型，调度、渠道上游
// 模型限制、GPT-5.5 退役判定都用它，必须和 Forward 的实际改写链一致（V02-T18，按上游
// openai_gateway_scheduling.go:819-866 的最终形态升级，去掉 CCAI 没有的 raw chat 分支）。
func resolveOpenAIAccountUpstreamModelForRequest(account *Account, requestedModel string, requireCompact bool) string {
	// 透传账号只替换认证：forwardOpenAIPassthrough 不套账号 model_mapping，也不做 Codex
	// 规范化；只有 compact 路径对请求模型套 compact_model_mapping。
	if account != nil && account.IsOpenAIPassthroughEnabled() {
		upstreamModel := strings.TrimSpace(requestedModel)
		if upstreamModel == "" {
			return ""
		}
		if requireCompact {
			return resolveOpenAICompactForwardModel(account, upstreamModel)
		}
		return upstreamModel
	}

	// 非透传：先套账号 model_mapping；compact 路径再按映射后的模型套 compact_model_mapping
	// （CCAI Forward 的 compact 映射以 billingModel 为键，不是上游那样先按客户端模型精确匹配），
	// 命中则不再做 OAuth 规范化；否则 OAuth 账号按 normalizeOpenAIModelForUpstream 规范化。
	upstreamModel := resolveOpenAIForwardModel(account, requestedModel, "")
	if upstreamModel == "" {
		return ""
	}
	if requireCompact {
		if compactModel := resolveOpenAICompactForwardModel(account, upstreamModel); compactModel != upstreamModel {
			return compactModel
		}
	}
	return normalizeOpenAIModelForUpstream(account, upstreamModel)
}

// selectAccountForModelWithExclusions 包一层代理断流熔断的 fail-open（V02-T06）：上游只包了
// 调度器路径；CCAI 的旧选号路径（Codex 模型清单、Gemini 兼容、内容中心等）同样经过
// resolveFresh/recheck 的隔离检查，所有候选都在被隔离代理下时也要整轮放行重选。
func (s *OpenAIGatewayService) selectAccountForModelWithExclusions(ctx context.Context, req OpenAIAccountScheduleRequest, countTokensGroup *Group) (*Account, error) {
	ctx = withOpenAISelectionBudget(ctx)
	account, err := s.selectAccountForModelWithExclusionsOnce(ctx, req, countTokensGroup)
	if failure := openAISelectionFailure(ctx); failure != nil {
		return nil, failure
	}
	if !s.shouldRetryOpenAISelectionWithQuarantineBypass(ctx, err, req.RequestedModel) {
		return account, err
	}
	return s.selectAccountForModelWithExclusionsOnce(withOpenAIProxyStreamQuarantineBypass(ctx), req, countTokensGroup)
}

// SelectAccountForCountTokens applies model/account admission without taking a
// generation slot or writing generation session affinity.
func (s *OpenAIGatewayService) SelectAccountForCountTokens(ctx context.Context, groupID *int64, group *Group, model string) (*Account, error) {
	return s.selectAccountForModelWithExclusions(ctx, OpenAIAccountScheduleRequest{GroupID: groupID, RequestedModel: model}, group)
}

// shouldRetryOpenAISelectionWithQuarantineBypass：本轮因无可用账号失败、且熔断确实隔离了代理时，
// 才值得带旁路标记整轮重选一次（上游 da49ce3f2）。
func (s *OpenAIGatewayService) shouldRetryOpenAISelectionWithQuarantineBypass(ctx context.Context, err error, requestedModel string) bool {
	if err == nil || openAIProxyStreamQuarantineBypassed(ctx) {
		return false
	}
	if !errors.Is(err, ErrNoAvailableAccounts) && !errors.Is(err, ErrNoAvailableCompactAccounts) {
		return false
	}
	// 尺寸档位轮次内的 fail-open 交由 selectAccountWithSchedulerBySize 在整轮层级耗尽后统一触发。
	if hasOpenAIImageSizePass(ctx) {
		return false
	}
	blocked := s.getOpenAIProxyStreamCircuit().activeBlockCount(time.Now())
	if blocked == 0 {
		return false
	}
	s.logOpenAIProxyStreamQuarantineFailOpen(requestedModel, blocked)
	return true
}

func (s *OpenAIGatewayService) selectAccountForModelWithExclusionsOnce(ctx context.Context, req OpenAIAccountScheduleRequest, countTokensGroup *Group) (*Account, error) {
	groupID, sessionHash, requestedModel, excludedIDs, requireCompact, stickyAccountID := req.GroupID, req.SessionHash, req.RequestedModel, req.ExcludedIDs, req.RequireCompact, req.StickyAccountID
	if s.checkChannelPricingRestriction(ctx, groupID, requestedModel) {
		slog.Warn("channel pricing restriction blocked request",
			"group_id", derefGroupID(groupID),
			"model", requestedModel)
		return nil, fmt.Errorf("%w supporting model: %s (channel pricing restriction)", ErrNoAvailableAccounts, requestedModel)
	}

	// 1. 尝试粘性会话命中
	// Try sticky session hit
	if account := s.tryStickySessionHit(ctx, groupID, sessionHash, requestedModel, excludedIDs, requireCompact, stickyAccountID); account != nil {
		return account, nil
	}

	// 2. 获取可调度的 OpenAI 账号
	// Get schedulable OpenAI accounts
	accounts, err := s.listSchedulableAccounts(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("query accounts failed: %w", err)
	}

	// 3. 按优先级 + LRU 选择最佳账号
	// Select by priority + LRU
	selected, compactBlocked, selectErr := s.selectBestAccount(ctx, req, accounts, countTokensGroup)
	if selectErr != nil {
		return nil, selectErr
	}

	if selected == nil {
		return nil, openAISelectionModelCooldownErrorWithContext(ctx, noAvailableOpenAISelectionError(requestedModel, compactBlocked), accounts, requestedModel, requireCompact, excludedIDs)
	}

	if req.Controls.LowUpstreamRatePriorityEnabled {
		// The selected DB row is already hydrated. Bind only after the slot and final recheck.
		return selected, nil
	}
	hydrated, err := s.hydrateSelectedAccount(ctx, selected)
	if err != nil {
		return nil, err
	}

	// 4. 设置粘性会话绑定
	// Set sticky session binding
	if sessionHash != "" {
		_ = s.setStickySessionAccountID(ctx, groupID, sessionHash, selected.ID, openaiStickySessionTTL)
	}

	return hydrated, nil
}

// tryStickySessionHit 尝试从粘性会话获取账号。
// 如果命中且账号可用则返回账号；如果账号不可用则清理会话并返回 nil。
//
// tryStickySessionHit attempts to get account from sticky session.
// Returns account if hit and usable; clears session and returns nil if account is unavailable.
func (s *OpenAIGatewayService) tryStickySessionHit(ctx context.Context, groupID *int64, sessionHash, requestedModel string, excludedIDs map[int64]struct{}, requireCompact bool, stickyAccountID int64) *Account {
	if sessionHash == "" {
		return nil
	}

	accountID := stickyAccountID
	if accountID <= 0 {
		var err error
		accountID, err = s.getStickySessionAccountID(ctx, groupID, sessionHash)
		if err != nil || accountID <= 0 {
			return nil
		}
	}

	if _, excluded := excludedIDs[accountID]; excluded {
		return nil
	}
	ctx = withOpenAIImageSizeStickyAccount(ctx, accountID)

	account, err := s.getSchedulableAccount(ctx, accountID)
	if err != nil {
		return nil
	}

	// 检查账号是否需要清理粘性会话
	// Check if sticky session should be cleared
	if shouldClearStickySession(account, requestedModel) || !s.openAIAccountMatchesCurrentGroup(ctx, account, groupID) {
		_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
		return nil
	}

	// 验证账号是否可用于当前请求
	// Verify account is usable for current request
	if !isOpenAIAccountEligibleForRequestWithContext(ctx, account, requestedModel, false) {
		return nil
	}
	if s.isOpenAIAccountRequestRuntimeBlocked(account, requestedModel) {
		_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
		return nil
	}
	account, recheckErr := s.recheckSelectedOpenAIAccountFromDBWithError(ctx, account, requestedModel, requireCompact)
	if recheckErr != nil {
		rememberOpenAISelectionFailure(ctx, recheckErr)
		return nil
	}
	if account == nil || !s.openAIAccountMatchesCurrentGroup(ctx, account, groupID) {
		_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
		return nil
	}
	if (s.openAIGroupRequiresPrivacySet(ctx, groupID) && !account.IsPrivacySet()) || !isCompositeAccountModelRouteAllowed(ctx, account) {
		_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
		return nil
	}
	if groupID != nil && s.needsUpstreamChannelRestrictionCheck(ctx, groupID) &&
		s.isUpstreamModelRestrictedByChannel(ctx, *groupID, account, requestedModel, requireCompact) {
		_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
		return nil
	}
	if vetoed, _ := openAIImageSizeVetoReason(ctx, account); vetoed {
		return nil
	}

	// 刷新会话 TTL 并返回账号
	// Refresh session TTL and return account
	_ = s.refreshStickySessionTTL(ctx, groupID, sessionHash, openaiStickySessionTTL)
	return account
}

// selectBestAccount 从候选账号中选择最佳账号（优先级 + LRU）。
// 返回 nil 表示无可用账号。
//
// selectBestAccount selects the best account from candidates (priority + LRU).
// Returns nil if no available account. The second return reports whether at
// least one candidate was filtered out solely because it lacks compact support
// (only meaningful when requireCompact=true).
func (s *OpenAIGatewayService) selectBestAccount(ctx context.Context, req OpenAIAccountScheduleRequest, accounts []Account, countTokensGroup *Group) (*Account, bool, error) {
	groupID, requestedModel, excludedIDs, requireCompact := req.GroupID, req.RequestedModel, req.ExcludedIDs, req.RequireCompact
	var eligible []*Account
	var selected *Account
	selectedCompactTier := -1
	compactBlocked := false
	needsUpstreamCheck := s.needsUpstreamChannelRestrictionCheck(ctx, groupID)
	requirePrivacy := req.RequirePrivacySet || (countTokensGroup != nil && countTokensGroup.RequirePrivacySet) || (countTokensGroup == nil && s.openAIGroupRequiresPrivacySet(ctx, groupID))

	for i := range accounts {
		acc := &accounts[i]

		// 跳过被排除的账号
		// Skip excluded accounts
		if _, excluded := excludedIDs[acc.ID]; excluded {
			continue
		}

		fresh := s.resolveFreshSchedulableOpenAIAccount(ctx, acc, requestedModel, false)
		if fresh == nil {
			continue
		}
		var recheckErr error
		fresh, recheckErr = s.recheckSelectedOpenAIAccountFromDBWithError(ctx, fresh, requestedModel, false)
		if recheckErr != nil {
			return nil, compactBlocked, fmt.Errorf("recheck OpenAI selection: %w", recheckErr)
		}
		if fresh == nil {
			continue
		}
		if vetoed, _ := openAIImageSizeVetoReason(ctx, fresh); vetoed {
			continue
		}
		if (requirePrivacy && !fresh.IsPrivacySet()) || !isCompositeAccountModelRouteAllowed(ctx, fresh) {
			continue
		}
		if countTokensGroup != nil && countTokensGroup.RequireOAuthOnly && fresh.Type == AccountTypeAPIKey {
			continue
		}
		if needsUpstreamCheck && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, fresh, requestedModel, requireCompact) {
			continue
		}
		compactTier := 0
		if requireCompact {
			compactTier = openAICompactSupportTier(fresh)
			if compactTier == 0 {
				compactBlocked = true
				continue
			}
		}

		if !profitControlAdmitsAccount(ctx, fresh, profitGateFromContext(ctx)) || !fresh.SupportsOpenAIEndpointCapability(req.RequiredCapability) {
			continue
		}
		if req.Controls.LowUpstreamRatePriorityEnabled {
			eligible = append(eligible, fresh)
			continue
		}

		// 选择优先级最高且最久未使用的账号
		// Select highest priority and least recently used
		if selected == nil {
			selected = fresh
			selectedCompactTier = compactTier
			continue
		}

		// compact 模式下高 tier 优先；同 tier 内才比较 priority/LRU。
		if requireCompact && compactTier != selectedCompactTier {
			if compactTier > selectedCompactTier {
				selected = fresh
				selectedCompactTier = compactTier
			}
			continue
		}

		if s.isBetterAccount(fresh, selected) {
			selected = fresh
			selectedCompactTier = compactTier
		}
	}

	if len(eligible) > 0 {
		sort.SliceStable(eligible, func(i, j int) bool { return s.isBetterAccount(eligible[i], eligible[j]) })
		if requireCompact {
			eligible = prioritizeOpenAICompactAccounts(eligible)
		}
		preferLowOpenAIRates(eligible, req.Controls, requireCompact)
		selected = eligible[0]
	}
	return selected, compactBlocked, nil
}

// isBetterAccount 判断 candidate 是否比 current 更优。
// 规则：优先级更高（数值更小）优先；同优先级时，未使用过的优先，其次是最久未使用的。
//
// isBetterAccount checks if candidate is better than current.
// Rules: higher priority (lower value) wins; same priority: never used > least recently used.
func (s *OpenAIGatewayService) isBetterAccount(candidate, current *Account) bool {
	// 优先级更高（数值更小）
	// Higher priority (lower value)
	if candidate.Priority < current.Priority {
		return true
	}
	if candidate.Priority > current.Priority {
		return false
	}

	// 同优先级，比较最后使用时间
	// Same priority, compare last used time
	switch {
	case candidate.LastUsedAt == nil && current.LastUsedAt != nil:
		// candidate 从未使用，优先
		return true
	case candidate.LastUsedAt != nil && current.LastUsedAt == nil:
		// current 从未使用，保持
		return false
	case candidate.LastUsedAt == nil && current.LastUsedAt == nil:
		// 都未使用，保持
		return false
	default:
		// 都使用过，选择最久未使用的
		return candidate.LastUsedAt.Before(*current.LastUsedAt)
	}
}

// SelectAccountWithLoadAwareness selects an account with load-awareness and wait plan.
func (s *OpenAIGatewayService) SelectAccountWithLoadAwareness(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*AccountSelectionResult, error) {
	ctx = withOpenAISelectionBudget(ctx)
	ctx = s.withOpenAIQuotaAutoPauseContext(ctx)
	ctx = s.withOpenAIGroupPrivacyRequirement(ctx, groupID)
	req := OpenAIAccountScheduleRequest{GroupID: groupID, SessionHash: sessionHash, RequestedModel: requestedModel, ExcludedIDs: excludedIDs, RequirePrivacySet: s.openAIGroupRequiresPrivacySet(ctx, groupID)}
	if requestedModel != "" && !profitControlSuppressed(ctx) && !s.isOpenAIAdvancedSchedulerEnabled(ctx) {
		req.Controls = s.schedulerControls(ctx)
	}
	selection, err := s.selectLegacyWithRecheck(s.withOpenAIProfitGate(ctx, groupID), req)
	if failure := openAISelectionFailure(ctx); failure != nil {
		if selection != nil && selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return nil, failure
	}
	return selection, err
}

func (s *OpenAIGatewayService) selectAccountWithLoadAwareness(ctx context.Context, req OpenAIAccountScheduleRequest) (*AccountSelectionResult, error) {
	groupID, sessionHash, requestedModel, excludedIDs, requireCompact := req.GroupID, req.SessionHash, req.RequestedModel, req.ExcludedIDs, req.RequireCompact
	if s.checkChannelPricingRestriction(ctx, groupID, requestedModel) {
		slog.Warn("channel pricing restriction blocked request",
			"group_id", derefGroupID(groupID),
			"model", requestedModel)
		return nil, fmt.Errorf("%w supporting model: %s (channel pricing restriction)", ErrNoAvailableAccounts, requestedModel)
	}

	cfg := s.schedulingConfig()
	needsUpstreamCheck := s.needsUpstreamChannelRestrictionCheck(ctx, groupID)
	requirePrivacy := req.RequirePrivacySet || s.openAIGroupRequiresPrivacySet(ctx, groupID)
	req.RequirePrivacySet = requirePrivacy
	var stickyAccountID int64
	if sessionHash != "" && s.cache != nil {
		if accountID, err := s.getStickySessionAccountID(ctx, groupID, sessionHash); err == nil {
			stickyAccountID = accountID
		}
	}
	ctx = withOpenAIImageSizeStickyAccount(ctx, stickyAccountID)
	finishAcquired := func(account *Account, release func()) (*AccountSelectionResult, error) {
		if !req.Controls.LowUpstreamRatePriorityEnabled {
			return s.newAcquiredSelectionResult(ctx, account, release)
		}
		return s.confirmOpenAISelection(ctx, req, &AccountSelectionResult{Account: account, Acquired: true, ReleaseFunc: release})
	}
	if s.concurrencyService == nil || !cfg.LoadBatchEnabled {
		req.StickyAccountID = stickyAccountID
		for {
			account, err := s.selectAccountForModelWithExclusions(ctx, req, nil)
			if err != nil {
				return nil, err
			}
			result, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
			if errors.Is(err, errOpenAISelectionBudgetExhausted) {
				return nil, err
			}
			if err == nil && result != nil && result.Acquired {
				selected, selectErr := finishAcquired(account, result.ReleaseFunc)
				if selected == nil && selectErr == nil {
					// Do not bind a candidate rejected by the post-acquire DB check.
					if req.ExcludedIDs == nil {
						req.ExcludedIDs = make(map[int64]struct{})
					}
					req.ExcludedIDs[account.ID] = struct{}{}
					continue
				}
				if selected != nil {
					if req.Controls.LowUpstreamRatePriorityEnabled && sessionHash != "" {
						_ = s.setStickySessionAccountID(ctx, groupID, sessionHash, account.ID, openaiStickySessionTTL)
					}
					selected.stickySessionHit = stickyAccountID > 0 && stickyAccountID == account.ID
				}
				return selected, selectErr
			}
			if stickyAccountID > 0 && stickyAccountID == account.ID && s.concurrencyService != nil {
				waitingCount, _ := s.concurrencyService.GetAccountWaitingCount(ctx, account.ID)
				if waitingCount < cfg.StickySessionMaxWaiting {
					return s.newStickySelectionResult(ctx, account, false, nil, &AccountWaitPlan{
						AccountID:      account.ID,
						MaxConcurrency: account.Concurrency,
						Timeout:        cfg.StickySessionWaitTimeout,
						MaxWaiting:     cfg.StickySessionMaxWaiting,
					})
				}
			}
			return s.newSelectionResult(ctx, account, false, nil, &AccountWaitPlan{
				AccountID:      account.ID,
				MaxConcurrency: account.Concurrency,
				Timeout:        cfg.FallbackWaitTimeout,
				MaxWaiting:     cfg.FallbackMaxWaiting,
			})
		}

	}

	accounts, err := s.listSchedulableAccounts(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, ErrNoAvailableAccounts
	}

	isExcluded := func(accountID int64) bool {
		if excludedIDs == nil {
			return false
		}
		_, excluded := excludedIDs[accountID]
		return excluded
	}

	// A saturated sticky queue spills one request without migrating the session.
	stickySpillover := false
	// ============ Layer 1: Sticky session ============
	if sessionHash != "" {
		accountID := stickyAccountID
		if accountID > 0 && !isExcluded(accountID) {
			account, err := s.getSchedulableAccount(ctx, accountID)
			if err == nil {
				clearSticky := shouldClearStickySession(account, requestedModel) || !s.openAIAccountMatchesCurrentGroup(ctx, account, groupID)
				if clearSticky {
					_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
				}
				if !clearSticky && isOpenAIAccountEligibleForRequestWithContext(ctx, account, requestedModel, false) {
					var recheckErr error
					account, recheckErr = s.recheckSelectedOpenAIAccountFromDBWithError(ctx, account, requestedModel, requireCompact)
					if recheckErr != nil {
						rememberOpenAISelectionFailure(ctx, recheckErr)
						return nil, fmt.Errorf("recheck OpenAI selection: %w", recheckErr)
					}
					if account == nil {
						_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
					} else if !s.openAIAccountMatchesCurrentGroup(ctx, account, groupID) {
						_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
					} else if requirePrivacy && !account.IsPrivacySet() {
						_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
					} else if !isCompositeAccountModelRouteAllowed(ctx, account) {
						_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
					} else if s.isOpenAIAccountRequestRuntimeBlocked(account, requestedModel) {
						_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
					} else if needsUpstreamCheck && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, account, requestedModel, requireCompact) {
						_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
					} else if vetoed, _ := openAIImageSizeVetoReason(ctx, account); vetoed {
						// 显式尺寸档位与粘性账号不符：不删除绑定，本轮交给负载均衡选允许该档位的账号。
					} else {
						result, err := s.tryAcquireAccountSlot(ctx, accountID, account.Concurrency)
						if errors.Is(err, errOpenAISelectionBudgetExhausted) {
							return nil, err
						}
						if err == nil && result != nil && result.Acquired {
							selection, selectErr := finishAcquired(account, result.ReleaseFunc)
							if selectErr != nil {
								return nil, selectErr
							}
							if selection != nil {
								_ = s.refreshStickySessionTTL(ctx, groupID, sessionHash, openaiStickySessionTTL)
								selection.stickySessionHit = true
								return selection, nil
							}
							_ = s.deleteStickySessionAccountID(ctx, groupID, sessionHash)
						} else {
							waitingCount, _ := s.concurrencyService.GetAccountWaitingCount(ctx, accountID)
							stickySpillover = waitingCount >= cfg.StickySessionMaxWaiting
							if waitingCount < cfg.StickySessionMaxWaiting {
								return s.newStickySelectionResult(ctx, account, false, nil, &AccountWaitPlan{
									AccountID:      accountID,
									MaxConcurrency: account.Concurrency,
									Timeout:        cfg.StickySessionWaitTimeout,
									MaxWaiting:     cfg.StickySessionMaxWaiting,
								})
							}
						}
					}
				}
			}
		}
	}

	// ============ Layer 2: Load-aware selection ============
	baseCandidateCount := 0
	candidates := make([]*Account, 0, len(accounts))
	for i := range accounts {
		acc := &accounts[i]
		if isExcluded(acc.ID) {
			continue
		}
		// Scheduler snapshots can be temporarily stale (bucket rebuild is throttled);
		// re-check schedulability here so recently rate-limited/overloaded accounts
		// are not selected again before the bucket is rebuilt.
		if !acc.IsSchedulable() {
			continue
		}
		if s.isOpenAIAccountRequestRuntimeBlocked(acc, requestedModel) {
			continue
		}
		if paused, reason := shouldAutoPauseOpenAIAccountByQuota(ctx, acc); paused {
			logOpenAIAccountAutoPausedByQuota(ctx, acc, reason)
			continue
		}
		if (requirePrivacy && !acc.IsPrivacySet()) || !isCompositeAccountModelRouteAllowed(ctx, acc) {
			continue
		}
		if vetoed, _ := openAIImageSizeVetoReason(ctx, acc); vetoed {
			continue
		}
		if (requestedModel != "" && !supportsOpenAIRequestModel(acc, requestedModel, requireCompact)) || openAIRequestModelRateLimitedWithContext(ctx, acc, requestedModel, requireCompact) {
			continue
		}
		if needsUpstreamCheck && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, acc, requestedModel, requireCompact) {
			continue
		}
		if !acc.IsOpenAI() || !acc.SupportsOpenAIEndpointCapability(req.RequiredCapability) || !profitControlAdmitsAccount(ctx, acc, profitGateFromContext(ctx)) {
			continue
		}
		baseCandidateCount++
		candidates = append(candidates, acc)
	}

	if len(candidates) == 0 {
		return nil, openAISelectionModelCooldownErrorWithContext(ctx, ErrNoAvailableAccounts, accounts, requestedModel, requireCompact, excludedIDs)
	}

	accountLoads := make([]AccountWithConcurrency, 0, len(candidates))
	for _, acc := range candidates {
		accountLoads = append(accountLoads, AccountWithConcurrency{
			ID:             acc.ID,
			MaxConcurrency: acc.EffectiveLoadFactor(),
		})
	}

	tryAcquireFromLoadMap := func(loadMap map[int64]*AccountLoadInfo) (*AccountSelectionResult, bool, error) {
		var available []accountWithLoad
		for _, acc := range candidates {
			loadInfo := loadMap[acc.ID]
			if loadInfo == nil {
				loadInfo = &AccountLoadInfo{AccountID: acc.ID}
			}
			if loadInfo.LoadRate < 100 {
				available = append(available, accountWithLoad{
					account:  acc,
					loadInfo: loadInfo,
				})
			}
		}

		if len(available) == 0 {
			return nil, false, nil
		}

		sort.SliceStable(available, func(i, j int) bool {
			a, b := available[i], available[j]
			if a.account.Priority != b.account.Priority {
				return a.account.Priority < b.account.Priority
			}
			if a.loadInfo.LoadRate != b.loadInfo.LoadRate {
				return a.loadInfo.LoadRate < b.loadInfo.LoadRate
			}
			switch {
			case a.account.LastUsedAt == nil && b.account.LastUsedAt != nil:
				return true
			case a.account.LastUsedAt != nil && b.account.LastUsedAt == nil:
				return false
			case a.account.LastUsedAt == nil && b.account.LastUsedAt == nil:
				return false
			default:
				return a.account.LastUsedAt.Before(*b.account.LastUsedAt)
			}
		})
		shuffleWithinSortGroups(available)

		selectionOrder := make([]*Account, 0, len(available))
		for _, item := range available {
			selectionOrder = append(selectionOrder, item.account)
		}
		if requireCompact {
			selectionOrder = prioritizeOpenAICompactAccounts(selectionOrder)
		}
		preferLowOpenAIRates(selectionOrder, req.Controls, requireCompact)

		for _, account := range selectionOrder {
			fresh := s.resolveFreshSchedulableOpenAIAccount(ctx, account, requestedModel, false)
			if fresh == nil {
				continue
			}
			fresh = s.recheckSelectedOpenAIAccountFromDB(ctx, fresh, requestedModel, requireCompact)
			if fresh == nil {
				continue
			}
			if (requirePrivacy && !fresh.IsPrivacySet()) || !isCompositeAccountModelRouteAllowed(ctx, fresh) {
				continue
			}
			if vetoed, _ := openAIImageSizeVetoReason(ctx, fresh); vetoed {
				continue
			}
			if needsUpstreamCheck && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, fresh, requestedModel, requireCompact) {
				continue
			}
			result, err := s.tryAcquireAccountSlot(ctx, fresh.ID, fresh.Concurrency)
			if err == nil && result != nil && result.Acquired {
				selection, selectErr := finishAcquired(fresh, result.ReleaseFunc)
				if selectErr != nil {
					return nil, true, selectErr
				}
				if selection == nil {
					continue
				}
				if sessionHash != "" && !stickySpillover {
					_ = s.setStickySessionAccountID(ctx, groupID, sessionHash, fresh.ID, openaiStickySessionTTL)
				}
				return selection, true, nil
			}
		}
		return nil, true, nil
	}

	loadMap, err := s.concurrencyService.GetAccountsLoadBatch(ctx, accountLoads)
	if err != nil {
		ordered := append([]*Account(nil), candidates...)
		sortAccountsByPriorityAndLastUsed(ordered, false)
		if requireCompact {
			ordered = prioritizeOpenAICompactAccounts(ordered)
		}
		preferLowOpenAIRates(ordered, req.Controls, requireCompact)
		for _, acc := range ordered {
			fresh := s.resolveFreshSchedulableOpenAIAccount(ctx, acc, requestedModel, false)
			if fresh == nil {
				continue
			}
			fresh = s.recheckSelectedOpenAIAccountFromDB(ctx, fresh, requestedModel, requireCompact)
			if fresh == nil {
				continue
			}
			if (requirePrivacy && !fresh.IsPrivacySet()) || !isCompositeAccountModelRouteAllowed(ctx, fresh) {
				continue
			}
			if vetoed, _ := openAIImageSizeVetoReason(ctx, fresh); vetoed {
				continue
			}
			if needsUpstreamCheck && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, fresh, requestedModel, requireCompact) {
				continue
			}
			result, err := s.tryAcquireAccountSlot(ctx, fresh.ID, fresh.Concurrency)
			if err == nil && result != nil && result.Acquired {
				selection, selectErr := finishAcquired(fresh, result.ReleaseFunc)
				if selectErr != nil {
					return nil, selectErr
				}
				if selection == nil {
					continue
				}
				if sessionHash != "" && !stickySpillover {
					_ = s.setStickySessionAccountID(ctx, groupID, sessionHash, fresh.ID, openaiStickySessionTTL)
				}
				return selection, nil
			}
		}
	} else {
		if selection, attempted, selectErr := tryAcquireFromLoadMap(loadMap); selectErr != nil {
			return nil, selectErr
		} else if selection != nil {
			return selection, nil
		} else if attempted {
			if freshLoadMap, loadErr := s.concurrencyService.GetAccountsLoadBatchFresh(ctx, accountLoads); loadErr == nil {
				if selection, _, selectErr := tryAcquireFromLoadMap(freshLoadMap); selectErr != nil {
					return nil, selectErr
				} else if selection != nil {
					return selection, nil
				}
			}
		}
	}

	// ============ Layer 3: Fallback wait ============
	sortAccountsByPriorityAndLastUsed(candidates, false)
	if requireCompact {
		candidates = prioritizeOpenAICompactAccounts(candidates)
	}
	preferLowOpenAIRates(candidates, req.Controls, requireCompact)
	for _, acc := range candidates {
		fresh := s.resolveFreshSchedulableOpenAIAccount(ctx, acc, requestedModel, false)
		if fresh == nil {
			continue
		}
		fresh = s.recheckSelectedOpenAIAccountFromDB(ctx, fresh, requestedModel, requireCompact)
		if fresh == nil {
			continue
		}
		if vetoed, _ := openAIImageSizeVetoReason(ctx, fresh); vetoed {
			continue
		}
		if needsUpstreamCheck && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, fresh, requestedModel, requireCompact) {
			continue
		}
		return s.newSelectionResult(ctx, fresh, false, nil, &AccountWaitPlan{
			AccountID:      fresh.ID,
			MaxConcurrency: fresh.Concurrency,
			Timeout:        cfg.FallbackWaitTimeout,
			MaxWaiting:     cfg.FallbackMaxWaiting,
		})
	}

	if requireCompact && baseCandidateCount > 0 {
		return nil, ErrNoAvailableCompactAccounts
	}
	return nil, ErrNoAvailableAccounts
}

func (s *OpenAIGatewayService) listSchedulableAccounts(ctx context.Context, groupID *int64) ([]Account, error) {
	_, pinned := compositePlatformForGroup(ctx, groupID)
	if s.schedulerSnapshot != nil {
		accounts, _, err := s.schedulerSnapshot.ListSchedulableAccounts(ctx, groupID, PlatformOpenAI, false)
		return s.filterAlphaSearchAccounts(ctx, accounts), err
	}
	var accounts []Account
	var err error
	if s.cfg != nil && s.cfg.RunMode == config.RunModeSimple && !pinned {
		accounts, err = s.accountRepo.ListSchedulableByPlatform(ctx, PlatformOpenAI)
	} else if groupID != nil {
		accounts, err = s.accountRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, PlatformOpenAI)
	} else {
		accounts, err = s.accountRepo.ListSchedulableUngroupedByPlatform(ctx, PlatformOpenAI)
	}
	if err != nil {
		return nil, fmt.Errorf("query accounts failed: %w", err)
	}
	return s.filterAlphaSearchAccounts(ctx, accounts), nil
}

func (s *OpenAIGatewayService) tryAcquireAccountSlot(ctx context.Context, accountID int64, maxConcurrency int) (*AcquireResult, error) {
	if err := reserveOpenAISelectionAttempt(ctx, false); err != nil {
		rememberOpenAISelectionFailure(ctx, err)
		return nil, err
	}
	if s.concurrencyService == nil {
		return &AcquireResult{Acquired: true, ReleaseFunc: func() {}}, nil
	}
	return s.concurrencyService.AcquireAccountSlot(ctx, accountID, maxConcurrency)
}

func (s *OpenAIGatewayService) resolveFreshSchedulableOpenAIAccount(ctx context.Context, account *Account, requestedModel string, requireCompact bool) *Account {
	if account == nil {
		return nil
	}

	fresh := account
	if s.schedulerSnapshot != nil {
		current, err := s.getSchedulableAccount(ctx, account.ID)
		if err != nil || current == nil {
			return nil
		}
		fresh = current
	}

	if (s.rateLimitService != nil && s.rateLimitService.ApplyAccountSchedulingThreshold(ctx, fresh)) || !isOpenAIAccountEligibleForRequestWithContext(ctx, fresh, requestedModel, requireCompact) {
		return nil
	}
	if s.isOpenAIAccountRequestRuntimeBlocked(fresh, requestedModel) {
		return nil
	}
	if s.isOpenAIProxyStreamQuarantined(ctx, fresh) {
		return nil
	}
	return fresh
}

func (s *OpenAIGatewayService) recheckSelectedOpenAIAccountFromDB(ctx context.Context, account *Account, requestedModel string, requireCompact bool) *Account {
	fresh, err := s.recheckSelectedOpenAIAccountFromDBWithError(ctx, account, requestedModel, requireCompact)
	rememberOpenAISelectionFailure(ctx, err)
	return fresh
}

func (s *OpenAIGatewayService) recheckSelectedOpenAIAccountFromDBWithError(ctx context.Context, account *Account, requestedModel string, requireCompact bool) (*Account, error) {
	if account == nil {
		return nil, nil
	}
	if err := reserveOpenAISelectionAttempt(ctx, true); err != nil {
		return nil, err
	}
	if s.schedulerSnapshot == nil || s.accountRepo == nil {
		if (s.rateLimitService != nil && s.rateLimitService.ApplyAccountSchedulingThreshold(ctx, account)) || !isOpenAIAccountEligibleForRequestWithContext(ctx, account, requestedModel, requireCompact) {
			return nil, nil
		}
		if s.isOpenAITeamDurablyBlocked(ctx, account) || s.isOpenAIProxyStreamQuarantined(ctx, account) {
			return nil, nil
		}
		return account, nil
	}

	latest, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if latest == nil || latest.ID != account.ID {
		return nil, nil
	}
	return s.validateOpenAIDBAccount(ctx, latest, requestedModel, requireCompact), nil
}

func (s *OpenAIGatewayService) validateOpenAIDBAccount(ctx context.Context, latest *Account, requestedModel string, requireCompact bool) *Account {
	if !s.alphaSearchSelectionAllows(ctx, latest) || (s.rateLimitService != nil && s.rateLimitService.ApplyAccountSchedulingThreshold(ctx, latest)) || !isOpenAIAccountEligibleForRequestWithContext(ctx, latest, requestedModel, requireCompact) {
		return nil
	}
	if s.isOpenAITeamDurablyBlocked(ctx, latest) {
		return nil
	}
	if s.isOpenAIAccountRequestRuntimeBlocked(latest, requestedModel) {
		return nil
	}
	if s.isOpenAIProxyStreamQuarantined(ctx, latest) {
		return nil
	}
	return latest
}

// isOpenAITeamDurablyBlocked closes the interval between another instance
// writing a Team block and this instance consuming its scheduler outbox. The
// scheduler snapshot is intentionally eventually consistent, while a Team
// workspace block must take effect across every instance before selection.
func (s *OpenAIGatewayService) isOpenAITeamDurablyBlocked(ctx context.Context, account *Account) bool {
	if s == nil || s.rateLimitService == nil || account == nil {
		return false
	}
	teamID := account.GetChatGPTAccountID()
	if teamID == "" {
		return false
	}
	checkCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	active, err := s.rateLimitService.HasActiveOpenAITeamBlockForTeam(checkCtx, teamID)
	if err != nil {
		// Durable state is the source of truth. Do not route through a Team when
		// it cannot be checked, because the alternative can bypass a workspace
		// circuit breaker on another application instance.
		slog.Error("openai_team_workspace_selection_check_failed", "account_id", account.ID, "team_id", teamID, "error", err)
		return true
	}
	return active
}

func (s *OpenAIGatewayService) getSchedulableAccount(ctx context.Context, accountID int64) (*Account, error) {
	var (
		account *Account
		err     error
	)
	if s.schedulerSnapshot != nil {
		account, err = s.schedulerSnapshot.GetAccount(ctx, accountID)
	} else {
		account, err = s.accountRepo.GetByID(ctx, accountID)
	}
	if err != nil || account == nil {
		return account, err
	}
	return account, nil
}

func (s *OpenAIGatewayService) hydrateSelectedAccount(ctx context.Context, account *Account) (*Account, error) {
	if account == nil || s.schedulerSnapshot == nil {
		return account, nil
	}
	hydrated, err := s.schedulerSnapshot.GetAccount(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	if hydrated == nil {
		return nil, fmt.Errorf("selected openai account %d not found during hydration", account.ID)
	}
	if s.isOpenAITeamDurablyBlocked(ctx, hydrated) {
		return nil, fmt.Errorf("selected openai account %d belongs to a blocked Team workspace", account.ID)
	}
	return hydrated, nil
}

func (s *OpenAIGatewayService) newSelectionResult(ctx context.Context, account *Account, acquired bool, release func(), waitPlan *AccountWaitPlan) (*AccountSelectionResult, error) {
	hydrated, err := s.hydrateSelectedAccount(ctx, account)
	if err != nil {
		return nil, err
	}
	return &AccountSelectionResult{
		Account:     hydrated,
		Acquired:    acquired,
		ReleaseFunc: release,
		WaitPlan:    waitPlan,
	}, nil
}

func (s *OpenAIGatewayService) newAcquiredSelectionResult(ctx context.Context, account *Account, release func()) (*AccountSelectionResult, error) {
	selection, err := s.newSelectionResult(ctx, account, true, release, nil)
	if err != nil && release != nil {
		release()
	}
	return selection, err
}

func (s *OpenAIGatewayService) schedulingConfig() config.GatewaySchedulingConfig {
	if s.cfg != nil {
		return s.cfg.Gateway.Scheduling
	}
	return config.GatewaySchedulingConfig{
		StickySessionMaxWaiting:  3,
		StickySessionWaitTimeout: 45 * time.Second,
		FallbackWaitTimeout:      30 * time.Second,
		FallbackMaxWaiting:       100,
		LoadBatchEnabled:         true,
		SlotCleanupInterval:      30 * time.Second,
	}
}

// GetAccessToken gets the access token for an OpenAI account
func (s *OpenAIGatewayService) GetAccessToken(ctx context.Context, account *Account) (string, string, error) {
	switch account.Type {
	case AccountTypeOAuth:
		if account.IsOpenAIAgentIdentity() {
			return "", OpenAIAuthModeAgentIdentity, nil
		}
		if account.Platform == PlatformGrok {
			if s.grokTokenProvider != nil {
				accessToken, err := s.grokTokenProvider.GetAccessToken(ctx, account)
				if err != nil {
					return "", "", err
				}
				return accessToken, "oauth", nil
			}
			accessToken := account.GetGrokAccessToken()
			if accessToken == "" {
				return "", "", errors.New("access_token not found in credentials")
			}
			return accessToken, "oauth", nil
		}
		// 使用 TokenProvider 获取缓存的 token
		if s.openAITokenProvider != nil {
			accessToken, err := s.openAITokenProvider.GetAccessToken(ctx, account)
			if err != nil {
				return "", "", err
			}
			return accessToken, "oauth", nil
		}
		// 降级：TokenProvider 未配置时直接从账号读取
		accessToken := account.GetOpenAIAccessToken()
		if accessToken == "" {
			return "", "", errors.New("access_token not found in credentials")
		}
		return accessToken, "oauth", nil
	case AccountTypeSetupToken:
		// OpenAI setup token 只用于推理，没有 refresh-token 生命周期，
		// 走与 OAuth 相同的 Codex 转发协议。
		if !account.IsOpenAIOAuthLike() {
			return "", "", fmt.Errorf("unsupported account type: %s", account.Type)
		}
		accessToken := account.GetOpenAIAccessToken()
		if accessToken == "" {
			return "", "", errors.New("access_token not found in credentials")
		}
		return accessToken, "oauth", nil
	case AccountTypeAPIKey:
		if account.Platform == PlatformGrok {
			apiKey := strings.TrimSpace(account.GetCredential("api_key"))
			if apiKey == "" {
				return "", "", errors.New("api_key not found in credentials")
			}
			return apiKey, "apikey", nil
		}
		apiKey := account.GetOpenAIProtocolAPIKey()
		if apiKey == "" {
			return "", "", errors.New("api_key not found in credentials")
		}
		return apiKey, "apikey", nil
	default:
		return "", "", fmt.Errorf("unsupported account type: %s", account.Type)
	}
}

func (s *OpenAIGatewayService) shouldFailoverUpstreamError(ctx context.Context, statusCode int) bool {
	if failoverOnAnyHTTPError(ctx, s.cfg, statusCode) {
		return true
	}
	switch statusCode {
	case 401, 402, 403, 429, 529:
		return true
	default:
		return statusCode >= 500
	}
}

func (s *OpenAIGatewayService) shouldFailoverOpenAIUpstreamResponse(ctx context.Context, statusCode int, upstreamMsg string, upstreamBody []byte) bool {
	// cyber_policy：不换号，直接透传给客户端
	if detected, _, _ := detectOpenAICyberPolicy(upstreamBody); detected {
		return false
	}
	// 上下文超限是确定性请求失败，换号无意义且不能降账号健康
	if isOpenAIContextWindowError(upstreamMsg, upstreamBody) {
		return false
	}
	// 非上下文窗口 413 属于账号/网关侧请求体上限，必须禁同号重试并切到其他账号
	if isOpenAIRequestBodyTooLargeError(statusCode, upstreamMsg, upstreamBody) {
		return true
	}
	// 请求级容量削减应允许按故障转移策略恢复
	if isOpenAIRequestScopedCapacityShed(upstreamMsg, upstreamBody) {
		return true
	}
	// 内容审核 / 图片用户错误：换号无意义，直接返回给用户（不受任意错误换号开关影响）
	if statusCode < 500 && isUserContentRejectionBody(upstreamBody) {
		return false
	}
	if statusCode == 400 && !isOpenAITransientProcessingError(statusCode, upstreamMsg, upstreamBody) && !isOpenAIModelUnavailableError(upstreamBody) {
		return false
	}
	if s.shouldFailoverUpstreamError(ctx, statusCode) {
		return true
	}
	return isOpenAITransientProcessingError(statusCode, upstreamMsg, upstreamBody)
}

func (s *OpenAIGatewayService) shouldRetryOpenAIHTTPStreamFailover(accountID int64, err error) bool {
	if s == nil || accountID <= 0 || err == nil {
		return false
	}
	var failoverErr *UpstreamFailoverError
	if !errors.As(err, &failoverErr) || failoverErr == nil || !failoverErr.RetryableOnSameAccount {
		return false
	}
	if failoverErr.Reason == GatewayFailureReasonPreOutput || failoverErr.Reason == GatewayFailureReasonPoolStatus {
		return false
	}
	if failoverErr.StatusCode != 0 && failoverErr.StatusCode != http.StatusBadGateway && failoverErr.StatusCode != http.StatusTooManyRequests {
		return false
	}
	_, loaded := s.openaiHTTPRetryOnce.LoadOrStore(accountID, struct{}{})
	return !loaded
}

func (s *OpenAIGatewayService) clearOpenAIHTTPStreamRetry(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.openaiHTTPRetryOnce.Delete(accountID)
}

func (s *OpenAIGatewayService) handleFailoverSideEffects(ctx context.Context, resp *http.Response, account *Account, responseBody []byte, canonicalModel ...string) bool {
	if resp == nil {
		return false
	}
	return s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, responseBody, canonicalModel...)
}

func applyCodexClientMetadataToBody(body []byte, account *Account) ([]byte, bool, error) {
	if account == nil || strings.TrimSpace(account.GetOpenAIDeviceID()) == "" {
		return body, false, nil
	}
	metadata := gjson.GetBytes(body, "client_metadata")
	if metadata.Exists() && !metadata.IsObject() {
		return body, false, nil
	}
	const key = "client_metadata.x-codex-installation-id"
	if strings.TrimSpace(gjson.GetBytes(body, key).String()) != "" {
		return body, false, nil
	}
	next, err := sjson.SetBytes(body, key, strings.TrimSpace(account.GetOpenAIDeviceID()))
	if err != nil {
		return body, false, err
	}
	return next, true, nil
}

// Forward forwards request to OpenAI API
func (s *OpenAIGatewayService) Forward(ctx context.Context, c *gin.Context, account *Account, body []byte) (*OpenAIForwardResult, error) {
	// Keep the decoded graph available within this attempt, including same-account
	// retries, but never retain it while the handler selects another account.
	defer releaseOpenAIParsedRequestBody(c)
	startTime := time.Now()
	beginUpstreamResponseModelObservation(c) // V03-R11：每次转发尝试重置上游响应模型观测
	// The actual upstream endpoint belongs to this attempt only. Failover reuses
	// one Gin context, so never inherit the previous account's endpoint.
	ClearActualOpenAIUpstreamEndpoint(c)
	// failover 会在同一个 *gin.Context 上重试下一个账号，先清掉上一次请求的工具映射。
	clearOpenAIResponsesNamespaceNames(c)
	clearOpenAIResponsesClientToolMapping(c)
	if c != nil {
		c.Set(codexToolNameReverseKey, nil)
	}
	// V04：WS 执行作用域按原始请求体捕获一次，后续重试复用首次记录。
	if c != nil {
		if _, captured := c.Get(openAIWSOriginalExecutionScopeKey); !captured {
			CaptureOpenAIWSExecutionScope(c, body)
		}
	}

	restrictionResult := s.detectCodexClientRestriction(c, account)
	apiKeyID := getAPIKeyIDFromContext(c)
	logCodexCLIOnlyDetection(ctx, c, account, apiKeyID, restrictionResult, body)
	if restrictionResult.Enabled && !restrictionResult.Matched {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{
			"error": gin.H{
				"type":    "forbidden_error",
				"message": "This account only allows Codex official clients",
			},
		})
		return nil, errors.New("codex_cli_only restriction: only codex official clients are allowed")
	}

	// Legacy Chat Completions-shaped ingress must converge on native Responses
	// input before schema sanitization: chat-style tools are converted into the
	// native shape here, so a later pass can repair their schemas too. Native
	// input is authoritative; only an absent input is converted from messages,
	// and the legacy aliases are removed either way.
	legacyIngressBody, legacyIngressChanged, legacyIngressErr := normalizeOpenAIResponsesLegacyIngress(body)
	if legacyIngressErr != nil {
		return nil, legacyIngressErr
	}
	if legacyIngressChanged {
		body = legacyIngressBody
	}

	// 工具 Schema 净化必须先于所有分流：OAuth / API Key / 透传 / CN / Grok / WS
	// 上游都会把 tools 原样带给上游，坏 schema（type:null、required:null、
	// 根级联合、lookaround pattern）会在账号池里反复重放出 400。
	if sanitizedBody, schemaChanged, schemaErr := sanitizeOpenAIResponsesToolSchemasForPlatform(body, account.Platform); schemaErr != nil {
		return nil, schemaErr
	} else if schemaChanged {
		body = sanitizedBody
	}

	// Codex compact 的 GPT-5.6 max 兼容必须在分流前落到 body：透传、原生
	// Responses 和后续重试都复用这份请求体，审计值也随之变成 xhigh。
	normalizedBody, normalized, normalizeErr := normalizeOpenAICodexCompactReasoningEffortForAccount(c, account, body)
	if normalizeErr != nil {
		return nil, normalizeErr
	}
	if normalized {
		body = normalizedBody
	}

	originalBody := body
	rememberOpenCodeInboundBody(c, originalBody)
	rememberOpenAIResponsesClientInstructions(c, body)
	reqModel, reqStream, promptCacheKey := extractOpenAIRequestMetaFromBody(body)
	originalModel := reqModel
	ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	effort := strings.ToLower(gjson.GetBytes(body, "reasoning.effort").String())
	ctx = context.WithValue(ctx, openAIHighEffortContextKey{}, effort == "high" || effort == "xhigh")
	if account.IsGrok() {
		return s.forwardGrokResponses(ctx, c, account, body, originalModel, reqStream, startTime)
	}
	if account.IsOpenAIApiKey() {
		// API-key Responses upstreams reject two semantically empty shapes:
		// parallel_tool_calls without tools, and replayed reasoning history when
		// the request explicitly disables server-side storage. Both rewrites are
		// local to the input graph and leave previous_response_id (and every
		// other byte) untouched so continuation still works.
		if next, changed, normalizeErr := normalizeOpenAIParallelToolCallsWithoutTools(body); normalizeErr != nil {
			return nil, normalizeErr
		} else if changed {
			body = next
			originalBody = next
		}
		if next, changed, normalizeErr := normalizeOpenAIAPIKeyStoreFalseReasoningReplay(body, isOpenAIResponsesCompactPath(c)); normalizeErr != nil {
			return nil, normalizeErr
		} else if changed {
			body = next
			originalBody = next
		}
		reqModel, reqStream, promptCacheKey = extractOpenAIRequestMetaFromBody(body)
		originalModel = reqModel
		ctx = upstreamErrorModelContext(ctx, []string{originalModel})
	}
	// 上游协议统一由 resolveUpstreamProtocolForRequest 判定（按模型分流或账号配置了
	// credentials.protocol_rules 时按映射后的模型匹配规则，并结合模型协议目录）。
	routingModel := upstreamRoutingModel(account, body, "")
	if account.IsOpenCodeGo() && IsOpenCodeUnsupportedModel(routingModel) {
		return nil, writeOpenCodeUnsupportedModelError(c, false, routingModel)
	}
	upstreamProtocol, routeErr := s.resolveUpstreamProtocolForRequest(ctx, account, APIProtocolResponses, routingModel, body)
	if routeErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": gin.H{
				"type":    "invalid_request_error",
				"message": routeErr.Error(),
			},
		})
		return nil, routeErr
	}
	switch upstreamProtocol {
	case APIProtocolAnthropic:
		return s.forwardResponsesViaNativeAnthropic(ctx, c, account, body, "")
	case APIProtocolChatCompletions:
		return s.forwardResponsesViaRawChatCompletions(ctx, c, account, body)
	}
	if account.IsOpenAIOAuthLike() {
		sanitizedBody, changed, sanitizeErr := sanitizeOpenAIResponsesOrphanToolOutputsBody(body)
		if sanitizeErr != nil {
			return nil, sanitizeErr
		}
		if changed {
			body = sanitizedBody
			originalBody = sanitizedBody
			reqModel, reqStream, promptCacheKey = extractOpenAIRequestMetaFromBody(sanitizedBody)
			originalModel = reqModel
			ctx = upstreamErrorModelContext(ctx, []string{originalModel})
		}
	}
	if account.Platform == PlatformOpenAI && account.Type == AccountTypeAPIKey {
		sanitizedBody, changed, sanitizeErr := sanitizeOpenAIResponsesInputItemIDs(body)
		if sanitizeErr != nil {
			return nil, fmt.Errorf("sanitize OpenAI Responses input item IDs: %w", sanitizeErr)
		}
		if changed {
			body = sanitizedBody
			originalBody = sanitizedBody
			reqModel, reqStream, promptCacheKey = extractOpenAIRequestMetaFromBody(sanitizedBody)
			originalModel = reqModel
			ctx = upstreamErrorModelContext(ctx, []string{originalModel})
		}
	}

	compatMessagesBridge := isOpenAICompatMessagesBridgeBody(body)
	setOpenAICompatMessagesBridgeContext(c, compatMessagesBridge)

	isCodexCLI := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) || (s.cfg != nil && s.cfg.Gateway.ForceCodexCLI)
	wsDecision := s.getOpenAIWSProtocolResolver().Resolve(account)
	clientTransport := GetOpenAIClientTransport(c)
	// 仅允许 WS 入站请求走 WS 上游，避免出现 HTTP -> WS 协议混用。
	wsDecision = resolveOpenAIWSDecisionByClientTransport(wsDecision, clientTransport)
	if c != nil {
		c.Set("openai_ws_transport_decision", string(wsDecision.Transport))
		c.Set("openai_ws_transport_reason", wsDecision.Reason)
	}
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
		logOpenAIWSModeDebug(
			"selected account_id=%d account_type=%s transport=%s reason=%s model=%s stream=%v",
			account.ID,
			account.Type,
			normalizeOpenAIWSLogValue(string(wsDecision.Transport)),
			normalizeOpenAIWSLogValue(wsDecision.Reason),
			reqModel,
			reqStream,
		)
	}
	// 当前仅支持 WSv2；WSv1 命中时直接返回错误，避免出现“配置可开但行为不确定”。
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocket {
		if c != nil {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": "OpenAI WSv1 is temporarily unsupported. Please enable responses_websockets_v2.",
				},
			})
		}
		return nil, errors.New("openai ws v1 is temporarily unsupported; use ws v2")
	}
	passthroughEnabled := account.IsOpenAIPassthroughEnabled()
	// namespace 工具处理必须在图片意图判定之后、上游序列化之前：handler 层
	// （ClassifyCodexImageRequest / PrepareCodexImageRouteRequest）已读完
	// input[].namespace=image_gen 的续写信号；下面的摊平显式排除 image_gen，
	// 清理只动 input 顶层条目的 namespace，Forward 内的图片意图判定读 tools/tool_choice。
	compactPath := isOpenAIResponsesCompactPath(c)
	namespaceBodyChanged := false
	if shouldFlattenOpenAIResponsesNamespaces(account, wsDecision.Transport, passthroughEnabled, compactPath) {
		flattened, flattenErr := flattenOpenAIResponsesNamespaces(c, body)
		if flattenErr != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, flattenErr.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": flattenErr.Error(),
					"param":   "tools",
				},
			})
			return nil, flattenErr
		}
		if !bytes.Equal(flattened, body) {
			body = flattened
			namespaceBodyChanged = true
		}
	}
	if shouldStripOpenAIResponsesInputNamespaces(account, wsDecision.Transport, passthroughEnabled) {
		keepToolCallNamespaces := shouldKeepOpenAIResponsesToolCallNamespaces(
			account, wsDecision.Transport, passthroughEnabled, compactPath, body,
		)
		stripped, stripErr := stripOpenAIResponsesInputNamespaces(body, keepToolCallNamespaces)
		if stripErr != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, stripErr.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": stripErr.Error(),
					"param":   "input",
				},
			})
			return nil, stripErr
		}
		if !bytes.Equal(stripped, body) {
			body = stripped
			namespaceBodyChanged = true
		}
	}
	if namespaceBodyChanged {
		// handler 预校验缓存的是改写前的请求体；后续 reqBody 重新序列化会把旧 namespace 写回。
		originalBody = body
		releaseOpenAIParsedRequestBody(c)
	}
	responsesLite := isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader)) || isOpenAIResponsesLiteWebSocketPayload(body)
	if responsesLite {
		liteBody, changed, liteErr := normalizeOpenAIResponsesLitePayloadForAccount(body, account)
		if liteErr != nil {
			param := "tools"
			var validationErr *openAIResponsesLiteValidationError
			if errors.As(liteErr, &validationErr) && validationErr.param != "" {
				param = validationErr.param
			}
			setOpsUpstreamError(c, http.StatusBadRequest, liteErr.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": liteErr.Error(), "param": param,
			}})
			return nil, liteErr
		}
		if changed {
			body = liteBody
			originalBody = body
			releaseOpenAIParsedRequestBody(c)
		}
	}
	if sc := StreamContinuationFromContext(c); sc.Active() && (passthroughEnabled || account.IsGrok() ||
		(account.Type == AccountTypeAPIKey && !openai_compat.ShouldUseResponsesAPI(account.Extra))) {
		// 续写进行中：透传 / Grok / Chat 兼容路径不支持流拼接，换下一个账号
		return nil, NewStreamContinuationUnsupportedFailover()
	}
	if passthroughEnabled && shouldPreserveOpenAIResponsesNoneReasoningEffort(account) {
		// 透传分支只需要轻量提取字段，避免热路径全量 Unmarshal。
		mappedModel := account.GetMappedModel(reqModel)
		reasoningEffort := extractOpenAIReasoningEffortFromBody(body, firstNonEmpty(mappedModel, reqModel))
		return s.forwardOpenAIPassthrough(ctx, c, account, originalBody, reqModel, reasoningEffort, reqStream, startTime)
	}

	if wsDecision.Transport == OpenAIUpstreamTransportHTTPSSE && clientTransport != OpenAIClientTransportWS &&
		!compatMessagesBridge && !responsesLite && isOpenAIResponsesRequestPath(c) && rawOpenAIResponsesRequestPathSuffix(c) == "" {
		filtered, changed, filterErr := filterOpenAIResponsesNoneReasoningEffortForAccount(account, body)
		if filterErr != nil {
			return nil, filterErr
		}
		if changed {
			// Decode and build retries from the same account-local bytes. Do
			// not mutate the caller's body or retain its pre-filter parse.
			body = filtered
			releaseOpenAIParsedRequestBody(c)
		}
	}

	// DeepSeek native Responses (API key, HTTP, non-compact, non-Lite) cannot take
	// custom/tool_search client tools, so lower them to function tools and record
	// the mapping for response restore.
	if account.Platform == PlatformDeepSeek && account.Type == AccountTypeAPIKey &&
		account.UsesNativeResponsesForDomesticProvider() &&
		wsDecision.Transport == OpenAIUpstreamTransportHTTPSSE && clientTransport != OpenAIClientTransportWS &&
		!compactPath && !responsesLite && needsOpenAIResponsesClientToolAdaptation(body) {
		adaptedBody, mapping, adaptErr := adaptOpenAIResponsesClientTools(body)
		if adaptErr != nil {
			return nil, fmt.Errorf("adapt DeepSeek Responses client tools: %w", adaptErr)
		}
		if !bytes.Equal(adaptedBody, body) {
			// Drop the parse cached for the caller's bytes; the adapted body is a new payload.
			body = adaptedBody
			releaseOpenAIParsedRequestBody(c)
		}
		setOpenAIResponsesClientToolMapping(c, mapping)
	}

	requestView := openAIRequestView{body: body}
	bodyModified := false
	var reqBody map[string]any
	// Each patched body supersedes the previous one, so this attempt holds only
	// the live output's budget, returned when Forward ends rather than retained
	// across failover attempts until the handler returns.
	releasePatchedBodyMemory := func() {}
	defer func() { releasePatchedBodyMemory() }()
	flushPatches := func() error {
		if !requestView.HasPatches() {
			return nil
		}
		patchCtx, releasePatch := httputil.WithRequestBodyMemoryScope(ctx)
		patchedBody, patchErr := requestView.ApplyPatches(patchCtx)
		if patchErr == nil {
			releasePatchedBodyMemory()
			releasePatchedBodyMemory = releasePatch
			body = patchedBody
			requestView = newOpenAIRequestView(body)
			reqBody = nil
			bodyModified = false
			return nil
		}
		releasePatch()
		if errors.Is(patchErr, httputil.ErrRequestBodyMemoryBudget) {
			return patchErr
		}
		// Raw edits cannot express this patch set. Replay it on the decoded
		// body so the map-based fallback still applies every edit.
		if reqBody == nil {
			decoded, decodeErr := requestView.Decode(c)
			if decodeErr != nil {
				return decodeErr
			}
			reqBody = decoded
		}
		requestView.MovePatchesTo(reqBody)
		return nil
	}
	// ensureReqBody materialises queued raw patches first and only then decodes
	// the request map. Requests whose edits all stay on simple scalar paths
	// never reach this point, so large input items stay on the raw bytes.
	ensureReqBody := func() (map[string]any, error) {
		if err := flushPatches(); err != nil {
			return nil, err
		}
		if reqBody != nil {
			return reqBody, nil
		}
		decoded, decodeErr := requestView.Decode(c)
		if decodeErr != nil {
			return nil, decodeErr
		}
		reqBody = decoded
		return reqBody, nil
	}
	markPatchSet := func(path string, value any) {
		bodyModified = true
		if requestView.patchesDisabled {
			if reqBody != nil {
				setOpenAIRequestMapPath(reqBody, path, value)
			}
			return
		}
		requestView.MarkPatchSet(path, value)
	}
	markPatchDelete := func(path string) {
		bodyModified = true
		if requestView.patchesDisabled {
			if reqBody != nil {
				deleteOpenAIRequestMapPath(reqBody, path)
			}
			return
		}
		requestView.MarkPatchDelete(path)
	}
	markDecodedModified := func() {
		bodyModified = true
		requestView.DisablePatches()
	}

	// One scan for the scalar fields; values are cloned so the view never
	// retains aliases into the (possibly huge) request buffer.
	requestView = newOpenAIRequestView(body)
	if requestView.Model != "" {
		reqModel = requestView.Model
		originalModel = reqModel
		// A duplicated model key is ambiguous on the raw wire (gjson returns the
		// first), while the decoded/mapped body keeps the last one. Only pay for
		// the extra full scan when a duplicate plausibly exists.
		if bytes.Count(body, []byte(`"model"`)) > 1 {
			bodyRoot := parseOpenAIRequestJSON(body)
			if modelValue := openAIJSONLastField(bodyRoot, "model"); modelValue.Type == gjson.String {
				reqModel = strings.Clone(strings.TrimSpace(modelValue.String()))
				originalModel = reqModel
			}
		}
	}
	reqStream = requestView.Stream
	if promptCacheKey == "" {
		promptCacheKey = requestView.PromptCacheKey
	}
	apiKey := getAPIKeyFromContext(c)
	imageGenerationAllowed := GroupAllowsImageGeneration(nil)
	if apiKey != nil {
		imageGenerationAllowed = GroupAllowsImageGeneration(apiKey.Group)
	}
	// One body pass decides both the disabled-group permission gate and the
	// image billing intent; the scan is reused below instead of re-reading the
	// (possibly multi-megabyte) payload.
	imagePermissionIntent, imageIntent := openAIPassthroughImageIntent(reqModel, body, !imageGenerationAllowed)
	if imagePermissionIntent && !imageGenerationAllowed {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{
			"error": gin.H{
				"type":    "permission_error",
				"message": ImageGenerationPermissionMessage(),
			},
		})
		return nil, errors.New("image generation disabled for group")
	}
	if openAIResponsesInputMayNeedTruncation(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if truncateOpenAIResponsesInputText(decoded) {
			markDecodedModified()
		}
	}
	if !imageGenerationAllowed && openAIRequestBodyHasImageGenerationDeclaration(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if stripOpenAIImageGenerationToolDeclarations(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Removed /responses image_generation tool declaration for disabled group")
		}
	}

	// 对所有请求执行模型映射（包含 Codex CLI）。
	billingModel := account.GetMappedModel(reqModel)
	if account.Platform == PlatformDeepSeek {
		// DeepSeek 官方名单不认识 Claude Code 的 [1m] 上下文后缀（admission 已去除）。
		// 出站 model 同样去除，否则上游会 404 model_not_found 并误触发模型冷却。
		billingModel = normalizeClaudeCodeLongContextModel(billingModel)
	}
	// The body-based explicit intent was already decided above; after mapping
	// only the model name can newly become an image model.
	if !imageGenerationAllowed && IsImageGenerationPermissionIntent(openAIResponsesEndpoint, billingModel, nil) {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{"error": gin.H{
			"type": "permission_error", "message": ImageGenerationPermissionMessage(),
		}})
		return nil, errors.New("image generation disabled for group")
	}
	if billingModel != reqModel {
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Model mapping applied: %s -> %s (account: %s, isCodexCLI: %v)", reqModel, billingModel, account.Name, isCodexCLI)
		markPatchSet("model", billingModel)
	}
	upstreamModel := billingModel

	imageWorkNeeded := imageGenerationAllowed && (isOpenAIImageGenerationModel(reqModel) ||
		isOpenAIImageGenerationModel(billingModel) ||
		openAIRequestBodyImageGenerationToolNeedsNormalization(body))
	codexImageGenerationBridgeEnabled := isCodexCLI &&
		!isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader)) &&
		imageGenerationAllowed &&
		account.CodexImageGenerationExplicitToolPolicy() != codexImageGenerationExplicitToolPolicyStrip &&
		s.isCodexImageGenerationBridgeEnabled(ctx, account, apiKey)
	if codexImageGenerationBridgeEnabled {
		imageWorkNeeded = true
	}
	if imageWorkNeeded {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if normalizeOpenAIResponsesImageGenerationTools(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized /responses image_generation tool payload")
		}
		if normalizeOpenAIResponsesImageGenerationToolsForModel(decoded, billingModel) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized /responses image_generation tool model")
		}
		if normalizeOpenAIResponsesImageOnlyModel(decoded, reqModel) {
			markDecodedModified()
			if model, ok := decoded["model"].(string); ok {
				upstreamModel = strings.TrimSpace(model)
			}
			logger.LegacyPrintf(
				"service.openai_gateway",
				"[OpenAI] Normalized /responses image-only model request inbound_model=%s image_model=%s upstream_model=%s",
				reqModel,
				billingModel,
				upstreamModel,
			)
		}
	}
	// Codex 客户端 hosted image_generation 注入（官方 sub2api 语义）。
	// 账号级显式 strip 策略优先：客户端自带的声明直接剔除。
	if isCodexCLI && account.CodexImageGenerationExplicitToolPolicy() == codexImageGenerationExplicitToolPolicyStrip &&
		openAIRequestBodyHasImageGenerationDeclaration(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if stripOpenAIImageGenerationToolDeclarations(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Stripped /responses image_generation tool for Codex client by account policy")
		}
	}
	// /responses/compact 是会话压缩请求：上游不接受 tool_choice，注入 image_generation
	// 工具也没有意义，整块豁免。
	if imageGenerationAllowed && !compactPath && codexImageGenerationBridgeEnabled {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if ensureOpenAIResponsesImageGenerationTool(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Injected /responses image_generation tool for Codex client")
		}
		if ensureOpenAIResponsesImageGenerationToolChoiceAuto(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Set /responses image_generation tool_choice=auto for Codex client")
		}
		if applyCodexImageGenerationBridgeInstructions(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Added Codex image_generation bridge instructions")
		}
	}
	if reqBody != nil {
		if err := validateOpenAIResponsesImageModel(reqBody, upstreamModel); err != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": err.Error(),
					"param":   "model",
				},
			})
			return nil, err
		}
		if hasOpenAIImageGenerationTool(reqBody) {
			imageIntent = true
			logger.LegacyPrintf(
				"service.openai_gateway",
				"[OpenAI] /responses image_generation request inbound_model=%s mapped_model=%s account_type=%s",
				reqModel,
				upstreamModel,
				account.Type,
			)
		}
	} else if imageGenerationAllowed && imageIntent && openAIRequestBodyHasImageGenerationTool(body) {
		logger.LegacyPrintf(
			"service.openai_gateway",
			"[OpenAI] /responses image_generation request inbound_model=%s mapped_model=%s account_type=%s",
			reqModel,
			upstreamModel,
			account.Type,
		)
	}
	if isCodexSparkModel(upstreamModel) && openAIRequestBodyMayContainImageInput(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if err := validateCodexSparkInput(decoded, upstreamModel); err != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": err.Error(),
					"param":   "input",
				},
			})
			return nil, err
		}
	}

	// Compact-only model 映射：仅在 /responses/compact 路径生效，且优先级高于
	// OAuth 模型规范化（避免 OAuth 规范化覆盖 compact-only 自定义模型）。
	isCompactRequest := isOpenAIResponsesCompactPath(c)
	compactMapped := false
	if isCompactRequest {
		compactMappedModel := resolveOpenAICompactForwardModel(account, billingModel)
		if compactMappedModel != "" && compactMappedModel != billingModel {
			compactMapped = true
			upstreamModel = compactMappedModel
			markPatchSet("model", compactMappedModel)
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Compact model mapping applied: %s -> %s (account: %s, isCodexCLI: %v)", billingModel, compactMappedModel, account.Name, isCodexCLI)
		}
	}

	// 只有 Codex OAuth 协议需要网关补齐默认 instructions。官方 OpenAI
	// API-key/兼容上游应保留客户端原始请求；额外注入一段系统指令会改变
	// 上游 prompt-cache 前缀，并可能让上游重新做完整推理。
	// 在模型映射之后按最终上游模型选择 base prompt：别名（如 astra-public ->
	// gpt-6-astra）必须命中 Astra 指令，显式 instructions 永不被覆盖。
	if account.UsesOpenAICodexProtocol() && !compatMessagesBridge {
		instructions := gjson.GetBytes(body, "instructions")
		if !instructions.Exists() || instructions.Type != gjson.String || strings.TrimSpace(instructions.String()) == "" {
			decoded, decodeErr := ensureReqBody()
			if decodeErr != nil {
				return nil, decodeErr
			}
			decoded["instructions"] = defaultCodexSynthInstructions(upstreamModel)
			markDecodedModified()
		}
	}

	// OpenAI OAuth 账号走 ChatGPT internal Codex endpoint，需要将模型名规范化为
	// 上游可识别的 Codex/GPT 系列。API Key 账号则应保留原始/映射后的模型名，
	// 以兼容自定义 base_url 的 OpenAI-compatible 上游。
	if !compactMapped {
		// Image-only normalization may already have promoted the model to the
		// Responses text driver, so normalize whatever the map currently holds.
		modelForNormalize := billingModel
		if reqBody != nil {
			if model := strings.TrimSpace(firstNonEmptyString(reqBody["model"])); model != "" {
				modelForNormalize = model
			}
		}
		upstreamModel = normalizeOpenAIModelForUpstream(account, modelForNormalize)
		if upstreamModel != "" && upstreamModel != modelForNormalize {
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Upstream model resolved: %s -> %s (account: %s, type: %s, isCodexCLI: %v)",
				modelForNormalize, upstreamModel, account.Name, account.Type, isCodexCLI)
			markPatchSet("model", upstreamModel)
		}
	}

	// Strip verbosity only when the resolved upstream model does not support it.
	if !SupportsVerbosity(upstreamModel) && gjson.GetBytes(body, "text.verbosity").Exists() {
		markPatchDelete("text.verbosity")
	}

	// 规范化 reasoning.effort 参数（minimal -> none），与上游允许值对齐。
	// Duplicate keys keep the decoded last-key semantics used by the map path.
	if bytes.Contains(body, []byte("minimal")) {
		root := gjson.Parse(openAIWSPayloadStringView(body))
		reasoning := openAIJSONLastField(root, "reasoning")
		effort := openAIJSONLastField(reasoning, "effort")
		if effort.Type == gjson.String && strings.TrimSpace(effort.String()) == "minimal" {
			markPatchSet("reasoning.effort", "none")
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized reasoning.effort: minimal -> none (account: %s)", account.Name)
		}
	}

	if account.UsesOpenAICodexProtocol() {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		// Responses OAuth 与 Chat 兼容入口保持一致：纯文本 system 可以无损提升后删除，
		// JSON object 模式仍需在 input 中保留 JSON 指令供上游兼容校验。
		omitPromotedSystemMessages := !strings.EqualFold(
			strings.TrimSpace(gjson.GetBytes(body, "text.format.type").String()),
			"json_object",
		)
		codexResult := codexTransformResult{}
		if compatMessagesBridge {
			codexResult = applyCodexOAuthTransformWithOptions(decoded, codexOAuthTransformOptions{
				IsCodexCLI:                            isCodexCLI,
				IsCompact:                             isCompactRequest,
				SkipDefaultInstructions:               true,
				PreserveToolCallIDs:                   true,
				ResponsesLite:                         responsesLite,
				OmitPromotedSystemMessagesFromInput:   omitPromotedSystemMessages,
				PreservePromotedSystemMessagesInInput: !omitPromotedSystemMessages,
			})
			ensureCodexOAuthInstructionsField(decoded)
			markDecodedModified()
		} else {
			codexResult = applyCodexOAuthTransformWithOptions(decoded, codexOAuthTransformOptions{
				IsCodexCLI:                            isCodexCLI,
				IsCompact:                             isCompactRequest,
				ResponsesLite:                         responsesLite,
				OmitPromotedSystemMessagesFromInput:   omitPromotedSystemMessages,
				PreservePromotedSystemMessagesInInput: !omitPromotedSystemMessages,
			})
		}
		if codexResult.Error != nil {
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": codexResult.Error.Error(), "param": "tools"}})
			return nil, codexResult.Error
		}
		if len(codexResult.ToolNameReverse) > 0 {
			setCodexToolNameReverse(c, codexResult.ToolNameReverse)
		}
		if codexResult.Modified {
			markDecodedModified()
		}
		if codexResult.NormalizedModel != "" {
			upstreamModel = codexResult.NormalizedModel
		}
		if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		}

		// 解析和暂存设备指纹收敛 ID，供后续头改写和体改写使用。
		// 必须在 OAuth transform 之后（以确保 body 的 client_metadata 已规范化），
		// 且在 buildUpstreamRequest 之前（以确保头改写时能读取）。
		fingerprintIDs := resolveCodexFingerprintIDsFromRequest(account, c.Request.Header)
		stageCodexFingerprintIDs(c, fingerprintIDs)

		// 对解析后的 body 应用设备指纹收敛：改写 client_metadata 和 prompt_cache_key。
		// 使用同一份 IDs 实例确保 turn_id 等随机字段一致。
		if applyStagedCodexFingerprintClientMetadata(c, account, decoded) {
			markDecodedModified()
		}
	}

	// Handle max_output_tokens based on platform and account type
	if !isCodexCLI {
		if maxOutputTokens := gjson.GetBytes(body, "max_output_tokens"); maxOutputTokens.Exists() {
			switch account.Platform {
			case PlatformOpenAI:
				// Responses-native OpenAI upstreams support max_output_tokens for
				// both OAuth and API-key accounts. Preserve the client's explicit
				// output bound; removing it lets the upstream select a much larger
				// default and needlessly extends generation time.
			case PlatformAnthropic:
				// For Anthropic (Claude), convert to max_tokens.
				decoded, decodeErr := ensureReqBody()
				if decodeErr != nil {
					return nil, decodeErr
				}
				delete(decoded, "max_output_tokens")
				if _, hasMaxTokens := decoded["max_tokens"]; !hasMaxTokens {
					// Preserve the wire numeric spelling instead of float64.
					decoded["max_tokens"] = json.Number(maxOutputTokens.Raw)
				}
				markDecodedModified()
			case PlatformGemini:
				markPatchDelete("max_output_tokens")
			default:
				// For unknown platforms, remove to be safe.
				markPatchDelete("max_output_tokens")
			}
		}

		// Also handle max_completion_tokens (similar logic)
		if gjson.GetBytes(body, "max_completion_tokens").Exists() &&
			(account.Type == AccountTypeAPIKey || account.Platform != PlatformOpenAI) {
			markPatchDelete("max_completion_tokens")
		}

		// Remove unsupported fields (not supported by upstream OpenAI API)
		for _, unsupportedField := range []string{"prompt_cache_retention", "safety_identifier"} {
			if gjson.GetBytes(body, unsupportedField).Exists() {
				markPatchDelete(unsupportedField)
			}
		}
	}

	// 仅在 WSv2 模式保留 previous_response_id，其他模式（HTTP/WSv1）统一过滤。
	// 注意：该规则同样适用于 Codex CLI 请求，避免 WSv1 向上游透传不支持字段。
	if wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 && gjson.GetBytes(body, "previous_response_id").Exists() {
		markPatchDelete("previous_response_id")
	}

	if openAIRequestBodyMayContainEmptyBase64InputImage(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if sanitizeEmptyBase64InputImagesInOpenAIRequestBodyMap(decoded) {
			markDecodedModified()
		}
	}

	// Apply OpenAI fast policy (参照 Claude BetaPolicy 的 fast-mode 过滤)：
	// 针对 body 的 service_tier 字段（"priority" 即 fast，"flex"），按策略
	// 执行 filter（删除字段）或 block（拒绝请求）。对 gpt-5.5 等模型屏蔽
	// fast 时在此生效。
	//
	// 注意：
	//   1. 此处统一使用 upstreamModel（已经过 GetMappedModel +
	//      normalizeOpenAIModelForUpstream + Codex OAuth normalize），与
	//      chat-completions / messages 入口保持一致，避免不同入口因为模型
	//      维度不同而出现 whitelist 命中差异。
	//   2. action=pass 时也要把 raw "fast" 归一化为 "priority" 写回 body，
	//      否则 native /responses 入口透传 "fast" 给上游会被拒。chat-
	//      completions 入口由 normalizeResponsesBodyServiceTier 完成同一
	//      行为，这里手工实现等效逻辑。
	rawTier := requestView.ServiceTier
	if rawTier == "" && s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, upstreamModel) {
		markPatchSet("service_tier", OpenAIFastTierPriority)
		rawTier = OpenAIFastTierPriority
	}
	if rawTier != "" {
		if normTier := normalizedOpenAIServiceTierValue(rawTier); normTier != "" {
			action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, upstreamModel, normTier)
			switch action {
			case BetaPolicyActionBlock:
				msg := errMsg
				if msg == "" {
					msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, upstreamModel)
				}
				blocked := &OpenAIFastBlockedError{Message: msg}
				writeOpenAIFastPolicyBlockedResponse(c, blocked)
				return nil, blocked
			case BetaPolicyActionFilter:
				markPatchDelete("service_tier")
			case OpenAIFastPolicyActionForcePriority:
				if rawTier != OpenAIFastTierPriority {
					markPatchSet("service_tier", OpenAIFastTierPriority)
				}
			default:
				// pass：若客户端传的是别名 "fast"，归一化为 "priority"
				// 后写回 body，确保上游收到的是其能识别的规范值。
				if normTier != rawTier {
					markPatchSet("service_tier", normTier)
				}
			}
		}
	}

	if !imageGenerationAllowed && !imagePermissionIntent {
		imagePermissionIntent = isOpenAIImageGenerationModel(billingModel) ||
			isOpenAIImageGenerationModel(upstreamModel) ||
			(reqBody != nil && IsImageGenerationPermissionIntentMap(openAIResponsesEndpoint, "", reqBody))
	}
	if !imageGenerationAllowed && imagePermissionIntent {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{
			"error": gin.H{
				"type":    "permission_error",
				"message": ImageGenerationPermissionMessage(),
			},
		})
		return nil, errors.New("image generation disabled for group")
	}

	// Re-serialize body only if modified. Raw patches are applied in order;
	// complex decoded mutations deliberately fall back to the map path and are
	// accounted under the attempt's memory budget scope.
	if bodyModified {
		if err := flushPatches(); err != nil {
			return nil, err
		}
		if bodyModified {
			decoded, decodeErr := ensureReqBody()
			if decodeErr != nil {
				return nil, decodeErr
			}
			marshalCtx, releaseMarshal := httputil.WithRequestBodyMemoryScope(ctx)
			reserved := int64(len(body))
			if err := httputil.ReserveRequestBodyMemory(marshalCtx, reserved); err != nil {
				releaseMarshal()
				return nil, err
			}
			marshaled, marshalErr := marshalOpenAIUpstreamJSON(decoded)
			if marshalErr != nil {
				releaseMarshal()
				return nil, fmt.Errorf("serialize request body: %w", marshalErr)
			}
			actualCharged := int64(cap(marshaled))
			if extra := actualCharged - reserved; extra > 0 {
				if err := httputil.ReserveRequestBodyMemory(marshalCtx, extra); err != nil {
					releaseMarshal()
					return nil, err
				}
			} else if extra < 0 {
				httputil.ReleaseRequestBodyMemory(marshalCtx, -extra)
			}
			releasePatchedBodyMemory()
			releasePatchedBodyMemory = releaseMarshal
			body = marshaled
			requestView = newOpenAIRequestView(body)
		}
	}
	imageBillingModel := ""
	imageSizeTier := ""
	imageInputSize := ""
	imageBillingIntent := imageIntent
	if reqBody != nil {
		imageBillingIntent = IsImageGenerationIntentMap(openAIResponsesEndpoint, "", reqBody) ||
			IsImageGenerationIntent(openAIResponsesEndpoint, billingModel, nil) ||
			IsImageGenerationIntent(openAIResponsesEndpoint, upstreamModel, nil)
	}
	if imageBillingIntent {
		var imageCfgErr error
		var imageCfg OpenAIResponsesImageBillingConfig
		if reqBody != nil {
			imageCfg, imageCfgErr = resolveOpenAIResponsesImageBillingConfigDetailed(reqBody, billingModel)
		} else {
			imageCfg, imageCfgErr = resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, billingModel)
		}
		if imageCfgErr != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, imageCfgErr.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": imageCfgErr.Error(),
					"param":   "size",
				},
			})
			return nil, imageCfgErr
		}
		imageBillingModel = imageCfg.Model
		imageSizeTier = imageCfg.SizeTier
		imageInputSize = imageCfg.InputSize
	}
	// 剥离本会话已被上游判定失效的加密项（invalid_encrypted_content lineage），
	// 阻断同一失效密文随客户端历史在每一轮重复触发"被拒→剥离→重试/重连"。
	// 清理先于下面的续写拼接；lineage 会话键统一按进场形态的 body 派生：
	// 后续重试可能改写 body，延迟计算会与下一请求的进场键漂移。
	lineageGroupID := getOpenAIGroupIDFromContext(c)
	lineageEntryBody := body
	lineageSessionHash := ""
	if stateStore := s.getOpenAIWSStateStore(); stateStore != nil && stateStore.HasAnySessionInvalidEncryptedContent() {
		lineageSessionHash = s.GenerateSessionHash(c, body)
		if invalidDigests := stateStore.GetSessionInvalidEncryptedContentDigests(lineageGroupID, lineageSessionHash); len(invalidDigests) > 0 {
			strippedBody, strippedCount := s.stripSessionInvalidEncryptedContentLogged(
				body, invalidDigests, "invalid_encrypted_lineage_strip", account.ID, 0,
			)
			if strippedCount > 0 {
				body = strippedBody
				// reqBody 与 body 同步剥离（WS 路径直接使用 reqBody）。
				stripOpenAIInvalidEncryptedContentItems(reqBody, invalidDigests)
			}
		}
	}
	// 流式续写：已推给客户端的内容作为 assistant 消息带给新账号，让它从断点接着写
	if sc := StreamContinuationFromContext(c); sc.Active() {
		if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
			// WS 上游路径不支持流拼接，换下一个账号
			return nil, NewStreamContinuationUnsupportedFailover()
		}
		body = sc.BuildResponsesContinuationBody(body)
	}
	// Get access token
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}

	// 命中 WS 时仅走 WebSocket Mode；不再自动回退 HTTP。
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
		// WS 需要结构化 payload 与重连恢复；命中后才展开完整 map。
		decodedWsBody, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		wsReqBody := decodedWsBody
		if len(decodedWsBody) > 0 {
			wsReqBody = make(map[string]any, len(decodedWsBody))
			for k, v := range decodedWsBody {
				wsReqBody[k] = v
			}
		}
		_, hasPreviousResponseID := wsReqBody["previous_response_id"]
		logOpenAIWSModeDebug(
			"forward_start account_id=%d account_type=%s model=%s stream=%v has_previous_response_id=%v",
			account.ID,
			account.Type,
			upstreamModel,
			reqStream,
			hasPreviousResponseID,
		)
		maxAttempts := openAIWSReconnectRetryLimit + 1
		wsAttempts := 0
		var wsResult *OpenAIForwardResult
		var wsErr error
		wsLastFailureReason := ""
		agentTaskRecoveryTried := false
		wsPrevResponseRecoveryTried := false
		wsInvalidEncryptedContentRecoveryTried := false
		recoverPrevResponseNotFound := func(attempt int) bool {
			if wsPrevResponseRecoveryTried {
				return false
			}
			previousResponseID := openAIWSPayloadString(wsReqBody, "previous_response_id")
			if previousResponseID == "" {
				logOpenAIWSModeInfo(
					"reconnect_prev_response_recovery_skip account_id=%d attempt=%d reason=missing_previous_response_id previous_response_id_present=false",
					account.ID,
					attempt,
				)
				return false
			}
			if HasFunctionCallOutput(wsReqBody) {
				logOpenAIWSModeInfo(
					"reconnect_prev_response_recovery_skip account_id=%d attempt=%d reason=has_function_call_output previous_response_id_present=true",
					account.ID,
					attempt,
				)
				return false
			}
			delete(wsReqBody, "previous_response_id")
			wsPrevResponseRecoveryTried = true
			logOpenAIWSModeInfo(
				"reconnect_prev_response_recovery account_id=%d attempt=%d action=drop_previous_response_id retry=1 previous_response_id=%s previous_response_id_kind=%s",
				account.ID,
				attempt,
				summarizeOptionalOpenAIWSIdentifierForLog(previousResponseID),
				normalizeOpenAIWSLogValue(ClassifyOpenAIPreviousResponseIDKind(previousResponseID)),
			)
			return true
		}
		recoverInvalidEncryptedContent := func(attempt int) bool {
			if wsInvalidEncryptedContentRecoveryTried {
				return false
			}
			// 写入 lineage 后，同一失效密文在后续 turn 进场时被预剥离，不再重复
			// 触发上游拒绝与重连。摘要取自进场形态的 body（密文项只可能来自
			// 客户端进场请求，重复摘要幂等）。
			invalidDigests := collectOpenAIEncryptedContentDigestsRaw(lineageEntryBody)
			removedReasoningItems := trimOpenAIEncryptedReasoningItems(wsReqBody)
			if !removedReasoningItems {
				logOpenAIWSModeInfo(
					"reconnect_invalid_encrypted_content_recovery_skip account_id=%d attempt=%d reason=missing_encrypted_reasoning_items",
					account.ID,
					attempt,
				)
				return false
			}
			if len(invalidDigests) > 0 {
				if lineageSessionHash == "" {
					lineageSessionHash = s.GenerateSessionHash(c, lineageEntryBody)
				}
				s.markOpenAIWSInvalidEncryptedContentLineage(lineageGroupID, lineageSessionHash, invalidDigests)
			}
			previousResponseID := openAIWSPayloadString(wsReqBody, "previous_response_id")
			hasFunctionCallOutput := HasFunctionCallOutput(wsReqBody)
			if previousResponseID != "" && !hasFunctionCallOutput {
				delete(wsReqBody, "previous_response_id")
			}
			wsInvalidEncryptedContentRecoveryTried = true
			logOpenAIWSModeInfo(
				"reconnect_invalid_encrypted_content_recovery account_id=%d attempt=%d action=drop_encrypted_reasoning_items retry=1 previous_response_id_present=%v previous_response_id=%s previous_response_id_kind=%s has_function_call_output=%v dropped_previous_response_id=%v",
				account.ID,
				attempt,
				previousResponseID != "",
				summarizeOptionalOpenAIWSIdentifierForLog(previousResponseID),
				normalizeOpenAIWSLogValue(ClassifyOpenAIPreviousResponseIDKind(previousResponseID)),
				hasFunctionCallOutput,
				previousResponseID != "" && !hasFunctionCallOutput,
			)
			return true
		}
		retryBudget := s.openAIWSRetryTotalBudget()
		retryStartedAt := time.Now()
	wsRetryLoop:
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			wsAttempts = attempt
			wsResult, wsErr = s.forwardOpenAIWSV2(
				ctx,
				c,
				account,
				wsReqBody,
				token,
				wsDecision,
				isCodexCLI,
				reqStream,
				originalModel,
				upstreamModel,
				startTime,
				attempt,
				wsLastFailureReason,
				&agentTaskRecoveryTried,
			)
			if wsErr == nil {
				break
			}
			if c != nil && c.Writer != nil && c.Writer.Written() {
				break
			}
			var taskRecoveredErr *agentIdentityTaskRecoveredError
			if errors.As(wsErr, &taskRecoveredErr) {
				continue
			}

			reason, retryable := classifyOpenAIWSReconnectReason(wsErr)
			if reason != "" {
				wsLastFailureReason = reason
			}
			// previous_response_not_found 说明续链锚点不可用：
			// 对非 function_call_output 场景，允许一次“去掉 previous_response_id 后重放”。
			if reason == "previous_response_not_found" && recoverPrevResponseNotFound(attempt) {
				continue
			}
			if reason == "invalid_encrypted_content" && recoverInvalidEncryptedContent(attempt) {
				continue
			}
			if retryable && attempt < maxAttempts {
				backoff := s.openAIWSRetryBackoff(attempt)
				if retryBudget > 0 && time.Since(retryStartedAt)+backoff > retryBudget {
					s.recordOpenAIWSRetryExhausted()
					logOpenAIWSModeInfo(
						"reconnect_budget_exhausted account_id=%d attempts=%d max_retries=%d reason=%s elapsed_ms=%d budget_ms=%d",
						account.ID,
						attempt,
						openAIWSReconnectRetryLimit,
						normalizeOpenAIWSLogValue(reason),
						time.Since(retryStartedAt).Milliseconds(),
						retryBudget.Milliseconds(),
					)
					break
				}
				s.recordOpenAIWSRetryAttempt(backoff)
				logOpenAIWSModeInfo(
					"reconnect_retry account_id=%d retry=%d max_retries=%d reason=%s backoff_ms=%d",
					account.ID,
					attempt,
					openAIWSReconnectRetryLimit,
					normalizeOpenAIWSLogValue(reason),
					backoff.Milliseconds(),
				)
				if backoff > 0 {
					timer := time.NewTimer(backoff)
					select {
					case <-ctx.Done():
						if !timer.Stop() {
							<-timer.C
						}
						wsErr = wrapOpenAIWSFallback("retry_backoff_canceled", ctx.Err())
						break wsRetryLoop
					case <-timer.C:
					}
				}
				continue
			}
			if retryable {
				s.recordOpenAIWSRetryExhausted()
				logOpenAIWSModeInfo(
					"reconnect_exhausted account_id=%d attempts=%d max_retries=%d reason=%s",
					account.ID,
					attempt,
					openAIWSReconnectRetryLimit,
					normalizeOpenAIWSLogValue(reason),
				)
			} else if reason != "" {
				s.recordOpenAIWSNonRetryableFastFallback()
				logOpenAIWSModeInfo(
					"reconnect_stop account_id=%d attempt=%d reason=%s",
					account.ID,
					attempt,
					normalizeOpenAIWSLogValue(reason),
				)
			}
			break
		}
		if wsErr == nil {
			firstTokenMs := int64(0)
			hasFirstTokenMs := wsResult != nil && wsResult.FirstTokenMs != nil
			if hasFirstTokenMs {
				firstTokenMs = int64(*wsResult.FirstTokenMs)
			}
			requestID := ""
			if wsResult != nil {
				requestID = strings.TrimSpace(wsResult.RequestID)
			}
			logOpenAIWSModeDebug(
				"forward_succeeded account_id=%d request_id=%s stream=%v has_first_token_ms=%v first_token_ms=%d ws_attempts=%d",
				account.ID,
				summarizeOptionalOpenAIWSIdentifierForLog(requestID),
				reqStream,
				hasFirstTokenMs,
				firstTokenMs,
				wsAttempts,
			)
			wsResult.UpstreamModel = upstreamModel
			if wsResult.ImageCount > 0 {
				wsResult.ImageSize = imageSizeTier
				wsResult.ImageInputSize = imageInputSize
				wsResult.BillingModel = imageBillingModel
			}
			return wsResult, nil
		}
		if s.writeOpenAIWSFallbackErrorResponse(c, account, wsErr) {
			return nil, wsErr
		}
		if c == nil || c.Writer == nil || c.Writer.Written() || !IsOpenAIWSHTTPFallbackSafe(wsErr) {
			return nil, wsErr
		}
		s.markOpenAIWSFallbackCooling(account.ID, wsLastFailureReason)
		logOpenAIWSModeInfo(
			"fallback_to_http account_id=%d reason=%s",
			account.ID,
			normalizeOpenAIWSLogValue(wsLastFailureReason),
		)
	}

	// Ordinary HTTP forwarding must normalize DeepSeek images just like passthrough.
	// Apply it after request rewrites and before initializing retry state so a
	// retry cannot rebuild the pre-normalization image list from a cached map.
	if account.Platform == PlatformDeepSeek || account.Platform == PlatformOpenAI {
		if normalized := normalizeDeepSeekResponsesRequestBody(account, body); !bytes.Equal(body, normalized) {
			body = normalized
			reqBody = nil
			releaseOpenAIParsedRequestBody(c)
		}
	}

	httpInvalidEncryptedContentRetryTried := false
	agentTaskRecoveryTried := false
	rejectedFieldRetryState := openAIResponsesRejectedFieldRetryStateForRequest(c, body)
	compactRetried := false
	retryCompact := func(resp *http.Response, status int, payload []byte) bool {
		next, model := s.prepareOpenAICompactFallbackRetry(ctx, c, account, originalModel, body, status, payload, compactRetried)
		if model == "" {
			return false
		}
		compactRetried = true
		body, upstreamModel = next, model
		if reqBody != nil {
			reqBody["model"] = model
		}
		recordOpenAICompactFallbackRetry(c, account, resp, status, model, false)
		return true
	}
	for {
		// Build upstream request
		upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
		syncOpenAIResponsesInstructionsEcho(c, body)
		upstreamReq, err := s.buildUpstreamRequest(upstreamCtx, c, account, body, token, reqStream, promptCacheKey, isCodexCLI)
		releaseUpstreamCtx()
		if err != nil {
			return nil, err
		}

		// Get proxy URL
		proxyURL := ""
		if account.ProxyID != nil && account.Proxy != nil {
			proxyURL = account.Proxy.URL()
		}

		// Send request
		if compactRetried {
			if err := checkOpenAICompactReplay(ctx, c); err != nil {
				return nil, err
			}
		}
		upstreamStart := time.Now()
		resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
		if err != nil {
			if IsOpenAIWSIngressLeaseLost(ctx, err) || IsOpenAIWSSessionPreempted(ctx, err) {
				return nil, err
			}
			// Ensure the client receives an error response (handlers assume Forward writes on non-failover errors).
			safeErr := sanitizeUpstreamErrorMessage(err.Error())
			setOpsUpstreamError(c, 0, safeErr, "")
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: 0,
				Kind:               "request_error",
				Message:            safeErr,
			})
			s.rateLimitService.noteOllamaCloudUsageTransportError(ctx, account, err)
			if foErr := newAnyErrorTransportFailover(ctx, s.cfg, err); foErr != nil {
				return nil, foErr
			}
			writeOpenAIJSONResponse(c, http.StatusBadGateway, gin.H{
				"error": gin.H{
					"type":    "upstream_error",
					"message": "Upstream request failed",
				},
			})
			return nil, fmt.Errorf("upstream request failed: %s", safeErr)
		}

		// Handle error response
		if resp.StatusCode >= 400 {
			respBody, readErr := s.readUpstreamErrorBodyWithError(resp)
			_ = resp.Body.Close()
			if isExplicitOpenAICompactRequest(c, body) && openAIUnarySSEAlreadyCommitted(c) {
				return nil, fmt.Errorf("upstream Compact request failed after response commitment: %d", resp.StatusCode)
			}
			if readErr == nil {
				if retryCompact(resp, resp.StatusCode, respBody) {
					continue
				}
				if accessErr := s.handleOpenAIHTTPAccessState(ctx, c, account, resp, respBody, false); accessErr != nil {
					return nil, accessErr
				}
			}
			resp.Body = io.NopCloser(bytes.NewReader(respBody))

			if !agentTaskRecoveryTried && s.isAgentIdentityAccount(ctx, account) && isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, respBody) {
				agentTaskRecoveryTried = true
				expectedTaskID := account.GetCredential("task_id")
				if err := s.recoverAgentIdentityTask(ctx, account, expectedTaskID); err != nil {
					return nil, fmt.Errorf("agent identity task recovery failed: %w", err)
				}
				continue
			}
			respBody = s.redactAgentIdentitySensitiveBody(ctx, account, respBody)
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
			upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			if next, _, changed, normErr := normalizeOpenAIResponsesRejectedFieldRetryBody(resp.StatusCode, body, respBody); normErr != nil {
				return nil, normErr
			} else if changed && rejectedFieldRetryState.Allow(next) {
				body = next
				reqBody, err = (openAIRequestView{body: body}).Decode(c)
				if err != nil {
					return nil, err
				}
				continue
			}
			if !httpInvalidEncryptedContentRetryTried && isOpenAIHTTPInvalidEncryptedContent(resp.StatusCode, respBody) {
				if reqBody == nil {
					reqBody, err = (openAIRequestView{body: body}).Decode(c)
					if err != nil {
						return nil, err
					}
				}
				invalidDigests := collectOpenAIEncryptedContentDigestsRaw(lineageEntryBody)
				if trimOpenAIEncryptedReasoningItems(reqBody) {
					body, err = marshalOpenAIUpstreamJSON(reqBody)
					if err != nil {
						return nil, fmt.Errorf("serialize invalid_encrypted_content retry body: %w", err)
					}
					if len(invalidDigests) > 0 {
						if lineageSessionHash == "" {
							lineageSessionHash = s.GenerateSessionHash(c, lineageEntryBody)
						}
						s.markOpenAIWSInvalidEncryptedContentLineage(lineageGroupID, lineageSessionHash, invalidDigests)
					}
					httpInvalidEncryptedContentRetryTried = true
					rejectedFieldRetryState.remember(body)
					logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying non-WSv2 request once after invalid_encrypted_content (account: %s)", account.Name)
					continue
				}
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Skip non-WSv2 invalid_encrypted_content retry because encrypted reasoning items are missing (account: %s)", account.Name)
			}
			if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(respBody) && !isOpenAIDeterministicRequestError(resp.StatusCode, respBody) && !isOpenAIContextWindowError(upstreamMsg, respBody) && !isOpenAIRequestBodyTooLargeError(resp.StatusCode, upstreamMsg, respBody) {
				return nil, poolModeStatusFailover(resp, account)
			}
			if s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody) {
				upstreamDetail := ""
				if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
					maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
					if maxBytes <= 0 {
						maxBytes = 2048
					}
					upstreamDetail = truncateString(string(respBody), maxBytes)
				}
				appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
					ProxyID:            opsUpstreamProxyID(account),
					ProxyName:          opsUpstreamProxyName(account),
					Platform:           account.Platform,
					AccountID:          account.ID,
					AccountName:        account.Name,
					UpstreamStatusCode: resp.StatusCode,
					UpstreamRequestID:  resp.Header.Get("x-request-id"),
					Kind:               "failover",
					Message:            upstreamMsg,
					Detail:             upstreamDetail,
				})

				shouldDisable := s.handleFailoverSideEffects(ctx, resp, account, respBody, upstreamModel)
				retryableOnSameAccount := !shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody))
				return nil, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, respBody, upstreamMsg, shouldDisable, retryableOnSameAccount)
			}
			// cyber_policy：标记供 handler 事后审计/计费/会话屏蔽，错误体按上游原样透传。
			if detected, code, msg := detectOpenAICyberPolicy(respBody); detected {
				MarkOpsCyberPolicy(c, CyberPolicyMark{
					Code:           code,
					Message:        msg,
					Body:           string(respBody),
					UpstreamStatus: resp.StatusCode,
				})
			}
			return s.handleErrorResponse(ctx, resp, c, account, body)
		}

		reasoningEffort := extractOpenAIReasoningEffortFromBody(body, firstNonEmpty(upstreamModel, billingModel, originalModel))
		serviceTier := extractOpenAIServiceTierFromBody(body)
		releaseOpenAIParsedRequestBody(c)

		if mapping, ok := openAIResponsesClientToolMapping(c); ok && reqStream && isEventStreamResponse(resp.Header) {
			maxLineSize := defaultMaxLineSize
			if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
				maxLineSize = s.cfg.Gateway.MaxLineSize
			}
			resp.Body = newGrokResponsesClientToolStreamBody(resp.Body, mapping, maxLineSize, s.cfg)
		}

		// Handle normal response
		var usage *OpenAIUsage
		var firstTokenMs *int
		var upstreamBillingPayload []byte
		responseID := ""
		imageCount := 0
		var imageOutputSizes []string
		clientDisconnect := false
		upstreamTerminalEvent := ""
		if reqStream {
			defer func() { _ = resp.Body.Close() }()
			streamResult, err := s.handleStreamingResponse(ctx, resp, c, account, startTime, originalModel, upstreamModel)
			if err != nil {
				if s.shouldRetryOpenAIHTTPStreamFailover(account.ID, err) {
					logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying HTTP stream once after upstream disconnect before client output (account: %s)", account.Name)
					continue
				}
				s.clearOpenAIHTTPStreamRetry(account.ID)
				return nil, err
			}
			s.clearOpenAIHTTPStreamRetry(account.ID)
			usage = streamResult.usage
			firstTokenMs = streamResult.firstTokenMs
			responseID = strings.TrimSpace(streamResult.responseID)
			imageCount = streamResult.imageCount
			imageOutputSizes = streamResult.imageOutputSizes
			upstreamBillingPayload = append([]byte(nil), streamResult.billingPayload...)
			clientDisconnect = streamResult.clientDisconnect
			upstreamTerminalEvent = streamResult.upstreamTerminalEvent
		} else {
			nonStreamResult, err := s.handleNonStreamingResponse(ctx, resp, c, account, originalModel, upstreamModel)
			_ = resp.Body.Close()
			if signal, ok := asOpenAICompactFallbackSignal(err); ok {
				if retryCompact(resp, http.StatusBadRequest, signal.payload) {
					continue
				}
				return nil, s.finishOpenAICompactFallbackSignal(c, resp, signal)
			}
			if err != nil {
				return nil, err
			}
			usage = nonStreamResult.usage
			responseID = strings.TrimSpace(nonStreamResult.responseID)
			imageCount = nonStreamResult.imageCount
			imageOutputSizes = nonStreamResult.imageOutputSizes
			upstreamBillingPayload = append([]byte(nil), nonStreamResult.billingPayload...)
		}

		// Extract and save Codex usage snapshot from response headers (for OAuth-like accounts)
		if account.UsesOpenAICodexProtocol() {
			if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
				s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
			}
		} else if account.IsShadow() && account.ParentAccountID != nil {
			notifyOpenAIAutoReset(*account.ParentAccountID)
		}

		if usage == nil {
			usage = &OpenAIUsage{}
		}
		s.bindHTTPResponseAccount(ctx, c, account, responseID)

		forwardResult := &OpenAIForwardResult{
			RequestID:              resp.Header.Get("x-request-id"),
			Usage:                  *usage,
			Model:                  originalModel,
			UpstreamModel:          upstreamModel,
			ServiceTier:            serviceTier,
			ReasoningEffort:        reasoningEffort,
			Stream:                 reqStream,
			OpenAIWSMode:           false,
			ClientDisconnect:       clientDisconnect,
			UpstreamTerminalEvent:  upstreamTerminalEvent,
			Duration:               time.Since(startTime),
			FirstTokenMs:           firstTokenMs,
			UpstreamBillingPayload: upstreamBillingPayload,
		}
		if imageCount > 0 {
			forwardResult.ImageCount = imageCount
			forwardResult.ImageSize = imageSizeTier
			forwardResult.ImageInputSize = imageInputSize
			forwardResult.ImageOutputSizes = imageOutputSizes
			forwardResult.BillingModel = imageBillingModel
		}
		return forwardResult, nil
	}
}

func (s *OpenAIGatewayService) forwardOpenAIPassthrough(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	reqModel string,
	reasoningEffort *string,
	reqStream bool,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	clientRequestedStream := reqStream
	upstreamPassthroughModel := ""
	if isOpenAIResponsesCompactPath(c) {
		compactMappedModel := resolveOpenAICompactForwardModel(account, reqModel)
		if compactMappedModel != "" && compactMappedModel != reqModel {
			nextBody, setErr := sjson.SetBytes(body, "model", compactMappedModel)
			if setErr != nil {
				return nil, fmt.Errorf("set compact passthrough model: %w", setErr)
			}
			body = nextBody
			upstreamPassthroughModel = compactMappedModel
		}
	}

	if account != nil && account.UsesOpenAICodexProtocol() {
		if isOpenAICodexModel(reqModel) && !gjson.GetBytes(body, "instructions").Exists() {
			nextBody, setErr := sjson.SetBytes(body, "instructions", defaultCodexSynthInstructions(reqModel))
			if setErr != nil {
				return nil, fmt.Errorf("set passthrough codex instructions: %w", setErr)
			}
			body = nextBody
		}

		aliasedBody, reverse, aliased, aliasErr := aliasOpenAIOAuthReservedToolNamesBody(body)
		if aliasErr != nil {
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": aliasErr.Error(), "param": "tools",
			}})
			return nil, aliasErr
		}
		if aliased {
			body = aliasedBody
			setCodexToolNameReverse(c, reverse)
		}
		normalizedBody, normalized, err := normalizeOpenAIPassthroughOAuthBody(body, isOpenAIResponsesCompactPath(c))
		if err != nil {
			return nil, err
		}
		if normalized {
			body = normalizedBody
		}
		if !isOpenAIResponsesCompactPath(c) {
			if nextBody, changed, metadataErr := applyCodexClientMetadataToBody(body, account); metadataErr != nil {
				return nil, fmt.Errorf("set Codex client metadata: %w", metadataErr)
			} else if changed {
				body = nextBody
			}
		}
		compatBody, compatChanged, compatErr := normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, account, openAIResponsesCompatibilityOptions{
			ResponsesLite: isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader)) || isOpenAIResponsesLiteWebSocketPayload(body),
			Compact:       isOpenAIResponsesCompactPath(c),
		})
		if compatErr != nil {
			return nil, fmt.Errorf("normalize passthrough Responses compatibility: %w", compatErr)
		}
		if compatChanged {
			body = compatBody
		}
		reqStream = gjson.GetBytes(body, "stream").Bool()
	}

	if account != nil && account.Platform == PlatformOpenAI && account.Type == AccountTypeAPIKey &&
		!isOpenAIResponsesCompactPath(c) && needsOpenAIResponsesClientToolAdaptation(body) {
		adaptedBody, mapping, adaptErr := adaptOpenAIResponsesClientTools(body)
		if adaptErr != nil {
			return nil, adaptErr
		}
		body = adaptedBody
		c.Set(openAIResponsesClientToolMappingContextKey, mapping)
	}

	sanitizedBody, sanitized, err := sanitizeEmptyBase64InputImagesInOpenAIBody(body)
	if err != nil {
		return nil, err
	}
	if sanitized {
		body = sanitizedBody
	}

	// Apply OpenAI fast policy to the passthrough body (filter/block by service_tier).
	// 统一使用 upstream 视角的 model：透传路径下 body 已经过 compact 映射 +
	// OAuth normalize，body 中的 model 字段即上游真正会看到的 slug。
	// 这样可以与 chat-completions / messages / native /responses 入口的
	// upstreamModel 保持一致，避免 whitelist 命中差异。当 body 中没有
	// model 字段时退回 reqModel。
	policyModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if policyModel == "" {
		policyModel = reqModel
	}
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, policyModel, body)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			writeOpenAIFastPolicyBlockedResponse(c, blocked)
		}
		return nil, policyErr
	}
	body = updatedBody

	apiKey := getAPIKeyFromContext(c)
	imageGenerationAllowed := GroupAllowsImageGeneration(apiKeyGroup(apiKey))
	imagePermissionIntent, imageBillingIntent := openAIPassthroughImageIntent(reqModel, body, !imageGenerationAllowed)
	if !imageGenerationAllowed && !imagePermissionIntent {
		strippedBody, stripped, stripErr := stripOpenAIImageGenerationToolDeclarationsWithMap(body)
		if stripErr != nil {
			return nil, stripErr
		}
		if stripped != nil {
			body = strippedBody
			imagePermissionIntent = openAIImageIntentAfterStrip(reqModel, stripped)
			imageBillingIntent = imagePermissionIntent
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI 自动透传] Removed /responses image_generation tool declaration for disabled group")
		}
	}
	if imagePermissionIntent {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{
			"error": gin.H{
				"type":    "permission_error",
				"message": ImageGenerationPermissionMessage(),
			},
		})
		return nil, errors.New("image generation disabled for group")
	}

	imageBillingModel := ""
	imageSizeTier := ""
	imageInputSize := ""
	if imageBillingIntent {
		imageCfg, imageCfgErr := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, reqModel)
		if imageCfgErr != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, imageCfgErr.Error(), "")
			writeOpenAIJSONResponse(c, http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": imageCfgErr.Error(),
					"param":   "size",
				},
			})
			return nil, imageCfgErr
		}
		imageBillingModel = imageCfg.Model
		imageSizeTier = imageCfg.SizeTier
		imageInputSize = imageCfg.InputSize
	}
	logger.LegacyPrintf("service.openai_gateway",
		"[OpenAI 自动透传] 命中自动透传分支: account=%d name=%s type=%s model=%s stream=%v",
		account.ID,
		account.Name,
		account.Type,
		reqModel,
		reqStream,
	)
	if reqStream && c != nil && c.Request != nil {
		if timeoutHeaders := collectOpenAIPassthroughTimeoutHeaders(c.Request.Header); len(timeoutHeaders) > 0 {
			streamWarnLogger := logger.FromContext(ctx).With(
				zap.String("component", "service.openai_gateway"),
				zap.Int64("account_id", account.ID),
				zap.Strings("timeout_headers", timeoutHeaders),
			)
			if s.isOpenAIPassthroughTimeoutHeadersAllowed() {
				streamWarnLogger.Warn("OpenAI passthrough 透传请求包含超时相关请求头，且当前配置为放行，可能导致上游提前断流")
			} else {
				streamWarnLogger.Warn("OpenAI passthrough 检测到超时相关请求头，将按配置过滤以降低断流风险")
			}
		}
	}

	// Get access token
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}

	lineageGroupID := getOpenAIGroupIDFromContext(c)
	lineageEntryBody := body
	lineageSessionHash := ""
	if stateStore := s.getOpenAIWSStateStore(); stateStore != nil && stateStore.HasAnySessionInvalidEncryptedContent() {
		lineageSessionHash = s.GenerateSessionHash(c, lineageEntryBody)
		if invalidDigests := stateStore.GetSessionInvalidEncryptedContentDigests(lineageGroupID, lineageSessionHash); len(invalidDigests) > 0 {
			body, _ = s.stripSessionInvalidEncryptedContentLogged(body, invalidDigests, "invalid_encrypted_lineage_strip", account.ID, 0)
		}
	}
	body = normalizeDeepSeekResponsesRequestBody(account, body)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	if c != nil {
		c.Set("openai_passthrough", true)
	}

	compactRetried := false
	requestRecoveryRetried := false
	agentTaskRecoveryTried := false
	rejectedFieldRetryState := openAIResponsesRejectedFieldRetryStateForRequest(c, body)
	retryCompact := func(resp *http.Response, status int, payload []byte) bool {
		next, model := s.prepareOpenAICompactFallbackRetry(ctx, c, account, reqModel, body, status, payload, compactRetried)
		if model == "" {
			return false
		}
		compactRetried = true
		body, upstreamPassthroughModel = next, model
		recordOpenAICompactFallbackRetry(c, account, resp, status, model, true)
		return true
	}
	for {
		upstreamBody := body
		attemptModel := strings.TrimSpace(gjson.GetBytes(upstreamBody, "model").String())
		if attemptModel == "" {
			attemptModel = strings.TrimSpace(upstreamPassthroughModel)
		}
		if attemptModel == "" {
			attemptModel = reqModel
		}
		if ResolveThinkingProtocol(attemptModel) == ThinkingProtocolPassbackRequired {
			if rewritten, applied := NormalizeChineseLLMThinking(upstreamBody, attemptModel); applied {
				upstreamBody = rewritten
				logger.LegacyPrintf("service.openai_gateway", "Account %d: rewrote thinking.type for %s (Anthropic-SDK default 'enabled' -> vendor-specific)", account.ID, attemptModel)
			}
		}
		upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
		syncOpenAIResponsesInstructionsEcho(c, upstreamBody)
		upstreamReq, err := s.buildUpstreamRequestOpenAIPassthrough(upstreamCtx, c, account, upstreamBody, token)
		releaseUpstreamCtx()
		if err != nil {
			return nil, err
		}
		if compactRetried {
			if err := checkOpenAICompactReplay(ctx, c); err != nil {
				return nil, err
			}
		}
		upstreamStart := time.Now()
		resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
		if err != nil {
			if IsOpenAIWSIngressLeaseLost(ctx, err) || IsOpenAIWSSessionPreempted(ctx, err) {
				return nil, err
			}
			if requestRecoveryRetried && !compactRetried {
				return nil, err
			}
			if isExplicitOpenAICompactRequest(c, body) && !openAIUnarySSEAlreadyCommitted(c) && (c == nil || c.Writer == nil || !c.Writer.Written()) {
				return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, true)
			}
			safeErr := sanitizeUpstreamErrorMessage(err.Error())
			setOpsUpstreamError(c, 0, safeErr, "")
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: 0,
				Passthrough:        true,
				Kind:               "request_error",
				Message:            safeErr,
			})
			s.rateLimitService.noteOllamaCloudUsageTransportError(ctx, account, err)
			if foErr := newAnyErrorTransportFailover(ctx, s.cfg, err); foErr != nil {
				return nil, foErr
			}
			writeOpenAIJSONResponse(c, http.StatusBadGateway, gin.H{
				"error": gin.H{
					"type":    "upstream_error",
					"message": "Upstream request failed",
				},
			})
			return nil, fmt.Errorf("upstream request failed: %s", safeErr)
		}
		if resp.StatusCode >= 400 && isExplicitOpenAICompactRequest(c, body) && openAIUnarySSEAlreadyCommitted(c) {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("upstream Compact request failed after response commitment: %d", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusUnauthorized && !agentTaskRecoveryTried && s.isAgentIdentityAccount(ctx, account) {
			// Peek only to identify an invalid task. Restore the body so the existing
			// passthrough error handling sees the same response after recovery fails.
			probeBody := s.readUpstreamErrorBody(resp)
			_ = resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(probeBody))
			if isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, probeBody) {
				agentTaskRecoveryTried = true
				if recoveryErr := s.recoverAgentIdentityTask(ctx, account, account.GetCredential("task_id")); recoveryErr != nil {
					return nil, fmt.Errorf("agent identity task recovery failed: %w", recoveryErr)
				}
				continue
			}
		}
		var errBodyReadErr error
		isCompactPreCommit := isExplicitOpenAICompactRequest(c, body) && !openAIUnarySSEAlreadyCommitted(c) && (c == nil || c.Writer == nil || !c.Writer.Written())
		if resp.StatusCode == http.StatusBadRequest || (resp.StatusCode == http.StatusNotFound &&
			s.resolveOpenAICompactFallbackTarget(c, account, reqModel, body, compactRetried) != "") {
			errBody, readErr := s.readUpstreamErrorBodyWithError(resp)
			_ = resp.Body.Close()
			if readErr != nil {
				errBodyReadErr = readErr
			}
			if readErr == nil && retryCompact(resp, resp.StatusCode, errBody) {
				continue
			}
			if readErr != nil && (isCompactPreCommit || (resp.StatusCode == http.StatusBadRequest && !requestRecoveryRetried)) {
				return nil, readErr
			}
			resp.Body = io.NopCloser(bytes.NewReader(errBody))
			if readErr == nil {
				if accessErr := s.handleOpenAIHTTPAccessState(ctx, c, account, resp, errBody, true); accessErr != nil {
					_ = resp.Body.Close()
					return nil, accessErr
				}
			}
			if resp.StatusCode == http.StatusBadRequest {
				next, _, changed, normErr := normalizeOpenAIResponsesRejectedFieldRetryBody(resp.StatusCode, body, errBody)
				if normErr != nil {
					return nil, normErr
				}
				if changed {
					if rejectedFieldRetryState.Allow(next) {
						body = next
						requestRecoveryRetried = true
						continue
					}
				} else if !requestRecoveryRetried && isOpenAIHTTPInvalidEncryptedContent(resp.StatusCode, errBody) {
					next, changed, normErr = trimOpenAIEncryptedContentRetryBody(body)
					if normErr != nil {
						return nil, fmt.Errorf("prepare passthrough invalid encrypted_content retry: %w", normErr)
					}
					if changed {
						if lineageSessionHash == "" {
							lineageSessionHash = s.GenerateSessionHash(c, lineageEntryBody)
						}
						s.markOpenAIWSInvalidEncryptedContentLineage(lineageGroupID, lineageSessionHash, collectOpenAIEncryptedContentDigestsRaw(body))
						body = next
						requestRecoveryRetried = true
						rejectedFieldRetryState.remember(body)
						continue
					}
				}
			}
		} else if resp.StatusCode >= 400 && account.Platform == PlatformOpenAI {
			// Inspect access state before pool-mode status retry. Reuse the bounded
			// error body for existing passthrough policy when no code matched.
			errBody, readErr := s.readUpstreamErrorBodyWithError(resp)
			_ = resp.Body.Close()
			if readErr != nil {
				errBodyReadErr = readErr
				if isCompactPreCommit {
					return nil, readErr
				}
			}
			if readErr == nil {
				if accessErr := s.handleOpenAIHTTPAccessState(ctx, c, account, resp, errBody, true); accessErr != nil {
					return nil, accessErr
				}
			}
			resp.Body = io.NopCloser(bytes.NewReader(errBody))
		}

		if resp.StatusCode >= 400 {
			defer func() { _ = resp.Body.Close() }()
		}
		if resp.StatusCode == 400 {
			errBody, _ := s.readUpstreamErrorBodyWithError(resp)
			rawMessage := extractUpstreamErrorMessage(errBody)
			contextWindow := isOpenAIContextWindowError(rawMessage, errBody)
			if contextWindow || (!isOpenAITransientProcessingError(resp.StatusCode, rawMessage, errBody) && !isOpenAIModelUnavailableError(errBody)) {
				upstreamMsg := sanitizeUpstreamErrorMessage(rawMessage)
				setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
				appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
					ProxyID:   opsUpstreamProxyID(account),
					ProxyName: opsUpstreamProxyName(account),
					Platform:  account.Platform, AccountID: account.ID, AccountName: account.Name,
					UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
					Passthrough: true, Kind: "http_error", Message: upstreamMsg,
				})
				if contextWindow {
					// Keep the 400 and the actionable context-window explanation without
					// exposing provider-supplied text to the caller.
					writeOpenAIPassthroughErrorEnvelope(c, resp.StatusCode, resp.Header, "The input exceeds the context window")
					return nil, wrapOpenAIContextWindowError(fmt.Errorf("upstream rejected request: %d", resp.StatusCode))
				} else if !writeOpenAICompactSSEBridge(c, resp.StatusCode, errBody) {
					// Every other non-failover 400 here is a deterministic client fault:
					// structured and message-only bodies both collapse into the generic
					// sanitized envelope, so upstream type/code/param and provider text
					// never reach the caller. The compact SSE termination above keeps its
					// priority, and the envelope applies the passthrough header policy
					// (no-store, filtered entity/auth headers, legal Retry-After only).
					writeSanitizedOpenAIPassthroughError(c, resp.StatusCode, resp.Header)
				}
				return nil, fmt.Errorf("upstream rejected request: %d", resp.StatusCode)
			}
			resp.Body = io.NopCloser(bytes.NewReader(errBody))
		}
		if resp.StatusCode >= 400 {
			errBody, readErr := s.readUpstreamErrorBodyWithError(resp)
			_ = resp.Body.Close()
			if readErr == nil {
				readErr = errBodyReadErr
			}
			if readErr != nil && isExplicitOpenAICompactRequest(c, body) && !openAIUnarySSEAlreadyCommitted(c) && (c == nil || c.Writer == nil || !c.Writer.Written()) {
				return nil, readErr
			}
			resp.Body = io.NopCloser(bytes.NewReader(errBody))
			if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(errBody) && !isOpenAIContextWindowError("", errBody) && !isOpenAIRequestBodyTooLargeError(resp.StatusCode, "", errBody) {
				return nil, poolModeStatusFailover(resp, account)
			}
			isCompactPreCommit5xx := isExplicitOpenAICompactRequest(c, body) && !openAIUnarySSEAlreadyCommitted(c) && (c == nil || c.Writer == nil || !c.Writer.Written()) &&
				(resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout)
			// 透传模式默认保持原样代理；容量错误、413 请求体限制、Compact 提交前 502/503/504
			// 以及 API-key 瞬时 5xx 应先触发多账号 failover，且此时尚未写入下游响应。
			if isCompactPreCommit5xx || shouldFailoverOpenAIPassthroughResponse(account, resp.StatusCode, errBody) {
				return nil, s.handleFailoverErrorResponsePassthrough(ctx, resp, c, account, body, errBody)
			}
			if failoverOnAnyHTTPError(ctx, s.cfg, resp.StatusCode) {
				if !isUserContentRejectionBody(errBody) && !isOpenAIContextWindowError("", errBody) {
					return nil, s.handleFailoverErrorResponsePassthrough(ctx, resp, c, account, body, errBody)
				}
			}
			return nil, s.handleErrorResponsePassthrough(ctx, resp, c, account, body, errBody)
		}
		if mapping, ok := openAIResponsesClientToolMapping(c); ok && clientRequestedStream && reqStream && isEventStreamResponse(resp.Header) {
			maxLineSize := defaultMaxLineSize
			if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
				maxLineSize = s.cfg.Gateway.MaxLineSize
			}
			resp.Body = newGrokResponsesClientToolStreamBody(resp.Body, mapping, maxLineSize, s.cfg)
		}

		serviceTier := extractOpenAIServiceTierFromBody(body)

		var usage *OpenAIUsage
		var firstTokenMs *int
		var upstreamBillingPayload []byte
		responseID := ""
		imageCount := 0
		var imageOutputSizes []string
		clientDisconnect := false
		upstreamTerminalEvent := ""
		if clientRequestedStream && reqStream {
			defer func() { _ = resp.Body.Close() }()
			result, err := s.handleStreamingResponsePassthrough(ctx, resp, c, account, startTime, reqModel, upstreamPassthroughModel)
			if err != nil {
				return nil, err
			}
			usage = result.usage
			firstTokenMs = result.firstTokenMs
			imageCount = result.imageCount
			imageOutputSizes = result.imageOutputSizes
			responseID = result.responseID
			upstreamBillingPayload = append([]byte(nil), result.billingPayload...)
			clientDisconnect = result.clientDisconnect
			upstreamTerminalEvent = result.upstreamTerminalEvent
		} else {
			result, err := s.handleNonStreamingResponsePassthrough(ctx, resp, c, reqModel, upstreamPassthroughModel, account)
			_ = resp.Body.Close()
			if signal, ok := asOpenAICompactFallbackSignal(err); ok {
				if retryCompact(resp, http.StatusBadRequest, signal.payload) {
					continue
				}
				return nil, s.finishOpenAICompactFallbackSignal(c, resp, signal)
			}
			if err != nil {
				return nil, err
			}
			usage = result.usage
			imageCount = result.imageCount
			imageOutputSizes = result.imageOutputSizes
			responseID = result.responseID
			upstreamBillingPayload = append([]byte(nil), result.billingPayload...)
		}

		if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
			s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
		}
		if account.ParentAccountID != nil {
			notifyOpenAIAutoReset(*account.ParentAccountID)
		}

		if usage == nil {
			usage = &OpenAIUsage{}
		}
		s.bindHTTPResponseAccount(ctx, c, account, responseID)

		forwardResult := &OpenAIForwardResult{
			RequestID:              resp.Header.Get("x-request-id"),
			Usage:                  *usage,
			Model:                  reqModel,
			UpstreamModel:          upstreamPassthroughModel,
			ServiceTier:            serviceTier,
			ReasoningEffort:        reasoningEffort,
			Stream:                 clientRequestedStream && reqStream,
			OpenAIWSMode:           false,
			ClientDisconnect:       clientDisconnect,
			UpstreamTerminalEvent:  upstreamTerminalEvent,
			Duration:               time.Since(startTime),
			FirstTokenMs:           firstTokenMs,
			UpstreamBillingPayload: upstreamBillingPayload,
		}
		if imageCount > 0 {
			forwardResult.ImageCount = imageCount
			forwardResult.ImageSize = imageSizeTier
			forwardResult.ImageInputSize = imageInputSize
			forwardResult.ImageOutputSizes = imageOutputSizes
			forwardResult.BillingModel = imageBillingModel
		}
		return forwardResult, nil
	}
}

func (s *OpenAIGatewayService) buildUpstreamRequestOpenAIPassthrough(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	token string,
) (*http.Request, error) {
	targetURL := openaiPlatformAPIURL
	switch account.Type {
	case AccountTypeOAuth:
		targetURL = chatgptCodexURL
	case AccountTypeSetupToken:
		if account.IsOpenAIOAuthLike() {
			targetURL = chatgptCodexURL
		}
	case AccountTypeAPIKey:
		baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolResponses)
		if baseURL != "" {
			validatedURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, err
			}
			targetURL = buildOpenAIResponsesURLForPlatform(account.Platform, validatedURL)
		}
	}
	targetURL = appendOpenAIResponsesRequestPathSuffix(targetURL, openAIResponsesRequestPathSuffix(c))

	// 解析和暂存设备指纹收敛 ID（透传路径）。必须在创建请求前完成，
	// 以便对 body 应用原始字节版改写。
	var fingerprintIDs *codexFingerprintIDs
	if account.UsesOpenAICodexProtocol() && c != nil {
		fingerprintIDs = resolveCodexFingerprintIDsFromRequest(account, c.Request.Header)
		stageCodexFingerprintIDs(c, fingerprintIDs)
		if fingerprintIDs != nil {
			// 透传是热路径，使用原始字节版改写避免全量 Unmarshal
			fingerprinted, modified, err := applyCodexFingerprintClientMetadataRaw(body, fingerprintIDs)
			if err != nil {
				return nil, err
			}
			if modified {
				body = fingerprinted
			}
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))

	// 透传客户端请求头（安全白名单）。
	allowTimeoutHeaders := s.isOpenAIPassthroughTimeoutHeadersAllowed()
	if c != nil && c.Request != nil {
		for key, values := range c.Request.Header {
			lower := strings.ToLower(strings.TrimSpace(key))
			if !isOpenAIPassthroughAllowedRequestHeader(lower, allowTimeoutHeaders) {
				continue
			}
			for _, v := range values {
				req.Header.Add(key, v)
			}
		}
	}

	// 覆盖入站鉴权残留，并注入上游认证
	req.Header.Del("authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("x-goog-api-key")
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// OAuth 透传到 ChatGPT internal API 时补齐必要头。
	if account.UsesOpenAICodexProtocol() {
		promptCacheKey := strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String())
		req.Host = "chatgpt.com"
		setOpenAIChatGPTAccountHeaders(req.Header, account)
		apiKeyID := getAPIKeyIDFromContext(c)
		// 先保存客户端原始值，再做 compact 补充，避免后续统一隔离时读到已处理的值。
		clientSessionID := strings.TrimSpace(req.Header.Get("session_id"))
		if clientSessionID == "" && c != nil {
			// session-id 不在透传白名单里（不会原样发出），只在这里读出来参与隔离（V02-T17）。
			clientSessionID = strings.TrimSpace(c.GetHeader("session-id"))
		}
		clientConversationID := strings.TrimSpace(req.Header.Get("conversation_id"))
		if isOpenAIResponsesCompactPath(c) {
			req.Header.Set("accept", "application/json")
			if req.Header.Get("version") == "" {
				req.Header.Set("version", CodexCanonicalClientVersion())
			}
			if clientSessionID == "" {
				clientSessionID = resolveOpenAICompactSessionID(c)
			}
		} else if req.Header.Get("accept") == "" {
			req.Header.Set("accept", "text/event-stream")
		}
		if req.Header.Get("OpenAI-Beta") == "" {
			req.Header.Set("OpenAI-Beta", openAILegacyResponsesBeta)
		}
		if isOpenAIResponsesRequestPath(c) {
			stripOpenAILegacyResponsesBetaHeader(req.Header)
		}
		if req.Header.Get("originator") == "" {
			req.Header.Set("originator", resolveCodexOutboundIdentity("").originator)
		}
		// 用隔离后的 session 标识符覆盖客户端透传值，防止跨用户会话碰撞。
		if clientSessionID == "" {
			clientSessionID = promptCacheKey
		}
		if clientConversationID == "" {
			clientConversationID = promptCacheKey
		}
		if clientSessionID != "" {
			req.Header.Set("session_id", isolateOpenAISessionID(apiKeyID, clientSessionID))
		}
		if clientConversationID != "" {
			req.Header.Set("conversation_id", isolateOpenAISessionID(apiKeyID, clientConversationID))
		}
	}

	// 透传模式也支持账户自定义 User-Agent 与 ForceCodexCLI 兜底。
	customUA := account.GetOpenAIUserAgent()
	if customUA != "" {
		req.Header.Set("user-agent", customUA)
	}
	if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		req.Header.Set("user-agent", CodexCanonicalUserAgent())
	}
	resolveOpenAIAgentIdentity(account).ApplyTo(req.Header, nil)

	// 浏览器型 UA 兜底：仅 OAuth（ChatGPT 内部接口）账号生效。带 originator 的请求随后被
	// 终态收口整体覆盖；保留它只为不带 originator 的路径（Messages 桥）不把浏览器 UA 发到上游。
	s.overrideBrowserUserAgent(ctx, account, req)
	// 应用设备指纹收敛头改写（透传路径也支持）。
	applyStagedCodexFingerprintHeaders(c, account, req.Header)
	// 终态收口：强制统一 OAuth 出站身份（User-Agent / originator / version 同源自洽）。
	// 原「非 Codex UA 兜底」已被收口吸收。
	s.enforceOpenAIOAuthCodexIdentity(c, account, req.Header)
	// Identity enforcement supplies the legacy beta token for ChatGPT OAuth;
	// remove only that token on Responses, after all header normalization.
	if account.UsesOpenAICodexProtocol() && isOpenAIResponsesRequestPath(c) {
		stripOpenAILegacyResponsesBetaHeader(req.Header)
	}

	if req.Header.Get("content-type") == "" {
		req.Header.Set("content-type", "application/json")
	}
	setOpenAICodexRoutingHintFromBody(req.Header, account, body)
	logOpenAIRoutingDiagnosticsFromBody(ctx, account, "http_passthrough", req.Header, body, "not_applicable")
	if err := applyMappedGPT55LiteCompatibility(req, account, body); err != nil {
		return nil, err
	}

	if isOpenAIResponsesCompactPath(c) {
		req.Header.Set("accept", "application/json")
	}
	applyOpenAICodexBetaFeatures(c, account, req.Header)
	s.guardOpenAICodexTurnStateEcho(c, account, req.Header)
	applyOpenCodeUpstreamUserAgent(account, targetURL, req.Header)
	account.ApplyHeaderOverrides(req.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, req.Header, body)
	return req, nil
}

func shouldFailoverOpenAIPassthroughResponse(account *Account, statusCode int, responseBody []byte) bool {
	if hit, _, _ := detectOpenAICyberPolicy(responseBody); hit {
		return false
	}
	if isOpenAIContextWindowError("", responseBody) {
		return false
	}
	if isOpenAIHTTPUpstreamAccessStateError(statusCode, "", responseBody) {
		return true
	}
	if isOpenAIRequestBodyTooLargeError(statusCode, "", responseBody) {
		return true
	}
	if isOpenAIRequestScopedCapacityShed("", responseBody) {
		return true
	}
	if account != nil && account.IsPoolMode() && account.IsPoolModeRetryableStatus(statusCode) {
		return true
	}
	switch statusCode {
	case http.StatusTooManyRequests, 529:
		return true
	}
	if account == nil || account.Type != AccountTypeAPIKey {
		return false
	}
	switch statusCode {
	case http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func (s *OpenAIGatewayService) handleFailoverErrorResponsePassthrough(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestBody []byte,
	preReadBody ...[]byte,
) error {
	var body []byte
	if len(preReadBody) > 0 {
		body = preReadBody[0]
	} else {
		body, _ = s.readUpstreamErrorBodyWithError(resp)
	}
	body = s.redactAgentIdentitySensitiveBody(ctx, account, body)

	upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(body))
	upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
	logOpenAIInstructionsRequiredDebug(ctx, c, account, resp.StatusCode, upstreamMsg, requestBody, body)
	reqModel := strings.TrimSpace(gjson.GetBytes(requestBody, "model").String())
	canonicalModel := canonicalOpenAIAccountSchedulingModel(account, reqModel)
	shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, body, canonicalModel)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:              opsUpstreamProxyID(account),
		ProxyName:            opsUpstreamProxyName(account),
		Platform:             account.Platform,
		AccountID:            account.ID,
		AccountName:          account.Name,
		UpstreamStatusCode:   resp.StatusCode,
		UpstreamRequestID:    resp.Header.Get("x-request-id"),
		Passthrough:          true,
		Kind:                 "failover",
		Message:              upstreamMsg,
		Detail:               upstreamDetail,
		UpstreamResponseBody: upstreamDetail,
	})
	retryableOnSameAccount := !shouldDisable && account != nil && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode)
	return s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, body, upstreamMsg, shouldDisable, retryableOnSameAccount)
}

func writeOpenAIPassthroughErrorHeaders(dst, src http.Header) {
	if dst == nil {
		return
	}
	dst.Set("Content-Type", "application/json; charset=utf-8")
	dst.Set("Cache-Control", "no-store")
	dst.Del("Retry-After")
	if src != nil {
		if raw := strings.TrimSpace(src.Get("Retry-After")); validOpenAIPassthroughRetryAfter(raw, time.Now()) {
			dst.Set("Retry-After", raw)
		}
	}
}
func validOpenAIPassthroughRetryAfter(raw string, now time.Time) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	numeric := true
	for i := range raw {
		if raw[i] < '0' || raw[i] > '9' {
			numeric = false
			break
		}
	}
	if numeric {
		n, err := strconv.ParseUint(raw, 10, 64)
		return err == nil && n > 0
	}
	parsed, err := http.ParseTime(raw)
	return err == nil && parsed.After(now)
}
func writeSanitizedOpenAIPassthroughError(c *gin.Context, status int, headers http.Header) {
	if c == nil {
		return
	}
	downstream, message := status, "Upstream request failed"
	switch status {
	case http.StatusUnauthorized:
		downstream, message = http.StatusBadGateway, "Upstream authentication failed"
	case http.StatusForbidden:
		downstream, message = http.StatusBadGateway, "Upstream access denied"
	default:
		if status >= 500 {
			message = "Upstream service temporarily unavailable"
		}
	}
	writeOpenAIPassthroughErrorEnvelope(c, downstream, headers, message)
}

func writeOpenAIPassthroughErrorEnvelope(c *gin.Context, downstream int, headers http.Header, message string) {
	body, _ := json.Marshal(gin.H{"error": gin.H{"type": "upstream_error", "message": message}})
	if writeOpenAICompactSSEBridge(c, downstream, body) {
		return
	}
	writeOpenAIPassthroughErrorHeaders(c.Writer.Header(), headers)
	c.Data(downstream, "application/json; charset=utf-8", body)
}

func (s *OpenAIGatewayService) handleErrorResponsePassthrough(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestBody []byte,
	preReadBody ...[]byte,
) error {
	var body []byte
	if len(preReadBody) > 0 {
		body = preReadBody[0]
	} else {
		body, _ = s.readUpstreamErrorBodyWithError(resp)
	}
	body = s.redactAgentIdentitySensitiveBody(ctx, account, body)

	upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(body))
	upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
	logOpenAIInstructionsRequiredDebug(ctx, c, account, resp.StatusCode, upstreamMsg, requestBody, body)
	// 透传模式保留原始上游错误响应，但运行态账号状态仍需更新，
	// 避免粘性路由继续复用刚被限流的账号。
	reqModel := strings.TrimSpace(gjson.GetBytes(requestBody, "model").String())
	canonicalModel := canonicalOpenAIAccountSchedulingModel(account, reqModel)
	_ = s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, body, canonicalModel)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:              opsUpstreamProxyID(account),
		ProxyName:            opsUpstreamProxyName(account),
		Platform:             account.Platform,
		AccountID:            account.ID,
		AccountName:          account.Name,
		UpstreamStatusCode:   resp.StatusCode,
		UpstreamRequestID:    resp.Header.Get("x-request-id"),
		Passthrough:          true,
		Kind:                 "http_error",
		Message:              upstreamMsg,
		Detail:               upstreamDetail,
		UpstreamResponseBody: upstreamDetail,
	})

	writeSanitizedOpenAIPassthroughError(c, resp.StatusCode, resp.Header)
	err := fmt.Errorf("upstream error: %d (client response sanitized)", resp.StatusCode)
	if isOpenAIContextWindowError(upstreamMsg, body) {
		return wrapOpenAIContextWindowError(err)
	}
	return err
}

func isOpenAIPassthroughAllowedRequestHeader(lowerKey string, allowTimeoutHeaders bool) bool {
	if lowerKey == "" {
		return false
	}
	if isOpenAIPassthroughTimeoutHeader(lowerKey) {
		return allowTimeoutHeaders
	}
	return openaiPassthroughAllowedHeaders[lowerKey]
}

func isOpenAIPassthroughTimeoutHeader(lowerKey string) bool {
	switch lowerKey {
	case "x-stainless-timeout", "x-stainless-read-timeout", "x-stainless-connect-timeout", "x-request-timeout", "request-timeout", "grpc-timeout":
		return true
	default:
		return false
	}
}

func (s *OpenAIGatewayService) isOpenAIPassthroughTimeoutHeadersAllowed() bool {
	return s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIPassthroughAllowTimeoutHeaders
}

func collectOpenAIPassthroughTimeoutHeaders(h http.Header) []string {
	if h == nil {
		return nil
	}
	var matched []string
	for key, values := range h {
		lowerKey := strings.ToLower(strings.TrimSpace(key))
		if isOpenAIPassthroughTimeoutHeader(lowerKey) {
			entry := lowerKey
			if len(values) > 0 {
				entry = fmt.Sprintf("%s=%s", lowerKey, strings.Join(values, "|"))
			}
			matched = append(matched, entry)
		}
	}
	sort.Strings(matched)
	return matched
}

type openaiStreamingResultPassthrough struct {
	usage                 *OpenAIUsage
	responseID            string
	firstTokenMs          *int
	imageCount            int
	imageOutputSizes      []string
	billingPayload        []byte
	clientDisconnect      bool
	upstreamTerminalEvent string
}

type openaiNonStreamingResultPassthrough struct {
	*OpenAIUsage
	usage            *OpenAIUsage
	responseID       string
	imageCount       int
	imageOutputSizes []string
	billingPayload   []byte
}

func openAIStreamClientOutputStarted(c *gin.Context, localStarted bool) bool {
	if localStarted {
		return true
	}
	return OpenAICompactKeepaliveAdjustedWrittenSize(c) > 0
}

func openAIStreamEventIsPreamble(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.created", "response.in_progress", "response.queued":
		return true
	default:
		return false
	}
}

func openAIStreamDataStartsClientOutput(data, eventType string) bool {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return false
	}
	if strings.TrimSpace(eventType) == "response.failed" {
		return false
	}
	return !openAIStreamEventIsPreamble(eventType)
}

// openAIStreamItemHasVisibleOutput 判断 output item 是否已携带客户端可见内容。
func openAIStreamItemHasVisibleOutput(item gjson.Result) bool {
	if item.Get("arguments").String() != "" || item.Get("input").String() != "" || item.Get("result").String() != "" {
		return true
	}
	for _, path := range []string{"content", "summary"} {
		for _, part := range item.Get(path).Array() {
			if part.Get("text").String() != "" || part.Get("transcript").String() != "" {
				return true
			}
		}
	}
	return false
}

// openAIStreamDataStartsVisibleOutput 判断该 SSE 事件是否携带首个真实可见输出。
func openAIStreamDataStartsVisibleOutput(data, eventType string) bool {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" || !gjson.Valid(trimmed) {
		return false
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		eventType = strings.TrimSpace(gjson.Get(trimmed, "type").String())
	}
	if strings.HasSuffix(eventType, ".delta") {
		delta := gjson.Get(trimmed, "delta")
		return delta.Exists() && delta.String() != ""
	}
	switch eventType {
	case "response.output_text.done",
		"response.reasoning_summary_text.done",
		"response.reasoning_text.done",
		"response.audio_transcript.done":
		return gjson.Get(trimmed, "text").String() != ""
	case "response.function_call_arguments.done":
		return gjson.Get(trimmed, "arguments").String() != ""
	case "response.custom_tool_call_input.done":
		return gjson.Get(trimmed, "input").String() != ""
	case "response.image_generation_call.partial_image":
		return gjson.Get(trimmed, "partial_image_b64").String() != ""
	case "response.content_part.added", "response.content_part.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		part := gjson.Get(trimmed, "part")
		return part.Get("text").String() != "" || part.Get("transcript").String() != ""
	case "response.output_item.added", "response.output_item.done":
		return openAIStreamItemHasVisibleOutput(gjson.Get(trimmed, "item"))
	case "response.completed", "response.done":
		for _, item := range gjson.Get(trimmed, "response.output").Array() {
			if openAIStreamItemHasVisibleOutput(item) {
				return true
			}
		}
	}
	return false
}

// openAIStreamDataStartsSemanticTTFT 历史兼容口径：跳过 Responses preamble 后，
// 首个语义 SSE 事件即视为首 token。
func openAIStreamDataStartsSemanticTTFT(data, eventType string) bool {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		return false
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" && gjson.Valid(trimmed) {
		eventType = strings.TrimSpace(gjson.Get(trimmed, "type").String())
	}
	switch eventType {
	case "response.failed":
		return false
	case "error":
		payload := []byte(trimmed)
		return !openAIStreamFailedEventShouldFailover(payload, extractOpenAISSEErrorMessage(payload))
	default:
		return !openAIStreamEventIsPreamble(eventType)
	}
}

func (s *OpenAIGatewayService) openAITTFTMode(ctx context.Context) string {
	mode := OpenAITTFTModeSemantic
	if s != nil && s.settingService != nil {
		mode = s.settingService.GetOpenAITTFTMode(ctx)
	} else if cached, ok := gatewayForwardingCache.Load().(*cachedGatewayForwardingSettings); ok && cached != nil {
		if cached.expiresAt == 0 || time.Now().UnixNano() < cached.expiresAt {
			mode = normalizeOpenAITTFTMode(cached.openAITTFTMode)
		}
	}
	return normalizeOpenAITTFTMode(mode)
}

func openAIStreamDataStartsTTFT(data, eventType string, forceOutput bool, mode string) bool {
	if mode == OpenAITTFTModeVisible {
		return openAIStreamDataStartsVisibleOutput(data, eventType)
	}
	return forceOutput || openAIStreamDataStartsSemanticTTFT(data, eventType)
}

// openAIStreamErrorStatusPaths 覆盖流内 error / response.failed 事件里上游状态码的
// 两种拼写：OpenAI 用 status_code，而不少 OpenAI 兼容上游（含二级中转）只写 status。
// 取自上游 37238c098。
var openAIStreamErrorStatusPaths = []string{
	"response.error.status_code",
	"response.error.status",
	"error.status_code",
	"error.status",
	"status_code",
	"status",
}

func openAIStreamFailedEventErrorCode(payload []byte) string {
	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String()))
	if code == "" {
		code = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.code").String()))
	}
	return code
}

// openAIStreamFailedEventSemanticStatus classifies a stream failure from its
// structured evidence. Account access state (workspace/account deactivated)
// outranks the generic permission wording so it can reach the account failover
// path instead of being treated as a request-scoped 403.
func openAIStreamFailedEventSemanticStatus(payload []byte, message string) int {
	if isOpenAIContextWindowError(message, payload) {
		return http.StatusBadRequest
	}
	code := openAIStreamFailedEventErrorCode(payload)
	errType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String()))
	if errType == "" {
		errType = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()))
	}
	combined := strings.TrimSpace(errType + " " + code + " " + strings.ToLower(strings.TrimSpace(message)))
	for _, path := range openAIStreamErrorStatusPaths {
		switch status := int(gjson.GetBytes(payload, path).Int()); status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, 529:
			return status
		}
	}
	switch {
	case strings.Contains(combined, "rate_limit"):
		return http.StatusTooManyRequests
	case strings.Contains(errType, "invalid_request"):
		return http.StatusBadRequest
	case strings.Contains(combined, "authentication") || strings.Contains(combined, "unauthorized") || strings.Contains(combined, "invalid_api_key"):
		return http.StatusUnauthorized
	case strings.Contains(combined, "permission") || strings.Contains(combined, "forbidden") || strings.Contains(combined, "access denied"):
		return http.StatusForbidden
	case isOpenAIUpstreamAccessStateError(message, payload):
		return http.StatusForbidden
	case isOpenAIUpstreamCapacityShedEvent(payload):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

// openAIStreamFailureStatus 决定流内失败事件对应的 failover 状态码。
// 401/403/429/529 原样返回（进入账号可配置的同号重试 / 换号策略），
// 容量降载保留 503；其余一律保持原来的 502。
func openAIStreamFailureStatus(payload []byte, message string) int {
	if len(bytes.TrimSpace(payload)) == 0 || !gjson.ValidBytes(payload) {
		return http.StatusBadGateway
	}
	switch semanticStatus := openAIStreamFailedEventSemanticStatus(payload, message); semanticStatus {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, 529:
		return semanticStatus
	case http.StatusServiceUnavailable:
		if isOpenAIUpstreamCapacityShedEvent(payload) {
			return semanticStatus
		}
	}
	return http.StatusBadGateway
}

// openAIStreamCredentialAuthFailure distinguishes credential failures from
// request/content permission denials carried inside an HTTP 200 stream. Do not
// infer credential health from free-form 403 messages: providers also use
// permission_error/forbidden/access denied for request-scoped policy failures.
func openAIStreamCredentialAuthFailure(payload []byte) bool {
	if len(bytes.TrimSpace(payload)) == 0 || !gjson.ValidBytes(payload) {
		return false
	}
	for _, path := range []string{"response.error.status_code", "error.status_code", "status_code"} {
		if int(gjson.GetBytes(payload, path).Int()) == http.StatusUnauthorized {
			return true
		}
	}
	for _, path := range []string{"response.error.type", "error.type", "type"} {
		switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, path).String())) {
		case "authentication_error", "authentication_failed", "unauthorized_error":
			return true
		}
	}
	for _, path := range []string{"response.error.code", "error.code", "code"} {
		switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, path).String())) {
		case "invalid_api_key", "api_key_disabled", "unauthorized", "authentication_error",
			"invalid_token", "access_token_invalid", "token_revoked", "token_invalidated",
			"invalid_credentials", "credential_invalid":
			return true
		}
	}
	return false
}

func openAIStream403AccountFailure(payload []byte, message string) bool {
	return isOpenAIUpstreamAccessStateError(message, payload) || openAIStreamCredentialAuthFailure(payload)
}

func openAIStreamFailedEventShouldFailover(payload []byte, message string) bool {
	// cyber_policy：不 failover，直接透传
	if detected, _, _ := detectOpenAICyberPolicy(payload); detected {
		return false
	}
	// 上下文窗口超限属于确定性请求错误，绝不换号
	if isOpenAIContextWindowError(message, payload) {
		return false
	}
	// response.failed 承载于 HTTP 200。限流语义优先于 invalid_request 这类通用 type，
	// 让它和普通 HTTP 429 一样进入 429 重试策略（上游 85a27fae3）。
	if openAIStreamFailureStatus(payload, message) == http.StatusTooManyRequests {
		return true
	}
	if isOpenAITransientProcessingError(http.StatusBadRequest, message, payload) {
		return true
	}
	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.code").String()))
	if code == "" {
		code = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.code").String()))
	}
	errType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.error.type").String()))
	if errType == "" {
		errType = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "error.type").String()))
	}
	combined := strings.ToLower(strings.TrimSpace(message + " " + code + " " + errType))
	if combined == "" {
		return true
	}
	nonRetryableMarkers := []string{
		"invalid_request",
		"content_policy",
		"policy",
		"safety",
		"not allowed",
		"violat",
	}
	for _, marker := range nonRetryableMarkers {
		if strings.Contains(combined, marker) {
			return false
		}
	}
	return true
}

func openAIStreamFailedEventRetryableOnSameAccount(account *Account, payload []byte, message string) bool {
	if account == nil || !account.IsPoolMode() {
		return false
	}
	statusCode := openAIStreamFailureStatus(payload, message)
	return account.IsPoolModeRetryableStatus(statusCode) || isOpenAITransientProcessingError(http.StatusBadRequest, message, payload)
}

// handleOpenAIStreamTerminalAccountSideEffects applies account-wide health
// updates for a terminal failure that was already delivered (or is about to be
// synthesized) on a committed stream. Callers invoke it once per turn so a bare
// error followed by response.failed does not update the account twice.
func (s *OpenAIGatewayService) handleOpenAIStreamTerminalAccountSideEffects(
	c *gin.Context,
	account *Account,
	payload []byte,
	message string,
	headers http.Header,
	canonicalModel ...string,
) (int, bool) {
	statusCode := openAIStreamFailureStatus(payload, message)
	switch statusCode {
	case http.StatusForbidden:
		if !openAIStream403AccountFailure(payload, message) {
			return statusCode, false
		}
		fallthrough
	case http.StatusServiceUnavailable:
		if statusCode == http.StatusServiceUnavailable && (account == nil || account.Platform != PlatformOpenAI || !isOpenAIRequestScopedCapacityShed(message, payload)) {
			return statusCode, false
		}
		fallthrough
	case http.StatusUnauthorized, http.StatusTooManyRequests, 529:
		var ctx context.Context = context.Background()
		if c != nil && c.Request != nil {
			ctx = c.Request.Context()
		}
		model := firstRequestedModel(canonicalModel)
		if model == "" {
			model = firstNonEmpty(gjson.GetBytes(payload, "model").String(), gjson.GetBytes(payload, "response.model").String())
		}
		accountHeaders := headers
		if statusCode == http.StatusTooManyRequests {
			// 普通模型的流式 429 不能继承外层 HTTP 200 的全局 quota 快照；
			// 只有 OAuth/SetupToken 的 Spark 配额 429 才需要保留 headers 读取明确的 5h/7d reset。
			accountHeaders = openAIWSSemantic429Headers(account, model, headers)
		}
		return statusCode, s.handleOpenAIAccountUpstreamError(ctx, account, statusCode, accountHeaders, payload, model)
	default:
		return statusCode, false
	}
}

func (s *OpenAIGatewayService) newOpenAIStreamFailoverError(
	c *gin.Context,
	account *Account,
	passthrough bool,
	upstreamRequestID string,
	payload []byte,
	message string,
	responseHeaders ...http.Header,
) *UpstreamFailoverError {
	return s.newOpenAIStreamFailoverErrorWithModel(c, account, passthrough, upstreamRequestID, payload, message, "", responseHeaders...)
}

func (s *OpenAIGatewayService) newOpenAIStreamFailoverErrorWithModel(
	c *gin.Context,
	account *Account,
	passthrough bool,
	upstreamRequestID string,
	payload []byte,
	message string,
	canonicalModel string,
	responseHeaders ...http.Header,
) *UpstreamFailoverError {
	message = sanitizeUpstreamErrorMessage(strings.TrimSpace(message))
	if message == "" {
		message = "OpenAI stream disconnected before completion"
	}
	var headers http.Header
	if len(responseHeaders) > 0 && responseHeaders[0] != nil {
		headers = responseHeaders[0].Clone()
	}
	statusCode, shouldDisable := s.handleOpenAIStreamTerminalAccountSideEffects(c, account, payload, message, headers, canonicalModel)
	detail := ""
	if len(payload) > 0 && s != nil && s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		detail = truncateString(string(payload), maxBytes)
	}
	if c != nil {
		setOpsUpstreamError(c, statusCode, message, detail)
		event := OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           PlatformOpenAI,
			UpstreamStatusCode: statusCode,
			UpstreamRequestID:  strings.TrimSpace(upstreamRequestID),
			Passthrough:        passthrough,
			Kind:               "failover",
			Message:            message,
			Detail:             detail,
		}
		if account != nil {
			event.Platform = account.Platform
			event.AccountID = account.ID
			event.AccountName = account.Name
		}
		appendOpsUpstreamError(c, event)
	}
	errType := "upstream_error"
	if statusCode == http.StatusTooManyRequests {
		errType = "rate_limit_error"
	}
	body, _ := json.Marshal(gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
	retryableOnSameAccount := openAIStreamFailedEventRetryableOnSameAccount(account, payload, message)
	classificationHeaders := headers
	if statusCode == http.StatusTooManyRequests {
		model := strings.TrimSpace(canonicalModel)
		if model == "" {
			model = firstNonEmpty(gjson.GetBytes(payload, "model").String(), gjson.GetBytes(payload, "response.model").String())
		}
		classificationHeaders = openAIWSSemantic429Headers(account, model, headers)
	}
	failoverErr := s.newOpenAIAccountFailoverErrorWithClassificationHeaders(account, statusCode, headers, classificationHeaders, payload, message, shouldDisable, retryableOnSameAccount)
	if failoverErr.IsCredentialFailure() || failoverErr.RequestScopedTransient {
		return failoverErr
	}
	failoverErr.ResponseBody = body
	return failoverErr
}

func (s *OpenAIGatewayService) nonStreamingTerminalFailureFailover(c *gin.Context, resp *http.Response, account *Account, passthrough bool, terminalType string, payload []byte, message string, canonicalModel ...string) *UpstreamFailoverError {
	if account == nil || openAIUnarySSEAlreadyCommitted(c) || isOpenAIContextWindowError(message, payload) {
		return nil
	}
	// 检测 cyber_policy 并标记
	if detected, code, msg := detectOpenAICyberPolicy(payload); detected {
		MarkOpsCyberPolicy(c, CyberPolicyMark{
			Code:           code,
			Message:        msg,
			Body:           string(payload),
			UpstreamStatus: 200,
		})
	}
	shouldFailover := openAIStreamFailedEventShouldFailover(payload, message)
	if terminalType == "error" {
		shouldFailover = openAIUnarySSEBareErrorShouldFailover(payload, message)
	}
	if !shouldFailover {
		return nil
	}
	var headers http.Header
	requestID := ""
	if resp != nil {
		headers = resp.Header
		requestID = strings.TrimSpace(resp.Header.Get("x-request-id"))
	}
	return s.newOpenAIStreamFailoverErrorWithModel(c, account, passthrough, requestID, payload, message, firstRequestedModel(canonicalModel), headers)
}

func shouldDiscardOpenOpenAISSEEvent(openEventActive, openEventTouchedTerminal bool, scanErr error) bool {
	if !openEventActive || scanErr == nil || errors.Is(scanErr, errStreamPrefixIdleTimeout) {
		return false
	}
	return openEventTouchedTerminal || errors.Is(scanErr, bufio.ErrTooLong) || errors.Is(scanErr, errSSETransportLimit)
}

type stagedOpenAISSEEventCommit struct {
	cyberMark                *CyberPolicyMark
	hasFailedEvent           bool
	hasErrorFailover         bool
	outputStartedBeforeEvent bool
	cyberHit                 bool
	payload                  []byte
	message                  string
}

func (c *stagedOpenAISSEEventCommit) latched() bool {
	return c != nil && (c.hasErrorFailover || c.hasFailedEvent)
}

func (s *OpenAIGatewayService) handleStreamingResponsePassthrough(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	startTime time.Time,
	originalModel string,
	mappedModel string,
) (*openaiStreamingResultPassthrough, error) {
	observeUpstreamResponseHeaders(c, resp.Header) // V03-T17：记下直接上游响应头，记账时解析 upstream_request_id
	// Snapshot the effective model for this attempt's Ops attribution.
	SetOpsUpstreamModel(c, mappedModel)
	// V04：仅守护首个有效输出之前的空闲/无输出前缀；之后归原有流处理器与计费。
	if err := s.guardResponsesFirstOutput(ctx, resp, c, account, true, mappedModel); err != nil {
		return nil, err
	}
	writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)

	// SSE headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	if v := resp.Header.Get("x-request-id"); v != "" {
		c.Header("x-request-id", v)
	}

	stagedTurnState := c.Writer.Header()
	stageOpenAICodexTurnState(&stagedTurnState, resp.Header)
	wrapResponsesTerminalWriter(c)
	defer restoreResponsesTerminalWriter(c)
	w := c.Writer
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported")
	}
	// 首条真实客户端输出前启动 SSE 心跳保活，避免长思考/代理缓冲导致客户端超时断开；
	// 心跳字节由 OpenAICompactKeepaliveAdjustedWrittenSize 排除，不触发 clientOutputStarted。
	stopPreOutputKeepalive := func() {}
	if s.cfg != nil && s.cfg.Gateway.StreamKeepaliveInterval > 0 {
		stopPreOutputKeepalive = startOpenAISSEKeepalive(c, time.Duration(s.cfg.Gateway.StreamKeepaliveInterval)*time.Second)
	}

	usage := &OpenAIUsage{}
	imageCounter := newOpenAIImageOutputCounter()
	var firstTokenMs *int
	ttftMode := s.openAITTFTMode(ctx)
	clientDisconnected := false
	sawDone := false
	sawTerminalEvent := false
	terminalEventType := ""
	var billingPayload []byte
	sawFailedEvent := false
	sawContextWindowFailure := false
	failedMessage := ""
	clientOutputStarted := false
	responseID := ""
	synthesizeBareError := account.IsOpenAIOAuthLike()
	compatibleBareError := false
	var bareErrorPayload []byte
	deferredDone := false // A synthesized failure must precede the stop sentinel.
	terminalSupersededBareError := false
	pendingSSEEventType := ""
	var createdAtTracker responsesCreatedAtStamper
	upstreamRequestID := strings.TrimSpace(resp.Header.Get("x-request-id"))
	pendingLines := make([]string, 0, 8)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	bufferedWriter := newResponsesStreamWriteBuffer(w, maxLineSize)
	residualEventOpen := false
	flushPendingOutput := func() {
		if !clientDisconnected && bufferedWriter.err == nil && bufferedWriter.Buffered() != 0 {
			s.noteStagedOpenAICodexTurnStateCommitted(c, account, stagedTurnState)
			if err := bufferedWriter.Flush(); err != nil {
				clientDisconnected = true
				return
			}
			flusher.Flush()
		}
	}
	defer func() {
		stopPreOutputKeepalive()
		// On a nonterminal EOF/read error the handler may append response.failed.
		// Separate it from an already-written residual; never release pendingLines
		// here, since a staged preamble must remain eligible for failover.
		if !clientDisconnected && residualEventOpen && !sawDone && !sawTerminalEvent && !sawFailedEvent {
			if err := bufferedWriter.WriteByte('\n'); err != nil {
				clientDisconnected = true
				return
			}
		}
		flushPendingOutput()
	}()
	writePendingLines := func() bool {
		for _, pending := range pendingLines {
			if _, err := fmt.Fprintln(bufferedWriter, pending); err != nil {
				return false
			}
		}
		pendingLines = nil
		return true
	}

	scanner := bufio.NewScanner(resp.Body)
	scanBuf := getSSEScannerBuf64K()
	scanner.Buffer(scanBuf[:0], maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))
	defer putSSEScannerBuf64K(scanBuf)
	documentScanner := newOpenAISSEJSONDocumentScanner(scanner)

	needModelReplace := strings.TrimSpace(originalModel) != "" && strings.TrimSpace(mappedModel) != "" && strings.TrimSpace(originalModel) != strings.TrimSpace(mappedModel)
	streamContentParts := newResponsesStreamContentParts()
	streamSequence := newResponsesStreamSequence()
	streamOutputAccumulator := apicompat.NewBufferedResponseAccumulator()
	streamDoneItems := newResponsesStreamOutputItems()
	streamImageOutputs := make([]json.RawMessage, 0, 1)
	streamSeenImages := make(map[string]struct{})
	resultWithUsage := func() *openaiStreamingResultPassthrough {
		resolvedTerminal := strings.TrimSpace(terminalEventType)
		if resolvedTerminal == "" && sawDone && !sawFailedEvent {
			resolvedTerminal = "[DONE]"
		}
		return &openaiStreamingResultPassthrough{
			usage:                 usage,
			responseID:            responseID,
			firstTokenMs:          firstTokenMs,
			imageCount:            imageCounter.Count(),
			imageOutputSizes:      imageCounter.Sizes(),
			billingPayload:        append([]byte(nil), billingPayload...),
			clientDisconnect:      clientDisconnected || (ctx != nil && ctx.Err() != nil),
			upstreamTerminalEvent: resolvedTerminal,
		}
	}

	type passthroughEventCheckpoint struct {
		bufLen                      int
		pendingLines                []string
		clientOutputStarted         bool
		sawDone                     bool
		sawTerminalEvent            bool
		terminalEventType           string
		billingLen                  int
		usage                       OpenAIUsage
		imageCounter                openAIImageOutputCounterMark
		firstTokenMs                *int
		responseID                  string
		sawFailedEvent              bool
		sawContextWindowFailure     bool
		failedMessage               string
		compatibleBareError         bool
		bareErrorPayload            []byte
		deferredDone                bool
		terminalSupersededBareError bool
		createdAtTracker            responsesCreatedAtStamper
		observedModel               upstreamResponseModelSnapshot
	}
	var eventCheckpoint passthroughEventCheckpoint
	openEventActive := false
	openEventTouchedTerminal := false
	var stagedEventCommit *stagedOpenAISSEEventCommit
	ensureStagedEventCommit := func() *stagedOpenAISSEEventCommit {
		if stagedEventCommit == nil {
			stagedEventCommit = &stagedOpenAISSEEventCommit{}
		}
		return stagedEventCommit
	}
	saveEventCheckpoint := func() {
		var savedPendingLines []string
		if !clientOutputStarted && len(pendingLines) > 0 {
			n := len(pendingLines)
			savedPendingLines = pendingLines[:n:n]
		}
		eventCheckpoint = passthroughEventCheckpoint{
			bufLen:                      bufferedWriter.Buffered(),
			pendingLines:                savedPendingLines,
			clientOutputStarted:         clientOutputStarted,
			sawDone:                     sawDone,
			sawTerminalEvent:            sawTerminalEvent,
			terminalEventType:           terminalEventType,
			billingLen:                  len(billingPayload),
			usage:                       *usage,
			imageCounter:                imageCounter.BeginEvent(),
			firstTokenMs:                firstTokenMs,
			responseID:                  responseID,
			sawFailedEvent:              sawFailedEvent,
			sawContextWindowFailure:     sawContextWindowFailure,
			failedMessage:               failedMessage,
			compatibleBareError:         compatibleBareError,
			bareErrorPayload:            bareErrorPayload,
			deferredDone:                deferredDone,
			terminalSupersededBareError: terminalSupersededBareError,
			createdAtTracker:            createdAtTracker,
			observedModel:               snapshotObservedOpenAIResponseModel(c),
		}
		stagedEventCommit = nil
	}
	restoreEventCheckpoint := func() {
		if !eventCheckpoint.clientOutputStarted {
			bufferedWriter.Reset()
			pendingLines = eventCheckpoint.pendingLines
		} else {
			bufferedWriter.Truncate(eventCheckpoint.bufLen)
		}
		clientOutputStarted = eventCheckpoint.clientOutputStarted
		residualEventOpen = false
		openEventActive = false
		openEventTouchedTerminal = false
		stagedEventCommit = nil
		pendingSSEEventType = ""
		sawDone = eventCheckpoint.sawDone
		sawTerminalEvent = eventCheckpoint.sawTerminalEvent
		terminalEventType = eventCheckpoint.terminalEventType
		billingPayload = billingPayload[:eventCheckpoint.billingLen]
		*usage = eventCheckpoint.usage
		imageCounter.RollbackEvent(eventCheckpoint.imageCounter)
		firstTokenMs = eventCheckpoint.firstTokenMs
		responseID = eventCheckpoint.responseID
		sawFailedEvent = eventCheckpoint.sawFailedEvent
		sawContextWindowFailure = eventCheckpoint.sawContextWindowFailure
		failedMessage = eventCheckpoint.failedMessage
		compatibleBareError = eventCheckpoint.compatibleBareError
		bareErrorPayload = eventCheckpoint.bareErrorPayload
		deferredDone = eventCheckpoint.deferredDone
		terminalSupersededBareError = eventCheckpoint.terminalSupersededBareError
		createdAtTracker = eventCheckpoint.createdAtTracker
		restoreObservedOpenAIResponseModel(c, eventCheckpoint.observedModel)
	}
	discardPreOutputBufferedForCommitReturn := func() {
		bufferedWriter.Reset()
		pendingLines = eventCheckpoint.pendingLines
		clientOutputStarted = eventCheckpoint.clientOutputStarted
		firstTokenMs = eventCheckpoint.firstTokenMs
		residualEventOpen = false
		openEventActive = false
		openEventTouchedTerminal = false
	}
	commitStagedEvent := func() error {
		commit := stagedEventCommit
		if commit == nil {
			return nil
		}
		stagedEventCommit = nil
		if commit.cyberMark != nil {
			MarkOpsCyberPolicy(c, *commit.cyberMark)
		}
		if commit.hasFailedEvent {
			if !commit.outputStartedBeforeEvent {
				// Account access state is an account-level fact and outranks a
				// client-facing passthrough mapping.
				if !commit.cyberHit && isOpenAIStreamAccountAccessState(account, commit.payload) {
					if !openAIUnarySSEAlreadyCommitted(c) {
						discardPreOutputBufferedForCommitReturn()
						return s.newOpenAIAccountAccessStateFailover(ctx, c, account, http.StatusForbidden, upstreamRequestID, true)
					}
				} else if !commit.cyberHit && openAIStreamFailedEventShouldFailover(commit.payload, commit.message) {
					discardPreOutputBufferedForCommitReturn()
					return s.newOpenAIStreamFailoverErrorWithModel(c, account, true, upstreamRequestID, commit.payload, commit.message, mappedModel, resp.Header)
				}
				if !commit.cyberHit {
					if ruleErr := writeOpenAIResponseFailedRule(c, account, true, upstreamRequestID, commit.payload, writeChatCompletionsError); ruleErr != nil {
						discardPreOutputBufferedForCommitReturn()
						return ruleErr
					}
				}
			} else if !commit.cyberHit && !isOpenAIStreamAccountAccessState(account, commit.payload) {
				// Output is already on the wire; settle transient account health
				// once here. Access-state is resolved before any write, so a
				// committed response must not retroactively block the account.
				s.handleOpenAIStreamTerminalAccountSideEffects(c, account, commit.payload, commit.message, resp.Header, mappedModel)
			}
			return nil
		}
		if commit.hasErrorFailover {
			discardPreOutputBufferedForCommitReturn()
			return s.newOpenAIStreamFailoverErrorWithModel(c, account, true, upstreamRequestID, commit.payload, commit.message, mappedModel, resp.Header)
		}
		return nil
	}

	terminalFrameComplete := false
	for !terminalFrameComplete && documentScanner.Scan() {
		line := documentScanner.Text()
		if line == "" {
			if commitErr := commitStagedEvent(); commitErr != nil {
				return resultWithUsage(), commitErr
			}
			pendingSSEEventType = ""
			openEventActive = false
			openEventTouchedTerminal = false
		} else {
			if stagedEventCommit.latched() {
				continue
			}
			if !openEventActive {
				saveEventCheckpoint()
				openEventActive = true
				openEventTouchedTerminal = false
			}
		}
		// Process the blank delimiter before finishing. A pending bare error
		// (even if followed by [DONE]) still needs an authoritative terminal.
		terminalFrameComplete = line == "" && sawTerminalEvent && len(bareErrorPayload) == 0
		if strings.HasPrefix(strings.TrimSpace(line), "event:") {
			billingPayload = appendFinanceBillingPayload(billingPayload, []byte(strings.TrimSpace(line)+"\n"))
		}
		lineStartsClientOutput := false
		forceFlushFailedEvent := false
		var beforeContentParts, afterContentParts [][]byte
		if eventType, ok := extractOpenAISSEEventLine(line); ok {
			pendingSSEEventType = eventType
			trimmedEventType := strings.TrimSpace(eventType)
			if openAIStreamEventTypeIsTerminal(trimmedEventType) || trimmedEventType == "error" {
				openEventTouchedTerminal = true
			}
			if synthesizeBareError && trimmedEventType == "error" {
				// Keep the event header with its bare-error payload; the handler
				// synthesizes a sole response.failed after draining the stream.
				continue
			}
		}
		if data, ok := extractOpenAISSEDataLine(line); ok {
			dataBytes := []byte(data)
			trimmedData := strings.TrimSpace(data)
			// V03-R11 审计：在模型名替换之前观测上游原始响应模型（只读）。
			observeOpenAIResponseModel(c, dataBytes, gjson.GetBytes(dataBytes, "type").String())
			if needModelReplace {
				line = s.replaceModelInSSELine(line, mappedModel, originalModel)
				if replacedData, replaced := extractOpenAISSEDataLine(line); replaced {
					dataBytes = []byte(replacedData)
					trimmedData = strings.TrimSpace(replacedData)
				}
			}
			if normalizedData, normalized := normalizeCompletedImageGenerationSSEData(dataBytes); normalized {
				dataBytes = normalizedData
				trimmedData = strings.TrimSpace(string(normalizedData))
				line = "data: " + string(normalizedData)
			}
			if normalizedData, normalized := normalizeOpenAIResponsesFunctionCallArguments(dataBytes); normalized {
				dataBytes = normalizedData
				trimmedData = strings.TrimSpace(string(normalizedData))
				line = "data: " + string(normalizedData)
			}
			if codexImageGenerationExtensionEnabled(c) {
				normalizedData := normalizeCodexImageGenerationExtensionResponse(c, dataBytes)
				if !bytes.Equal(normalizedData, dataBytes) {
					dataBytes = normalizedData
					trimmedData = strings.TrimSpace(string(normalizedData))
					line = "data: " + string(normalizedData)
				}
			}
			if trimmedData != "[DONE]" {
				restoredData, restoreErr := restoreOpenAIResponsesNamespacePayload(c, dataBytes)
				if restoreErr != nil {
					return resultWithUsage(), fmt.Errorf("restore OpenAI passthrough namespace response: %w", restoreErr)
				}
				if !bytes.Equal(restoredData, dataBytes) {
					dataBytes = restoredData
					trimmedData = strings.TrimSpace(string(restoredData))
					line = "data: " + string(restoredData)
				}
			}
			if trimmedData != "[DONE]" {
				restoredData := restoreCodexToolNamesFromContext(c, dataBytes)
				if !bytes.Equal(restoredData, dataBytes) {
					dataBytes = restoredData
					trimmedData = strings.TrimSpace(string(restoredData))
					line = "data: " + string(restoredData)
				}
			}
			eventType := ""
			if trimmedData != "[DONE]" {
				eventType = effectiveOpenAISSEEventType(dataBytes, pendingSSEEventType)
			}
			trimmedEventType := strings.TrimSpace(eventType)
			isTerminalOrError := trimmedData == "[DONE]" ||
				openAIStreamEventIsTerminalWithType(trimmedData, eventType) ||
				openAIStreamEventTypeIsTerminal(trimmedEventType) ||
				trimmedEventType == "error"
			validTerminalJSON := trimmedData == "[DONE]" || !isTerminalOrError || json.Valid(dataBytes)
			if isTerminalOrError {
				openEventTouchedTerminal = true
			}
			if validTerminalJSON && openAIStreamEventTypeIsTerminal(eventType) {
				terminalEventType = eventType
				compatibleBareError = false
				if len(bareErrorPayload) > 0 {
					bareErrorPayload = nil // An authoritative terminal supersedes a bare error.
					terminalSupersededBareError = true
				}
			}
			if trimmedData == "[DONE]" {
				terminalEventType = "[DONE]"
			}
			if stampedData, changed := createdAtTracker.Stamp(dataBytes, eventType); changed {
				dataBytes = stampedData
				trimmedData = strings.TrimSpace(string(stampedData))
				line = "data: " + trimmedData
			}
			if responseID == "" {
				responseID = extractOpenAIResponseIDFromJSONBytes(dataBytes)
			}
			restoredData := restoreOpenAIResponsesInstructionsEchoInEvent(c, dataBytes)
			if !bytes.Equal(restoredData, dataBytes) {
				dataBytes = restoredData
				trimmedData = strings.TrimSpace(string(restoredData))
				line = "data: " + string(restoredData)
			}
			cyberHit := false
			if validTerminalJSON && (eventType == "response.failed" || eventType == "error") {
				// Failed events carry the usage already consumed upstream; parse
				// it before staging cyber so the mark sees the real token counts.
				s.parseSSEUsageBytesWithType(dataBytes, eventType, usage)
				if hit, code, msg := detectOpenAICyberPolicy(dataBytes); hit {
					cyberHit = true
					commit := ensureStagedEventCommit()
					if commit.cyberMark == nil {
						mark := CyberPolicyMark{
							Code:           code,
							Message:        msg,
							Body:           truncateString(string(dataBytes), 4096),
							UpstreamStatus: http.StatusOK,
							UpstreamInTok:  usage.InputTokens,
							UpstreamOutTok: usage.OutputTokens,
						}
						commit.cyberMark = &mark
					}
				}
			}
			if validTerminalJSON && eventType == "response.failed" {
				if sawFailedEvent {
					// A repeated failed terminal must not be delivered or settle
					// account health twice for the same turn.
					continue
				}
				failedMessage = extractOpenAISSEErrorMessage(dataBytes)
				if isOpenAIContextWindowError(failedMessage, dataBytes) {
					sawContextWindowFailure = true
				}
				commit := ensureStagedEventCommit()
				commit.hasFailedEvent = true
				commit.outputStartedBeforeEvent = openAIStreamClientOutputStarted(c, eventCheckpoint.clientOutputStarted)
				commit.cyberHit = cyberHit
				commit.payload = bytes.Clone(dataBytes)
				commit.message = failedMessage
				forceFlushFailedEvent = true
				sawFailedEvent = true
			}
			if validTerminalJSON && eventType == "error" && !sawFailedEvent {
				message := extractOpenAISSEErrorMessage(dataBytes)
				if isOpenAIContextWindowError(message, dataBytes) {
					sawContextWindowFailure = true
				}
				if !openAIStreamClientOutputStarted(c, eventCheckpoint.clientOutputStarted) && !cyberHit && openAIStreamFailedEventShouldFailover(dataBytes, message) {
					commit := ensureStagedEventCommit()
					commit.hasErrorFailover = true
					commit.outputStartedBeforeEvent = false
					commit.cyberHit = false
					commit.payload = bytes.Clone(dataBytes)
					commit.message = message
					continue
				}
				if synthesizeBareError {
					bareErrorPayload = bytes.Clone(dataBytes)
					failedMessage = message
					continue // Emit response.failed after draining the Codex stream.
				}
				compatibleBareError = account != nil && account.Platform == PlatformOpenAI
			}
			if trimmedData == "[DONE]" {
				sawDone = true
				if len(bareErrorPayload) > 0 && !sawFailedEvent {
					deferredDone = true
					continue
				}
			}
			if trimmedData != "[DONE]" {
				billingPayload = appendFinanceBillingPayload(billingPayload, []byte("data: "+string(dataBytes)+"\n\n"))
			}
			if validTerminalJSON && openAIStreamEventIsTerminalWithType(trimmedData, eventType) {
				sawTerminalEvent = true
			}
			if imageOutput, imageOK := extractImageGenerationOutputFromSSEData(dataBytes, streamSeenImages); imageOK {
				streamImageOutputs = append(streamImageOutputs, imageOutput)
			}
			streamDoneItems.Observe(dataBytes)
			if responsesStreamEventMayContributeToOutput(eventType) {
				var streamEvent apicompat.ResponsesStreamEvent
				if unmarshalErr := json.Unmarshal(dataBytes, &streamEvent); unmarshalErr == nil {
					streamOutputAccumulator.ProcessEvent(&streamEvent)
				}
			}
			if normalizedData, normalized := normalizeResponsesStreamingTerminalOutput(dataBytes, streamOutputAccumulator, streamDoneItems, streamImageOutputs); normalized {
				dataBytes = normalizedData
				trimmedData = strings.TrimSpace(string(normalizedData))
				line = "data: " + trimmedData
			}
			beforeContentParts = streamContentParts.Before(dataBytes)
			afterContentParts = streamContentParts.After(dataBytes)
			beforeContentParts, dataBytes, afterContentParts = streamSequence.Rewrite(beforeContentParts, dataBytes, afterContentParts)
			if data := string(dataBytes); data != trimmedData {
				trimmedData = data
				line = "data: " + data
			}
			imageCounter.AddSSEData(dataBytes)
			if sanitized, changed := sanitizeOpenAIResponseFailedEventForClient(dataBytes, eventType); changed {
				dataBytes = sanitized
				trimmedData = strings.TrimSpace(string(sanitized))
				line = "data: " + string(sanitized)
			}
			lineStartsClientOutput = forceFlushFailedEvent || openAIStreamDataStartsClientOutput(trimmedData, eventType)
			if firstTokenMs == nil && openAIStreamDataStartsTTFT(trimmedData, eventType, forceFlushFailedEvent, ttftMode) {
				ms := int(time.Since(startTime).Milliseconds())
				firstTokenMs = &ms
			}
			s.parseSSEUsageBytesWithType(dataBytes, eventType, usage)
		}

		if !clientDisconnected {
			if !clientOutputStarted && !lineStartsClientOutput {
				pendingLines = append(pendingLines, line)
				continue
			}
			if !clientOutputStarted {
				stopPreOutputKeepalive()
			}
			if !clientOutputStarted && len(pendingLines) > 0 {
				if !writePendingLines() {
					return resultWithUsage(), bufferedWriter.err
				}
			}
			if !writeResponsesDataPayloads(bufferedWriter, beforeContentParts) {
				return resultWithUsage(), bufferedWriter.err
			}
			if _, err := fmt.Fprintln(bufferedWriter, line); err != nil {
				return resultWithUsage(), err
			}
			clientOutputStarted = true
			if !writeResponsesDataPayloads(bufferedWriter, afterContentParts) {
				return resultWithUsage(), bufferedWriter.err
			}
			residualEventOpen = line != "" && len(afterContentParts) == 0
			if line == "" {
				flushPendingOutput()
			}
		}
	}
	stopPreOutputKeepalive()
	if shouldDiscardOpenOpenAISSEEvent(openEventActive, openEventTouchedTerminal, documentScanner.Err()) {
		restoreEventCheckpoint()
	}
	if commitErr := commitStagedEvent(); commitErr != nil {
		return resultWithUsage(), commitErr
	}
	if terminalFrameComplete && terminalSupersededBareError && !clientDisconnected {
		if trailer := readOpenAIBareErrorDoneTrailer(resp, documentScanner.nextLine); trailer != "" {
			if _, err := fmt.Fprintln(w, trailer+"\n"); err == nil {
				flusher.Flush()
			}
		}
	}
	if compatibleBareError && (sawDone || documentScanner.Err() == nil) {
		if clientOutputStarted && !clientDisconnected {
			MarkResponseCommitted(c)
		}
		err := errors.New("upstream stream ended after an error event")
		if sawContextWindowFailure {
			err = wrapOpenAIContextWindowError(err)
		}
		return resultWithUsage(), err
	}
	if err := documentScanner.Err(); err != nil {
		if (sawDone || sawTerminalEvent) && !sawFailedEvent {
			s.clearOpenAIProxyStreamDisconnect(account)
			return resultWithUsage(), nil
		}
		if sawFailedEvent {
			failErr := fmt.Errorf("upstream response failed: %s", failedMessage)
			if sawContextWindowFailure {
				failErr = wrapOpenAIContextWindowError(failErr)
			}
			return resultWithUsage(), failErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", err)
		}
		if errors.Is(err, errStreamPrefixIdleTimeout) {
			if clientDisconnected {
				return resultWithUsage(), fmt.Errorf("stream usage incomplete after timeout")
			}
			return resultWithUsage(), fmt.Errorf("stream data interval timeout")
		}
		if errors.Is(err, bufio.ErrTooLong) {
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI passthrough] SSE line too long: account=%d max_size=%d error=%v", account.ID, maxLineSize, err)
			return resultWithUsage(), err
		}
		if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
			msg := "OpenAI stream disconnected before completion"
			if errText := strings.TrimSpace(err.Error()); errText != "" {
				msg += ": " + errText
			}
			return resultWithUsage(),
				s.newOpenAIStreamFailoverError(c, account, true, upstreamRequestID, nil, msg)
		}
		if clientDisconnected {
			return resultWithUsage(), fmt.Errorf("stream usage incomplete after disconnect: %w", err)
		}
		s.recordOpenAIProxyStreamDisconnect(account, err, upstreamRequestID)
		logger.LegacyPrintf("service.openai_gateway",
			"[OpenAI passthrough] 流读取异常中断: account=%d request_id=%s err=%v",
			account.ID,
			summarizeOptionalOpenAIWSIdentifierForLog(upstreamRequestID),
			err,
		)
		return resultWithUsage(), fmt.Errorf("stream read error: %w", err)
	}
	if sawFailedEvent {
		failErr := fmt.Errorf("upstream response failed: %s", failedMessage)
		if sawContextWindowFailure {
			failErr = wrapOpenAIContextWindowError(failErr)
		}
		return resultWithUsage(), failErr
	}
	if len(bareErrorPayload) > 0 && !isOpenAIStreamAccountAccessState(account, bareErrorPayload) {
		// The bare error never became an authoritative terminal. Apply the
		// account-health decision exactly once for this turn, even when the
		// client already disconnected. A committed stream must not retroactively
		// block an access-state account.
		s.handleOpenAIStreamTerminalAccountSideEffects(c, account, bareErrorPayload, failedMessage, resp.Header, mappedModel)
	}
	if len(bareErrorPayload) > 0 && !clientDisconnected {
		stopPreOutputKeepalive()
		// Responses streams terminate with response.failed rather than a bare
		// error. Replace the deferred error after draining [DONE], so failover
		// and account-state decisions above keep their existing semantics.
		if !writePendingLines() {
			return resultWithUsage(), bufferedWriter.err
		}
		if residualEventOpen {
			if err := bufferedWriter.WriteByte('\n'); err != nil {
				return resultWithUsage(), err
			}
		}
		payload := buildOpenAIResponseFailedData(responseID, originalModel, createdAtTracker.Value(), bareErrorPayload, failedMessage)
		payload = streamSequence.RewriteSynthetic(payload)
		if _, err := fmt.Fprintf(bufferedWriter, "event: response.failed\ndata: %s\n\n", payload); err != nil {
			return resultWithUsage(), err
		}
		if deferredDone {
			if _, err := bufferedWriter.WriteString("data: [DONE]\n\n"); err != nil {
				return resultWithUsage(), err
			}
		}
		flushPendingOutput()
		sawFailedEvent = true
		failErr := fmt.Errorf("upstream response failed: %s", failedMessage)
		if sawContextWindowFailure {
			failErr = wrapOpenAIContextWindowError(failErr)
		}
		return resultWithUsage(), failErr
	}
	if !clientDisconnected && !sawDone && !sawTerminalEvent && ctx.Err() == nil {
		logger.FromContext(ctx).With(
			zap.String("component", "service.openai_gateway"),
			zap.Int64("account_id", account.ID),
			zap.String("upstream_request_id", summarizeHeaderValueForLog(upstreamRequestID)),
		).Info("OpenAI passthrough 上游流在未收到 [DONE] 时结束，疑似断流")
		if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
			return resultWithUsage(),
				s.newOpenAIStreamFailoverError(c, account, true, upstreamRequestID, nil, "OpenAI stream ended before a terminal event")
		}
		s.recordOpenAIProxyStreamDisconnect(account, errors.New("stream ended before terminal event"), upstreamRequestID)
		return resultWithUsage(), errors.New("stream usage incomplete: missing terminal event")
	}
	if (sawDone || sawTerminalEvent) && !sawFailedEvent {
		s.clearOpenAIProxyStreamDisconnect(account)
	}
	logOpenAISuccessMissingUsage(ctx, c, account, resp, usage, terminalEventType, clientDisconnected)

	return resultWithUsage(), nil
}

func (s *OpenAIGatewayService) handleNonStreamingResponsePassthrough(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	accounts ...*Account,
) (*openaiNonStreamingResultPassthrough, error) {
	observeUpstreamResponseHeaders(c, resp.Header) // V03-T17：记下直接上游响应头，记账时解析 upstream_request_id
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	observeOpenAIResponseBody(c, body) // V03-R11 审计：只读观测
	validJSON := gjson.ValidBytes(body)
	if !validJSON {
		if bodyHasSSEFraming(body) {
			// Restore SSE tool events only after classifying the actual body, not
			// from a header that might describe valid JSON as an event stream.
			if mapping, ok := openAIResponsesClientToolMapping(c); ok {
				maxLineSize := defaultMaxLineSize
				if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
					maxLineSize = s.cfg.Gateway.MaxLineSize
				}
				stream := newGrokResponsesClientToolStreamBody(io.NopCloser(bytes.NewReader(body)), mapping, maxLineSize, s.cfg)
				defer func() { _ = stream.Close() }()
				body, err = ReadUpstreamResponseBody(stream, s.cfg, c, openAITooLargeError)
				if err != nil {
					return nil, err
				}
			}
			return s.handlePassthroughSSEToJSON(resp, c, body, originalModel, mappedModel, accounts...)
		}
		account := firstOpenAIResponseAccount(accounts)
		if account == nil || account.Platform != PlatformOpenAI || openAIUnarySSEAlreadyCommitted(c) {
			return nil, fmt.Errorf("parse response: invalid json response")
		}
		const message = "Upstream returned an invalid non-streaming response"
		requestID := strings.TrimSpace(resp.Header.Get("x-request-id"))
		payload := []byte(`{"error":{"type":"upstream_error","message":"` + message + `"}}`)
		if err := writeOpenAIResponseFailedRule(c, account, true, requestID, payload, writeChatCompletionsError); err != nil {
			return nil, err
		}
		blockedByPolicy := false
		if s.rateLimitService != nil {
			policyContext := context.WithValue(ctx, upstreamErrorDiagnosticMessageKey{}, message)
			blockedByPolicy = s.rateLimitService.HandleUpstreamError(policyContext, account, http.StatusBadGateway, resp.Header, body, mappedModel)
		}
		failure := s.newOpenAIStreamFailoverError(c, account, true, requestID, payload, message, resp.Header)
		failure.RetryableOnSameAccount = failure.RetryableOnSameAccount && !blockedByPolicy
		failure.rawNonJSONResponseBody = body
		return nil, failure
	}
	usageValue, _ := extractOpenAIUsageFromJSONBytes(body)
	usage := &usageValue

	writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)

	contentType := resp.Header.Get("Content-Type")
	if validJSON {
		contentType = openAINonStreamingJSONContentType(contentType)
	} else if contentType == "" {
		contentType = "application/json"
	}
	if originalModel != "" && mappedModel != "" && originalModel != mappedModel {
		body = s.replaceModelInResponseBody(body, mappedModel, originalModel)
	}
	body = normalizeOpenAICompactResponseBody(c, body)
	if codexImageGenerationExtensionEnabled(c) {
		body = normalizeCodexImageGenerationExtensionResponse(c, body)
	}
	body, err = restoreGrokResponsesClientToolPayload(c, body)
	if err != nil {
		return nil, fmt.Errorf("restore Grok Responses client tool response: %w", err)
	}
	body, err = restoreOpenAIResponsesNamespacePayload(c, body)
	if err != nil {
		return nil, fmt.Errorf("restore OpenAI passthrough namespace response: %w", err)
	}
	if mapping, ok := openAIResponsesClientToolMapping(c); ok && json.Valid(body) {
		body, _, err = apicompat.RestoreResponsesClientToolPayload(body, mapping)
		if err != nil {
			return nil, fmt.Errorf("restore OpenAI Responses client tools: %w", err)
		}
	}
	body = restoreCodexToolNamesFromContext(c, body)
	body = restoreOpenAIResponsesInstructionsEchoInResponse(c, body)
	body = ensureOpenAIResponseObjectCreatedAt(body)
	s.relayOpenAICodexTurnState(c, firstOpenAIResponseAccount(accounts), resp.Header)
	if !writeOpenAICompactSSEBridge(c, resp.StatusCode, body) {
		c.Writer.Header().Set("Content-Type", contentType)
		c.Data(resp.StatusCode, contentType, body)
	}
	return &openaiNonStreamingResultPassthrough{
		OpenAIUsage:      usage,
		usage:            usage,
		responseID:       extractOpenAIResponseIDFromJSONBytes(body),
		imageCount:       countOpenAIResponseImageOutputsFromJSONBytes(body),
		imageOutputSizes: collectOpenAIResponseImageOutputSizesFromJSONBytes(body),
		billingPayload:   append([]byte(nil), body...),
	}, nil
}

// handlePassthroughSSEToJSON converts an SSE response body into a JSON
// response for the passthrough path. It mirrors handleSSEToJSON while
// preserving passthrough payloads, except compact-only model remapping may
// rewrite model fields back to the original requested model.
func (s *OpenAIGatewayService) handlePassthroughSSEToJSON(resp *http.Response, c *gin.Context, body []byte, originalModel string, mappedModel string, accounts ...*Account) (*openaiNonStreamingResultPassthrough, error) {
	if openAIUnarySSEAlreadyCommitted(c) {
		return nil, fmt.Errorf("cannot convert OpenAI SSE after response commitment")
	}
	bodyText, terminal := inspectOpenAIUnarySSE(string(body))
	if terminal.kind == "response.failed" || terminal.kind == "error" {
		return nil, s.handleOpenAIUnarySSETerminalFailure(c, resp, firstOpenAIResponseAccount(accounts), true, terminal, mappedModel)
	}
	finalResponse := terminal.response
	ok := finalResponse != nil
	usage := &OpenAIUsage{}
	if ok {
		if parsedUsage, parsed := extractOpenAIUsageFromJSONBytes(finalResponse); parsed {
			*usage = parsedUsage
		} else {
			// Use only the selected response's SSE segment. It excludes prior
			// failed attempts and frames after the authoritative terminal.
			usage = s.parseSSEUsageFromBody(bodyText)
		}
		// When the terminal event has an empty output array, reconstruct
		// output from accumulated delta events so the client gets full content.
		if len(gjson.GetBytes(finalResponse, "output").Array()) == 0 {
			if outputJSON, reconstructed := reconstructResponseOutputFromSSE(bodyText); reconstructed {
				if patched, err := sjson.SetRawBytes(finalResponse, "output", outputJSON); err == nil {
					finalResponse = patched
				}
			}
		}
		finalResponse = supplementCompactionItemFromSSE(c, finalResponse, bodyText)
		body = finalResponse
		if originalModel != "" && mappedModel != "" && originalModel != mappedModel {
			body = s.replaceModelInResponseBody(body, mappedModel, originalModel)
		}
		body = normalizeOpenAICompactResponseBody(c, body)
		// Correct tool calls in final response
		body = s.correctToolCallsInResponseBody(body)
		restoredBody, restoreErr := restoreOpenAIResponsesNamespacePayload(c, body)
		if restoreErr != nil {
			return nil, fmt.Errorf("restore OpenAI passthrough namespace response: %w", restoreErr)
		}
		body = restoreOpenAIResponsesInstructionsEchoInResponse(c, restoredBody)
		body = ensureOpenAIResponseObjectCreatedAt(body)
	} else {
		usage = s.parseSSEUsageFromBody(bodyText)
		if originalModel != "" && mappedModel != "" && originalModel != mappedModel {
			bodyText = s.replaceModelInSSEBody(bodyText, mappedModel, originalModel)
		}
		bodyText = restoreOpenAIResponsesInstructionsEchoInSSEBody(c, bodyText)
		body = []byte(bodyText)
	}

	contentType := "application/json; charset=utf-8"
	if !ok {
		contentType = "text/event-stream"
		if isEventStreamResponse(resp.Header) {
			contentType = resp.Header.Get("Content-Type")
		}
	}
	if codexImageGenerationExtensionEnabled(c) {
		body = normalizeCodexImageGenerationExtensionResponse(c, body)
	}
	s.relayOpenAICodexTurnState(c, firstOpenAIResponseAccount(accounts), resp.Header)
	if !writeOpenAICompactSSEBridge(c, resp.StatusCode, body) {
		// c.Data does not replace the already relayed text/event-stream header.
		// Set the aggregated representation explicitly for a stream=false client.
		c.Writer.Header().Set("Content-Type", contentType)
		c.Data(resp.StatusCode, contentType, body)
	}

	return &openaiNonStreamingResultPassthrough{
		OpenAIUsage:      usage,
		usage:            usage,
		responseID:       extractOpenAIResponseIDFromJSONBytes(body),
		imageCount:       countOpenAIImageOutputsFromSSEBody(bodyText),
		imageOutputSizes: collectOpenAIImageOutputSizesFromSSEBody(bodyText),
		billingPayload:   append([]byte(nil), body...),
	}, nil
}

func buildOpenAIResponseFailedSSE(responseID, model string, createdAt int64, source []byte, fallbackMessage string) string {
	return "event: response.failed\ndata: " + string(buildOpenAIResponseFailedData(responseID, model, createdAt, source, fallbackMessage)) + "\n\n"
}

func buildOpenAIResponseFailedData(responseID, model string, createdAt int64, source []byte, fallbackMessage string) []byte {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		responseID = "resp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	message := strings.TrimSpace(extractOpenAISSEErrorMessage(source))
	if message == "" {
		message = strings.TrimSpace(fallbackMessage)
	}
	if message == "" {
		message = "Upstream response failed"
	}
	errorType := strings.TrimSpace(gjson.GetBytes(source, "error.type").String())
	if errorType == "" {
		errorType = strings.TrimSpace(gjson.GetBytes(source, "response.error.type").String())
	}
	errorCode := strings.TrimSpace(gjson.GetBytes(source, "error.code").String())
	if errorCode == "" {
		errorCode = strings.TrimSpace(gjson.GetBytes(source, "response.error.code").String())
	}
	if errorCode == "" {
		errorCode = errorType
	}
	if errorCode == "" {
		errorCode = "upstream_error"
	}
	errorBody := gin.H{"code": errorCode, "message": message}
	if errorType != "" {
		errorBody["type"] = errorType
	}
	if createdAt <= 0 {
		createdAt = time.Now().Unix()
	}
	sequenceNumber := openAIResponsesFailedSequenceNumber(source)
	response := gin.H{
		"id": responseID, "object": "response", "created_at": createdAt,
		"status": "failed", "output": []any{}, "error": errorBody,
	}
	if model = strings.TrimSpace(model); model != "" {
		response["model"] = model
	}
	payload, err := marshalOpenAIUpstreamJSON(gin.H{
		"type": "response.failed", "sequence_number": sequenceNumber, "response": response,
	})
	if err != nil {
		payload = []byte(`{"type":"response.failed","sequence_number":` + strconv.FormatInt(sequenceNumber, 10) +
			`,"response":{"object":"response","created_at":` + strconv.FormatInt(createdAt, 10) +
			`,"status":"failed","output":[],"error":{"code":"upstream_error","message":"Upstream response failed"}}}`)
	}
	return payload
}

func writeOpenAIPassthroughResponseHeaders(dst http.Header, src http.Header, filter *responseheaders.CompiledHeaderFilter) {
	if dst == nil || src == nil {
		return
	}
	if filter != nil {
		responseheaders.WriteFilteredHeaders(dst, src, filter)
	} else {
		// 兜底：尽量保留最基础的 content-type
		if v := strings.TrimSpace(src.Get("Content-Type")); v != "" {
			dst.Set("Content-Type", v)
		}
	}
	dst.Del(openAICodexTurnStateHeader)
	if state := extractOpenAICodexTurnState(src); state != "" {
		dst.Set(openAICodexTurnStateHeader, state)
	}

	// 透传模式强制放行 x-codex-* 响应头（若上游返回）。
	// 注意：真实 http.Response.Header 的 key 一般会被 canonicalize；但为了兼容测试/自建响应，
	// 这里用 EqualFold 做一次大小写不敏感的查找。
	getCaseInsensitiveValues := func(h http.Header, want string) []string {
		if h == nil {
			return nil
		}
		for k, vals := range h {
			if strings.EqualFold(k, want) {
				return vals
			}
		}
		return nil
	}

	for _, rawKey := range []string{
		"x-reasoning-included",
		"x-codex-primary-used-percent",
		"x-codex-primary-reset-after-seconds",
		"x-codex-primary-window-minutes",
		"x-codex-secondary-used-percent",
		"x-codex-secondary-reset-after-seconds",
		"x-codex-secondary-window-minutes",
		"x-codex-primary-over-secondary-limit-percent",
	} {
		vals := getCaseInsensitiveValues(src, rawKey)
		if len(vals) == 0 {
			continue
		}
		key := http.CanonicalHeaderKey(rawKey)
		dst.Del(key)
		for _, v := range vals {
			dst.Add(key, v)
		}
	}
}

func (s *OpenAIGatewayService) buildUpstreamRequest(ctx context.Context, c *gin.Context, account *Account, body []byte, token string, isStream bool, promptCacheKey string, isCodexCLI bool) (*http.Request, error) {
	// Determine target URL based on account type
	var targetURL string
	switch account.Type {
	case AccountTypeOAuth:
		// OAuth accounts use ChatGPT internal API
		targetURL = chatgptCodexURL
	case AccountTypeSetupToken:
		// OpenAI SetupToken uses the same ChatGPT/Codex protocol as OAuth but is
		// never refreshed; foreign platforms keep the platform API.
		if account.IsOpenAIOAuthLike() {
			targetURL = chatgptCodexURL
		} else {
			targetURL = openaiPlatformAPIURL
		}
	case AccountTypeAPIKey:
		// API Key accounts use Platform API or custom base URL
		baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolResponses)
		if baseURL == "" {
			targetURL = openaiPlatformAPIURL
		} else {
			validatedURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, err
			}
			targetURL = buildOpenAIResponsesURLForPlatform(account.Platform, validatedURL)
		}
	default:
		targetURL = openaiPlatformAPIURL
	}
	targetURL = appendOpenAIResponsesRequestPathSuffix(targetURL, openAIResponsesRequestPathSuffix(c))

	req, err := http.NewRequestWithContext(ctx, "POST", targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))

	// Build authentication for this request. Agent Identity signs a fresh
	// assertion here; OAuth/PAT/API-key keep their existing Bearer behavior.
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// Set headers specific to OAuth accounts (ChatGPT internal API)
	if account.UsesOpenAICodexProtocol() {
		// Required: set Host for ChatGPT API (must use req.Host, not Header.Set)
		req.Host = "chatgpt.com"
		// Required: set chatgpt-account-id and x-openai-fedramp headers
		setOpenAIChatGPTAccountHeaders(req.Header, account)
	}

	// OpenAI-Beta on native Responses is caller-owned, apart from the exact
	// legacy OAuth token filtered below. Do not add it to unrelated routes.
	responsesPath := isOpenAIResponsesRequestPath(c)
	for key, values := range c.Request.Header {
		lowerKey := strings.ToLower(key)
		if openaiAllowedHeaders[lowerKey] || (responsesPath && lowerKey == "openai-beta") {
			for _, v := range values {
				req.Header.Add(key, v)
			}
		}
	}
	if account.UsesOpenAICodexProtocol() {
		compatMessagesBridge := isOpenAICompatMessagesBridgeContext(c) || isOpenAICompatMessagesBridgeBody(body)
		// 清除客户端透传的 session 头，后续用隔离后的值重新设置，防止跨用户会话碰撞。
		clientConversationID := strings.TrimSpace(req.Header.Get("conversation_id"))
		req.Header.Del("conversation_id")
		req.Header.Del("session_id")

		if compatMessagesBridge {
			req.Header.Del("OpenAI-Beta")
			req.Header.Del("originator")
		} else {
			if req.Header.Get("OpenAI-Beta") == "" {
				req.Header.Set("OpenAI-Beta", openAILegacyResponsesBeta)
			}
			if responsesPath {
				stripOpenAILegacyResponsesBetaHeader(req.Header)
			}
			req.Header.Set("originator", resolveOpenAIUpstreamOriginator(c, isCodexCLI))
		}
		apiKeyID := getAPIKeyIDFromContext(c)
		if isOpenAIResponsesCompactPath(c) {
			req.Header.Set("accept", "application/json")
			if req.Header.Get("version") == "" {
				req.Header.Set("version", CodexCanonicalClientVersion())
			}
			compactSession := resolveOpenAICompactSessionID(c)
			req.Header.Set("session_id", isolateOpenAISessionID(apiKeyID, compactSession))
		} else {
			req.Header.Set("accept", "text/event-stream")
		}
		if promptCacheKey != "" {
			isolated := isolateOpenAISessionID(apiKeyID, promptCacheKey)
			req.Header.Set("session_id", isolated)
			if !compatMessagesBridge || clientConversationID != "" {
				req.Header.Set("conversation_id", isolated)
			}
		}
	}

	// Apply custom User-Agent if configured
	customUA := account.GetOpenAIUserAgent()
	if customUA != "" {
		req.Header.Set("user-agent", customUA)
	}
	resolveOpenAIAgentIdentity(account).ApplyTo(req.Header, nil)

	// 若开启 ForceCodexCLI，则强制将上游 User-Agent 伪装为规范 Codex 身份。
	// 用于网关未透传/改写 User-Agent 时，仍能命中 Codex 侧识别逻辑。
	if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		req.Header.Set("user-agent", CodexCanonicalUserAgent())
	}

	// 浏览器型 UA 兜底：仅 OAuth（ChatGPT 内部接口）账号生效。带 originator 的请求随后被
	// 终态收口整体覆盖；保留它只为不带 originator 的路径（Messages 桥）不把浏览器 UA 发到上游。
	s.overrideBrowserUserAgent(ctx, account, req)
	// 应用设备指纹收敛头改写：必须在所有 User-Agent 改写之后，
	// 但在 enforceOpenAIOAuthCodexIdentity 之前，以确保身份头的最终顺序正确。
	applyStagedCodexFingerprintHeaders(c, account, req.Header)
	// 终态收口：强制统一 OAuth 出站身份，必须在所有 User-Agent 改写之后。
	s.enforceOpenAIOAuthCodexIdentity(c, account, req.Header)
	// Identity enforcement supplies the legacy beta token for ChatGPT OAuth;
	// remove only that token on Responses, after all header normalization.
	if account.UsesOpenAICodexProtocol() && isOpenAIResponsesRequestPath(c) {
		stripOpenAILegacyResponsesBetaHeader(req.Header)
	}

	// Ensure required headers exist
	if req.Header.Get("content-type") == "" {
		req.Header.Set("content-type", "application/json")
	}
	// 路由提示（V02-T17）：按最终出站 body 的 model 和 service_tier 生成，入站同名头先删。
	setOpenAICodexRoutingHintFromBody(req.Header, account, body)
	logOpenAIRoutingDiagnosticsFromBody(ctx, account, "http", req.Header, body, "not_applicable")
	if err := applyMappedGPT55LiteCompatibility(req, account, body); err != nil {
		return nil, err
	}

	if isOpenAIResponsesCompactPath(c) {
		req.Header.Set("accept", "application/json")
	}
	applyOpenAICodexBetaFeatures(c, account, req.Header)
	s.guardOpenAICodexTurnStateEcho(c, account, req.Header)
	applyOpenCodeUpstreamUserAgent(account, targetURL, req.Header)
	account.ApplyHeaderOverrides(req.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, req.Header, body, openCodeSessionHintBody(promptCacheKey))
	return req, nil
}

// overrideBrowserUserAgent 检查请求的最终 user-agent，若为浏览器 UA 则替换为后台配置的 Codex UA。
// 用于规避 Cloudflare 对浏览器型 UA 在 ChatGPT 内部接口上的访问质询。
// 影响范围严格限定：仅 OAuth（Codex/ChatGPT 内部接口）账号生效；API Key 等其他账号原样透传。
// 仅在识别为浏览器（Mozilla/...）时改写，其他 CLI/工具 UA 不动。
func (s *OpenAIGatewayService) overrideBrowserUserAgent(ctx context.Context, account *Account, req *http.Request) {
	if req == nil || account == nil {
		return
	}
	if !account.UsesOpenAICodexProtocol() {
		return
	}
	currentUA := req.Header.Get("user-agent")
	if !openai.IsBrowserUserAgent(currentUA) {
		return
	}
	codexUA := DefaultOpenAICodexUserAgent
	if s != nil && s.settingService != nil {
		if v := strings.TrimSpace(s.settingService.GetOpenAICodexUserAgent(ctx)); v != "" {
			codexUA = v
		}
	}
	req.Header.Set("user-agent", codexUA)
}

// codexIdentityOverrideUA 返回账号级显式配置的出站 User-Agent，供强制统一身份时作为覆写来源。
// ForceCodexCLI 语义是「强制使用 Codex CLI 身份」，等价于使用网关规范身份，故返回空串
// （上游 openai_gateway_forward.go codexIdentityOverrideUA）。
func (s *OpenAIGatewayService) codexIdentityOverrideUA(account *Account) string {
	if s != nil && s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		return ""
	}
	if account == nil {
		return ""
	}
	return account.GetOpenAIUserAgent()
}

// codexIdentityPinnedByAccount 判断账号是否用 codex_fingerprint_mode=full 钉住了 UA。
// full 档的作用是让出站 UA 等于账号 UA，收口会重建版本段并重配 originator，
// 因此 full 档账号跳过收口（V02 审核取舍 5，AC63）。
// 账号没填 UA 时 full 档不写 UA，照常收口。
func codexIdentityPinnedByAccount(account *Account) bool {
	if account == nil || !account.IsOpenAIOAuthLike() || account.Extra == nil {
		return false
	}
	mode := codexFingerprintModeFromExtra(account.Extra)
	if mode != codexFingerprintFull {
		return false
	}
	// full 档但账号没有 user_agent 时，仍需要应用收口规范
	ua := account.GetOpenAIUserAgent()
	return ua != ""
}

// enforceOpenAIOAuthCodexIdentity 是 HTTP 转发、透传、WS 握手共用的终态收口入口（V02-T15）。
// 只作用于 OpenAI OAuth 账号；Messages 桥不发 originator，收口自然跳过。
func (s *OpenAIGatewayService) enforceOpenAIOAuthCodexIdentity(c *gin.Context, account *Account, h http.Header) {
	if account == nil || !account.IsOpenAIOAuthLike() || codexIdentityPinnedByAccount(account) {
		return
	}
	if isOpenAICompatMessagesBridgeContext(c) {
		return
	}
	enforceCodexIdentityHeadersWithUA(h, s.codexIdentityOverrideUA(account))
}

func (s *OpenAIGatewayService) handleErrorResponse(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestBody []byte,
	canonicalModel ...string,
) (*OpenAIForwardResult, error) {
	modelForError := firstRequestedModel(canonicalModel)
	if modelForError == "" && len(requestBody) > 0 {
		modelForError = strings.TrimSpace(gjson.GetBytes(requestBody, "model").String())
	}
	modelForError = canonicalOpenAIAccountSchedulingModel(account, modelForError)
	scheduleOpenCodeGoUsageActivity(s.deferredService, account)
	body, _ := s.readUpstreamErrorBodyWithError(resp)
	body = s.redactAgentIdentitySensitiveBody(ctx, account, body)
	if account != nil && account.Platform == PlatformGrok && isGrokContentPolicyRejection(resp.StatusCode, body) {
		clientMsg := grokContentPolicyClientMessage(body)
		setOpsUpstreamError(c, resp.StatusCode, clientMsg, truncateString(string(body), 2048))
		writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{"error": gin.H{"type": "invalid_request_error", "message": clientMsg}})
		return nil, fmt.Errorf("grok content policy rejection: %s", clientMsg)
	}

	upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(body))
	upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
	logOpenAIInstructionsRequiredDebug(ctx, c, account, resp.StatusCode, upstreamMsg, requestBody, body)

	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		logger.LegacyPrintf("service.openai_gateway",
			"OpenAI upstream error %d (account=%d platform=%s type=%s): %s",
			resp.StatusCode,
			account.ID,
			account.Platform,
			account.Type,
			truncateForLog(body, s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes),
		)
	}
	// Passthrough rules alter only the client response; they cannot bypass a
	// Team-wide circuit breaker by returning before normal error handling.
	if s.rateLimitService != nil {
		if s.rateLimitService.HandleOpenAITeamWorkspaceDeactivation(ctx, account, resp.StatusCode, resp.Header, body) {
			ctx = MarkOpenAITeamWorkspaceDeactivationHandled(ctx)
			c.Request = c.Request.WithContext(ctx)
		}
	}

	if status, errType, errMsg, matched := applyErrorPassthroughRule(
		c,
		PlatformOpenAI,
		resp.StatusCode,
		body,
		http.StatusBadGateway,
		"upstream_error",
		"Upstream request failed",
	); matched {
		MarkResponseCommitted(c)
		writeOpenAIJSONResponse(c, status, gin.H{
			"error": gin.H{
				"type":    errType,
				"message": errMsg,
			},
		})
		if upstreamMsg == "" {
			upstreamMsg = errMsg
		}
		var err error
		if upstreamMsg == "" {
			err = fmt.Errorf("upstream error: %d (passthrough rule matched)", resp.StatusCode)
		} else {
			err = fmt.Errorf("upstream error: %d (passthrough rule matched) message=%s", resp.StatusCode, upstreamMsg)
		}
		if isOpenAIContextWindowError(upstreamMsg, body) {
			return nil, wrapOpenAIContextWindowError(err)
		}
		return nil, err
	}

	// Check custom error codes
	if !account.ShouldHandleErrorCode(resp.StatusCode) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "http_error",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})
		MarkResponseCommitted(c)
		writeOpenAIJSONResponse(c, http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"type":    "upstream_error",
				"message": "Upstream gateway error",
			},
		})
		var err error
		if upstreamMsg == "" {
			err = fmt.Errorf("upstream error: %d (not in custom error codes)", resp.StatusCode)
		} else {
			err = fmt.Errorf("upstream error: %d (not in custom error codes) message=%s", resp.StatusCode, upstreamMsg)
		}
		if isOpenAIContextWindowError(upstreamMsg, body) {
			return nil, wrapOpenAIContextWindowError(err)
		}
		return nil, err
	}

	// Handle upstream error (mark account status)
	shouldDisable := s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, body, modelForError)
	kind := "http_error"
	if shouldDisable {
		kind = "failover"
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		Kind:               kind,
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
	if shouldDisable {
		return nil, &UpstreamFailoverError{
			StatusCode:             resp.StatusCode,
			ResponseBody:           body,
			RetryableOnSameAccount: account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
		}
	}

	if isOpenAIContextWindowError(upstreamMsg, body) {
		msg := upstreamMsg
		if msg == "" {
			msg = "The input exceeds the context window"
		}
		MarkResponseCommitted(c)
		if !writeOpenAICompactSSEBridge(c, resp.StatusCode, body) {
			writeOpenAIJSONResponse(c, resp.StatusCode, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"code":    "context_length_exceeded",
					"message": msg,
				},
			})
		}
		return nil, wrapOpenAIContextWindowError(fmt.Errorf("upstream rejected request: %d", resp.StatusCode))
	}
	if isOpenAIDeterministicClientError(resp.StatusCode) {
		if !writeOpenAICompactSSEBridge(c, resp.StatusCode, body) {
			writeOpenAIUpstreamClientError(c, resp.StatusCode, body, upstreamMsg)
		}
		return nil, fmt.Errorf("upstream rejected request: %d", resp.StatusCode)
	}
	// Return appropriate error response
	var errType, errMsg string
	var statusCode int

	switch resp.StatusCode {
	case 401:
		statusCode = http.StatusBadGateway
		errType = "upstream_error"
		errMsg = "Upstream authentication failed, please contact administrator"
	case 402:
		statusCode = http.StatusBadGateway
		errType = "upstream_error"
		errMsg = "Upstream payment required: insufficient balance or billing issue"
	case 403:
		statusCode = http.StatusBadGateway
		errType = "upstream_error"
		errMsg = "Upstream access forbidden, please contact administrator"
	case 429:
		statusCode = http.StatusTooManyRequests
		errType = "rate_limit_error"
		errMsg = "Upstream rate limit exceeded, please retry later"
	default:
		statusCode = http.StatusBadGateway
		errType = "upstream_error"
		errMsg = "Upstream request failed"
	}

	writeOpenAIJSONResponse(c, statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": errMsg,
		},
	})

	if upstreamMsg == "" {
		return nil, fmt.Errorf("upstream error: %d", resp.StatusCode)
	}
	return nil, fmt.Errorf("upstream error: %d message=%s", resp.StatusCode, upstreamMsg)
}

// compatErrorWriter is the signature for format-specific error writers used by
// the compat paths (Chat Completions and Anthropic Messages).
type compatErrorWriter func(c *gin.Context, statusCode int, errType, message string)

// handleCompatErrorResponse is the shared non-failover error handler for the
// Chat Completions and Anthropic Messages compat paths. It mirrors the logic of
// handleErrorResponse (passthrough rules, ShouldHandleErrorCode, rate-limit
// tracking, secondary failover) but delegates the final error write to the
// format-specific writer function.
func (s *OpenAIGatewayService) handleCompatErrorResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	writeError compatErrorWriter,
	requestedModel ...string,
) (*OpenAIForwardResult, error) {
	modelForError := canonicalOpenAIAccountSchedulingModel(account, firstRequestedModel(requestedModel))
	body, _ := s.readUpstreamErrorBodyWithError(resp)
	body = s.redactAgentIdentitySensitiveBody(context.Background(), account, body)
	if account != nil && account.Platform == PlatformGrok && isGrokContentPolicyRejection(resp.StatusCode, body) {
		clientMsg := grokContentPolicyClientMessage(body)
		setOpsUpstreamError(c, resp.StatusCode, clientMsg, truncateString(string(body), 2048))
		writeError(c, http.StatusForbidden, "invalid_request_error", clientMsg)
		return nil, fmt.Errorf("grok content policy rejection: %s", clientMsg)
	}

	upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(body))
	if upstreamMsg == "" {
		upstreamMsg = fmt.Sprintf("Upstream error: %d", resp.StatusCode)
	}
	upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)

	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)

	// Keep Team workspace protection independent from format-specific error
	// writers and the passthrough rule immediately below.
	if s.rateLimitService != nil {
		ctx := c.Request.Context()
		if s.rateLimitService.HandleOpenAITeamWorkspaceDeactivation(ctx, account, resp.StatusCode, resp.Header, body) {
			c.Request = c.Request.WithContext(MarkOpenAITeamWorkspaceDeactivationHandled(ctx))
		}
	}

	// Apply error passthrough rules
	if status, errType, errMsg, matched := applyErrorPassthroughRule(
		c, account.Platform, resp.StatusCode, body,
		http.StatusBadGateway, "api_error", "Upstream request failed",
	); matched {
		MarkResponseCommitted(c)
		writeError(c, status, errType, errMsg)
		if upstreamMsg == "" {
			upstreamMsg = errMsg
		}
		var err error
		if upstreamMsg == "" {
			err = fmt.Errorf("upstream error: %d (passthrough rule matched)", resp.StatusCode)
		} else {
			err = fmt.Errorf("upstream error: %d (passthrough rule matched) message=%s", resp.StatusCode, upstreamMsg)
		}
		if isOpenAIContextWindowError(upstreamMsg, body) {
			return nil, wrapOpenAIContextWindowError(err)
		}
		return nil, err
	}

	// Check custom error codes — if the account does not handle this status,
	// return a generic error without exposing upstream details.
	if !account.ShouldHandleErrorCode(resp.StatusCode) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "http_error",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})
		MarkResponseCommitted(c)
		writeError(c, http.StatusInternalServerError, "api_error", "Upstream gateway error")
		var err error
		if upstreamMsg == "" {
			err = fmt.Errorf("upstream error: %d (not in custom error codes)", resp.StatusCode)
		} else {
			err = fmt.Errorf("upstream error: %d (not in custom error codes) message=%s", resp.StatusCode, upstreamMsg)
		}
		if isOpenAIContextWindowError(upstreamMsg, body) {
			return nil, wrapOpenAIContextWindowError(err)
		}
		return nil, err
	}

	// Track rate limits and decide whether to trigger secondary failover.
	shouldDisable := s.handleOpenAIAccountUpstreamError(
		c.Request.Context(), account, resp.StatusCode, resp.Header, body, modelForError,
	)
	kind := "http_error"
	if shouldDisable {
		kind = "failover"
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		Kind:               kind,
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
	if shouldDisable {
		return nil, &UpstreamFailoverError{
			StatusCode:             resp.StatusCode,
			ResponseBody:           body,
			RetryableOnSameAccount: account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
		}
	}

	if isOpenAIContextWindowError(upstreamMsg, body) {
		writeError(c, resp.StatusCode, "invalid_request_error", upstreamMsg)
		return nil, wrapOpenAIContextWindowError(fmt.Errorf("upstream error: %d %s", resp.StatusCode, upstreamMsg))
	}

	// Map status code to error type and write response
	errType := "api_error"
	switch {
	case resp.StatusCode == 400:
		errType = "invalid_request_error"
	case resp.StatusCode == 404:
		errType = "not_found_error"
	case resp.StatusCode == 429:
		errType = "rate_limit_error"
	case resp.StatusCode >= 500:
		errType = "api_error"
	}

	writeError(c, resp.StatusCode, errType, upstreamMsg)
	return nil, fmt.Errorf("upstream error: %d %s", resp.StatusCode, upstreamMsg)
}

// openaiStreamingResult streaming response result
type openaiStreamingResult struct {
	usage                 *OpenAIUsage
	responseID            string
	firstTokenMs          *int
	imageCount            int
	imageOutputSizes      []string
	billingPayload        []byte
	clientDisconnect      bool
	upstreamTerminalEvent string
}

type openaiNonStreamingResult struct {
	*OpenAIUsage
	usage            *OpenAIUsage
	responseID       string
	imageCount       int
	imageOutputSizes []string
	billingPayload   []byte
}

// GrokWSHTTPRequireTerminalKey is set on the buffered HTTP fallback for a Grok WS turn.
const GrokWSHTTPRequireTerminalKey = "grok_ws_http_require_terminal"

const GrokWSHTTPMissingTerminalReason GatewayFailureReason = "grok_ws_http_missing_terminal"

func (s *OpenAIGatewayService) handleStreamingResponse(ctx context.Context, resp *http.Response, c *gin.Context, account *Account, startTime time.Time, originalModel, mappedModel string) (*openaiStreamingResult, error) {
	requireGrokTerminal := account.IsGrok() && c.GetBool(GrokWSHTTPRequireTerminalKey)
	observeUpstreamResponseHeaders(c, resp.Header) // V03-T17：记下直接上游响应头，记账时解析 upstream_request_id
	// Snapshot the effective model for this attempt's Ops attribution.
	SetOpsUpstreamModel(c, mappedModel)
	// V04：仅守护首个有效输出之前的空闲/无输出前缀；之后归原有流处理器与计费。
	if err := s.guardResponsesFirstOutput(ctx, resp, c, account, false, mappedModel); err != nil {
		return nil, err
	}
	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}

	// Set SSE response headers
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	// Pass through other headers
	if v := resp.Header.Get("x-request-id"); v != "" {
		c.Header("x-request-id", v)
	}

	stagedTurnState := c.Writer.Header()
	stageOpenAICodexTurnState(&stagedTurnState, resp.Header)
	wrapResponsesTerminalWriter(c)
	defer restoreResponsesTerminalWriter(c)
	w := c.Writer
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, errors.New("streaming not supported")
	}
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	bufferedWriter := newResponsesStreamWriteBuffer(w, maxLineSize)
	flushBuffered := func() error {
		s.noteStagedOpenAICodexTurnStateCommitted(c, account, stagedTurnState)
		if err := bufferedWriter.Flush(); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	usage := &OpenAIUsage{}
	imageCounter := newOpenAIImageOutputCounter()
	responseID := ""
	var firstTokenMs *int
	ttftMode := s.openAITTFTMode(ctx)
	scanner := bufio.NewScanner(resp.Body)
	scanBuf := getSSEScannerBuf64K()
	scanner.Buffer(scanBuf[:0], maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))
	documentScanner := newOpenAISSEJSONDocumentScanner(scanner)

	streamInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		streamInterval = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	// Grok streams always carry an upstream-read deadline: a zero global setting
	// would otherwise let a hung upstream SSE body pin the request forever
	// (V06-AC63).
	if account != nil && account.Platform == PlatformGrok && s.cfg != nil {
		streamInterval = resolveGrokStreamIdleTimeout(s.cfg.Gateway.StreamDataIntervalTimeout)
	}
	// 仅监控上游数据间隔超时，不被下游写入阻塞影响
	var intervalTicker *time.Ticker
	if streamInterval > 0 {
		intervalTicker = time.NewTicker(streamInterval)
		defer intervalTicker.Stop()
	}
	var intervalCh <-chan time.Time
	if intervalTicker != nil {
		intervalCh = intervalTicker.C
	}

	keepaliveInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamKeepaliveInterval > 0 {
		keepaliveInterval = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}
	// 下游 keepalive 仅用于防止代理空闲断开
	var keepaliveTicker *time.Ticker
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		defer keepaliveTicker.Stop()
	}
	var keepaliveCh <-chan time.Time
	if keepaliveTicker != nil {
		keepaliveCh = keepaliveTicker.C
	}
	// Track downstream writes separately from upstream reads: pre-output failover
	// can buffer response.created / response.in_progress, so keepalive must be
	// based on downstream idle time.
	lastDownstreamWriteAt := time.Now()

	// Preserve the legacy local error envelope only before downstream output.
	errorEventSent := false
	clientDisconnected := false // 客户端断开后继续 drain 上游以收集 usage
	sawTerminalEvent := false
	terminalEventType := ""
	var billingPayload []byte
	sawFailedEvent := false
	sawContextWindowFailure := false
	failedMessage := ""
	clientOutputStarted := false
	synthesizeBareError := account.IsOpenAIOAuthLike()
	compatibleBareError := false
	var bareErrorPayload []byte
	deferredDone := false // A synthesized failure must precede the stop sentinel.
	terminalSupersededBareError := false
	bareErrorSideEffectsPending := false
	var pendingSSEEventType string
	var eventInProgress, eventShouldFlush bool
	flushPending := func() {
		if clientDisconnected || bufferedWriter.Buffered() == 0 {
			return
		}
		if err := flushBuffered(); err != nil {
			clientDisconnected = true
			logger.LegacyPrintf("service.openai_gateway", "Client disconnected during streaming flush, continuing to drain upstream for billing")
			return
		}
		clientOutputStarted = true
		lastDownstreamWriteAt = time.Now()
	}
	grokSearch := grokSearchCounterFromContext(c)
	type pendingGrokSearchObservation struct {
		data      string
		eventType string
	}
	var pendingGrokSearch []pendingGrokSearchObservation
	flushPendingGrokSearch := func() {
		if grokSearch == nil || len(pendingGrokSearch) == 0 {
			return
		}
		for _, obs := range pendingGrokSearch {
			grokSearch.observeEvent(obs.data, obs.eventType)
		}
		clear(pendingGrokSearch)
		pendingGrokSearch = pendingGrokSearch[:0]
	}
	clearPendingGrokSearch := func() {
		if len(pendingGrokSearch) == 0 {
			return
		}
		clear(pendingGrokSearch)
		pendingGrokSearch = pendingGrokSearch[:0]
	}
	flushResidual := func() {
		if clientDisconnected || (!eventShouldFlush && !sawTerminalEvent && !openAIStreamClientOutputStarted(c, clientOutputStarted)) {
			return
		}
		flushPendingGrokSearch()
		if eventInProgress {
			// Delimit an EOF residual before the handler can write a terminal frame.
			if err := bufferedWriter.WriteByte('\n'); err != nil {
				clientDisconnected = true
				return
			}
			eventInProgress = false
		}
		flushPending()
	}
	upstreamRequestID := strings.TrimSpace(resp.Header.Get("x-request-id"))
	var streamFailoverErr error
	// 流式续写：已推给客户端的内容不撤回，中途断开时换号让新账号接着写（仅内存、仅本次请求）
	streamCont := StreamContinuationFromContext(c)
	if streamCont != nil {
		streamCont.BeginAttempt()
		streamCont.beginResponsesAttempt()
	}
	interruptForContinuation := func(message string) error {
		if streamCont == nil || clientDisconnected || !streamCont.Active() || !streamCont.Recoverable() {
			return nil
		}
		// 已记录为"推给客户端"的内容必须真正落到客户端，再换号续写
		if err := flushBuffered(); err != nil {
			clientDisconnected = true
			return nil
		}
		logger.LegacyPrintf("service.openai_gateway", "Stream interrupted mid-output (account=%d), failing over with continuation: %s", account.ID, message)
		foErr := streamCont.NewStreamInterruptedFailover(message)
		// 带上本次尝试已观测的用量：只进财务成本证据；续写耗尽时作为「最后一个有用量的尝试」收费。
		attachObservedOpenAIUsage(foErr, usage, originalModel, mappedModel)
		return foErr
	}
	sendErrorEvent := func(code, message string) {
		if errorEventSent || clientDisconnected || sawFailedEvent {
			return
		}
		errorEventSent = true
		code = strings.TrimSpace(code)
		if code == "" {
			code = "upstream_error"
		}
		message = sanitizeUpstreamErrorMessage(strings.TrimSpace(message))
		if message == "" {
			message = code
		}
		if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
			bufferedWriter.Reset() // Do not commit an unfinished, output-free upstream event.
		} else if eventInProgress {
			if err := bufferedWriter.WriteByte('\n'); err != nil {
				clientDisconnected = true
				return
			}
			eventInProgress = false
		}
		payload := `{"type":"error","sequence_number":0,"code":` + strconv.Quote(code) + `,"message":` + strconv.Quote(message) + `,"param":null}`
		if _, err := bufferedWriter.WriteString("event: error\ndata: " + payload + "\n\n"); err != nil {
			clientDisconnected = true
			return
		}
		if err := flushBuffered(); err != nil {
			clientDisconnected = true
			return
		}
		MarkResponseCommitted(c)
		clientOutputStarted = true
		lastDownstreamWriteAt = time.Now()
	}

	needModelReplace := originalModel != mappedModel
	var createdAtStamper responsesCreatedAtStamper
	streamOutputAccumulator := apicompat.NewBufferedResponseAccumulator()
	streamDoneItems := newResponsesStreamOutputItems()
	streamContentParts := newResponsesStreamContentParts()
	streamSequence := newResponsesStreamSequence()
	streamImageOutputs := make([]json.RawMessage, 0, 1)
	streamSeenImages := make(map[string]struct{})
	type responseEventCheckpoint struct {
		bufLen                      int
		clientOutputStarted         bool
		sawTerminalEvent            bool
		terminalEventType           string
		billingLen                  int
		usage                       OpenAIUsage
		imageCounter                openAIImageOutputCounterMark
		firstTokenMs                *int
		responseID                  string
		sawFailedEvent              bool
		sawContextWindowFailure     bool
		failedMessage               string
		compatibleBareError         bool
		bareErrorPayload            []byte
		deferredDone                bool
		terminalSupersededBareError bool
		bareErrorSideEffectsPending bool
		createdAtStamper            responsesCreatedAtStamper
		streamSequence              responsesStreamSequence
		streamCont                  responsesContCheckpoint
		observedModel               upstreamResponseModelSnapshot
	}
	var eventCheckpoint responseEventCheckpoint
	openEventActive := false
	openEventTouchedTerminal := false
	var stagedEventCommit *stagedOpenAISSEEventCommit
	ensureStagedEventCommit := func() *stagedOpenAISSEEventCommit {
		if stagedEventCommit == nil {
			stagedEventCommit = &stagedOpenAISSEEventCommit{}
		}
		return stagedEventCommit
	}
	saveEventCheckpoint := func() {
		eventCheckpoint = responseEventCheckpoint{
			bufLen:                      bufferedWriter.Buffered(),
			clientOutputStarted:         clientOutputStarted,
			sawTerminalEvent:            sawTerminalEvent,
			terminalEventType:           terminalEventType,
			billingLen:                  len(billingPayload),
			usage:                       *usage,
			imageCounter:                imageCounter.BeginEvent(),
			firstTokenMs:                firstTokenMs,
			responseID:                  responseID,
			sawFailedEvent:              sawFailedEvent,
			sawContextWindowFailure:     sawContextWindowFailure,
			failedMessage:               failedMessage,
			compatibleBareError:         compatibleBareError,
			bareErrorPayload:            bareErrorPayload,
			deferredDone:                deferredDone,
			terminalSupersededBareError: terminalSupersededBareError,
			bareErrorSideEffectsPending: bareErrorSideEffectsPending,
			createdAtStamper:            createdAtStamper,
			streamSequence:              *streamSequence,
			streamCont:                  streamCont.checkpointResponses(),
			observedModel:               snapshotObservedOpenAIResponseModel(c),
		}
		stagedEventCommit = nil
		clearPendingGrokSearch()
	}
	restoreEventCheckpoint := func() {
		bufferedWriter.Truncate(eventCheckpoint.bufLen)
		clientOutputStarted = eventCheckpoint.clientOutputStarted
		eventInProgress = false
		eventShouldFlush = false
		openEventActive = false
		openEventTouchedTerminal = false
		stagedEventCommit = nil
		clearPendingGrokSearch()
		pendingSSEEventType = ""
		sawTerminalEvent = eventCheckpoint.sawTerminalEvent
		terminalEventType = eventCheckpoint.terminalEventType
		billingPayload = billingPayload[:eventCheckpoint.billingLen]
		*usage = eventCheckpoint.usage
		imageCounter.RollbackEvent(eventCheckpoint.imageCounter)
		firstTokenMs = eventCheckpoint.firstTokenMs
		responseID = eventCheckpoint.responseID
		sawFailedEvent = eventCheckpoint.sawFailedEvent
		sawContextWindowFailure = eventCheckpoint.sawContextWindowFailure
		failedMessage = eventCheckpoint.failedMessage
		compatibleBareError = eventCheckpoint.compatibleBareError
		bareErrorPayload = eventCheckpoint.bareErrorPayload
		deferredDone = eventCheckpoint.deferredDone
		terminalSupersededBareError = eventCheckpoint.terminalSupersededBareError
		bareErrorSideEffectsPending = eventCheckpoint.bareErrorSideEffectsPending
		createdAtStamper = eventCheckpoint.createdAtStamper
		*streamSequence = eventCheckpoint.streamSequence
		streamCont.restoreResponses(eventCheckpoint.streamCont)
		restoreObservedOpenAIResponseModel(c, eventCheckpoint.observedModel)
	}
	discardStagedOutputForCommitReturn := func(preOutput bool) {
		if preOutput {
			bufferedWriter.Reset()
		} else {
			bufferedWriter.Truncate(eventCheckpoint.bufLen)
		}
		clientOutputStarted = eventCheckpoint.clientOutputStarted
		firstTokenMs = eventCheckpoint.firstTokenMs
		eventInProgress = false
		eventShouldFlush = false
		openEventActive = false
		openEventTouchedTerminal = false
		clearPendingGrokSearch()
		streamCont.restoreResponses(eventCheckpoint.streamCont)
	}
	commitStagedEvent := func() error {
		commit := stagedEventCommit
		if commit == nil {
			return nil
		}
		stagedEventCommit = nil
		if commit.cyberMark != nil {
			MarkOpsCyberPolicy(c, *commit.cyberMark)
		}
		if commit.hasFailedEvent {
			if !commit.outputStartedBeforeEvent {
				// Account access state is an account-level fact and outranks a
				// client-facing passthrough mapping.
				if !commit.cyberHit && isOpenAIStreamAccountAccessState(account, commit.payload) {
					if !openAIUnarySSEAlreadyCommitted(c) {
						discardStagedOutputForCommitReturn(true)
						return s.newOpenAIAccountAccessStateFailover(ctx, c, account, http.StatusForbidden, upstreamRequestID, false)
					}
				} else if !commit.cyberHit && openAIStreamFailedEventShouldFailover(commit.payload, commit.message) {
					discardStagedOutputForCommitReturn(true)
					return s.newOpenAIStreamFailoverErrorWithModel(c, account, false, upstreamRequestID, commit.payload, commit.message, mappedModel, resp.Header)
				}
				if !commit.cyberHit {
					if ruleErr := writeOpenAIResponseFailedRule(c, account, false, upstreamRequestID, commit.payload, writeChatCompletionsError); ruleErr != nil {
						discardStagedOutputForCommitReturn(true)
						return ruleErr
					}
				}
			} else if !commit.cyberHit && !isOpenAIStreamAccountAccessState(account, commit.payload) {
				// Output is already on the wire; settle transient account health
				// once here. Access-state is resolved before any write, so a
				// committed response must not retroactively block the account.
				s.handleOpenAIStreamTerminalAccountSideEffects(c, account, commit.payload, commit.message, resp.Header, mappedModel)
			}
			// 已开始输出后上游返回 response.failed：可重试类错误换号续写
			if !commit.cyberHit && openAIStreamFailedEventShouldFailover(commit.payload, commit.message) &&
				streamCont != nil && !clientDisconnected && streamCont.Active() && streamCont.Recoverable() {
				discardStagedOutputForCommitReturn(false)
				if foErr := interruptForContinuation("upstream response failed mid-stream: " + commit.message); foErr != nil {
					return foErr
				}
			}
			return nil
		}
		if commit.hasErrorFailover {
			if !commit.outputStartedBeforeEvent {
				discardStagedOutputForCommitReturn(true)
				return s.newOpenAIStreamFailoverErrorWithModel(c, account, false, upstreamRequestID, commit.payload, commit.message, mappedModel, resp.Header)
			}
			discardStagedOutputForCommitReturn(false)
			if foErr := interruptForContinuation("upstream bare error mid-stream: " + commit.message); foErr != nil {
				return foErr
			}
		}
		return nil
	}
	resultWithUsage := func() *openaiStreamingResult {
		return &openaiStreamingResult{
			usage:                 usage,
			firstTokenMs:          firstTokenMs,
			responseID:            responseID,
			imageCount:            imageCounter.Count(),
			imageOutputSizes:      imageCounter.Sizes(),
			billingPayload:        append([]byte(nil), billingPayload...),
			clientDisconnect:      clientDisconnected || (ctx != nil && ctx.Err() != nil),
			upstreamTerminalEvent: strings.TrimSpace(terminalEventType),
		}
	}
	finalizeStream := func() (*openaiStreamingResult, error) {
		if commitErr := commitStagedEvent(); commitErr != nil {
			return resultWithUsage(), commitErr
		}
		flushPendingGrokSearch()
		flushResidual()
		if len(bareErrorPayload) > 0 && !sawFailedEvent {
			// The bare error never became an authoritative terminal. Apply the
			// account-health decision exactly once for this turn, even when the
			// client already disconnected.
			if bareErrorSideEffectsPending {
				bareErrorSideEffectsPending = false
				if !isOpenAIStreamAccountAccessState(account, bareErrorPayload) {
					s.handleOpenAIStreamTerminalAccountSideEffects(c, account, bareErrorPayload, failedMessage, resp.Header, mappedModel)
				}
			}
			if !clientDisconnected {
				// Drain first to allow a real terminal to supersede a bare error,
				// but never expose [DONE] before this synthesized failure.
				sawTerminalEvent = true
				sawFailedEvent = true
				payload := buildOpenAIResponseFailedData(responseID, originalModel, createdAtStamper.Value(), bareErrorPayload, failedMessage)
				if streamCont == nil || !streamCont.continuing {
					payload = streamSequence.RewriteSynthetic(payload)
				}
				if streamCont != nil {
					rewritten, _ := streamCont.RewriteResponsesData(string(payload), true)
					payload = []byte(rewritten)
				}
				if _, err := fmt.Fprintf(bufferedWriter, "event: response.failed\ndata: %s\n\n", payload); err != nil {
					clientDisconnected = true
				} else if deferredDone && !writeResponsesDataPayloads(bufferedWriter, [][]byte{[]byte("[DONE]")}) {
					clientDisconnected = true
				} else if err := flushBuffered(); err != nil {
					clientDisconnected = true
				} else {
					clientOutputStarted = true
					lastDownstreamWriteAt = time.Now()
				}
			}
		}
		if compatibleBareError {
			// A bare provider error is already on the wire. STOP or EOF does
			// not turn it into success or require a second client error frame.
			if clientOutputStarted && !clientDisconnected {
				MarkResponseCommitted(c)
			}
			err := errors.New("upstream stream ended after an error event")
			if sawContextWindowFailure {
				err = wrapOpenAIContextWindowError(err)
			}
			return resultWithUsage(), err
		}
		if sawTerminalEvent && !sawFailedEvent {
			s.clearOpenAIProxyStreamDisconnect(account)
		}
		if !sawTerminalEvent {
			// 已有输出、客户端没断开时上游提前结束：计入代理断流熔断。必须在
			// interruptForContinuation 之前，否则开了流式续写的分组会先 return，
			// 断流永远不会被记录（V02-T06）。
			if openAIStreamClientOutputStarted(c, clientOutputStarted) && !clientDisconnected {
				s.recordOpenAIProxyStreamDisconnect(account, errors.New("stream ended before terminal event"), upstreamRequestID)
			}
			if foErr := interruptForContinuation("upstream stream ended before a terminal event"); foErr != nil {
				return nil, foErr
			}
			if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
				failure := s.newOpenAIStreamFailoverError(
					c,
					account,
					false,
					upstreamRequestID,
					nil,
					"OpenAI stream ended before a terminal event",
				)
				if requireGrokTerminal {
					failure.Reason = GrokWSHTTPMissingTerminalReason
				}
				return resultWithUsage(), failure
			}
			return resultWithUsage(), fmt.Errorf("stream usage incomplete: missing terminal event")
		}
		if sawFailedEvent {
			failErr := fmt.Errorf("upstream response failed: %s", failedMessage)
			if sawContextWindowFailure {
				failErr = wrapOpenAIContextWindowError(failErr)
			}
			return resultWithUsage(), failErr
		}
		logOpenAISuccessMissingUsage(ctx, c, account, resp, usage, terminalEventType, clientDisconnected)
		return resultWithUsage(), nil
	}
	handleIdleTimeout := func() (*openaiStreamingResult, error) {
		if sawTerminalEvent || sawFailedEvent || len(bareErrorPayload) > 0 || stagedEventCommit != nil {
			// A terminal can arrive without a delimiter, then the upstream may stall.
			return finalizeStream()
		}
		flushResidual()
		if clientDisconnected {
			return resultWithUsage(), fmt.Errorf("stream usage incomplete after timeout")
		}
		logger.LegacyPrintf("service.openai_gateway", "Stream data interval timeout: account=%d model=%s interval=%s", account.ID, originalModel, streamInterval)
		if s.rateLimitService != nil {
			s.rateLimitService.HandleStreamTimeout(ctx, account, originalModel)
		}
		if foErr := interruptForContinuation(fmt.Sprintf("upstream stream idle for %s", streamInterval)); foErr != nil {
			return nil, foErr
		}
		// A Grok stream that produced no client-visible output is recoverable:
		// switch accounts now instead of returning a terminal timeout (V06-AC63).
		// Nothing has been committed downstream, so no error terminal is written.
		if failure := s.grokPreOutputIdleFailover(c, account, upstreamRequestID, streamInterval, clientOutputStarted); failure != nil {
			return resultWithUsage(), failure
		}
		if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
			sendErrorEvent("stream_timeout", "Upstream response stream timed out")
		}
		return resultWithUsage(), fmt.Errorf("stream data interval timeout")
	}
	handleScanErr := func(scanErr error) (*openaiStreamingResult, error, bool) {
		if scanErr == nil {
			return nil, nil, false
		}
		if shouldDiscardOpenOpenAISSEEvent(openEventActive, openEventTouchedTerminal, scanErr) {
			restoreEventCheckpoint()
		}
		if sawTerminalEvent || sawFailedEvent {
			if !sawFailedEvent {
				logger.LegacyPrintf("service.openai_gateway", "Upstream scan ended after terminal event: %v", scanErr)
			}
			result, err := finalizeStream()
			return result, err, true
		}
		flushResidual()
		// 客户端断开/取消请求时，上游读取往往会返回 context canceled。
		// /v1/responses 的 SSE 事件必须符合 OpenAI 协议；这里不注入自定义 error event，避免下游 SDK 解析失败。
		if errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded) {
			return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", scanErr), true
		}
		if errors.Is(scanErr, errStreamPrefixIdleTimeout) {
			result, err := handleIdleTimeout()
			return result, err, true
		}
		if !errors.Is(scanErr, bufio.ErrTooLong) {
			// 已有输出后的读错误计入代理断流熔断，放在续写之前（V02-T06）。
			if openAIStreamClientOutputStarted(c, clientOutputStarted) && !clientDisconnected {
				s.recordOpenAIProxyStreamDisconnect(account, scanErr, upstreamRequestID)
			}
			if foErr := interruptForContinuation("upstream stream disconnected: " + sanitizeStreamError(scanErr)); foErr != nil {
				return nil, foErr, true
			}
		}
		if errors.Is(scanErr, bufio.ErrTooLong) {
			logger.LegacyPrintf("service.openai_gateway", "SSE line too long: account=%d max_size=%d error=%v", account.ID, maxLineSize, scanErr)
			sendErrorEvent("response_too_large", "Upstream response exceeded the size limit")
			return resultWithUsage(), scanErr, true
		}
		if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
			msg := "OpenAI stream disconnected before completion"
			if errText := strings.TrimSpace(scanErr.Error()); errText != "" {
				msg += ": " + errText
			}
			failure := s.newOpenAIStreamFailoverError(c, account, false, upstreamRequestID, nil, msg)
			if requireGrokTerminal && errors.Is(scanErr, io.ErrUnexpectedEOF) {
				failure.Reason = GrokWSHTTPMissingTerminalReason
			}
			return resultWithUsage(), failure, true
		}
		// 客户端已断开时，上游出错仅影响体验，不影响计费；返回已收集 usage
		if clientDisconnected {
			return resultWithUsage(), fmt.Errorf("stream usage incomplete after disconnect: %w", scanErr), true
		}
		errCode, errMsg := classifyOpenAIUpstreamStreamReadError(scanErr)
		MarkOpsStreamFailure(c, errCode, "stream_read", errMsg, http.StatusBadGateway)
		sendErrorEvent(errCode, errMsg)
		return resultWithUsage(), newOpenAIUpstreamStreamReadError(scanErr), true
	}
	processSSELine := func(line string, queueDrained bool) {
		if streamFailoverErr != nil {
			return
		}
		if line == "" {
			if commitErr := commitStagedEvent(); commitErr != nil {
				streamFailoverErr = commitErr
				return
			}
			flushPendingGrokSearch()
			eventInProgress = false
			pendingSSEEventType = ""
		} else {
			if stagedEventCommit.latched() {
				return
			}
			if !openEventActive {
				saveEventCheckpoint()
				openEventActive = true
				openEventTouchedTerminal = false
			}
			eventInProgress = true
		}
		if eventType, ok := extractOpenAISSEEventLine(line); ok {
			pendingSSEEventType = eventType
			trimmedEventType := strings.TrimSpace(eventType)
			if openAIStreamEventTypeIsTerminal(trimmedEventType) || trimmedEventType == "error" {
				openEventTouchedTerminal = true
			}
			if synthesizeBareError && (eventType == "error" || (len(bareErrorPayload) > 0 && eventType != "response.failed")) {
				// The data line will decide whether a later completed event
				// supersedes the pending bare error.
				return
			}
		}
		if strings.HasPrefix(strings.TrimSpace(line), "event:") {
			billingPayload = appendFinanceBillingPayload(billingPayload, []byte(strings.TrimSpace(line)+"\n"))
		}
		// Extract data from SSE line (supports both "data: " and "data:" formats)
		if data, ok := extractOpenAISSEDataLine(line); ok {
			originalData := data
			originalDone := strings.TrimSpace(data) == "[DONE]"
			if originalDone {
				openEventTouchedTerminal = true
			}
			if originalDone && len(bareErrorPayload) > 0 && !sawFailedEvent {
				deferredDone = true
				return
			}
			if requireGrokTerminal && originalDone && !sawTerminalEvent {
				if !openAIStreamClientOutputStarted(c, clientOutputStarted) {
					failure := s.newOpenAIStreamFailoverError(c, account, false, upstreamRequestID, nil, "Grok stream sent [DONE] before a terminal event")
					failure.Reason = GrokWSHTTPMissingTerminalReason
					streamFailoverErr = failure
				} else {
					streamFailoverErr = errors.New("Grok stream sent [DONE] before a terminal event")
				}
				return
			}
			// Keep the original type for terminal detection and model audit. Only
			// downstream processing uses the trimmed type or SSE event fallback.
			originalEventType := effectiveOpenAISSEEventType([]byte(data), pendingSSEEventType)
			trimmedOriginalEventType := strings.TrimSpace(originalEventType)
			isOriginalTerminalOrError := originalDone ||
				openAIStreamEventIsTerminalWithType(originalData, originalEventType) ||
				openAIStreamEventTypeIsTerminal(trimmedOriginalEventType) ||
				trimmedOriginalEventType == "error"
			validOriginalTerminalJSON := originalDone || !isOriginalTerminalOrError || json.Valid([]byte(originalData))
			if isOriginalTerminalOrError {
				openEventTouchedTerminal = true
			}
			if validOriginalTerminalJSON && openAIStreamEventTypeIsTerminal(originalEventType) {
				terminalEventType = trimmedOriginalEventType
				compatibleBareError = false
				if len(bareErrorPayload) > 0 {
					bareErrorPayload = nil
					failedMessage = ""
					terminalSupersededBareError = true
				}
			}
			// V03-R11 审计：在模型名替换之前观测上游原始响应模型（只读）。
			observeOpenAIResponseModel(c, []byte(data), originalEventType)
			if grokSearch != nil {
				if obsType := firstNonEmpty(originalEventType, pendingSSEEventType); obsType == "response.output_item.done" || obsType == "response.completed" || obsType == "response.done" {
					pendingGrokSearch = append(pendingGrokSearch, pendingGrokSearchObservation{
						data:      data,
						eventType: obsType,
					})
				}
			}
			dataBytes := []byte(data)
			if responseID == "" {
				responseID = extractOpenAIResponseIDFromJSONBytes(dataBytes)
			}
			if normalizedData, normalized := normalizeCompletedImageGenerationSSEData(dataBytes); normalized {
				dataBytes = normalizedData
				data = string(normalizedData)
				line = "data: " + data
			}
			if codexImageGenerationExtensionEnabled(c) {
				normalizedData := normalizeCodexImageGenerationExtensionResponse(c, dataBytes)
				if !bytes.Equal(normalizedData, dataBytes) {
					dataBytes = normalizedData
					data = string(normalizedData)
					line = "data: " + data
				}
			}
			if strings.TrimSpace(data) != "[DONE]" {
				restoredData, restoreErr := restoreOpenAIResponsesNamespacePayload(c, dataBytes)
				if restoreErr != nil {
					streamFailoverErr = fmt.Errorf("restore OpenAI namespace response: %w", restoreErr)
					return
				}
				if !bytes.Equal(restoredData, dataBytes) {
					dataBytes = restoredData
					data = string(restoredData)
					line = "data: " + data
				}
			}
			if strings.TrimSpace(data) != "[DONE]" {
				restoredData := restoreCodexToolNamesFromContext(c, dataBytes)
				if !bytes.Equal(restoredData, dataBytes) {
					dataBytes = restoredData
					data = string(restoredData)
					line = "data: " + data
				}
			}
			if strings.TrimSpace(data) != "[DONE]" {
				billingPayload = appendFinanceBillingPayload(billingPayload, []byte("data: "+string(dataBytes)+"\n\n"))
			}
			var validTerminalJSON bool
			if data == originalData {
				validTerminalJSON = validOriginalTerminalJSON
				if validTerminalJSON {
					sawTerminalEvent = sawTerminalEvent || openAIStreamEventIsTerminalWithType(originalData, originalEventType)
				}
			} else {
				// A compatibility transform can reserialize an event. Read the
				// final wire type anew rather than assuming identical semantics.
				originalEventType = effectiveOpenAISSEEventType(dataBytes, pendingSSEEventType)
				trimmedTransformedType := strings.TrimSpace(originalEventType)
				isTransformedTerminalOrError := originalDone ||
					openAIStreamEventIsTerminalWithType(data, originalEventType) ||
					openAIStreamEventTypeIsTerminal(trimmedTransformedType) ||
					trimmedTransformedType == "error"
				validTerminalJSON = originalDone || !isTransformedTerminalOrError || json.Valid(dataBytes)
				if isTransformedTerminalOrError {
					openEventTouchedTerminal = true
				}
				if validTerminalJSON {
					sawTerminalEvent = sawTerminalEvent || openAIStreamEventIsTerminalWithType(data, originalEventType)
				}
			}
			eventType := strings.TrimSpace(originalEventType)
			if eventType == "" {
				eventType = pendingSSEEventType
			}
			if originalDone {
				terminalEventType = "[DONE]"
			} else if validTerminalJSON && openAIStreamEventTypeIsTerminal(eventType) {
				terminalEventType = eventType
			}
			if restored := restoreOpenAIResponsesInstructionsEchoInEvent(c, dataBytes); !bytes.Equal(restored, dataBytes) {
				dataBytes = restored
				data = string(restored)
				line = "data: " + data
			}
			if stampedData, stamped := createdAtStamper.Stamp(dataBytes, eventType); stamped {
				dataBytes = stampedData
				data = string(stampedData)
				line = "data: " + data
			}
			if imageOutput, imageOK := extractImageGenerationOutputFromSSEData(dataBytes, streamSeenImages); imageOK {
				streamImageOutputs = append(streamImageOutputs, imageOutput)
			}
			streamDoneItems.Observe(dataBytes)
			if responsesStreamEventMayContributeToOutput(eventType) {
				var streamEvent apicompat.ResponsesStreamEvent
				if unmarshalErr := json.Unmarshal(dataBytes, &streamEvent); unmarshalErr == nil {
					streamOutputAccumulator.ProcessEvent(&streamEvent)
				}
			}
			if normalizedData, normalized := normalizeResponsesStreamingTerminalOutput(dataBytes, streamOutputAccumulator, streamDoneItems, streamImageOutputs); normalized {
				dataBytes = normalizedData
				data = string(normalizedData)
				line = "data: " + data
			}
			beforeContentParts := streamContentParts.Before(dataBytes)
			afterContentParts := streamContentParts.After(dataBytes)
			forceFlushFailedEvent := false
			cyberHit := false
			if validTerminalJSON && (eventType == "response.failed" || eventType == "error") {
				// Failed events carry the usage already consumed upstream; parse
				// it before staging cyber so the mark sees the real token counts.
				s.parseSSEUsageBytesWithType(dataBytes, eventType, usage)
				if hit, code, msg := detectOpenAICyberPolicy(dataBytes); hit {
					cyberHit = true
					commit := ensureStagedEventCommit()
					if commit.cyberMark == nil {
						mark := CyberPolicyMark{
							Code:           code,
							Message:        msg,
							Body:           truncateString(string(dataBytes), 4096),
							UpstreamStatus: http.StatusOK,
							UpstreamInTok:  usage.InputTokens,
							UpstreamOutTok: usage.OutputTokens,
						}
						commit.cyberMark = &mark
					}
				}
			}
			if validTerminalJSON && eventType == "error" && !sawFailedEvent {
				message := extractOpenAISSEErrorMessage(dataBytes)
				if isOpenAIContextWindowError(message, dataBytes) {
					sawContextWindowFailure = true
				}
				if !cyberHit && openAIStreamFailedEventShouldFailover(dataBytes, message) {
					if !openAIStreamClientOutputStarted(c, eventCheckpoint.clientOutputStarted) {
						commit := ensureStagedEventCommit()
						commit.hasErrorFailover = true
						commit.outputStartedBeforeEvent = false
						commit.cyberHit = false
						commit.payload = bytes.Clone(dataBytes)
						commit.message = message
						return
					}
					if streamCont != nil && !clientDisconnected && streamCont.Active() && streamCont.Recoverable() {
						commit := ensureStagedEventCommit()
						commit.hasErrorFailover = true
						commit.outputStartedBeforeEvent = true
						commit.cyberHit = false
						commit.payload = bytes.Clone(dataBytes)
						commit.message = message
						return
					}
				}
				if synthesizeBareError {
					bareErrorPayload = bytes.Clone(dataBytes)
					failedMessage = message
					// Defer account health until the authoritative response.failed
					// arrives, or until finalizeStream synthesizes the sole terminal.
					bareErrorSideEffectsPending = true
					return
				}
				compatibleBareError = account != nil && account.Platform == PlatformOpenAI
			}
			if validTerminalJSON && eventType == "response.failed" {
				if sawFailedEvent {
					// A repeated failed terminal must not be delivered or settle
					// account health twice for the same turn.
					return
				}
				bareErrorPayload = nil
				bareErrorSideEffectsPending = false
				failedMessage = extractOpenAISSEErrorMessage(dataBytes)
				if isOpenAIContextWindowError(failedMessage, dataBytes) {
					sawContextWindowFailure = true
				}
				commit := ensureStagedEventCommit()
				commit.hasFailedEvent = true
				commit.outputStartedBeforeEvent = openAIStreamClientOutputStarted(c, eventCheckpoint.clientOutputStarted)
				commit.cyberHit = cyberHit
				commit.payload = bytes.Clone(dataBytes)
				commit.message = failedMessage
				forceFlushFailedEvent = true
				sawFailedEvent = true
			}
			imageCounter.AddSSEData(dataBytes)
			if sanitized, changed := sanitizeOpenAIResponseFailedEventForClient(dataBytes, eventType); changed {
				dataBytes = sanitized
				data = string(sanitized)
				line = "data: " + data
			}

			// Correct Codex tool calls if needed (apply_patch -> edit, etc.)
			if correctedData, corrected := s.toolCorrector.CorrectToolCallsInSSEBytes(dataBytes); corrected {
				dataBytes = correctedData
				data = string(correctedData)
				line = "data: " + data
				eventType = effectiveOpenAISSEEventType(dataBytes, pendingSSEEventType)
			}
			startsClientOutput := forceFlushFailedEvent || openAIStreamDataStartsClientOutput(data, eventType)

			// An attached continuation also observes the first attempt. Allocate
			// inserted lifecycle events before it tracks that attempt's sequence;
			// on retries the continuation itself owns the shared sequence space.
			if streamCont == nil || !streamCont.continuing {
				beforeContentParts, dataBytes, afterContentParts = streamSequence.Rewrite(beforeContentParts, dataBytes, afterContentParts)
				data = string(dataBytes)
				line = "data: " + data
			}
			if streamCont != nil {
				beforeContentParts = rewriteSynthesizedResponsesData(streamCont, beforeContentParts, startsClientOutput)
				rewritten, keep := streamCont.RewriteResponsesData(data, startsClientOutput)
				if !keep {
					s.parseSSEUsageBytesWithType(dataBytes, eventType, usage)
					return
				}
				data = rewritten
				dataBytes = []byte(rewritten)
				line = "data: " + rewritten
				afterContentParts = rewriteSynthesizedResponsesData(streamCont, afterContentParts, startsClientOutput)
			}

			// 写入客户端（客户端断开后继续 drain 上游）
			if !clientDisconnected {
				// Restore the public model after compatibility transforms can no
				// longer rebuild the line. Leave audit and billing data unchanged.
				if needModelReplace && mappedModel != "" {
					line = s.replaceModelInSSELine(line, mappedModel, originalModel)
				}
				shouldFlush := queueDrained && (clientOutputStarted || startsClientOutput)
				if firstTokenMs == nil && startsClientOutput {
					// 保证首个 token 事件尽快出站，避免影响 TTFT。
					shouldFlush = true
				}
				if !writeResponsesDataPayloads(bufferedWriter, beforeContentParts) {
					clientDisconnected = true
				} else if _, err := bufferedWriter.WriteString(line); err != nil {
					clientDisconnected = true
					logger.LegacyPrintf("service.openai_gateway", "Client disconnected during streaming, continuing to drain upstream for billing")
				} else if _, err := bufferedWriter.WriteString("\n"); err != nil {
					clientDisconnected = true
					logger.LegacyPrintf("service.openai_gateway", "Client disconnected during streaming, continuing to drain upstream for billing")
				} else {
					eventShouldFlush = eventShouldFlush || shouldFlush
				}
				if !clientDisconnected && !writeResponsesDataPayloads(bufferedWriter, afterContentParts) {
					clientDisconnected = true
				}
			}

			// Record first token time
			if firstTokenMs == nil && openAIStreamDataStartsTTFT(data, eventType, forceFlushFailedEvent, ttftMode) {
				ms := int(time.Since(startTime).Milliseconds())
				firstTokenMs = &ms
			}
			s.parseSSEUsageBytesWithType(dataBytes, eventType, usage)
			return
		}

		// Forward non-data lines as-is
		if !clientDisconnected {
			if _, err := bufferedWriter.WriteString(line); err != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.openai_gateway", "Client disconnected during streaming, continuing to drain upstream for billing")
			} else if _, err := bufferedWriter.WriteString("\n"); err != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.openai_gateway", "Client disconnected during streaming, continuing to drain upstream for billing")
			} else if !eventInProgress {
				if eventShouldFlush || (clientOutputStarted && (queueDrained || bufferedWriter.Buffered() >= 4*1024)) {
					flushPending()
				}
				eventShouldFlush = false
			}
		}
		if line == "" {
			openEventActive = false
			openEventTouchedTerminal = false
		}
	}

	terminalFrameComplete := func() bool {
		// A data line alone is not a finished SSE frame. Keep reading through
		// the delimiter, and never treat [DONE] after a bare error as success.
		return sawTerminalEvent && !eventInProgress && len(bareErrorPayload) == 0
	}
	forwardTerminalTrailer := func(nextLine func() (string, bool)) {
		if !terminalSupersededBareError || clientDisconnected {
			return
		}
		flushPending() // The optional trailer must not delay the typed terminal.
		if !clientDisconnected {
			if trailer := readOpenAIBareErrorDoneTrailer(resp, nextLine); trailer != "" {
				processSSELine(trailer, true)
				processSSELine("", true)
			}
		}
	}

	// 无超时/无 keepalive 的常见路径走同步扫描，减少 goroutine 与 channel 开销。
	if streamInterval <= 0 && keepaliveInterval <= 0 {
		defer putSSEScannerBuf64K(scanBuf)
		for documentScanner.Scan() {
			processSSELine(documentScanner.Text(), true)
			if bufferedWriter.err != nil {
				return resultWithUsage(), bufferedWriter.err
			}
			if streamFailoverErr != nil {
				return resultWithUsage(), streamFailoverErr
			}
			if terminalFrameComplete() {
				forwardTerminalTrailer(documentScanner.nextLine)
				return finalizeStream()
			}
		}
		if result, err, done := handleScanErr(documentScanner.Err()); done {
			return result, err
		}
		return finalizeStream()
	}

	type scanEvent struct {
		line string
		err  error
	}
	// 独立 goroutine 读取上游，避免读取阻塞影响 keepalive/超时处理
	events := make(chan scanEvent, 16)
	done := make(chan struct{})
	queueBudget := newSSEQueueBudget(s.cfg)
	sendEvent := func(ev scanEvent) bool {
		if !queueBudget.acquire(len(ev.line), done) {
			return false
		}
		select {
		case events <- ev:
			return true
		case <-done:
			queueBudget.release(len(ev.line))
			return false
		}
	}
	var lastReadAt int64
	atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
	go func(scanBuf *sseScannerBuf64K) {
		defer putSSEScannerBuf64K(scanBuf)
		defer close(events)
		for documentScanner.Scan() {
			atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
			if !sendEvent(scanEvent{line: documentScanner.Text()}) {
				return
			}
		}
		if err := documentScanner.Err(); err != nil {
			_ = sendEvent(scanEvent{err: err})
		}
	}(scanBuf)
	defer close(done)

	for {
		select {
		case ev, ok := <-events:
			if ok {
				queueBudget.release(len(ev.line))
			}
			if !ok {
				return finalizeStream()
			}
			if result, err, done := handleScanErr(ev.err); done {
				return result, err
			}
			processSSELine(ev.line, len(events) == 0)
			if bufferedWriter.err != nil {
				return resultWithUsage(), bufferedWriter.err
			}
			if streamFailoverErr != nil {
				return resultWithUsage(), streamFailoverErr
			}
			if terminalFrameComplete() {
				forwardTerminalTrailer(func() (string, bool) {
					next, ok := <-events
					if ok {
						queueBudget.release(len(next.line))
					}
					return next.line, ok && next.err == nil
				})
				result, err := finalizeStream()
				// The scanner goroutine may already be blocked reading the next frame.
				_ = resp.Body.Close()
				return result, err
			}

		case <-intervalCh:
			lastRead := time.Unix(0, atomic.LoadInt64(&lastReadAt))
			if len(events) > 0 || time.Since(lastRead) < streamInterval {
				// The watchdog must not preempt frames already read upstream.
				continue
			}
			return handleIdleTimeout()

		case <-keepaliveCh:
			if clientDisconnected || eventInProgress {
				continue
			}
			if time.Since(lastDownstreamWriteAt) < keepaliveInterval {
				continue
			}
			n, err := bufferedWriter.WriteString(":\n\n")
			if err != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.openai_gateway", "Client disconnected during streaming, continuing to drain upstream for billing")
				continue
			}
			if err := flushBuffered(); err != nil {
				clientDisconnected = true
				logger.LegacyPrintf("service.openai_gateway", "Client disconnected during keepalive flush, continuing to drain upstream for billing")
			} else {
				recordOpenAIStreamKeepaliveBytes(c, n)
				lastDownstreamWriteAt = time.Now()
			}
		}
	}

}

// extractOpenAISSEDataLine 低开销提取 SSE `data:` 行内容。
// 兼容 `data: xxx` 与 `data:xxx` 两种格式。
func extractOpenAISSEDataLine(line string) (string, bool) {
	if !strings.HasPrefix(line, "data:") {
		return "", false
	}
	start := len("data:")
	for start < len(line) {
		if line[start] != ' ' && line[start] != '	' {
			break
		}
		start++
	}
	return line[start:], true
}

func extractOpenAISSEEventLine(line string) (string, bool) {
	if !strings.HasPrefix(line, "event:") {
		return "", false
	}
	start := len("event:")
	for start < len(line) {
		if line[start] != ' ' && line[start] != '	' {
			break
		}
		start++
	}
	return strings.TrimSpace(line[start:]), true
}

type openAICompatSSEFrame struct {
	EventType string
	Data      string
}

type openAICompatSSEFrameParser struct {
	eventType string
	dataLines []string
}

func (p *openAICompatSSEFrameParser) AddLine(line string) (openAICompatSSEFrame, bool) {
	if line == "" {
		return p.dispatch()
	}
	if strings.HasPrefix(line, ":") {
		return openAICompatSSEFrame{}, false
	}
	if eventType, ok := extractOpenAISSEEventLine(line); ok {
		p.eventType = eventType
		return openAICompatSSEFrame{}, false
	}
	if data, ok := extractOpenAISSEDataLine(line); ok {
		p.dataLines = append(p.dataLines, data)
	}
	return openAICompatSSEFrame{}, false
}

func (p *openAICompatSSEFrameParser) Finish() (openAICompatSSEFrame, bool) {
	return p.dispatch()
}

func (p *openAICompatSSEFrameParser) dispatch() (openAICompatSSEFrame, bool) {
	frame := openAICompatSSEFrame{
		EventType: p.eventType,
		Data:      strings.Join(p.dataLines, "\n"),
	}
	p.eventType = ""
	p.dataLines = nil
	return frame, frame.Data != ""
}

func openAICompatPayloadWithEventType(payload, eventType string) string {
	eventType = strings.TrimSpace(eventType)
	if eventType == "" || strings.TrimSpace(payload) == "" || strings.TrimSpace(payload) == "[DONE]" {
		return payload
	}
	if strings.TrimSpace(gjson.Get(payload, "type").String()) != "" {
		return payload
	}
	patched, err := sjson.Set(payload, "type", eventType)
	if err != nil {
		return payload
	}
	return patched
}

func (s *OpenAIGatewayService) replaceModelInSSELine(line, fromModel, toModel string) string {
	if fromModel == "" || toModel == "" || fromModel == toModel {
		return line
	}
	data, ok := extractOpenAISSEDataLine(line)
	// Fast path: text delta frames carry no "model" key and skip JSON validation.
	if !ok || !strings.Contains(data, `"model"`) || !gjson.Valid(data) {
		return line
	}
	updated := data
	// Only protocol model fields are rewritten; text and tool payloads are untouched.
	// Fields already carrying toModel are left as they are.
	for _, path := range []string{"model", "response.model"} {
		if m := gjson.Get(updated, path); m.Type == gjson.String && m.Str != toModel {
			var err error
			updated, err = sjson.Set(updated, path, toModel)
			if err != nil {
				return line
			}
		}
	}
	if updated == data {
		return line
	}
	return "data: " + updated
}

// correctToolCallsInResponseBody 修正响应体中的工具调用
func (s *OpenAIGatewayService) correctToolCallsInResponseBody(body []byte) []byte {
	if len(body) == 0 {
		return body
	}

	updated := body
	if s != nil && s.toolCorrector != nil {
		if corrected, changed := s.toolCorrector.CorrectToolCallsInSSEBytes(updated); changed {
			updated = corrected
		}
	}
	if normalized, changed := normalizeOpenAIResponsesFunctionCallArguments(updated); changed {
		updated = normalized
	}
	return updated
}

func normalizeOpenAIResponsesFunctionCallArguments(data []byte) ([]byte, bool) {
	if len(bytes.TrimSpace(data)) == 0 || !bytes.Contains(data, []byte(`"arguments"`)) {
		return data, false
	}
	if !gjson.ValidBytes(data) {
		return data, false
	}

	updated := data
	changed := false
	setDedupedArgument := func(path string) {
		arg := gjson.GetBytes(updated, path)
		if !arg.Exists() || arg.Type != gjson.String {
			return
		}
		deduped, ok := dedupeRepeatedJSONArgumentString(arg.Str)
		if !ok {
			return
		}
		next, err := sjson.SetBytes(updated, path, deduped)
		if err != nil {
			return
		}
		updated = next
		changed = true
	}

	eventType := strings.TrimSpace(gjson.GetBytes(updated, "type").String())
	if eventType == "response.function_call_arguments.done" {
		setDedupedArgument("arguments")
	}
	if itemType := strings.TrimSpace(gjson.GetBytes(updated, "item.type").String()); isResponsesFunctionCallItemType(itemType) {
		setDedupedArgument("item.arguments")
	}
	dedupeResponsesFunctionCallOutputArguments(updated, "response.output", setDedupedArgument)
	dedupeResponsesFunctionCallOutputArguments(updated, "output", setDedupedArgument)

	return updated, changed
}

func dedupeResponsesFunctionCallOutputArguments(data []byte, outputPath string, setDedupedArgument func(string)) {
	output := gjson.GetBytes(data, outputPath)
	if !output.Exists() || !output.IsArray() {
		return
	}
	for i, item := range output.Array() {
		if !isResponsesFunctionCallItemType(strings.TrimSpace(item.Get("type").String())) {
			continue
		}
		setDedupedArgument(outputPath + "." + strconv.Itoa(i) + ".arguments")
	}
}

func isResponsesFunctionCallItemType(itemType string) bool {
	return itemType == "function_call" || itemType == "custom_tool_call"
}

func dedupeRepeatedJSONArgumentString(arguments string) (string, bool) {
	if len(arguments) == 0 || len(arguments)%2 != 0 {
		return "", false
	}
	halfLen := len(arguments) / 2
	first := arguments[:halfLen]
	if first != arguments[halfLen:] {
		return "", false
	}
	trimmed := strings.TrimSpace(first)
	if trimmed == "" || (!strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[")) {
		return "", false
	}
	if !json.Valid([]byte(first)) {
		return "", false
	}
	return first, true
}

func (s *OpenAIGatewayService) parseSSEUsage(data string, usage *OpenAIUsage) {
	s.parseSSEUsageBytes([]byte(data), usage)
}

func (s *OpenAIGatewayService) parseSSEUsageBytes(data []byte, usage *OpenAIUsage) {
	s.parseSSEUsageBytesWithType(data, "", usage)
}

// parseSSEUsageBytesWithType applies the per-turn usage rules while allowing a
// caller's SSE `event:` field to classify frames whose payload omits "type".
// A terminal usage carrying any billed tokens is authoritative as a whole; an
// all-zero terminal never erases a non-zero progressive observation.
func (s *OpenAIGatewayService) parseSSEUsageBytesWithType(data []byte, eventType string, usage *OpenAIUsage) {
	if usage == nil || len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		return
	}
	// Most deltas carry no usage. A Unicode escape can spell part of a
	// usage key, so leave those frames to the normal JSON parser.
	if !bytes.Contains(data, []byte(`"usage"`)) && !bytes.Contains(data, []byte(`\u`)) {
		return
	}
	parsedUsage, ok := extractOpenAIUsageFromJSONBytes(data)
	if !ok {
		return
	}
	if openAIStreamEventTypeIsTerminal(effectiveOpenAISSEEventType(data, eventType)) {
		if !openAIUsageHasTokens(&parsedUsage) && openAIUsageHasTokens(usage) {
			// A zero terminal cannot wipe counters observed earlier in the turn.
			return
		}
		*usage = parsedUsage
		return
	}
	// Compatible upstreams may report usage before the terminal event.
	// Keep only positive fields as fallback; a billed terminal replaces them.
	mergeOpenAIUsageNonZero(usage, parsedUsage)
}

// mergeOpenAIUsageNonZero copies positive token fields from src into dst.
// Zero fields in src never clear fields already in dst.
func mergeOpenAIUsageNonZero(dst *OpenAIUsage, src OpenAIUsage) {
	if dst == nil {
		return
	}
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.ImageInputTokens > 0 {
		dst.ImageInputTokens = src.ImageInputTokens
	}
	if src.ImageCacheReadTokens > 0 {
		dst.ImageCacheReadTokens = src.ImageCacheReadTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
	if src.ImageOutputTokens > 0 {
		dst.ImageOutputTokens = src.ImageOutputTokens
	}
}

func openAIUsageHasTokens(usage *OpenAIUsage) bool {
	return usage != nil && (usage.InputTokens > 0 || usage.ImageInputTokens > 0 ||
		usage.OutputTokens > 0 || usage.CacheCreationInputTokens > 0 ||
		usage.CacheReadInputTokens > 0 || usage.ImageOutputTokens > 0)
}

const openAIMissingUsageLogInterval = time.Minute

type openAIMissingUsageLogSampler struct {
	total      atomic.Uint64
	suppressed atomic.Uint64
	lastLog    atomic.Int64
}

var openAIMissingUsageSampler openAIMissingUsageLogSampler

func (s *openAIMissingUsageLogSampler) sample(now time.Time) (logNow bool, total uint64, suppressed uint64) {
	total = s.total.Add(1)
	nowNanos := now.UnixNano()
	for {
		last := s.lastLog.Load()
		if last != 0 && nowNanos-last < int64(openAIMissingUsageLogInterval) {
			s.suppressed.Add(1)
			return false, total, 0
		}
		if s.lastLog.CompareAndSwap(last, nowNanos) {
			return true, total, s.suppressed.Swap(0)
		}
	}
}

// logOpenAISuccessMissingUsage samples successful responses whose usage stayed
// empty. A bounded rate keeps observability without flooding the log; the
// counters expose how many occurrences the sample suppressed.
func logOpenAISuccessMissingUsage(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, usage *OpenAIUsage, terminalEvent string, clientDisconnected bool) {
	if resp == nil || resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices || openAIUsageHasTokens(usage) {
		return
	}
	terminalEvent = strings.TrimSpace(terminalEvent)
	if terminalEvent != "response.completed" && terminalEvent != "response.done" && terminalEvent != "[DONE]" && terminalEvent != "json" {
		return
	}
	logNow, total, suppressed := openAIMissingUsageSampler.sample(time.Now())
	if !logNow {
		return
	}
	accountID := int64(0)
	accountType := ""
	if account != nil {
		accountID = account.ID
		accountType = string(account.Type)
	}
	inboundEndpoint := ""
	if c != nil && c.Request != nil && c.Request.URL != nil {
		inboundEndpoint = c.Request.URL.Path
	}
	logger.FromContext(ctx).With(
		zap.String("component", "service.openai_gateway"),
		zap.Int64("account_id", accountID),
		zap.String("account_type", accountType),
		zap.String("inbound_endpoint", inboundEndpoint),
		zap.String("upstream_request_id", summarizeHeaderValueForLog(strings.TrimSpace(resp.Header.Get("x-request-id")))),
		zap.Int("upstream_status_code", resp.StatusCode),
		zap.String("terminal_event", terminalEvent),
		zap.Bool("client_disconnected", clientDisconnected),
		zap.Uint64("missing_usage_total", total),
		zap.Uint64("suppressed_since_last", suppressed),
	).Warn("openai_usage.success_missing_usage")
}

func extractOpenAIUsageFromJSONBytes(body []byte) (OpenAIUsage, bool) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return OpenAIUsage{}, false
	}
	usage, ok := openAIUsageFromGJSON(gjson.GetBytes(body, "usage"))
	if !ok {
		usage, ok = openAIUsageFromGJSON(gjson.GetBytes(body, "response.usage"))
	}
	if ok {
		usage.ResponseServiceTier = observeOpenAIResponseServiceTier(body)
	}
	return usage, ok
}

func ExtractOpenAIUsageFromJSONBytes(body []byte) (OpenAIUsage, bool) {
	return extractOpenAIUsageFromJSONBytes(body)
}

func openAIUsageFromGJSON(value gjson.Result) (OpenAIUsage, bool) {
	if !value.Exists() || !value.IsObject() {
		return OpenAIUsage{}, false
	}
	inputTokens := value.Get("input_tokens").Int()
	if inputTokens == 0 {
		inputTokens = value.Get("prompt_tokens").Int()
	}
	outputTokens := value.Get("output_tokens").Int()
	if outputTokens == 0 {
		outputTokens = value.Get("completion_tokens").Int()
	}
	reasoningTokens := value.Get("output_tokens_details.reasoning_tokens").Int()
	if reasoningTokens == 0 {
		reasoningTokens = value.Get("completion_tokens_details.reasoning_tokens").Int()
	}
	outputTokens = xai.IncludeIndependentReasoningTokens(inputTokens, outputTokens, value.Get("total_tokens").Int(), reasoningTokens)
	cacheReadTokens := value.Get("input_tokens_details.cached_tokens").Int()
	if cacheReadTokens == 0 {
		cacheReadTokens = value.Get("prompt_tokens_details.cached_tokens").Int()
	}
	if cacheReadTokens == 0 {
		cacheReadTokens = value.Get("cache_read_input_tokens").Int()
	}
	if cacheReadTokens == 0 {
		cacheReadTokens = value.Get("cache_read_tokens").Int()
	}
	cacheCreationTokens := value.Get("cache_creation_input_tokens").Int()
	if cacheCreationTokens == 0 {
		cacheCreationTokens = value.Get("cache_creation_tokens").Int()
	}
	if cacheCreationTokens == 0 {
		cacheCreationTokens = value.Get("cache_write_tokens").Int()
	}
	if cacheCreationTokens == 0 {
		cacheCreationTokens = value.Get("input_tokens_details.cache_write_tokens").Int()
	}
	if cacheCreationTokens == 0 {
		cacheCreationTokens = value.Get("prompt_tokens_details.cache_write_tokens").Int()
	}
	imageOutputTokens := value.Get("output_tokens_details.image_tokens").Int()
	if imageOutputTokens == 0 {
		imageOutputTokens = value.Get("completion_tokens_details.image_tokens").Int()
	}
	// 图片输入 token（如 gpt-image-2 图片编辑、图文混合输入）在 input_tokens_details.image_tokens
	// 单独回传，用于图/文输入分价计费（上游 62d57c02d）。普通文本请求为 0，行为不变。
	imageInputTokens := value.Get("input_tokens_details.image_tokens").Int()
	if imageInputTokens <= 0 {
		imageInputTokens = value.Get("prompt_tokens_details.image_tokens").Int()
	}
	if imageInputTokens < 0 {
		imageInputTokens = 0
	}
	return OpenAIUsage{
		InputTokens:              int(inputTokens),
		ImageInputTokens:         int(imageInputTokens),
		OutputTokens:             int(outputTokens),
		CacheCreationInputTokens: int(cacheCreationTokens),
		CacheReadInputTokens:     int(cacheReadTokens),
		ImageOutputTokens:        int(imageOutputTokens),
	}, true
}

func (s *OpenAIGatewayService) handleNonStreamingResponse(ctx context.Context, resp *http.Response, c *gin.Context, account *Account, originalModel, mappedModel string) (*openaiNonStreamingResult, error) {
	observeUpstreamResponseHeaders(c, resp.Header) // V03-T17：记下直接上游响应头，记账时解析 upstream_request_id
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	observeOpenAIResponseBody(c, body) // V03-R11 审计：只读观测

	// The body takes precedence over Content-Type. A valid JSON response
	// need not include usage, and an SSE response need not advertise SSE.
	if !gjson.ValidBytes(body) {
		if bodyHasSSEFraming(body) {
			return s.handleSSEToJSON(resp, c, body, originalModel, mappedModel, account)
		}
		if account == nil || account.Platform != PlatformOpenAI || openAIUnarySSEAlreadyCommitted(c) {
			return nil, fmt.Errorf("parse response: invalid json response")
		}
		// A 2xx protocol mismatch is not an account-health signal. Apply the
		// normal OpenAI protocol-error rule to sanitized evidence before retrying.
		// Unknown response formats may contain sensitive text; do not retain the
		// raw body in rule matching or error diagnostics.
		const message = "Upstream returned an invalid non-streaming response"
		requestID := strings.TrimSpace(resp.Header.Get("x-request-id"))
		payload := []byte(`{"error":{"type":"upstream_error","message":"` + message + `"}}`)
		if err := writeOpenAIResponseFailedRule(c, account, false, requestID, payload, writeChatCompletionsError); err != nil {
			return nil, err
		}
		return nil, s.newOpenAIStreamFailoverError(c, account, false, requestID, payload, message, resp.Header)
	}
	if account != nil && account.IsGrok() && isOpenAIResponsesCompactPath(c) {
		body, err = convertGrokResponseToOpenAICompact(body)
		if err != nil {
			return nil, fmt.Errorf("convert Grok compact response: %w", err)
		}
	}

	usageValue, _ := extractOpenAIUsageFromJSONBytes(body)
	usage := &usageValue
	logOpenAISuccessMissingUsage(ctx, c, account, resp, usage, "json", false)
	if tracker := grokSearchCounterFromContext(c); tracker != nil {
		tracker.observeOutput(gjson.ParseBytes(body))
	}

	// Replace model in response if needed
	if originalModel != mappedModel {
		body = s.replaceModelInResponseBody(body, mappedModel, originalModel)
	}
	body = normalizeOpenAICompactResponseBody(c, body)
	if codexImageGenerationExtensionEnabled(c) {
		body = normalizeCodexImageGenerationExtensionResponse(c, body)
	}
	body, err = restoreGrokResponsesClientToolPayload(c, body)
	if err != nil {
		return nil, fmt.Errorf("restore Grok Responses client tool response: %w", err)
	}
	body, err = restoreOpenAIResponsesClientToolPayload(c, body)
	if err != nil {
		return nil, fmt.Errorf("restore OpenAI Responses client tool response: %w", err)
	}
	body, err = restoreOpenAIResponsesNamespacePayload(c, body)
	if err != nil {
		return nil, fmt.Errorf("restore OpenAI namespace response: %w", err)
	}
	body = restoreCodexToolNamesFromContext(c, body)
	body = restoreOpenAIResponsesInstructionsEchoInResponse(c, body)
	body = ensureOpenAIResponseObjectCreatedAt(body)
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)

	contentType := "application/json"
	if s.cfg != nil && !s.cfg.Security.ResponseHeaders.Enabled {
		contentType = openAINonStreamingJSONContentType(resp.Header.Get("Content-Type"))
	}

	s.relayOpenAICodexTurnState(c, account, resp.Header)
	if !writeGrokStructuredSearch(c, resp.StatusCode, body) && !writeOpenAICompactSSEBridge(c, resp.StatusCode, body) {
		c.Writer.Header().Set("Content-Type", contentType)
		c.Data(resp.StatusCode, contentType, body)
	}

	return &openaiNonStreamingResult{
		OpenAIUsage:      usage,
		usage:            usage,
		responseID:       extractOpenAIResponseIDFromJSONBytes(body),
		imageCount:       countOpenAIResponseImageOutputsFromJSONBytes(body),
		imageOutputSizes: collectOpenAIResponseImageOutputSizesFromJSONBytes(body),
		billingPayload:   append([]byte(nil), body...),
	}, nil
}

func openAINonStreamingJSONContentType(upstreamType string) string {
	mediaType, _, err := mime.ParseMediaType(upstreamType)
	if err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")) {
		return upstreamType
	}
	return "application/json"
}

func isEventStreamResponse(header http.Header) bool {
	contentType := strings.ToLower(header.Get("Content-Type"))
	return strings.Contains(contentType, "text/event-stream")
}

func bodyHasSSEFraming(body []byte) bool {
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("data:")) || bytes.HasPrefix(line, []byte("event:")) {
			return true
		}
	}
	return false
}

func (s *OpenAIGatewayService) handleSSEToJSON(resp *http.Response, c *gin.Context, body []byte, originalModel, mappedModel string, accounts ...*Account) (*openaiNonStreamingResult, error) {
	if openAIUnarySSEAlreadyCommitted(c) {
		return nil, fmt.Errorf("cannot convert OpenAI SSE after response commitment")
	}
	bodyText, terminal := inspectOpenAIUnarySSE(string(body))
	if terminal.kind == "response.failed" || terminal.kind == "error" {
		return nil, s.handleOpenAIUnarySSETerminalFailure(c, resp, firstOpenAIResponseAccount(accounts), false, terminal, mappedModel)
	}
	grokSearchCounterFromContext(c).observeSSE(bodyText)
	finalResponse := terminal.response
	ok := finalResponse != nil
	usage := &OpenAIUsage{}
	if ok {
		if parsedUsage, parsed := extractOpenAIUsageFromJSONBytes(finalResponse); parsed {
			*usage = parsedUsage
		} else {
			usage = s.parseSSEUsageFromBody(bodyText)
		}
		// When the terminal event has an empty output array, reconstruct
		// output from accumulated delta events so the client gets full content.
		// gjson Array() returns empty slice for null, missing, or empty arrays.
		if len(gjson.GetBytes(finalResponse, "output").Array()) == 0 {
			if outputJSON, reconstructed := reconstructResponseOutputFromSSE(bodyText); reconstructed {
				if patched, err := sjson.SetRawBytes(finalResponse, "output", outputJSON); err == nil {
					finalResponse = patched
				}
			}
		}
		finalResponse = supplementCompactionItemFromSSE(c, finalResponse, bodyText)
		body = finalResponse
		if originalModel != mappedModel {
			body = s.replaceModelInResponseBody(body, mappedModel, originalModel)
		}
		body = normalizeOpenAICompactResponseBody(c, body)
		// Correct tool calls in final response
		body = s.correctToolCallsInResponseBody(body)
		restoredBody, restoreErr := restoreGrokResponsesClientToolPayload(c, body)
		if restoreErr != nil {
			return nil, fmt.Errorf("restore Grok Responses client tool response: %w", restoreErr)
		}
		restoredBody, restoreErr = restoreOpenAIResponsesClientToolPayload(c, restoredBody)
		if restoreErr != nil {
			return nil, fmt.Errorf("restore OpenAI Responses client tool response: %w", restoreErr)
		}
		restoredBody, restoreErr = restoreOpenAIResponsesNamespacePayload(c, restoredBody)
		if restoreErr != nil {
			return nil, fmt.Errorf("restore OpenAI namespace response: %w", restoreErr)
		}
		restoredBody = restoreOpenAIResponsesInstructionsEchoInResponse(c, restoredBody)
		body = ensureOpenAIResponseObjectCreatedAt(restoredBody)
	} else {
		usage = s.parseSSEUsageFromBody(bodyText)
		if originalModel != mappedModel {
			bodyText = s.replaceModelInSSEBody(bodyText, mappedModel, originalModel)
		}
		bodyText = restoreOpenAIResponsesInstructionsEchoInSSEBody(c, bodyText)
		body = []byte(bodyText)
	}

	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	logKind := terminal.kind
	if logKind == "" && strings.Contains(bodyText, "[DONE]") {
		logKind = "[DONE]"
	}
	logOpenAISuccessMissingUsage(c.Request.Context(), c, firstOpenAIResponseAccount(accounts), resp, usage, logKind, false)

	contentType := "application/json; charset=utf-8"
	if !ok {
		contentType = "text/event-stream"
		if isEventStreamResponse(resp.Header) {
			contentType = resp.Header.Get("Content-Type")
		}
	}
	if codexImageGenerationExtensionEnabled(c) {
		body = normalizeCodexImageGenerationExtensionResponse(c, body)
	}
	s.relayOpenAICodexTurnState(c, firstOpenAIResponseAccount(accounts), resp.Header)
	if !writeGrokStructuredSearch(c, resp.StatusCode, body) && !writeOpenAICompactSSEBridge(c, resp.StatusCode, body) {
		c.Writer.Header().Set("Content-Type", contentType)
		c.Data(resp.StatusCode, contentType, body)
	}

	return &openaiNonStreamingResult{
		OpenAIUsage:      usage,
		usage:            usage,
		responseID:       extractOpenAIResponseIDFromJSONBytes(body),
		imageCount:       countOpenAIImageOutputsFromSSEBody(bodyText),
		imageOutputSizes: collectOpenAIImageOutputSizesFromSSEBody(bodyText),
		billingPayload:   append([]byte(nil), body...),
	}, nil
}

func extractOpenAISSEErrorMessage(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	for _, path := range []string{"response.error.message", "error.message", "message"} {
		if msg := strings.TrimSpace(gjson.GetBytes(payload, path).String()); msg != "" {
			return sanitizeUpstreamErrorMessage(msg)
		}
	}
	return sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(payload)))
}

func (s *OpenAIGatewayService) writeOpenAINonStreamingProtocolError(resp *http.Response, c *gin.Context, message string) error {
	message = sanitizeUpstreamErrorMessage(strings.TrimSpace(message))
	if message == "" {
		message = "Upstream returned an invalid non-streaming response"
	}
	setOpsUpstreamError(c, http.StatusBadGateway, message, "")
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writeOpenAIJSONResponse(c, http.StatusBadGateway, gin.H{
		"error": gin.H{
			"type":    "upstream_error",
			"message": message,
		},
	})
	return fmt.Errorf("non-streaming openai protocol error: %s", message)
}

func extractCodexFinalResponse(body string) ([]byte, bool) {
	var finalResponse []byte
	forEachOpenAISSEFrame(body, func(eventType string, data []byte) {
		if finalResponse != nil {
			return
		}
		if normalized, changed := normalizeCompletedImageGenerationStatus(data); changed {
			data = normalized
		}
		if eventType == "response.done" || eventType == "response.completed" {
			if response := gjson.GetBytes(data, "response"); response.Exists() && response.Type == gjson.JSON && response.Raw != "" {
				finalResponse = []byte(response.Raw)
			}
		}
	})
	if finalResponse != nil {
		return finalResponse, true
	}
	return nil, false
}

func responsesStreamEventMayContributeToOutput(eventType string) bool {
	switch eventType {
	case "response.output_text.delta",
		"response.output_item.added",
		"response.function_call_arguments.delta",
		"response.reasoning_summary_text.delta":
		return true
	default:
		return false
	}
}

func buildResponsesOutputJSON(acc *apicompat.BufferedResponseAccumulator, imageOutputs []json.RawMessage) ([]byte, bool) {
	if (acc == nil || !acc.HasContent()) && len(imageOutputs) == 0 {
		return nil, false
	}
	var output []json.RawMessage
	if acc != nil && acc.HasContent() {
		outputJSON, err := json.Marshal(acc.BuildOutput())
		if err == nil {
			_ = json.Unmarshal(outputJSON, &output)
		}
	}
	output = append(output, imageOutputs...)
	if len(output) == 0 {
		return nil, false
	}

	outputJSON, err := json.Marshal(output)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

// reconstructResponseOutputFromSSE scans raw SSE body text for delta events and
// returns a JSON-encoded output array reconstructed from accumulated deltas.
// Returns (nil, false) if no content was found in deltas.
func reconstructResponseOutputFromSSE(bodyText string) ([]byte, bool) {
	if outputJSON, ok := collectRawResponsesOutputItemsFromSSE(bodyText); ok {
		return outputJSON, true
	}
	acc := apicompat.NewBufferedResponseAccumulator()
	imageOutputs := make([]json.RawMessage, 0, 1)
	seenImages := make(map[string]struct{})
	forEachOpenAISSEFrame(bodyText, func(eventType string, data []byte) {
		data = []byte(openAICompatPayloadWithEventType(string(data), eventType))
		if imageOutput, ok := extractImageGenerationOutputFromSSEData(data, seenImages); ok {
			imageOutputs = append(imageOutputs, imageOutput)
		}
		if responsesStreamEventMayContributeToOutput(eventType) {
			var event apicompat.ResponsesStreamEvent
			if err := json.Unmarshal(data, &event); err == nil {
				acc.ProcessEvent(&event)
			}
		}
	})
	if !acc.HasContent() && len(imageOutputs) == 0 {
		return nil, false
	}

	var output []json.RawMessage
	if acc.HasContent() {
		outputJSON, err := json.Marshal(acc.BuildOutput())
		if err == nil {
			_ = json.Unmarshal(outputJSON, &output)
		}
	}
	output = append(output, imageOutputs...)
	if len(output) == 0 {
		return nil, false
	}

	outputJSON, err := json.Marshal(output)
	if err != nil {
		return nil, false
	}
	return outputJSON, true
}

func extractImageGenerationOutputFromSSEData(data []byte, seen map[string]struct{}) (json.RawMessage, bool) {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return nil, false
	}
	if gjson.GetBytes(data, "type").String() != "response.output_item.done" {
		return nil, false
	}
	item := gjson.GetBytes(data, "item")
	if !item.Exists() || !item.IsObject() || item.Get("type").String() != "image_generation_call" {
		return nil, false
	}
	if strings.TrimSpace(item.Get("result").String()) == "" {
		return nil, false
	}
	key := strings.TrimSpace(item.Get("id").String())
	if key == "" {
		key = strings.TrimSpace(item.Get("output_format").String()) + "|" + strings.TrimSpace(item.Get("result").String())
	}
	if key != "" && seen != nil {
		if _, exists := seen[key]; exists {
			return nil, false
		}
		seen[key] = struct{}{}
	}
	return json.RawMessage(item.Raw), true
}

func codexImageGenerationExtensionEnabled(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, exists := c.Get(OpenAICodexImageGenerationExtensionContextKey)
	if !exists {
		return false
	}
	enabled, _ := value.(bool)
	return enabled
}

// CodexImageGenerationToolCalled reports whether the upstream orchestrator
// selected imagegen for this request. A false result means the intent-aware
// orchestration completed as an ordinary text turn.
func CodexImageGenerationToolCalled(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, exists := c.Get(OpenAICodexImageGenerationToolCalledContextKey)
	if !exists {
		return false
	}
	called, _ := value.(bool)
	return called
}

func markCodexImageGenerationToolCall(c *gin.Context, data []byte) {
	if c == nil || CodexImageGenerationToolCalled(c) || !hasCodexImageGenerationFunctionCall(data) {
		return
	}
	c.Set(OpenAICodexImageGenerationToolCalledContextKey, true)
}

func hasCodexImageGenerationFunctionCall(data []byte) bool {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return false
	}
	isImagegen := func(item gjson.Result) bool {
		if !item.Exists() || !item.IsObject() || strings.TrimSpace(item.Get("type").String()) != "function_call" {
			return false
		}
		name := strings.TrimSpace(item.Get("name").String())
		return name == codexImageGenToolName || name == codexImageGenNamespace+"__"+codexImageGenToolName
	}
	containsImagegen := func(items gjson.Result) bool {
		for _, item := range items.Array() {
			if isImagegen(item) {
				return true
			}
		}
		return false
	}

	eventType := strings.TrimSpace(gjson.GetBytes(data, "type").String())
	switch eventType {
	case "response.output_item.added", "response.output_item.done":
		return isImagegen(gjson.GetBytes(data, "item"))
	case "response.completed", "response.done":
		return containsImagegen(gjson.GetBytes(data, "response.output"))
	default:
		return containsImagegen(gjson.GetBytes(data, "output"))
	}
}

func normalizeCodexImageGenerationExtensionResponse(c *gin.Context, data []byte) []byte {
	if !codexImageGenerationExtensionEnabled(c) {
		return data
	}
	markCodexImageGenerationToolCall(c, data)
	normalized, _ := normalizeCodexImageGenerationFunctionCallNamespace(data)
	return normalized
}

// normalizeCodexImageGenerationFunctionCallNamespace restores the namespace
// some OpenAI-compatible upstreams omit from imagegen function calls and removes
// argument shapes rejected by the current Codex image extension. The generation
// form omits both image selectors; edit calls provide exactly one selector.
func normalizeCodexImageGenerationFunctionCallNamespace(data []byte) ([]byte, bool) {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return data, false
	}

	normalized := data
	changed := false
	setNamespace := func(path string, item gjson.Result) {
		name := strings.TrimSpace(item.Get("name").String())
		if strings.TrimSpace(item.Get("type").String()) != "function_call" ||
			(name != codexImageGenToolName && name != codexImageGenNamespace+"__"+codexImageGenToolName) {
			return
		}
		if name != codexImageGenToolName {
			next, err := sjson.SetBytes(normalized, path+".name", codexImageGenToolName)
			if err != nil {
				return
			}
			normalized = next
			changed = true
		}
		if strings.TrimSpace(item.Get("namespace").String()) == "" {
			next, err := sjson.SetBytes(normalized, path+".namespace", codexImageGenNamespace)
			if err != nil {
				return
			}
			normalized = next
			changed = true
		}
		arguments := strings.TrimSpace(item.Get("arguments").String())
		if arguments == "" || !gjson.Valid(arguments) {
			return
		}
		normalizedArguments, argumentsChanged := normalizeCodexImageGenerationArguments(arguments)
		if !argumentsChanged {
			return
		}
		next, err := sjson.SetBytes(normalized, path+".arguments", normalizedArguments)
		if err != nil {
			return
		}
		normalized = next
		changed = true
	}

	eventType := strings.TrimSpace(gjson.GetBytes(data, "type").String())
	switch eventType {
	case "response.output_item.added", "response.output_item.done":
		setNamespace("item", gjson.GetBytes(data, "item"))
	case "response.completed", "response.done":
		for index, item := range gjson.GetBytes(data, "response.output").Array() {
			setNamespace(fmt.Sprintf("response.output.%d", index), item)
		}
	default:
		for index, item := range gjson.GetBytes(data, "output").Array() {
			setNamespace(fmt.Sprintf("output.%d", index), item)
		}
	}
	return normalized, changed
}

func normalizeCodexImageGenerationArguments(arguments string) (string, bool) {
	normalized := arguments
	changed := false

	paths := gjson.Get(normalized, "referenced_image_paths")
	if paths.Exists() && paths.IsArray() {
		values := paths.Array()
		if len(values) == 0 {
			next, err := sjson.Delete(normalized, "referenced_image_paths")
			if err == nil {
				normalized = next
				changed = true
			}
		} else {
			if len(values) > 5 {
				trimmed := make([]string, 0, 5)
				for _, value := range values[:5] {
					trimmed = append(trimmed, value.String())
				}
				next, err := sjson.Set(normalized, "referenced_image_paths", trimmed)
				if err == nil {
					normalized = next
					changed = true
				}
			}
			if gjson.Get(normalized, "num_last_images_to_include").Exists() {
				next, err := sjson.Delete(normalized, "num_last_images_to_include")
				if err == nil {
					normalized = next
					changed = true
				}
			}
		}
	}

	count := gjson.Get(normalized, "num_last_images_to_include")
	if !count.Exists() {
		return normalized, changed
	}
	if count.Type != gjson.Number || count.Float() != float64(count.Int()) || count.Int() <= 0 {
		next, err := sjson.Delete(normalized, "num_last_images_to_include")
		if err == nil {
			normalized = next
			changed = true
		}
		return normalized, changed
	}
	if count.Int() > 5 {
		next, err := sjson.Set(normalized, "num_last_images_to_include", 5)
		if err == nil {
			normalized = next
			changed = true
		}
	}
	return normalized, changed
}

// normalizeCompletedImageGenerationSSEData fixes upstream terminal events that
// contain a final image result but still mark the image call as "generating".
// Codex treats the item status as authoritative when rendering the completed
// response, so terminal result-bearing image items must be "completed".
func normalizeCompletedImageGenerationStatus(data []byte) ([]byte, bool) {
	return normalizeCompletedImageGenerationSSEData(data)
}

func sanitizeOpenAIResponseFailedEventForClient(payload []byte, eventType string) ([]byte, bool) {
	if eventType != "response.failed" || len(payload) == 0 || !gjson.ValidBytes(payload) || !gjson.GetBytes(payload, "response").Exists() {
		return payload, false
	}
	updated := payload
	for _, path := range []string{
		"response.instructions", "response.output", "response.usage", "response.metadata",
		"response.reasoning", "response.tools", "response.tool_choice", "response.parallel_tool_calls",
		"response.text", "response.truncation", "response.max_output_tokens", "response.incomplete_details",
	} {
		next, err := sjson.DeleteBytes(updated, path)
		if err != nil {
			return payload, false
		}
		updated = next
	}
	return updated, !bytes.Equal(updated, payload)
}

func normalizeCompletedImageGenerationSSEData(data []byte) ([]byte, bool) {
	if len(data) == 0 || !gjson.ValidBytes(data) {
		return data, false
	}

	switch strings.TrimSpace(gjson.GetBytes(data, "type").String()) {
	case "response.output_item.done":
		item := gjson.GetBytes(data, "item")
		if item.Get("type").String() != "image_generation_call" ||
			strings.TrimSpace(item.Get("result").String()) == "" ||
			item.Get("status").String() == "completed" {
			return data, false
		}
		normalized, err := sjson.SetBytes(data, "item.status", "completed")
		if err != nil {
			return data, false
		}
		return normalized, true

	case "response.completed", "response.done":
		output := gjson.GetBytes(data, "response.output")
		if !output.IsArray() {
			return data, false
		}
		normalized := data
		changed := false
		for index, item := range output.Array() {
			if item.Get("type").String() != "image_generation_call" ||
				strings.TrimSpace(item.Get("result").String()) == "" ||
				item.Get("status").String() == "completed" {
				continue
			}
			next, err := sjson.SetBytes(normalized, fmt.Sprintf("response.output.%d.status", index), "completed")
			if err != nil {
				continue
			}
			normalized = next
			changed = true
		}
		return normalized, changed

	default:
		return data, false
	}
}

func (s *OpenAIGatewayService) parseSSEUsageFromBody(body string) *OpenAIUsage {
	usage := &OpenAIUsage{}
	forEachOpenAISSEFrame(body, func(eventType string, data []byte) {
		s.parseSSEUsageBytesWithType(data, eventType, usage)
	})
	return usage
}

func (s *OpenAIGatewayService) replaceModelInSSEBody(body, fromModel, toModel string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if _, ok := extractOpenAISSEDataLine(line); !ok {
			continue
		}
		lines[i] = s.replaceModelInSSELine(line, fromModel, toModel)
	}
	return strings.Join(lines, "\n")
}

func (s *OpenAIGatewayService) validateUpstreamBaseURL(raw string) (string, error) {
	if s.cfg != nil && !s.cfg.Security.URLAllowlist.Enabled {
		normalized, err := urlvalidator.ValidateURLFormat(raw, s.cfg.Security.URLAllowlist.AllowInsecureHTTP)
		if err != nil {
			return "", fmt.Errorf("invalid base_url: %w", err)
		}
		return normalized, nil
	}
	normalized, err := urlvalidator.ValidateHTTPSURL(raw, urlvalidator.ValidationOptions{
		AllowedHosts:     s.cfg.Security.URLAllowlist.UpstreamHosts,
		RequireAllowlist: true,
		AllowPrivate:     s.cfg.Security.URLAllowlist.AllowPrivateHosts,
	})
	if err != nil {
		return "", fmt.Errorf("invalid base_url: %w", err)
	}
	return normalized, nil
}

// buildOpenAIResponsesURL 组装 OpenAI Responses 端点。
// - base 以 /v1 结尾：追加 /responses
// - base 以其他版本段结尾（如 /v4）：追加 /responses
// - base 已是 /responses：原样返回
// - 其他情况：追加 /v1/responses
func buildOpenAIResponsesURL(base string) string {
	return buildOpenAIEndpointURL(base, "/v1/responses")
}

// buildOpenAIResponsesURLForPlatform 组装按平台区分的 Responses 端点。
// 若 provider profile 声明了 ResponsesPath（如 DeepSeek 为 /responses），按该路径拼接；
// 其余平台沿用 buildOpenAIResponsesURL。
func buildOpenAIResponsesURLForPlatform(platform, base string) string {
	if profile := LookupProviderProfile(platform); profile != nil && profile.ResponsesPath != "" {
		return buildOpenAIEndpointURL(base, profile.ResponsesPath)
	}
	return buildOpenAIResponsesURL(base)
}
func isOpenAIHTTPInvalidEncryptedContent(status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	switch extractUpstreamErrorCode(body) {
	case "invalid_encrypted_content":
		return true
	case "thinking_signature_invalid":
		msg := extractUpstreamErrorMessage(body)
		return strings.Contains(msg, "The encrypted content") &&
			strings.Contains(msg, "could not be verified") &&
			strings.Contains(msg, "could not be decrypted or parsed")
	default:
		return false
	}
}

func trimOpenAIEncryptedReasoningItems(reqBody map[string]any) bool {
	if len(reqBody) == 0 {
		return false
	}

	inputValue, has := reqBody["input"]
	if !has {
		return false
	}

	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := sanitizeEncryptedReasoningInputItem(item)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			filtered = append(filtered, nextItem)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case []map[string]any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := sanitizeEncryptedReasoningInputItem(item)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			nextMap, ok := nextItem.(map[string]any)
			if !ok {
				filtered = append(filtered, item)
				continue
			}
			filtered = append(filtered, nextMap)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case map[string]any:
		nextItem, changed, keep := sanitizeEncryptedReasoningInputItem(input)
		if !changed {
			return false
		}
		if !keep {
			delete(reqBody, "input")
			return true
		}
		nextMap, ok := nextItem.(map[string]any)
		if !ok {
			return false
		}
		reqBody["input"] = nextMap
		return true
	default:
		return false
	}
}

func sanitizeEncryptedReasoningInputItem(item any) (next any, changed bool, keep bool) {
	inputItem, ok := item.(map[string]any)
	if !ok {
		return item, false, true
	}

	itemType, _ := inputItem["type"].(string)
	switch strings.TrimSpace(itemType) {
	case "compaction", "compaction_summary":
		if _, encrypted := inputItem["encrypted_content"]; encrypted {
			return nil, true, false
		}
		return item, false, true
	case "reasoning":
	default:
		return item, false, true
	}

	_, hasEncryptedContent := inputItem["encrypted_content"]
	if !hasEncryptedContent {
		return item, false, true
	}

	delete(inputItem, "encrypted_content")
	if len(inputItem) == 1 {
		return nil, true, false
	}
	return inputItem, true, true
}

// SanitizeOpenAICrossModeFailoverReasoning derives a failover attempt body from
// the canonical request body by dropping provider-specific encrypted reasoning
// input items in full (encrypted_content plus the coupled id/summary shape).
//
// This is the proactive counterpart to the reactive same-account
// invalid_encrypted_content recovery in Forward: when a failover switches from an
// OpenAI passthrough account (which forwards upstream-native encrypted reasoning,
// e.g. Kiro) to a non-passthrough account (e.g. Bedrock Mantle) that rejects the
// provider-specific reasoning IDs/shape, the whole reasoning item must go before
// the request reaches the new upstream. Unlike trimOpenAIEncryptedReasoningItems,
// which only strips the encrypted_content / null-content fields while preserving
// the reasoning item's id and summary, this drops the entire item.
//
// The input slice is treated as immutable and is never mutated; a distinct slice
// is returned only when changed is true.
func SanitizeOpenAICrossModeFailoverReasoning(body []byte) (sanitized []byte, changed bool, err error) {
	if len(body) == 0 {
		return body, false, nil
	}
	if !gjson.GetBytes(body, "input").Exists() {
		return body, false, nil
	}
	var decoded map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return body, false, fmt.Errorf("decode cross-mode failover body: %w", err)
	}
	if !dropOpenAIEncryptedReasoningInputItems(decoded) {
		return body, false, nil
	}
	out, marshalErr := marshalOpenAIUpstreamJSON(decoded)
	if marshalErr != nil {
		return body, false, fmt.Errorf("serialize cross-mode failover body: %w", marshalErr)
	}
	return out, true, nil
}

// dropOpenAIEncryptedReasoningInputItems removes reasoning input items that carry
// provider-specific encrypted_content in full, including their coupled id and
// summary, and reports whether anything changed. Contrast with
// trimOpenAIEncryptedReasoningItems, which only strips fields while keeping the
// reasoning item skeleton.
func dropOpenAIEncryptedReasoningInputItems(reqBody map[string]any) bool {
	if len(reqBody) == 0 {
		return false
	}
	inputValue, has := reqBody["input"]
	if !has {
		return false
	}
	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			if isOpenAIEncryptedReasoningInputItem(item) {
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case []map[string]any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			if isOpenAIEncryptedReasoningInputItem(item) {
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case map[string]any:
		if isOpenAIEncryptedReasoningInputItem(input) {
			delete(reqBody, "input")
			return true
		}
		return false
	default:
		return false
	}
}

func isOpenAIEncryptedReasoningInputItem(item any) bool {
	inputItem, ok := item.(map[string]any)
	if !ok {
		return false
	}
	if itemType, _ := inputItem["type"].(string); strings.TrimSpace(itemType) != "reasoning" {
		return false
	}
	_, has := inputItem["encrypted_content"]
	return has
}

func normalizeOpenAICompactResponseBody(c *gin.Context, body []byte) []byte {
	if !isOpenAIResponsesCompactPath(c) || len(body) == 0 || !gjson.ValidBytes(body) {
		return body
	}
	value := gjson.ParseBytes(body)
	if !value.IsObject() {
		return body
	}

	patched := body
	if !gjson.GetBytes(patched, "object").Exists() {
		if next, err := sjson.SetBytes(patched, "object", "response"); err == nil {
			patched = next
		}
	}
	if !gjson.GetBytes(patched, "status").Exists() {
		if next, err := sjson.SetBytes(patched, "status", "completed"); err == nil {
			patched = next
		}
	}
	if !gjson.GetBytes(patched, "output").Exists() {
		if next, err := sjson.SetRawBytes(patched, "output", []byte("[]")); err == nil {
			patched = next
		}
	}
	return patched
}

func IsOpenAIResponsesCompactPathForTest(c *gin.Context) bool {
	return isOpenAIResponsesCompactPath(c)
}

func OpenAICompactSessionSeedKeyForTest() string {
	return openAICompactSessionSeedKey
}

func NormalizeOpenAICompactRequestBodyForTest(body []byte) ([]byte, bool, error) {
	return normalizeOpenAICompactRequestBody(body)
}

func isOpenAIResponsesCompactPath(c *gin.Context) bool {
	suffix := strings.TrimSpace(openAIResponsesRequestPathSuffix(c))
	return suffix == "/compact" || strings.HasPrefix(suffix, "/compact/")
}

// isOpenAIResponsesRequestPath scopes Responses-only compatibility headers to
// the Responses endpoint. Image endpoints share the ChatGPT OAuth upstream but
// must retain their own OpenAI-Beta header semantics.
func isOpenAIResponsesRequestPath(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	normalizedPath := strings.TrimRight(strings.TrimSpace(c.Request.URL.Path), "/")
	if normalizedPath == "" {
		return false
	}
	idx := strings.LastIndex(normalizedPath, "/responses")
	if idx < 0 {
		return false
	}
	remainder := normalizedPath[idx+len("/responses"):]
	return remainder == "" || strings.HasPrefix(remainder, "/")
}

func normalizeOpenAICompactRequestBody(body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}

	normalized := []byte(`{}`)
	// Keep the current Codex /compact schema while still dropping request-scoped
	// fields such as prompt_cache_key, store, and stream.
	for _, field := range []string{
		"model",
		"input",
		"instructions",
		"tools",
		"parallel_tool_calls",
		"reasoning",
		"text",
		"previous_response_id",
	} {
		value := gjson.GetBytes(body, field)
		if !value.Exists() {
			continue
		}
		next, err := sjson.SetRawBytes(normalized, field, []byte(value.Raw))
		if err != nil {
			return body, false, fmt.Errorf("normalize compact body %s: %w", field, err)
		}
		normalized = next
	}

	if bytes.Equal(bytes.TrimSpace(body), bytes.TrimSpace(normalized)) {
		return body, false, nil
	}
	return normalized, true, nil
}

// normalizeOpenAICodexCompactReasoningEffortForAccount narrows the max→xhigh
// downgrade to OpenAI OAuth /responses/compact requests only. API-key compact
// requests, ordinary Responses requests, and other platforms (including Grok
// OAuth) keep the requested value untouched.
func normalizeOpenAICodexCompactReasoningEffortForAccount(c *gin.Context, account *Account, body []byte) ([]byte, bool, error) {
	if account == nil || !account.IsOpenAIOAuthLike() || !isOpenAIResponsesCompactPath(c) {
		return body, false, nil
	}

	requestedModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	effectiveModel := account.GetMappedModel(requestedModel)
	return normalizeOpenAICodexCompactReasoningEffort(body, effectiveModel)
}

func normalizeOpenAICodexCompactReasoningEffort(body []byte, effectiveModel string) ([]byte, bool, error) {
	if !isOpenAIGPT56Model(effectiveModel) ||
		!strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String()), "max") {
		return body, false, nil
	}

	// Codex Ultra 在客户端编排层会下发 max；ChatGPT compact 端点目前只接受
	// xhigh。这里只降级 OpenAI OAuth 的 GPT-5.6 compact 子请求，普通 Responses、
	// API Key 请求和其他平台的 OAuth 请求保留 max。
	normalized, err := sjson.SetBytes(body, "reasoning.effort", "xhigh")
	if err != nil {
		return body, false, fmt.Errorf("normalize codex compact reasoning effort: %w", err)
	}
	return normalized, true, nil
}

func resolveOpenAICompactSessionID(c *gin.Context) string {
	if c != nil {
		if sessionID := strings.TrimSpace(c.GetHeader("session_id")); sessionID != "" {
			return sessionID
		}
		if conversationID := strings.TrimSpace(c.GetHeader("conversation_id")); conversationID != "" {
			return conversationID
		}
		if seed, ok := c.Get(openAICompactSessionSeedKey); ok {
			if seedStr, ok := seed.(string); ok && strings.TrimSpace(seedStr) != "" {
				return strings.TrimSpace(seedStr)
			}
		}
	}
	return uuid.NewString()
}

// openAIResponsesRequestPathSuffix 返回可拼接到上游 /responses URL 后面的子路径。
// 不可转发的子路径返回空串（退化为裸 /responses）；真正的拒绝由入口守卫
// IsForwardableOpenAIResponsesRequestPath 负责。这样即便将来新增路由漏挂守卫，
// 拼进上游 URL 的也只会是合规片段。
func openAIResponsesRequestPathSuffix(c *gin.Context) string {
	suffix, ok := sanitizedUpstreamPathSuffix(rawOpenAIResponsesRequestPathSuffix(c))
	if !ok {
		return ""
	}
	return suffix
}

// IsOpenAIResponsesInputTokensRequestPath reports whether the request targets
// the native Responses input-token counting endpoint.
func IsOpenAIResponsesInputTokensRequestPath(c *gin.Context) bool {
	return openAIResponsesRequestPathSuffix(c) == "/input_tokens"
}

// IsForwardableOpenAIResponsesRequestPath 判断入站请求携带的 /responses 子路径
// 是否可以安全转发。路由层用它在鉴权后、调度前直接拒绝畸形子路径。
//
// 除了实际转发的后缀（最后一个 /responses 之后），还要校验路由通配符匹配到的
// 整段子路径：否则 /responses/%2e%2e/responses/compact 这类请求，不合规片段
// 藏在后一个 /responses 之前，会躲过校验进入调度。
func IsForwardableOpenAIResponsesRequestPath(c *gin.Context) bool {
	if _, ok := sanitizedUpstreamPathSuffix(rawOpenAIResponsesRequestPathSuffix(c)); !ok {
		return false
	}
	if c == nil {
		return true
	}
	if subpath := c.Param("subpath"); subpath != "" && subpath != "/" {
		if _, ok := sanitizedUpstreamPathSuffix(strings.TrimRight(subpath, "/")); !ok {
			return false
		}
	}
	return true
}

// rawOpenAIResponsesRequestPathSuffix 仅做提取，不做任何安全判断。
func rawOpenAIResponsesRequestPathSuffix(c *gin.Context) string {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return ""
	}
	normalizedPath := strings.TrimRight(strings.TrimSpace(c.Request.URL.Path), "/")
	if normalizedPath == "" {
		return ""
	}
	idx := strings.LastIndex(normalizedPath, "/responses")
	if idx < 0 {
		return ""
	}
	suffix := normalizedPath[idx+len("/responses"):]
	if suffix == "" || suffix == "/" {
		return ""
	}
	if !strings.HasPrefix(suffix, "/") {
		return ""
	}
	return suffix
}

func appendOpenAIResponsesRequestPathSuffix(baseURL, suffix string) string {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	// 兜底：调用方漏了校验时，这里也不会把不合规的片段拼进上游 URL。
	trimmedSuffix, ok := sanitizedUpstreamPathSuffix(suffix)
	if !ok || trimmedBase == "" || trimmedSuffix == "" {
		return trimmedBase
	}
	return trimmedBase + trimmedSuffix
}

func (s *OpenAIGatewayService) replaceModelInResponseBody(body []byte, fromModel, toModel string) []byte {
	// A mapped request must retain its public name even when upstream uses an alias.
	if fromModel == "" || toModel == "" || fromModel == toModel || !bytes.Contains(body, []byte(`"model"`)) || !gjson.ValidBytes(body) {
		return body
	}
	if m := gjson.GetBytes(body, "model"); m.Type == gjson.String && m.Str != toModel {
		newBody, err := sjson.SetBytes(body, "model", toModel)
		if err != nil {
			return body
		}
		return newBody
	}
	return body
}

// OpenAIRecordUsageInput input for recording usage
type OpenAIRecordUsageInput struct {
	Result                 *OpenAIForwardResult
	APIKey                 *APIKey
	User                   *User
	Account                *Account
	Subscription           *UserSubscription
	InboundEndpoint        string
	UpstreamEndpoint       string
	UserAgent              string // 请求的 User-Agent
	IPAddress              string // 请求的客户端 IP 地址
	SessionID              string // V03-R11：客户端显式会话标识请求头，仅用于审计关联，不含粘性哈希
	RequestPayloadHash     string
	APIKeyService          APIKeyQuotaUpdater
	UpstreamCostMultiplier *decimal.Decimal // 账号选中时的上游采购倍率快照
	UpstreamAttempts       []UsageUpstreamAttempt
	// StandaloneSearchQuote pins the fixed charge used for admission.
	StandaloneSearchQuote *GrokSearchQuote
	// AlphaSearchQuote 固定 alpha/search 网页搜索的倍率与单次金额；非空时结算使用该倍率，
	// 且 Result.WebSearchCalls 必须与报价次数一致。
	AlphaSearchQuote *AlphaSearchQuote
	// CyberBlocked 为 true 时把该用量行标记为 cyber（request_type=cyber），计费逻辑不变。
	CyberBlocked bool
	// RequestedPublicModel preserves a composite alias in usage_logs.RequestedModel.
	RequestedPublicModel string
	// NativeCompactionV2 is an orthogonal semantic flag captured by the Responses
	// handler from stream=true + compaction_trigger. It never stores the request
	// payload and does not replace the transport request type.
	NativeCompactionV2    bool
	grokVideoSettlementID string // minted only from a verified durable task
	ChannelUsageFields
}

// RecordUsage records usage and deducts balance
func (s *OpenAIGatewayService) RecordUsage(ctx context.Context, input *OpenAIRecordUsageInput) error {
	if input == nil {
		return errors.New("openai usage input is nil")
	}
	result := input.Result
	if result == nil {
		return errors.New("openai usage result is nil")
	}
	if input.APIKey != nil && input.APIKey.Group != nil && input.APIKey.Group.Platform == PlatformComposite && input.Account != nil {
		ctx = withUsagePricingPlatform(ctx, input.Account.Platform)
	}
	if !result.RequestStartedAt.IsZero() {
		ctx = context.WithValue(ctx, channelPricingStartKey{}, result.RequestStartedAt)
	}
	s.rateLimitService.noteOllamaCloudUsageActivity(ctx, input.Account)
	if s.rateLimitService != nil && input.Account != nil && input.Account.Platform == PlatformOpenAI {
		s.rateLimitService.ResetOpenAI403Counter(ctx, input.Account.ID)
	}

	apiKey := input.APIKey
	user := input.User
	account := input.Account
	subscription := input.Subscription
	if !isGrokVideoUsageResult(result, nil) {
		ApplyOpenAIImageBillingResolution(result)
	}
	if result.UpstreamResponseServiceTier == "" {
		result.UpstreamResponseServiceTier = result.Usage.ResponseServiceTier
	}
	logServiceTierBillingDowngrade("service.openai_gateway", account, result.RequestID, ApplyOpenAIServiceTierBillingResolution(account, result))

	// 计算实际的新输入token（减去缓存读取的token）
	// 因为 input_tokens 包含了 cache_read_tokens，而缓存读取的token不应按输入价格计费
	actualInputTokens := result.Usage.InputTokens - result.Usage.CacheReadInputTokens
	if actualInputTokens < 0 {
		actualInputTokens = 0
	}

	// Calculate cost
	// 图片缓存命中 token 已包含在 image 输入内；非缓存图片输入要扣除图片缓存部分，
	// 再按 actualInputTokens（已扣缓存）封顶，避免图片输入超过非缓存总输入。
	imageCacheReadTokens := max(result.Usage.ImageCacheReadTokens, 0)
	imageInputNonCached := max(result.Usage.ImageInputTokens-imageCacheReadTokens, 0)
	imageInputNonCached = min(imageInputNonCached, actualInputTokens)
	tokens := UsageTokens{
		InputTokens:          actualInputTokens,
		ImageInputTokens:     imageInputNonCached,
		ImageCacheReadTokens: imageCacheReadTokens,
		OutputTokens:         result.Usage.OutputTokens,
		CacheCreationTokens:  result.Usage.CacheCreationInputTokens,
		CacheReadTokens:      result.Usage.CacheReadInputTokens,
		ImageOutputTokens:    result.Usage.ImageOutputTokens,
	}

	standaloneSearch := input.StandaloneSearchQuote != nil
	var multiplier float64
	if standaloneSearch {
		multiplier = input.StandaloneSearchQuote.multiplier
	} else if input.AlphaSearchQuote != nil {
		// 使用报价时固定的倍率结算；次数必须与显式 WebSearchCalls 一致，避免按报价计费却记录了不同次数。
		if result.WebSearchCalls != input.AlphaSearchQuote.count {
			return fmt.Errorf("alpha search quote count %d does not match web search calls %d", input.AlphaSearchQuote.count, result.WebSearchCalls)
		}
		multiplier = input.AlphaSearchQuote.multiplier
	} else {
		multiplier = s.usageRateMultiplier(ctx, apiKey, user.ID)
	}
	// 图片/视频/音频倍率基于不含高峰的基础倍率；高峰只乘入文本 token 倍率，且不作用于报价固定的搜索计费。
	baseMultiplier := multiplier
	imageMultiplier := resolveImageRateMultiplier(apiKey, multiplier)
	videoMultiplier := resolveVideoRateMultiplier(apiKey, multiplier)
	if !standaloneSearch && input.AlphaSearchQuote == nil {
		multiplier, _ = peakAwareMultipliers(apiKey, multiplier, time.Now())
	}

	var cost *CostBreakdown
	var err error
	billingModel := forwardResultBillingModel(result.Model, result.UpstreamModel)
	if result.BillingModel != "" {
		billingModel = strings.TrimSpace(result.BillingModel)
	}
	compositeUsage := apiKey != nil && apiKey.Group != nil && apiKey.Group.Platform == PlatformComposite
	if compositeUsage {
		billingModel = compositeBillingModel(ctx, input.RequestedPublicModel, input.ChannelMappedModel, result.UpstreamModel, result.BillingModel, result.Model)
	}
	skipChannelMappedBilling := s.shouldBillOpenAINonImageResultAsRequestedText(ctx, result, apiKey, input)
	if !compositeUsage && input.BillingModelSource == BillingModelSourceChannelMapped && input.ChannelMappedModel != "" && input.ChannelMappedModel != input.OriginalModel && !skipChannelMappedBilling {
		billingModel = input.ChannelMappedModel
	}
	if !compositeUsage && input.BillingModelSource == BillingModelSourceRequested && input.OriginalModel != "" {
		billingModel = input.OriginalModel
	}
	var billingModels []string
	if compositeUsage {
		billingModels = usageBillingModelCandidates(billingModel)
	} else if skipChannelMappedBilling {
		billingModels = usageBillingModelCandidates(
			input.OriginalModel,
			result.UpstreamModel,
			result.Model,
		)
	} else {
		billingModels = usageBillingModelCandidates(
			billingModel,
			result.BillingModel,
			input.ChannelMappedModel,
			input.OriginalModel,
			result.UpstreamModel,
			result.Model,
		)
	}
	hadBillingModels := len(billingModels) > 0
	billingModels = s.filterCNProviderBillingModelCandidates(ctx, account, apiKey, billingModels)
	if (account.IsCNProvider() || account.IsOpenCodeGo()) && isClaudeModelName(billingModel) && !s.hasExplicitOpenAIModelPricing(ctx, billingModel, apiKey) && len(billingModels) > 0 {
		billingModel = billingModels[0]
	}
	serviceTier := ""
	if result.ServiceTier != nil {
		serviceTier = strings.TrimSpace(*result.ServiceTier)
	}
	nativeSearch := account.IsGrok() && result.GrokNativeSearchCount > 0 && !standaloneSearch
	if standaloneSearch {
		cost = &CostBreakdown{BillingMode: string(BillingModePerRequest)}
	} else if input.AlphaSearchQuote != nil {
		// Copy the admitted quote: a later group price change must not change settlement.
		quotedCost := input.AlphaSearchQuote.cost
		cost = &quotedCost
	} else if hadBillingModels && len(billingModels) == 0 {
		// 国产平台未配置显式分组/渠道定价的 claude-* 候选已被过滤，走既有零成本告警路径，
		// 绝不按 Claude 默认价误计费。
		logger.L().With(
			zap.String("component", "service.openai_gateway"),
			zap.String("requested_model", input.OriginalModel),
			zap.String("mapped_model", input.ChannelMappedModel),
			zap.String("upstream_model", result.UpstreamModel),
			zap.Int64("api_key_id", apiKey.ID),
			zap.Int64("account_id", account.ID),
		).Warn("openai_usage.pricing_missing_record_zero_cost", zap.String("reason", "cn_provider_claude_requires_explicit_pricing"))
		cost = &CostBreakdown{BillingMode: string(BillingModeToken)}
	} else {
		cost, err = s.calculateOpenAIRecordUsageCost(ctx, result, apiKey, billingModels, multiplier, imageMultiplier, videoMultiplier, tokens, serviceTier, account.IsGrok(), baseMultiplier)
		if err != nil {
			if nativeSearch || input.grokVideoSettlementID != "" || errors.Is(err, errGrokMediaPricingUnavailable) || !isUsagePricingUnavailableError(err) {
				return err
			}
			logger.L().With(
				zap.String("component", "service.openai_gateway"),
				zap.Strings("billing_models", billingModels),
				zap.String("requested_model", input.OriginalModel),
				zap.String("mapped_model", input.ChannelMappedModel),
				zap.String("upstream_model", result.UpstreamModel),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int64("account_id", account.ID),
			).Warn("openai_usage.pricing_missing_record_zero_cost", zap.Error(err))
			cost = &CostBreakdown{BillingMode: string(BillingModeToken)}
		}
	}

	// V07-T34: Recalculate cost at Standard tier if FreeOpenAIFast is enabled for OpenAI accounts
	// Only update ActualCost; preserve TotalCost and service_tier from priority pricing
	if groupBillsOpenAIFastAtStandard(apiKey, account, serviceTier) {
		standardCost, standardErr := s.calculateOpenAIRecordUsageCost(ctx, result, apiKey, billingModels, multiplier, imageMultiplier, videoMultiplier, tokens, "", account.IsGrok())
		if standardErr != nil {
			if !isUsagePricingUnavailableError(standardErr) {
				// Non-pricing-unavailable error: fail the entire recalculation
				return standardErr
			}
			// Pricing unavailable: preserve zero-cost usage log
			logger.L().With(
				zap.String("component", "service.openai_gateway"),
				zap.Bool("free_openai_fast", apiKey.Group.FreeOpenAIFast),
				zap.String("original_service_tier", serviceTier),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Int64("account_id", account.ID),
			).Warn("openai_usage.free_fast_standard_pricing_unavailable", zap.Error(standardErr))
		} else if standardCost != nil && cost != nil {
			// Apply Free Fast subsidy: use Standard tier's ActualCost
			cost.ActualCost = standardCost.ActualCost
			// Keep original TotalCost and service_tier (priority)
		}
	}

	// Determine billing type
	isSubscriptionBilling := subscription != nil && apiKey.Group != nil && apiKey.Group.IsSubscriptionType()
	billingType := BillingTypeBalance
	if isSubscriptionBilling {
		billingType = BillingTypeSubscription
	}

	// Create usage log
	durationMs := int(result.Duration.Milliseconds())
	accountRateMultiplier := account.BillingRateMultiplier()
	rawRequestID := strings.TrimSpace(result.ForcedBillingRequestID)
	if !isForcedUsageBillingRequestID(rawRequestID) {
		rawRequestID = strings.TrimSpace(input.grokVideoSettlementID)
	}
	var requestID, legacyRequestID string
	if rawRequestID != "" {
		requestID, legacyRequestID = NormalizeUsageBillingRequestID(rawRequestID)
	} else {
		requestID, legacyRequestID = resolveUsageBillingRequestIDPair(ctx, result.RequestID)
	}

	// 确定 RequestedModel（渠道映射前的原始模型）
	requestedModel := result.Model
	if input.OriginalModel != "" {
		requestedModel = input.OriginalModel
	}
	if compositeUsage && strings.TrimSpace(input.RequestedPublicModel) != "" {
		requestedModel = strings.TrimSpace(input.RequestedPublicModel)
	}

	usageLog := &UsageLog{
		UserID:                 user.ID,
		APIKeyID:               apiKey.ID,
		AccountID:              account.ID,
		RequestID:              requestID,
		Model:                  result.Model,
		RequestedModel:         requestedModel,
		UpstreamModel:          optionalNonEqualStringPtr(result.UpstreamModel, result.Model),
		ServiceTier:            result.ServiceTier,
		ReasoningEffort:        result.ReasoningEffort,
		InboundEndpoint:        optionalTrimmedStringPtr(input.InboundEndpoint),
		UpstreamEndpoint:       optionalTrimmedStringPtr(input.UpstreamEndpoint),
		InputTokens:            actualInputTokens,
		OutputTokens:           result.Usage.OutputTokens,
		CacheCreationTokens:    result.Usage.CacheCreationInputTokens,
		CacheReadTokens:        result.Usage.CacheReadInputTokens,
		ImageInputTokens:       min(result.Usage.ImageInputTokens, actualInputTokens),
		ImageOutputTokens:      result.Usage.ImageOutputTokens,
		ImageCount:             result.ImageCount,
		ImageSize:              optionalTrimmedStringPtr(result.ImageSize),
		ImageInputSize:         optionalTrimmedStringPtr(result.ImageInputSize),
		ImageOutputSize:        optionalTrimmedStringPtr(result.ImageOutputSize),
		ImageSizeSource:        optionalTrimmedStringPtr(result.ImageSizeSource),
		ImageSizeBreakdown:     result.ImageSizeBreakdown,
		UpstreamBillingPayload: append([]byte(nil), result.UpstreamBillingPayload...),
		pricingStartedAt:       result.RequestStartedAt,
	}
	// V03-R11 用量审计字段：只读写入，不参与任何金额计算。
	usageLog.UsageAuditFields = buildUsageAuditFields(
		upstreamSentModel(result.Model, result.UpstreamModel),
		result.UpstreamResponseModel,
		input.SessionID,
		result.RequestedReasoningEffort,
		result.ReasoningEffort,
	)
	usageLog.UpstreamRequestID = usageUpstreamRequestIDPtr(account, result.UpstreamHeaders, result.OpenAIWSMode)
	isVideoUsage := isGrokVideoUsageResult(result, billingModels)
	if isVideoUsage {
		usageLog.VideoCount = result.VideoCount
		usageLog.VideoResolution = optionalTrimmedStringPtr(NormalizeVideoBillingResolutionOrDefault(result.VideoResolution))
		videoDurationSeconds := NormalizeVideoBillingDurationSecondsOrDefault(result.VideoDurationSeconds)
		usageLog.VideoDurationSeconds = &videoDurationSeconds
		usageLog.VideoTaskID = optionalTrimmedStringPtr(result.ResponseID)
	}
	if cost != nil {
		usageLog.InputCost = cost.InputCost
		usageLog.ImageInputCost = cost.ImageInputCost
		usageLog.OutputCost = cost.OutputCost
		usageLog.ImageOutputCost = cost.ImageOutputCost
		usageLog.CacheCreationCost = cost.CacheCreationCost
		usageLog.CacheReadCost = cost.CacheReadCost
		usageLog.TotalCost = cost.TotalCost
		usageLog.ActualCost = cost.ActualCost
		usageLog.LongContextBillingApplied = cost.LongContextBillingApplied
	}
	if result.AudioUsage != nil {
		usageLog.RateMultiplier = baseMultiplier
	} else if isVideoUsage && (cost == nil || cost.BillingMode != string(BillingModeToken)) {
		usageLog.RateMultiplier = videoMultiplier
	} else if result.ImageCount > 0 && (cost == nil || cost.BillingMode != string(BillingModeToken)) {
		usageLog.RateMultiplier = imageMultiplier
	} else {
		usageLog.RateMultiplier = multiplier
	}
	usageLog.AccountRateMultiplier = &accountRateMultiplier
	usageLog.UpstreamCostMultiplier = ResolveUpstreamCostMultiplierSnapshot(input.UpstreamCostMultiplier, account)
	usageLog.UpstreamAttempts = CloneUsageUpstreamAttempts(input.UpstreamAttempts)
	ApplyAccountFinanceEvidenceToUsageLog(usageLog, account)
	usageLog.BillingType = billingType
	usageLog.Stream = result.Stream
	if input.CyberBlocked {
		usageLog.RequestType = RequestTypeCyberBlocked
	}
	usageLog.OpenAIWSMode = result.OpenAIWSMode
	usageLog.NativeCompactionV2 = input.NativeCompactionV2
	usageLog.DurationMs = &durationMs
	usageLog.FirstTokenMs = result.FirstTokenMs
	usageLog.CreatedAt = time.Now()
	// 设置渠道信息
	usageLog.ChannelID = optionalInt64Ptr(input.ChannelID)
	usageLog.ModelMappingChain = optionalTrimmedStringPtr(input.ModelMappingChain)
	// 设置计费模式
	if cost != nil && cost.BillingMode != "" {
		billingMode := cost.BillingMode
		usageLog.BillingMode = &billingMode
	} else if isVideoUsage {
		billingMode := string(BillingModeVideo)
		usageLog.BillingMode = &billingMode
	} else if result.ImageCount > 0 {
		billingMode := string(BillingModeImage)
		usageLog.BillingMode = &billingMode
	} else {
		billingMode := string(BillingModeToken)
		usageLog.BillingMode = &billingMode
	}
	// 添加 UserAgent
	if input.UserAgent != "" {
		usageLog.UserAgent = &input.UserAgent
	}

	// 添加 IPAddress
	if input.IPAddress != "" {
		usageLog.IPAddress = &input.IPAddress
	}

	if apiKey.GroupID != nil {
		usageLog.GroupID = apiKey.GroupID
	}
	if subscription != nil {
		usageLog.SubscriptionID = &subscription.ID
	}
	legacyPricingSource := ResolveLegacySalesPricingModelSource(
		input.BillingModelSource,
		requestedModel,
		billingModel,
		input.ChannelMappedModel,
		result.UpstreamModel,
	)
	if !standaloneSearch {
		salesPricingCtx := ctx
		if account.IsCNProvider() {
			var group *Group
			if apiKey != nil {
				group = apiKey.Group
			}
			salesPricingCtx = withCNProviderClaudeExplicitPricingOnly(salesPricingCtx, group)
		}
		pricingResolver, pricingSettings := s.resolver, s.settingService
		if input.AlphaSearchQuote != nil || result.AudioUsage != nil {
			// Snapshot the realized per-call/audio price. Model/channel pricing, including v2,
			// must not replace an admitted search quote or explicit group audio charge.
			pricingResolver, pricingSettings = nil, nil
		}
		if account != nil && (account.IsOpenCodeGo() || account.IsCNProvider()) {
			salesPricingCtx = WithRejectBuiltinClaudeFallbackPricing(salesPricingCtx)
		}
		pricingContext, pricingErr := ResolveLegacySalesPricingContext(
			salesPricingCtx,
			pricingResolver,
			s.billingService,
			requestedModel,
			billingModel,
			legacyPricingSource,
			apiKey.GroupID,
			BillingMode(effectiveUsageBillingMode(usageLog)),
			max(max(usageLog.ImageCount, usageLog.VideoCount), 1),
			intSnapshotValue(usageLog.VideoDurationSeconds),
			cost,
			decimal.NewFromFloat(usageLog.RateMultiplier),
			pricingSettings,
		)
		if pricingErr != nil {
			logger.L().With(zap.String("component", "service.openai_gateway"), zap.String("billing_model", billingModel)).Warn("usage.sales_pricing_snapshot_failed", zap.Error(pricingErr))
		} else {
			appliedCost, applyErr := ApplyConfiguredSalesPricing(
				salesPricingCtx, pricingSettings, pricingResolver, s.channelService, s.billingService,
				apiKey.GroupID, requestedModel, usageLog, pricingContext, cost,
				decimal.NewFromFloat(usageLog.RateMultiplier),
			)
			cost = appliedCost
			if applyErr != nil {
				logger.L().With(zap.String("component", "service.openai_gateway"), zap.String("billing_model", billingModel)).Warn("usage.sales_pricing_snapshot_failed", zap.Error(applyErr))
			}
		}
	}
	tokenListCost := cost.TotalCost
	searchQuote := input.StandaloneSearchQuote
	if nativeSearch {
		searchQuote, err = newGrokSearchQuote(apiKey.Group, multiplier, result.GrokNativeSearchCount)
		if err != nil {
			return err
		}
	}
	if searchQuote != nil {
		if err := searchQuote.addToUsage(usageLog, cost, standaloneSearch); err != nil {
			return err
		}
		if searchQuote.configured && searchQuote.per1K.IsZero() {
			logger.L().Info("openai_usage.search_price_per_1k_explicit_free", zap.Int64("api_key_id", apiKey.ID), zap.Int("search_count", searchQuote.count))
		}
	}

	// 计算账号统计定价费用（使用最终上游模型匹配自定义规则）
	if apiKey.GroupID != nil {
		applyAccountStatsCost(ctx, usageLog, s.channelService, s.billingService,
			account.ID, *apiKey.GroupID, apiKey.Group, result.UpstreamModel, result.Model,
			tokens, tokenListCost,
		)
	}

	if s.cfg != nil && s.cfg.RunMode == config.RunModeSimple {
		s.recordGatewayTelemetry(ctx, input, result)
		writeUsageLogBestEffort(ctx, s.usageLogRepo, usageLog, "service.openai_gateway")
		logger.LegacyPrintf("service.openai_gateway", "[SIMPLE MODE] Usage recorded (not billed): user=%d, tokens=%d", usageLog.UserID, usageLog.TotalTokens())
		s.deferredService.ScheduleLastUsedUpdate(account.ID)
		return nil
	}

	applied, billingErr := applyUsageBilling(ctx, requestID, usageLog, &postUsageBillingParams{
		Cost:                  cost,
		User:                  user,
		APIKey:                apiKey,
		Account:               account,
		Subscription:          subscription,
		RequestPayloadHash:    resolveUsageBillingPayloadFingerprint(ctx, input.RequestPayloadHash),
		RequestFingerprint:    input.grokVideoSettlementID,
		IsSubscriptionBill:    isSubscriptionBilling,
		AccountRateMultiplier: accountRateMultiplier,
		APIKeyService:          input.APIKeyService,
		Platform:               PlatformFromAPIKey(apiKey),
		BillingLegacyRequestID: legacyRequestID,
	}, s.billingDeps(), s.usageBillingRepo)

	if input.grokVideoSettlementID != "" && (billingErr != nil || !applied) {
		// Don't let a failed attempt or a racing duplicate write its own
		// cost to the shared usage-log key before the successful settlement.
		return billingErr
	}
	if billingErr != nil {
		usageLog.ActualCost = 0
		writeUsageLogBestEffort(ctx, s.usageLogRepo, usageLog, "service.openai_gateway")
		return billingErr
	}
	writeUsageLogBestEffort(ctx, s.usageLogRepo, usageLog, "service.openai_gateway")
	s.recordGatewayTelemetry(ctx, input, result)

	return nil
}

func (s *OpenAIGatewayService) recordGatewayTelemetry(ctx context.Context, input *OpenAIRecordUsageInput, result *OpenAIForwardResult) {
	if s == nil || s.gatewayTelemetry == nil || input == nil || input.Account == nil || result == nil {
		return
	}
	if err := s.gatewayTelemetry.RecordGatewayTelemetry(ctx, input.Account.ID, result.UpstreamModel, "operational", int(result.Duration.Milliseconds()), time.Now().UTC()); err != nil {
		logger.L().With(zap.String("component", "service.openai_gateway"), zap.Int64("account_id", input.Account.ID)).Warn("channel_monitor.gateway_telemetry_failed", zap.Error(err))
	}
}

func (s *OpenAIGatewayService) shouldBillOpenAINonImageResultAsRequestedText(ctx context.Context, result *OpenAIForwardResult, apiKey *APIKey, input *OpenAIRecordUsageInput) bool {
	if s.settingService != nil && !s.settingService.IsSalesPricingResolverEnabled(ctx) {
		return false
	}
	if s == nil || s.resolver == nil || result == nil || input == nil || apiKey == nil || apiKey.Group == nil {
		return false
	}
	if result.ImageCount > 0 {
		return false
	}
	if input.BillingModelSource != BillingModelSourceChannelMapped {
		return false
	}
	if strings.TrimSpace(input.OriginalModel) == "" {
		return false
	}
	mappedModel := strings.TrimSpace(input.ChannelMappedModel)
	if mappedModel == "" || mappedModel == input.OriginalModel {
		return false
	}
	gid := apiKey.Group.ID
	resolved := s.resolver.Resolve(ctx, PricingInput{Model: mappedModel, GroupID: &gid})
	return resolved != nil && resolved.Source == PricingSourceChannel && resolved.Mode == BillingModeImage
}

// AlphaSearchQuote 是一次 alpha/search 网页搜索的已固定报价（单次价 × 次数 × 倍率）。
// handler 派发前通过 QuoteAlphaSearch 获取，并通过 OpenAIRecordUsageInput.AlphaSearchQuote
// 传给 RecordUsage，使结算使用报价时的单价和倍率。
type AlphaSearchQuote struct {
	count      int
	multiplier float64
	cost       CostBreakdown
}

// Charge 返回该报价的用户扣费金额（ActualCost）。
func (q *AlphaSearchQuote) Charge() float64 { return q.cost.ActualCost }

// QuoteAlphaSearch 按 RecordUsage 非 standalone 路径相同的倍率解析（usageRateMultiplier）
// 固定一次 alpha/search 搜索的报价。
func (s *OpenAIGatewayService) QuoteAlphaSearch(ctx context.Context, key *APIKey, userID int64) (*AlphaSearchQuote, error) {
	if s == nil || s.billingService == nil || key == nil {
		return nil, errors.New("alpha search quote requires service, billing service and api key")
	}
	price, err := webSearchPricePerCallForGroup(key.Group)
	if err != nil {
		return nil, err
	}
	multiplier := s.usageRateMultiplier(ctx, key, userID)
	cost := s.billingService.CalculateWebSearchCostAtPrice(1, price, multiplier)
	return &AlphaSearchQuote{count: 1, multiplier: multiplier, cost: *cost}, nil
}

// openAIResultReasoningEffort returns the effort recorded on a forward result, or "" when absent.
func openAIResultReasoningEffort(result *OpenAIForwardResult) string {
	if result == nil {
		return ""
	}
	return optionalStringValue(result.ReasoningEffort)
}

func (s *OpenAIGatewayService) calculateOpenAIRecordUsageCost(
	ctx context.Context,
	result *OpenAIForwardResult,
	apiKey *APIKey,
	billingModels []string,
	multiplier float64,
	imageMultiplier float64,
	videoMultiplier float64,
	tokens UsageTokens,
	serviceTier string,
	grokAccount bool,
	audioMultiplierOpt ...float64,
) (*CostBreakdown, error) {
	if result != nil && result.WebSearchCalls > 0 {
		// Codex alpha/search 网页搜索按次计费：显式搜索次数 × 单次价 × 分组倍率。
		// 此分支先于 token/媒体路径返回，不回退到 token 计费（上游 usage 可能缺失或为零）。
		var searchGroup *Group
		if apiKey != nil {
			searchGroup = apiKey.Group
		}
		price, err := webSearchPricePerCallForGroup(searchGroup)
		if err != nil {
			return nil, err
		}
		return s.billingService.CalculateWebSearchCostAtPrice(result.WebSearchCalls, price, multiplier), nil
	}
	if result != nil && result.AudioUsage != nil {
		audioMultiplier := multiplier
		if len(audioMultiplierOpt) > 0 {
			audioMultiplier = audioMultiplierOpt[0]
		}
		cfg := groupAudioPriceConfigFromAPIKey(apiKey)
		return s.billingService.CalculateAudioCost(result.AudioUsage.Mode, result.AudioUsage.DurationOrUnits, cfg, audioMultiplier), nil
	}
	billingModel := firstUsageBillingModel(billingModels)
	// Final forwarded effort selects the reasoning-effort multiplier (V09-R10).
	reasoningEffort := openAIResultReasoningEffort(result)
	strictMedia := isGrokMediaPricingModel(billingModel) || isGrokVideoUsageResult(result, billingModels) || (result != nil &&
		(isGrokMediaPricingModel(result.UpstreamModel) || (grokAccount && (result.VideoCount > 0 || result.ImageCount > 0))))
	if result != nil && result.VideoCount > 0 && strictMedia {
		if resolved := s.resolveOpenAIChannelPricing(ctx, billingModel, apiKey); resolved == nil || resolved.Mode != BillingModeToken {
			return s.calculateOpenAIVideoCost(ctx, billingModel, apiKey, result, videoMultiplier)
		}
	}
	if result != nil && result.ImageCount > 0 {
		// 分组开启按张计费且来自图片端点时强制按张（V03-T15，上游 fd998129e / aa1a1b11c）：
		// 渠道 token 定价被跳过，按次/图片模式渠道价或分组图片价按实际张数结算。
		if !imageCountBillingApplies(apiKey, result.ImageEndpoint) {
			if resolved := s.resolveOpenAIChannelPricing(ctx, billingModel, apiKey); resolved != nil {
				gid := apiKey.Group.ID
				channelMultiplier := imageMultiplier
				if resolved.Mode == BillingModeToken {
					channelMultiplier = multiplier
				}
				cost, err := s.billingService.CalculateCostUnified(CostInput{
					Ctx:                   ctx,
					Model:                 billingModel,
					GroupID:               &gid,
					Tokens:                tokens,
					RequestCount:          result.ImageCount,
					SizeTier:              NormalizeImageBillingTierOrDefault(result.ImageSize),
					RateMultiplier:        channelMultiplier,
					ServiceTier:           serviceTier,
					Resolver:              s.resolver,
					Resolved:              resolved,
					requireGrokMediaPrice: strictMedia,
				})
				if !errors.Is(err, errGrokMediaPricingUnavailable) {
					return cost, err
				}
			}
		}
		return s.calculateOpenAIImageCost(ctx, billingModel, apiKey, result, imageMultiplier, strictMedia)
	}
	if strictMedia {
		// Never try another candidate (such as a text alias) when the media
		// model lacks pricing. Explicitly configured token pricing still works.
		if !isGrokMediaPricingModel(billingModel) {
			if resolved := s.resolveOpenAIChannelPricing(ctx, billingModel, apiKey); resolved == nil || resolved.Mode != BillingModeToken {
				return nil, fmt.Errorf("%w for model %s", errGrokMediaPricingUnavailable, billingModel)
			}
		}
		return s.calculateOpenAIRecordUsageTokenCost(ctx, apiKey, billingModel, multiplier, tokens, serviceTier, true, reasoningEffort)
	}
	if len(billingModels) == 0 || billingModel == "" {
		return nil, fmt.Errorf("%w: openai usage billing model is empty", ErrModelPricingUnavailable)
	}
	if len(result.AuxiliaryUsages) > 0 {
		mainTokens := tokens
		for _, auxiliary := range result.AuxiliaryUsages {
			mainTokens = subtractUsageTokens(mainTokens, usageTokensFromOpenAIUsage(auxiliary.Usage))
		}
		combined, err := s.calculateOpenAIRecordUsageTokenCostCandidates(ctx, apiKey, billingModels, multiplier, mainTokens, serviceTier, reasoningEffort)
		if err != nil {
			return nil, err
		}
		for _, auxiliary := range result.AuxiliaryUsages {
			model := strings.TrimSpace(auxiliary.Model)
			if model == "" {
				return nil, errors.New("openai auxiliary usage billing model is empty")
			}
			auxiliaryCost, err := s.calculateOpenAIRecordUsageTokenCost(ctx, apiKey, model, multiplier, usageTokensFromOpenAIUsage(auxiliary.Usage), "", false, reasoningEffort)
			if err != nil {
				if !isUsagePricingUnavailableError(err) {
					return nil, fmt.Errorf("calculate auxiliary model %s cost: %w", model, err)
				}
				// Preserve the correctly calculated main-model charge. The global
				// missing-pricing policy remains fail-open, but an auxiliary lookup
				// must never zero the entire multi-model request.
				logger.L().With(
					zap.String("component", "service.openai_gateway"),
					zap.String("auxiliary_model", model),
					zap.Int64("api_key_id", apiKey.ID),
				).Warn("openai_usage.auxiliary_pricing_missing_skipped", zap.Error(err))
				continue
			}
			addCostBreakdown(combined, auxiliaryCost)
		}
		return combined, nil
	}
	return s.calculateOpenAIRecordUsageTokenCostCandidates(ctx, apiKey, billingModels, multiplier, tokens, serviceTier, reasoningEffort)
}

func (s *OpenAIGatewayService) calculateOpenAIRecordUsageTokenCostCandidates(
	ctx context.Context,
	apiKey *APIKey,
	billingModels []string,
	multiplier float64,
	tokens UsageTokens,
	serviceTier string,
	reasoningEffort string,
) (*CostBreakdown, error) {
	var lastErr error
	for _, candidate := range billingModels {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		cost, err := s.calculateOpenAIRecordUsageTokenCost(ctx, apiKey, candidate, multiplier, tokens, serviceTier, false, reasoningEffort)
		if err == nil {
			return cost, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no non-empty billing model candidates")
	}
	return nil, fmt.Errorf("calculate OpenAI usage cost failed for billing models %s: %w", strings.Join(billingModels, ","), lastErr)
}

func usageTokensFromOpenAIUsage(usage OpenAIUsage) UsageTokens {
	actualInputTokens := usage.InputTokens - usage.CacheReadInputTokens
	if actualInputTokens < 0 {
		actualInputTokens = 0
	}
	return UsageTokens{
		InputTokens:         actualInputTokens,
		ImageInputTokens:    min(usage.ImageInputTokens, actualInputTokens),
		OutputTokens:        usage.OutputTokens,
		CacheCreationTokens: usage.CacheCreationInputTokens,
		CacheReadTokens:     usage.CacheReadInputTokens,
		ImageOutputTokens:   usage.ImageOutputTokens,
	}
}

func subtractUsageTokens(total, sub UsageTokens) UsageTokens {
	total.InputTokens = max(total.InputTokens-sub.InputTokens, 0)
	total.ImageInputTokens = min(max(total.ImageInputTokens-sub.ImageInputTokens, 0), total.InputTokens)
	total.OutputTokens = max(total.OutputTokens-sub.OutputTokens, 0)
	total.CacheCreationTokens = max(total.CacheCreationTokens-sub.CacheCreationTokens, 0)
	total.CacheReadTokens = max(total.CacheReadTokens-sub.CacheReadTokens, 0)
	total.CacheCreation5mTokens = max(total.CacheCreation5mTokens-sub.CacheCreation5mTokens, 0)
	total.CacheCreation1hTokens = max(total.CacheCreation1hTokens-sub.CacheCreation1hTokens, 0)
	total.ImageOutputTokens = max(total.ImageOutputTokens-sub.ImageOutputTokens, 0)
	return total
}

func addCostBreakdown(dst, src *CostBreakdown) {
	if dst == nil || src == nil {
		return
	}
	dst.InputCost += src.InputCost
	dst.ImageInputCost += src.ImageInputCost
	dst.OutputCost += src.OutputCost
	dst.ImageOutputCost += src.ImageOutputCost
	dst.CacheCreationCost += src.CacheCreationCost
	dst.CacheReadCost += src.CacheReadCost
	dst.TotalCost += src.TotalCost
	dst.ActualCost += src.ActualCost
}

func isGrokVideoBillingModel(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "grok-imagine-video")
}

func isGrokVideoUsageResult(result *OpenAIForwardResult, billingModels []string) bool {
	if result == nil || result.VideoCount <= 0 {
		return false
	}
	candidates := append([]string{}, billingModels...)
	candidates = append(candidates, result.BillingModel, result.Model, result.UpstreamModel)
	for _, candidate := range candidates {
		if isGrokVideoBillingModel(candidate) {
			return true
		}
	}
	return false
}

// filterCNProviderBillingModelCandidates 过滤国产单一厂商（kimi/zhipu/deepseek/minimax）与 OpenCode 账号的
// 计费候选模型名：claude-* 候选仅在运营者显式配置了分组/渠道定价时保留，避免无显式定价时按 Claude 原价静默出账。
// 聚合平台（Command Code / Cline）真正提供 Claude 模型，适用默认定价，不在此过滤范围内。
func (s *OpenAIGatewayService) filterCNProviderBillingModelCandidates(ctx context.Context, account *Account, apiKey *APIKey, candidates []string) []string {
	if account == nil || (!account.IsCNProvider() && !account.IsOpenCodeGo()) {
		return candidates
	}
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		trimmed := strings.TrimSpace(candidate)
		if trimmed == "" {
			continue
		}
		if strings.Contains(strings.ToLower(trimmed), "claude") &&
			!s.hasExplicitOpenAIModelPricing(ctx, trimmed, apiKey) {
			continue
		}
		out = append(out, candidate)
	}
	return out
}

func isUsagePricingUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrModelPricingUnavailable) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no pricing available") || strings.Contains(msg, "pricing not found")
}

func (s *OpenAIGatewayService) calculateOpenAIRecordUsageTokenCost(
	ctx context.Context,
	apiKey *APIKey,
	billingModel string,
	multiplier float64,
	tokens UsageTokens,
	serviceTier string,
	strictMedia bool,
	reasoningEffort string,
) (*CostBreakdown, error) {
	if (s.settingService == nil || s.settingService.IsSalesPricingResolverEnabled(ctx)) && s.resolver != nil && apiKey.Group != nil {
		gid := apiKey.Group.ID
		return s.billingService.CalculateCostUnified(CostInput{
			Ctx:                   ctx,
			Model:                 billingModel,
			GroupID:               &gid,
			Tokens:                tokens,
			RequestCount:          1,
			RateMultiplier:        multiplier,
			ServiceTier:           serviceTier,
			ReasoningEffort:       reasoningEffort,
			Resolver:              s.resolver,
			requireGrokMediaPrice: strictMedia,
		})
	}
	if strictMedia {
		pricing, err := s.billingService.GetModelPricing(billingModel)
		if err != nil || !hasGrokMediaTokenPrice(pricing) {
			return nil, fmt.Errorf("%w for token model %s", errGrokMediaPricingUnavailable, billingModel)
		}
		return s.billingService.computeTokenBreakdown(pricing, tokens, multiplier, serviceTier, LongContextPricingEnabledForGroup(apiKey.Group)), nil
	}
	return s.billingService.CalculateCostForGroup(billingModel, tokens, multiplier, serviceTier, apiKey.Group)
}

func (s *OpenAIGatewayService) calculateOpenAIImageCost(
	ctx context.Context,
	billingModel string,
	apiKey *APIKey,
	result *OpenAIForwardResult,
	multiplier float64,
	strictMedia bool,
) (*CostBreakdown, error) {
	sizeTier := NormalizeImageBillingTierOrDefault(result.ImageSize)
	if resolved := s.resolveOpenAIChannelPricing(ctx, billingModel, apiKey); resolved != nil &&
		(resolved.Mode == BillingModePerRequest || resolved.Mode == BillingModeImage) {
		gid := apiKey.Group.ID
		cost, err := s.billingService.CalculateCostUnified(CostInput{
			Ctx:                   ctx,
			Model:                 billingModel,
			GroupID:               &gid,
			RequestCount:          result.ImageCount,
			SizeTier:              sizeTier,
			RateMultiplier:        multiplier,
			Resolver:              s.resolver,
			Resolved:              resolved,
			requireGrokMediaPrice: strictMedia,
		})
		if err == nil {
			return cost, nil
		}
		logger.LegacyPrintf("service.openai_gateway", "Calculate image channel cost failed: %v", err)
	}

	var groupConfig *ImagePriceConfig
	if apiKey != nil && apiKey.Group != nil {
		groupConfig = &ImagePriceConfig{
			Price1K: apiKey.Group.ImagePrice1K,
			Price2K: apiKey.Group.ImagePrice2K,
			Price4K: apiKey.Group.ImagePrice4K,
		}
	}
	if strictMedia {
		return s.billingService.strictGrokImageCost(billingModel, sizeTier, result.ImageCount, groupConfig, multiplier)
	}
	return s.billingService.CalculateImageCost(billingModel, sizeTier, result.ImageCount, groupConfig, multiplier), nil
}

func (s *OpenAIGatewayService) calculateOpenAIVideoCost(
	ctx context.Context,
	billingModel string,
	apiKey *APIKey,
	result *OpenAIForwardResult,
	multiplier float64,
) (*CostBreakdown, error) {
	videoCount := result.VideoCount
	if videoCount <= 0 {
		videoCount = 1
	}
	resolution := NormalizeVideoBillingResolutionOrDefault(result.VideoResolution)
	durationSeconds := NormalizeVideoBillingDurationSecondsOrDefault(result.VideoDurationSeconds)
	groupConfig := videoPriceConfigFromAPIKey(apiKey)
	if groupConfig.configuredVideoUnitPrice(billingModel, result.VideoResolution) != nil {
		return s.billingService.strictGrokVideoCost(billingModel, result.VideoResolution, videoCount, durationSeconds, groupConfig, multiplier)
	}
	if resolved := s.resolveOpenAIChannelPricing(ctx, billingModel, apiKey); resolved != nil &&
		(resolved.Mode == BillingModePerRequest || resolved.Mode == BillingModeImage || resolved.Mode == BillingModePerSecond) {
		requestCount := videoCount
		if resolved.Mode == BillingModePerSecond {
			requestCount *= durationSeconds
		}
		gid := apiKey.Group.ID
		cost, err := s.billingService.CalculateCostUnified(CostInput{
			Ctx:                   ctx,
			Model:                 billingModel,
			GroupID:               &gid,
			RequestCount:          requestCount,
			SizeTier:              resolution,
			RateMultiplier:        multiplier,
			Resolver:              s.resolver,
			Resolved:              resolved,
			requireGrokMediaPrice: true,
		})
		if err == nil {
			cost.BillingMode = string(BillingModeVideo)
			return cost, nil
		}
		logger.LegacyPrintf("service.openai_gateway", "Calculate video channel cost failed: %v", err)
	}
	return s.billingService.strictGrokVideoCost(billingModel, result.VideoResolution, videoCount, durationSeconds, groupConfig, multiplier)
}

func (s *OpenAIGatewayService) resolveOpenAIChannelPricing(ctx context.Context, billingModel string, apiKey *APIKey) *ResolvedPricing {
	if s.settingService != nil && !s.settingService.IsSalesPricingResolverEnabled(ctx) {
		return nil
	}
	if s.resolver == nil || apiKey == nil || apiKey.Group == nil {
		return nil
	}
	gid := apiKey.Group.ID
	resolved := s.resolver.Resolve(ctx, PricingInput{Model: billingModel, GroupID: &gid})
	if resolved != nil && (resolved.Source == PricingSourceChannel || resolved.Source == PricingSourceMixed) && isExplicitCustomSalesPricing(resolved) {
		return resolved
	}
	return nil
}

// hasExplicitOpenAIModelPricing 报告模型在当前分组/渠道下是否配置了显式定价
// （渠道定价或分组级 ModelPricing 显式价格字段）。
func (s *OpenAIGatewayService) hasExplicitOpenAIModelPricing(ctx context.Context, billingModel string, apiKey *APIKey) bool {
	if apiKey == nil {
		return false
	}
	var groupID *int64
	if apiKey.Group != nil {
		gid := apiKey.Group.ID
		groupID = &gid
	} else if apiKey.GroupID != nil {
		groupID = apiKey.GroupID
	}
	if groupID == nil {
		return false
	}
	resolverEnabled := s.settingService == nil || s.settingService.IsSalesPricingResolverEnabled(ctx)
	if resolverEnabled {
		if s.resolver != nil {
			resolved := s.resolver.Resolve(ctx, PricingInput{Model: billingModel, GroupID: groupID})
			if isExplicitCustomSalesPricing(resolved) {
				return true
			}
		}
		if s.channelService != nil && s.channelService.GetChannelModelPricing(ctx, *groupID, billingModel) != nil {
			return true
		}
	}
	if groupHasExplicitModelPricing(apiKey.Group, billingModel) {
		return true
	}
	if resolverEnabled && s.resolver != nil && s.resolver.groupRepo != nil {
		if group, err := s.resolver.groupRepo.GetByIDLite(ctx, *groupID); err == nil && group != nil {
			if groupHasExplicitModelPricing(group, billingModel) {
				return true
			}
		}
	}
	return false
}

func groupHasExplicitModelPricing(group *Group, model string) bool {
	if group == nil || len(group.ModelPricing) == 0 {
		return false
	}
	gp, ok := group.ModelPricing[model]
	if !ok {
		for name, pricing := range group.ModelPricing {
			if strings.EqualFold(name, model) {
				gp, ok = pricing, true
				break
			}
		}
	}
	if !ok {
		return false
	}
	if parseGroupPrice(gp.Input) != nil || parseGroupPrice(gp.Output) != nil || parseGroupPrice(gp.CacheRead) != nil {
		return true
	}
	if group.LongContextPricingEnabled {
		for _, iv := range gp.Intervals {
			if parseGroupPrice(iv.Input) != nil || parseGroupPrice(iv.Output) != nil || parseGroupPrice(iv.CacheRead) != nil {
				return true
			}
		}
	}
	return false
}

// ParseCodexRateLimitHeaders extracts Codex usage limits from response headers.
// Exported for use in ratelimit_service when handling OpenAI 429 responses.
func ParseCodexRateLimitHeaders(headers http.Header) *OpenAICodexUsageSnapshot {
	snapshot := &OpenAICodexUsageSnapshot{}
	hasData := false

	// Helper to parse float64 from header
	parseFloat := func(key string) *float64 {
		if v := headers.Get(key); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return &f
			}
		}
		return nil
	}

	// Helper to parse int from header
	parseInt := func(key string) *int {
		if v := headers.Get(key); v != "" {
			if i, err := strconv.Atoi(v); err == nil {
				return &i
			}
		}
		return nil
	}

	// Primary (weekly) limits
	if v := parseFloat("x-codex-primary-used-percent"); v != nil {
		snapshot.PrimaryUsedPercent = v
		hasData = true
	}
	if v := parseInt("x-codex-primary-reset-after-seconds"); v != nil {
		snapshot.PrimaryResetAfterSeconds = v
		hasData = true
	}
	if v := parseInt("x-codex-primary-window-minutes"); v != nil {
		snapshot.PrimaryWindowMinutes = v
		hasData = true
	}

	// Secondary (5h) limits
	if v := parseFloat("x-codex-secondary-used-percent"); v != nil {
		snapshot.SecondaryUsedPercent = v
		hasData = true
	}
	if v := parseInt("x-codex-secondary-reset-after-seconds"); v != nil {
		snapshot.SecondaryResetAfterSeconds = v
		hasData = true
	}
	if v := parseInt("x-codex-secondary-window-minutes"); v != nil {
		snapshot.SecondaryWindowMinutes = v
		hasData = true
	}

	// Overflow ratio
	if v := parseFloat("x-codex-primary-over-secondary-limit-percent"); v != nil {
		snapshot.PrimaryOverSecondaryPercent = v
		hasData = true
	}

	if !hasData {
		return nil
	}

	snapshot.UpdatedAt = time.Now().Format(time.RFC3339)
	return snapshot
}

func codexSnapshotBaseTime(snapshot *OpenAICodexUsageSnapshot, fallback time.Time) time.Time {
	if snapshot == nil {
		return fallback
	}
	if snapshot.UpdatedAt == "" {
		return fallback
	}
	base, err := time.Parse(time.RFC3339, snapshot.UpdatedAt)
	if err != nil {
		return fallback
	}
	return base
}

func codexResetAtRFC3339(base time.Time, resetAfterSeconds *int) *string {
	if resetAfterSeconds == nil {
		return nil
	}
	sec := *resetAfterSeconds
	if sec < 0 {
		sec = 0
	}
	resetAt := base.Add(time.Duration(sec) * time.Second).Format(time.RFC3339)
	return &resetAt
}

func buildCodexUsageExtraUpdates(snapshot *OpenAICodexUsageSnapshot, fallbackNow time.Time) map[string]any {
	if snapshot == nil {
		return nil
	}

	baseTime := codexSnapshotBaseTime(snapshot, fallbackNow)
	updates := make(map[string]any)

	// 保存原始 primary/secondary 字段，便于排查问题
	if snapshot.PrimaryUsedPercent != nil {
		updates["codex_primary_used_percent"] = *snapshot.PrimaryUsedPercent
	}
	if snapshot.PrimaryResetAfterSeconds != nil {
		updates["codex_primary_reset_after_seconds"] = *snapshot.PrimaryResetAfterSeconds
	}
	if snapshot.PrimaryWindowMinutes != nil {
		updates["codex_primary_window_minutes"] = *snapshot.PrimaryWindowMinutes
	}
	if snapshot.SecondaryUsedPercent != nil {
		updates["codex_secondary_used_percent"] = *snapshot.SecondaryUsedPercent
	}
	if snapshot.SecondaryResetAfterSeconds != nil {
		updates["codex_secondary_reset_after_seconds"] = *snapshot.SecondaryResetAfterSeconds
	}
	if snapshot.SecondaryWindowMinutes != nil {
		updates["codex_secondary_window_minutes"] = *snapshot.SecondaryWindowMinutes
	}
	if snapshot.PrimaryOverSecondaryPercent != nil {
		updates["codex_primary_over_secondary_percent"] = *snapshot.PrimaryOverSecondaryPercent
	}
	updates["codex_usage_updated_at"] = baseTime.Format(time.RFC3339)

	// 归一化到 5h/7d 规范字段
	if normalized := snapshot.Normalize(); normalized != nil {
		if normalized.Used5hPercent != nil {
			updates["codex_5h_used_percent"] = *normalized.Used5hPercent
		}
		if normalized.Reset5hSeconds != nil {
			updates["codex_5h_reset_after_seconds"] = *normalized.Reset5hSeconds
		}
		if normalized.Window5hMinutes != nil {
			updates["codex_5h_window_minutes"] = *normalized.Window5hMinutes
		}
		if normalized.Used7dPercent != nil {
			updates["codex_7d_used_percent"] = *normalized.Used7dPercent
		}
		if normalized.Reset7dSeconds != nil {
			updates["codex_7d_reset_after_seconds"] = *normalized.Reset7dSeconds
		}
		if normalized.Window7dMinutes != nil {
			updates["codex_7d_window_minutes"] = *normalized.Window7dMinutes
		}
		if reset5hAt := codexResetAtRFC3339(baseTime, normalized.Reset5hSeconds); reset5hAt != nil {
			updates["codex_5h_reset_at"] = *reset5hAt
		}
		if reset7dAt := codexResetAtRFC3339(baseTime, normalized.Reset7dSeconds); reset7dAt != nil {
			updates["codex_7d_reset_at"] = *reset7dAt
		}
	}

	return updates
}

// updateCodexUsageSnapshot saves the Codex usage snapshot to account's Extra field
func (s *OpenAIGatewayService) updateCodexUsageSnapshot(ctx context.Context, accountID int64, snapshot *OpenAICodexUsageSnapshot) {
	if snapshot == nil {
		return
	}
	if s == nil || s.accountRepo == nil {
		return
	}

	now := time.Now()
	updates := buildCodexUsageExtraUpdates(snapshot, now)
	if len(updates) == 0 {
		return
	}
	if !s.getCodexSnapshotThrottle().Allow(accountID, now) {
		return
	}

	go func() {
		updateCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.accountRepo.UpdateExtra(updateCtx, accountID, updates); err == nil {
			notifyOpenAIAutoReset(accountID)
		}
	}()
}

func (s *OpenAIGatewayService) UpdateCodexUsageSnapshotFromHeaders(ctx context.Context, accountID int64, headers http.Header) {
	if accountID <= 0 || headers == nil {
		return
	}
	if snapshot := ParseCodexRateLimitHeaders(headers); snapshot != nil {
		s.updateCodexUsageSnapshot(ctx, accountID, snapshot)
	}
}

func getOpenAIReasoningEffortFromReqBody(reqBody map[string]any, requestedModel string) (value string, present bool) {
	if reqBody == nil {
		return "", false
	}

	// Primary: reasoning.effort
	if reasoning, ok := reqBody["reasoning"].(map[string]any); ok {
		if effort, ok := reasoning["effort"].(string); ok {
			return normalizeOpenAIReasoningEffortForModel(effort, requestedModel), true
		}
	}

	// Fallback: some clients may use a flat field.
	if effort, ok := reqBody["reasoning_effort"].(string); ok {
		return normalizeOpenAIReasoningEffortForModel(effort, requestedModel), true
	}

	return "", false
}

func deriveOpenAIReasoningEffortFromModel(model string) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}

	modelID := strings.TrimSpace(model)
	if strings.Contains(modelID, "/") {
		parts := strings.Split(modelID, "/")
		modelID = parts[len(parts)-1]
	}

	parts := strings.FieldsFunc(strings.ToLower(modelID), func(r rune) bool {
		switch r {
		case '-', '_', ' ':
			return true
		default:
			return false
		}
	})
	if len(parts) == 0 {
		return ""
	}

	return normalizeOpenAIReasoningEffortForModel(parts[len(parts)-1], modelID)
}

func extractOpenAIRequestMetaFromBody(body []byte) (model string, stream bool, promptCacheKey string) {
	if len(body) == 0 {
		return "", false, ""
	}

	model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	stream = gjson.GetBytes(body, "stream").Bool()
	promptCacheKey = strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String())
	return model, stream, promptCacheKey
}

// normalizeOpenAIResponsesWebSocketCompatibilityBody 对 WS 入站 response.create
// 报文做与 HTTP 转发路径一致的兼容归一化。当前覆盖工具 Schema 净化；后续
// namespace / Responses Lite 归一化也接在这里，保证两条路径共用同一入口。
// 非 OpenAI 平台账号不走 WS 原生链路（Grok 强制 HTTP bridge），保持原样。
func normalizeOpenAIResponsesWebSocketCompatibilityBody(body []byte, account *Account, responsesLite bool) ([]byte, bool, error) {
	return normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, account, openAIResponsesCompatibilityOptions{ResponsesLite: responsesLite})
}

type openAIResponsesCompatibilityOptions struct {
	ResponsesLite            bool
	Compact                  bool
	DeferOrphanOutputCleanup bool // HTTP bridge follow-up can supply missing context from this socket's replay.
}

func normalizeOpenAIResponsesCompatibilityBodyWithOptions(body []byte, account *Account, opts openAIResponsesCompatibilityOptions) ([]byte, bool, error) {
	responsesLite := opts.ResponsesLite
	if account == nil || !account.IsOpenAI() {
		return body, false, nil
	}
	normalized, changed, err := sanitizeOpenAIResponsesToolSchemasForPlatform(body, account.Platform)
	if err != nil {
		return normalized, changed, err
	}
	if account.IsOpenAIOAuthLike() {
		if next, legacyChanged, legacyErr := normalizeOpenAIResponsesLegacyIngress(normalized); legacyErr != nil {
			return body, false, legacyErr
		} else if legacyChanged {
			normalized = next
			changed = true
		}
		if next, metadataChanged, metadataErr := stripOpenAIInternalInputMetadataBytes(normalized); metadataErr != nil {
			return body, false, metadataErr
		} else if metadataChanged {
			normalized = next
			changed = true
		}
		if !opts.DeferOrphanOutputCleanup && openAIResponsesInputMayNeedOrphanCleanup(normalized) {
			orphanSafeBody, orphanChanged, orphanErr := sanitizeOpenAIResponsesOrphanCompatBody(normalized)
			if orphanErr != nil {
				return body, false, orphanErr
			}
			normalized = orphanSafeBody
			changed = changed || orphanChanged
		}
	}
	// This entry services passthrough and WS payloads that bypass the Codex
	// transform, so the full input graph is repaired for both API-key and OAuth
	// accounts here. The HTTP non-passthrough OAuth path keeps using the Codex
	// transform's item_reference pairing instead.
	if next, idsChanged, idsErr := sanitizeOpenAIResponsesInputItemIDs(normalized); idsErr != nil {
		return body, false, fmt.Errorf("sanitize websocket Responses input item IDs: %w", idsErr)
	} else if idsChanged {
		normalized = next
		changed = true
	}
	if account.IsOpenAIOAuthLike() && !opts.Compact {
		webSearchBody, webSearchChanged, webSearchErr := ensureOpenAIOAuthWebSearchToolForHistoryBody(normalized, responsesLite)
		if webSearchErr != nil {
			return body, false, fmt.Errorf("normalize web search history: %w", webSearchErr)
		}
		normalized = webSearchBody
		changed = changed || webSearchChanged
	}
	if !responsesLite {
		return normalized, changed, nil
	}
	liteBody, liteChanged, err := normalizeOpenAIResponsesLitePayloadForAccount(normalized, account)
	return liteBody, changed || liteChanged, err
}

func stripOpenAIInternalInputMetadata(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	input, ok := reqBody["input"].([]any)
	if !ok {
		return false
	}
	changed := false
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if _, exists := item["internal_chat_message_metadata_passthrough"]; exists {
			delete(item, "internal_chat_message_metadata_passthrough")
			changed = true
		}
	}
	return changed
}

func stripOpenAIInternalInputMetadataBytes(body []byte) ([]byte, bool, error) {
	if !gjson.GetBytes(body, "input").IsArray() {
		return body, false, nil
	}
	normalized := body
	changed := false
	for i, item := range gjson.GetBytes(normalized, "input").Array() {
		if !item.IsObject() || !item.Get("internal_chat_message_metadata_passthrough").Exists() {
			continue
		}
		next, err := sjson.DeleteBytes(normalized, fmt.Sprintf("input.%d.internal_chat_message_metadata_passthrough", i))
		if err != nil {
			return body, false, fmt.Errorf("strip oauth input metadata: %w", err)
		}
		normalized, changed = next, true
	}
	return normalized, changed, nil
}

func normalizeOpenAIOAuthResponsesCompatibilityFields(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	changed := false
	if input, hasInput := reqBody["input"]; !hasInput || input == nil {
		// Only the legacy string alias maps to input; object prompt templates
		// (e.g. {"id":"pmpt_...","variables":{...}}) and other shapes must be
		// preserved untouched in reqBody["prompt"].
		if prompt, ok := reqBody["prompt"].(string); ok {
			reqBody["input"] = prompt
			delete(reqBody, "prompt")
			changed = true
		}
	}
	return stripOpenAIInternalInputMetadata(reqBody) || changed
}

func normalizeOpenAIOAuthResponsesCompatibilityBody(body []byte) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, err
	}
	if !normalizeOpenAIOAuthResponsesCompatibilityFields(reqBody) {
		return body, false, nil
	}
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, err
	}
	return normalized, true, nil
}

// normalizeOpenAIPassthroughOAuthBody 将透传 OAuth 请求体收敛为旧链路关键行为：
// 1) 删除 ChatGPT internal API 不支持的顶层 Responses 参数
// 2) store=false 3) 非 compact 保持 stream=true；compact 强制 stream=false
func normalizeOpenAIPassthroughOAuthBody(body []byte, compact bool) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}

	normalized := body
	changed := false

	for _, field := range openAIChatGPTInternalUnsupportedFields {
		if value := gjson.GetBytes(normalized, field); !value.Exists() {
			continue
		}
		next, err := sjson.DeleteBytes(normalized, field)
		if err != nil {
			return body, false, fmt.Errorf("normalize passthrough body delete %s: %w", field, err)
		}
		normalized = next
		changed = true
	}

	if inputResult := gjson.GetBytes(normalized, "input"); inputResult.Exists() {
		switch {
		case inputResult.Type == gjson.String:
			text := inputResult.String()
			var inputValue any
			if strings.TrimSpace(text) != "" {
				inputValue = []map[string]any{{"type": "message", "role": "user", "content": text}}
			} else {
				inputValue = []any{}
			}
			next, err := sjson.SetBytes(normalized, "input", inputValue)
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body input string: %w", err)
			}
			normalized, changed = next, true
		case inputResult.Type == gjson.JSON && !inputResult.IsArray():
			next, err := sjson.SetRawBytes(normalized, "input", []byte("["+inputResult.Raw+"]"))
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body input object: %w", err)
			}
			normalized, changed = next, true
		}
	}

	if metadataBody, metadataChanged, metadataErr := stripOpenAIInternalInputMetadataBytes(normalized); metadataErr != nil {
		return body, false, metadataErr
	} else if metadataChanged {
		normalized, changed = metadataBody, true
	}

	if compact {
		if store := gjson.GetBytes(normalized, "store"); store.Exists() {
			next, err := sjson.DeleteBytes(normalized, "store")
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body delete store: %w", err)
			}
			normalized = next
			changed = true
		}
		if stream := gjson.GetBytes(normalized, "stream"); stream.Exists() {
			next, err := sjson.DeleteBytes(normalized, "stream")
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body delete stream: %w", err)
			}
			normalized = next
			changed = true
		}
	} else {
		if store := gjson.GetBytes(normalized, "store"); !store.Exists() || store.Type != gjson.False {
			next, err := sjson.SetBytes(normalized, "store", false)
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body store=false: %w", err)
			}
			normalized = next
			changed = true
		}
		if stream := gjson.GetBytes(normalized, "stream"); !stream.Exists() || stream.Type != gjson.True {
			next, err := sjson.SetBytes(normalized, "stream", true)
			if err != nil {
				return body, false, fmt.Errorf("normalize passthrough body stream=true: %w", err)
			}
			normalized = next
			changed = true
		}
	}

	return normalized, changed, nil
}

func isOpenAICodexModel(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "codex")
}

func extractOpenAIReasoningEffortFromBody(body []byte, requestedModel string) *string {
	// gjson string results may alias the request buffer; clone before storing
	// them in forwarding results so a queued usage task cannot retain the body.
	reasoningEffort := strings.Clone(strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String()))
	if reasoningEffort == "" {
		reasoningEffort = strings.Clone(strings.TrimSpace(gjson.GetBytes(body, "reasoning_effort").String()))
	}
	if reasoningEffort != "" {
		normalized := normalizeOpenAIReasoningEffortForModel(reasoningEffort, requestedModel)
		if normalized == "" {
			return nil
		}
		return &normalized
	}

	value := deriveOpenAIReasoningEffortFromModel(requestedModel)
	if value == "" {
		return nil
	}
	return &value
}

func extractOpenAIServiceTier(reqBody map[string]any) *string {
	if reqBody == nil {
		return nil
	}
	raw, ok := reqBody["service_tier"].(string)
	if !ok {
		return nil
	}
	return normalizeOpenAIServiceTier(raw)
}

func extractOpenAIServiceTierFromBody(body []byte) *string {
	if len(body) == 0 {
		return nil
	}
	return normalizeOpenAIServiceTier(strings.Clone(gjson.GetBytes(body, "service_tier").String()))
}

func normalizeOpenAIServiceTier(raw string) *string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return nil
	}
	if value == "fast" {
		value = "priority"
	}
	// 放过 OpenAI 官方文档定义的所有合法 tier 值：priority/flex/auto/default/scale。
	// 对 Codex 客户端零影响（Codex 只发 priority 或 flex，见 codex-rs/core/src/client.rs），
	// 但能让直连 OpenAI SDK 的用户透传 auto/default/scale 以便抓包/调试。
	// 真未知值仍返回 nil，由 normalizeResponsesBodyServiceTier 从 body 中删除。
	switch value {
	case "priority", "flex", "auto", "default", "scale":
		return &value
	default:
		return nil
	}
}

// OpenAIFastBlockedError indicates a request was rejected by the OpenAI fast
// policy (action=block). Mirrors BetaBlockedError on the Claude side.
type OpenAIFastBlockedError struct {
	Message string
}

func (e *OpenAIFastBlockedError) Error() string { return e.Message }

// evaluateOpenAIFastPolicy returns the action and error message that should be
// applied for a request with the given account/model/service_tier. When the
// policy service is unavailable or no rule matches, it returns
// (BetaPolicyActionPass, "") so callers can short-circuit safely.
//
// Matching rules:
//   - Scope filters by account type (all / oauth / apikey / bedrock)
//   - ServiceTier must be empty (= any), "all", or equal the normalized tier
//   - ModelWhitelist narrows the rule to specific models; FallbackAction
//     handles the non-matching case (default: pass)
//
// 与 Claude BetaPolicy 的差异（保留首条匹配 short-circuit）：
//   - BetaPolicy 处理的是 anthropic-beta header 中的 token 集合，不同
//     规则可能针对不同 token，filter 需要累加成 set；block 则 first-match。
//   - OpenAI fast policy 操作的是单个字段 service_tier：filter 即删字段，
//     没有可累加的对象。一次请求只携带一个 service_tier，规则的 tier
//     维度天然互斥；同一 (scope, tier) 下若多条规则的 model whitelist
//     发生重叠，admin 可通过规则顺序明确意图。因此采用 first-match 而
//     非 BetaPolicy 那样的"block 覆盖 filter 覆盖 pass"语义。
func (s *OpenAIGatewayService) evaluateOpenAIFastPolicy(ctx context.Context, account *Account, model, serviceTier string) (action, errMsg string) {
	if s == nil || s.settingService == nil {
		return BetaPolicyActionPass, ""
	}
	tier := strings.ToLower(strings.TrimSpace(serviceTier))
	if tier == "" {
		return BetaPolicyActionPass, ""
	}
	settings := openAIFastPolicySettingsFromContext(ctx)
	if settings == nil {
		fetched, err := s.settingService.GetOpenAIFastPolicySettings(ctx)
		if err != nil || fetched == nil {
			return BetaPolicyActionPass, ""
		}
		settings = fetched
	}
	return evaluateOpenAIFastPolicyWithSettings(settings, openAIFastPolicyUserID(ctx), account, model, tier)
}

// shouldForceOpenAIFastPriorityForMissingTier reports whether a request that
// omitted service_tier should be upgraded to priority. This is opt-in through
// the dedicated "missing" tier matcher; legacy "all" rules apply only to
// requests that explicitly selected a recognized tier.
// V07-T34: Also check if the group has ForceOpenAIFast enabled.
func (s *OpenAIGatewayService) shouldForceOpenAIFastPriorityForMissingTier(ctx context.Context, account *Account, model string) bool {
	if account == nil || account.Platform != PlatformOpenAI {
		return false
	}
	if openAIGroupForcesFast(ctx, account) {
		return true
	}
	if s == nil || s.settingService == nil {
		return false
	}
	action, _ := s.evaluateOpenAIFastPolicy(ctx, account, model, OpenAIFastTierMissing)
	return action == OpenAIFastPolicyActionForcePriority
}

// openAIGroupForcesFast reports whether the trusted request group forces
// service_tier=priority. Group force is applied before the global policy; the
// policy remains authoritative and may still pass, filter, or block.
func openAIGroupForcesFast(ctx context.Context, account *Account) bool {
	if ctx == nil || account == nil || account.Platform != PlatformOpenAI {
		return false
	}
	group, _ := ctx.Value(ctxkey.Group).(*Group)
	return IsGroupContextValid(group) && groupSupportsOpenAIFast(group.Platform) && group.ForceOpenAIFast
}

// openAIFastPolicyUserID returns the trusted Sub2API user ID set by the API key
// middleware. The request body "user" field is never used for this.
func openAIFastPolicyUserID(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	if userID <= 0 {
		return 0
	}
	return userID
}

// evaluateOpenAIFastPolicyWithSettings is the pure-function core extracted so
// long-lived sessions (e.g. WS) can prefetch settings once and avoid hitting
// the settingService on every frame. See WSSession entry and
// openAIFastPolicySettingsFromContext for the caching glue.
//
// User-scoped rules (non-empty UserIDs) are evaluated before global rules.
// Within each group, the first matching rule in configured order wins.
func evaluateOpenAIFastPolicyWithSettings(settings *OpenAIFastPolicySettings, userID int64, account *Account, model, tier string) (action, errMsg string) {
	if settings == nil {
		return BetaPolicyActionPass, ""
	}
	isOAuth := account != nil && account.IsOAuth()
	isBedrock := account != nil && account.IsBedrock()
	for _, userScoped := range []bool{true, false} {
		for _, rule := range settings.Rules {
			if (len(rule.UserIDs) > 0) != userScoped || !openAIFastPolicyUserMatches(rule.UserIDs, userID) {
				continue
			}
			if !betaPolicyScopeMatches(rule.Scope, isOAuth, isBedrock) {
				continue
			}
			ruleTier := strings.ToLower(strings.TrimSpace(rule.ServiceTier))
			if tier == OpenAIFastTierMissing {
				// "missing" only matches an explicit missing-tier rule. "all" does not expand to it.
				if ruleTier != OpenAIFastTierMissing {
					continue
				}
			} else if ruleTier != "" && ruleTier != OpenAIFastTierAny && ruleTier != tier {
				continue
			}
			if rule.Action == OpenAIFastPolicyActionForcePriority {
				return OpenAIFastPolicyActionForcePriority, ""
			}
			eff := BetaPolicyRule{
				Action:               rule.Action,
				ErrorMessage:         rule.ErrorMessage,
				ModelWhitelist:       rule.ModelWhitelist,
				FallbackAction:       rule.FallbackAction,
				FallbackErrorMessage: rule.FallbackErrorMessage,
			}
			return resolveRuleAction(eff, model)
		}
	}
	return BetaPolicyActionPass, ""
}

// openAIFastPolicyUserMatches reports whether a rule applies to userID.
// An empty rule list applies to every user.
func openAIFastPolicyUserMatches(ruleUserIDs []int64, userID int64) bool {
	if len(ruleUserIDs) == 0 {
		return true
	}
	for _, ruleUserID := range ruleUserIDs {
		if ruleUserID == userID {
			return true
		}
	}
	return false
}

// openAIFastPolicyCtxKey 是 context 中预取的 OpenAIFastPolicySettings 缓存
// 键，仅用于 WebSocket 长会话内多帧复用同一份策略快照，避免每帧 DB 命中。
//
// Trade-off：策略变更不会影响当前 WS session（只影响新 session）。这是
// 有意为之 —— 对长会话来说，"策略一致性"比"立刻生效"更重要，且 Claude
// BetaPolicy 的 gin.Context 缓存也是同样取舍。需要 hot-reload 时管理员
// 可以通过踢断 session 强制刷新。
type openAIFastPolicyCtxKeyType struct{}

var openAIFastPolicyCtxKey = openAIFastPolicyCtxKeyType{}

// withOpenAIFastPolicyContext 将一份 settings 快照绑定到 context，供该 ctx
// 衍生 goroutine 中的 evaluateOpenAIFastPolicy 复用。
func withOpenAIFastPolicyContext(ctx context.Context, settings *OpenAIFastPolicySettings) context.Context {
	if ctx == nil || settings == nil {
		return ctx
	}
	return context.WithValue(ctx, openAIFastPolicyCtxKey, settings)
}

func openAIFastPolicySettingsFromContext(ctx context.Context) *OpenAIFastPolicySettings {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(openAIFastPolicyCtxKey).(*OpenAIFastPolicySettings); ok {
		return v
	}
	return nil
}

// applyOpenAIFastPolicyToBody applies the OpenAI fast policy to a raw request
// body. When action=filter it removes the service_tier field; when
// action=block it returns (body, *OpenAIFastBlockedError). On pass it
// normalizes the service_tier value (e.g. client alias "fast" → "priority"),
// rewriting the body so the upstream receives a slug it recognizes.
//
// Rationale for normalize-on-pass: chat-completions / messages 入口在调用本
// 函数之前已经通过 normalizeResponsesBodyServiceTier 把 service_tier 归一化
// 到了上游可识别值；passthrough（OpenAI 自动透传） / native /responses 等
// 入口没有这一前置步骤，pass 路径下若不在此处归一化，"fast" 就会被原样
// 透传到 OpenAI 上游导致 400/拒绝。把归一化收敛到本函数，所有入口行为一致。
func (s *OpenAIGatewayService) applyOpenAIFastPolicyToBody(ctx context.Context, account *Account, model string, body []byte) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}

	// V07-T34: Group force sets priority first; the global policy below remains
	// authoritative and may still pass, filter, or block the final value.
	if openAIGroupForcesFast(ctx, account) {
		updated, err := sjson.SetBytes(body, "service_tier", OpenAIFastTierPriority)
		if err != nil {
			return body, fmt.Errorf("force group service_tier priority on body: %w", err)
		}
		body = updated
	}

	rawTier := gjson.GetBytes(body, "service_tier").String()
	if rawTier == "" {
		if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, model) {
			updated, err := sjson.SetBytes(body, "service_tier", OpenAIFastTierPriority)
			if err != nil {
				return body, fmt.Errorf("force missing service_tier priority on body: %w", err)
			}
			return updated, nil
		}
		return body, nil
	}
	normTier := normalizedOpenAIServiceTierValue(rawTier)
	if normTier == "" {
		return body, nil
	}
	action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, model, normTier)
	switch action {
	case BetaPolicyActionBlock:
		msg := errMsg
		if msg == "" {
			msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, model)
		}
		return body, &OpenAIFastBlockedError{Message: msg}
	case BetaPolicyActionFilter:
		trimmed, err := sjson.DeleteBytes(body, "service_tier")
		if err != nil {
			return body, fmt.Errorf("strip service_tier from body: %w", err)
		}
		return trimmed, nil
	case OpenAIFastPolicyActionForcePriority:
		updated, err := sjson.SetBytes(body, "service_tier", OpenAIFastTierPriority)
		if err != nil {
			return body, fmt.Errorf("force service_tier priority on body: %w", err)
		}
		return updated, nil
	default:
		// pass：把别名（如 "fast"）写回为规范值（"priority"）。
		if normTier == rawTier {
			return body, nil
		}
		updated, err := sjson.SetBytes(body, "service_tier", normTier)
		if err != nil {
			return body, fmt.Errorf("normalize service_tier on pass: %w", err)
		}
		return updated, nil
	}
}

// writeOpenAIFastPolicyBlockedResponse writes a 403 JSON response for a
// request blocked by the OpenAI fast policy.
func writeOpenAIFastPolicyBlockedResponse(c *gin.Context, err *OpenAIFastBlockedError) {
	if c == nil || err == nil {
		return
	}
	MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	if StopOpenAICompactSSEKeepaliveCommitted(c) {
		MarkOpsStreamErrorValue(c, OpsStreamError{
			ErrType:        "permission_error",
			Message:        err.Message,
			IntendedStatus: http.StatusForbidden,
			RequestScoped:  true,
		})
		writeOpenAICompactSSEFailureMessage(c, http.StatusForbidden, "permission_error", err.Message)
		return
	}
	writeOpenAIJSONResponse(c, http.StatusForbidden, gin.H{
		"error": gin.H{
			"type":    "permission_error",
			"message": err.Message,
		},
	})
}

// applyOpenAIFastPolicyToWSResponseCreate evaluates the OpenAI fast policy
// against a single client→upstream WebSocket frame whose top-level
// "type"=="response.create". It mirrors the HTTP-side
// applyOpenAIFastPolicyToBody contract but operates on a Realtime/Responses
// WS payload:
//
//   - pass: keeps service_tier, normalizing aliases such as "fast" to "priority"
//   - filter: returns a copy with top-level service_tier removed
//   - block: returns (frame, *OpenAIFastBlockedError)
//
// Only frames whose "type" field strictly equals "response.create" are
// inspected/mutated. Any other frame type — including the empty string —
// passes through untouched. The OpenAI Realtime client-event spec requires
// "type" to be set, so an empty type is treated as a malformed frame we do
// not police; the upstream is the source of truth for rejecting it.
//
// service_tier lives at the top level of response.create — same as the
// Responses HTTP body shape (see openai_gateway_chat_completions.go:304 +
// extractOpenAIServiceTierFromBody at line 5593, and the test fixture at
// openai_ws_forwarder_ingress_session_test.go:402). We therefore only need
// to inspect / strip the top-level field; there is no nested form in the
// schema today.
//
// The caller is responsible for choosing the upstream model passed in —
// this helper does not re-derive it.
func (s *OpenAIGatewayService) applyOpenAIFastPolicyToWSResponseCreate(
	ctx context.Context,
	account *Account,
	model string,
	frame []byte,
) ([]byte, *OpenAIFastBlockedError, error) {
	if len(frame) == 0 {
		return frame, nil, nil
	}
	if !gjson.ValidBytes(frame) {
		return frame, nil, nil
	}
	frameType := strings.TrimSpace(gjson.GetBytes(frame, "type").String())
	// Strict match: only response.create is policy-checked. Empty / other
	// types pass through untouched so we never accidentally strip fields
	// from response.cancel, conversation.item.create, or any future
	// client-event the spec adds. The Realtime spec requires "type" on
	// every client event, so an empty type is malformed input — let the
	// upstream reject it rather than guessing at our layer.
	if frameType != "response.create" {
		return frame, nil, nil
	}

	// V07-T34: Group force sets priority first; the global policy below remains
	// authoritative and may still pass, filter, or block the final value.
	if openAIGroupForcesFast(ctx, account) {
		updated, err := sjson.SetBytes(frame, "service_tier", OpenAIFastTierPriority)
		if err != nil {
			return frame, nil, fmt.Errorf("force group service_tier priority in WS frame: %w", err)
		}
		frame = updated
	}

	rawTier := gjson.GetBytes(frame, "service_tier").String()
	if rawTier == "" {
		if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, model) {
			updated, err := sjson.SetBytes(frame, "service_tier", OpenAIFastTierPriority)
			if err != nil {
				return frame, nil, fmt.Errorf("force missing service_tier priority in ws frame: %w", err)
			}
			return updated, nil, nil
		}
		return frame, nil, nil
	}
	normTier := normalizedOpenAIServiceTierValue(rawTier)
	if normTier == "" {
		return frame, nil, nil
	}
	action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, model, normTier)
	switch action {
	case BetaPolicyActionBlock:
		msg := errMsg
		if msg == "" {
			msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, model)
		}
		return frame, &OpenAIFastBlockedError{Message: msg}, nil
	case BetaPolicyActionFilter:
		trimmed, err := sjson.DeleteBytes(frame, "service_tier")
		if err != nil {
			return frame, nil, fmt.Errorf("strip service_tier from ws frame: %w", err)
		}
		return trimmed, nil, nil
	case OpenAIFastPolicyActionForcePriority:
		updated, err := sjson.SetBytes(frame, "service_tier", OpenAIFastTierPriority)
		if err != nil {
			return frame, nil, fmt.Errorf("force service_tier priority in ws frame: %w", err)
		}
		return updated, nil, nil
	default:
		if normTier == rawTier {
			return frame, nil, nil
		}
		updated, err := sjson.SetBytes(frame, "service_tier", normTier)
		if err != nil {
			return frame, nil, fmt.Errorf("normalize service_tier in ws frame: %w", err)
		}
		return updated, nil, nil
	}
}

// newOpenAIFastPolicyWSEventID returns a Realtime-style event_id for a
// server-emitted error event. Matches the loose "evt_<rand>" convention used
// by upstream Realtime servers; the exact value is not load-bearing and is
// only required for client-side log correlation. We reuse the existing
// google/uuid dependency rather than pulling a new one.
func newOpenAIFastPolicyWSEventID() string {
	id, err := uuid.NewRandom()
	if err != nil {
		// Extremely unlikely; fall back to a fixed prefix so the field is
		// still non-empty and the schema stays self-consistent.
		return "evt_openai_fast_policy"
	}
	// Strip dashes so it visually matches "evt_<hex>" rather than UUID v4
	// canonical form, mirroring what real Realtime traces look like.
	return "evt_" + strings.ReplaceAll(id.String(), "-", "")
}

// buildOpenAIFastPolicyBlockedWSEvent renders an OpenAI Realtime/Responses
// style "error" event payload for a request blocked by the OpenAI fast
// policy. The shape mirrors Realtime error events as observed in upstream
// traces and per the spec's server "error" event:
//
//	{
//	  "event_id": "evt_<random>",
//	  "type": "error",
//	  "error": {
//	    "type": "invalid_request_error",
//	    "code": "policy_violation",
//	    "message": "..."
//	  }
//	}
//
// event_id lets clients correlate the rejection in their logs; "code" gives
// programmatic clients a stable identifier (HTTP-side equivalent is the
// 403 permission_error JSON body).
func buildOpenAIFastPolicyBlockedWSEvent(err *OpenAIFastBlockedError) []byte {
	if err == nil {
		return nil
	}
	eventID := newOpenAIFastPolicyWSEventID()
	payload, mErr := json.Marshal(map[string]any{
		"event_id": eventID,
		"type":     "error",
		"error": map[string]any{
			"type":    "invalid_request_error",
			"code":    "policy_violation",
			"message": err.Message,
		},
	})
	if mErr != nil {
		// Fallback to a minimal hand-rolled payload; Marshal of the literal
		// shape above should never fail in practice.
		return []byte(`{"event_id":"` + eventID + `","type":"error","error":{"type":"invalid_request_error","code":"policy_violation","message":"openai fast policy blocked this request"}}`)
	}
	return payload
}

// openAIRequestBodyMayContainImageInput is a cheap raw precheck used to avoid a
// full decode for Spark validation on every request. Escaped JSON is handled by
// gjson so input_image / image_url spellings survive unicode escapes.
func openAIRequestBodyMayContainImageInput(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	input := gjson.GetBytes(body, "input")
	messages := gjson.GetBytes(body, "messages.#-1")
	return openAIJSONValueMayContainImageInput(input) || openAIJSONValueMayContainImageInput(messages)
}

// openAIRequestBodyMayContainEmptyBase64InputImage keeps the empty-base64
// sanitizer off the hot path: only bodies that may carry an input_image token
// (including unicode-escaped spellings) are decoded.
func openAIRequestBodyMayContainEmptyBase64InputImage(body []byte) bool {
	if len(body) == 0 || !openAIRequestBodyMayContainInputImageToken(body) {
		return false
	}
	input := openAIJSONLastField(gjson.Parse(openAIWSPayloadStringView(body)), "input")
	return openAIJSONValueMayContainEmptyBase64InputImage(input)
}

func openAIRequestBodyMayContainInputImageToken(body []byte) bool {
	if bytes.Contains(body, []byte("input_image")) {
		return true
	}
	// JSON strings may escape any character; defer to a gjson scan for \u.
	return bytes.Contains(body, []byte("\\u"))
}

func openAIJSONValueMayContainEmptyBase64InputImage(value gjson.Result) bool {
	if !value.Exists() {
		return false
	}
	if value.IsArray() {
		found := false
		value.ForEach(func(_, item gjson.Result) bool {
			if openAIJSONValueMayContainEmptyBase64InputImage(item) {
				found = true
				return false
			}
			return true
		})
		return found
	}
	if value.IsObject() {
		if strings.TrimSpace(value.Get("type").String()) == "input_image" && isEmptyBase64DataURI(value.Get("image_url").String()) {
			return true
		}
		return openAIJSONValueMayContainEmptyBase64InputImage(value.Get("content"))
	}
	return false
}

func sanitizeEmptyBase64InputImagesInOpenAIBody(body []byte) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte("input_image")) && !bytes.Contains(body, []byte(`\u`)) {
		return body, false, nil
	}
	if json.Valid(body) && !openAIRequestHasEmptyBase64InputImage(body) {
		return body, false, nil
	}

	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("sanitize request body: %w", err)
	}
	if !sanitizeEmptyBase64InputImagesInOpenAIRequestBodyMap(reqBody) {
		return body, false, nil
	}
	normalized, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize sanitized request body: %w", err)
	}
	return normalized, true, nil
}

// Inspect only the two shapes the sanitizer actually edits, borrowing the raw
// bytes so a valid base64 attachment does not incur a full input decode.
func openAIRequestHasEmptyBase64InputImage(body []byte) bool {
	input := openAIJSONLastField(gjson.Parse(openAIWSPayloadStringView(body)), "input")
	return openAIJSONArrayAny(input, func(item gjson.Result) bool {
		return openAIJSONIsEmptyBase64Image(item) ||
			openAIJSONArrayAny(openAIJSONLastField(item, "content"), openAIJSONIsEmptyBase64Image)
	})
}

func openAIJSONLastField(object gjson.Result, field string) (result gjson.Result) {
	if object.IsObject() {
		object.ForEach(func(key, value gjson.Result) bool {
			if key.Str == field {
				result = value
			}
			return true
		})
	}
	return result
}

func openAIJSONArrayAny(array gjson.Result, match func(gjson.Result) bool) bool {
	if !array.IsArray() {
		return false
	}
	found := false
	array.ForEach(func(_ gjson.Result, item gjson.Result) bool {
		found = match(item)
		return !found
	})
	return found
}

func openAIJSONIsEmptyBase64Image(item gjson.Result) bool {
	if openAIJSONString(openAIJSONLastField(item, "type")) != "input_image" {
		return false
	}
	url := openAIJSONLastField(item, "image_url")
	return url.Type == gjson.String && isEmptyBase64DataURI(url.Str)
}

func sanitizeEmptyBase64InputImagesInOpenAIRequestBodyMap(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	input, ok := reqBody["input"]
	if !ok {
		return false
	}
	normalizedInput, changed := sanitizeEmptyBase64InputImagesInOpenAIInput(input)
	if !changed {
		return false
	}
	reqBody["input"] = normalizedInput
	return true
}

func sanitizeEmptyBase64InputImagesInOpenAIInput(input any) (any, bool) {
	items, ok := input.([]any)
	if !ok {
		return input, false
	}

	normalizedItems := make([]any, 0, len(items))
	changed := false
	for _, item := range items {
		itemMap, ok := item.(map[string]any)
		if !ok {
			normalizedItems = append(normalizedItems, item)
			continue
		}
		if shouldDropEmptyBase64InputImagePart(itemMap) {
			changed = true
			continue
		}
		content, ok := itemMap["content"]
		if !ok {
			normalizedItems = append(normalizedItems, itemMap)
			continue
		}
		parts, ok := content.([]any)
		if !ok {
			normalizedItems = append(normalizedItems, itemMap)
			continue
		}

		normalizedParts := make([]any, 0, len(parts))
		itemChanged := false
		for _, part := range parts {
			if shouldDropEmptyBase64InputImagePart(part) {
				changed = true
				itemChanged = true
				continue
			}
			normalizedParts = append(normalizedParts, part)
		}
		if itemChanged {
			if len(normalizedParts) == 0 {
				continue
			}
			itemMap["content"] = normalizedParts
		}
		normalizedItems = append(normalizedItems, itemMap)
	}
	if !changed {
		return input, false
	}
	return normalizedItems, true
}

func shouldDropEmptyBase64InputImagePart(part any) bool {
	partMap, ok := part.(map[string]any)
	if !ok {
		return false
	}
	typeValue, _ := partMap["type"].(string)
	if strings.TrimSpace(typeValue) != "input_image" {
		return false
	}
	imageURL, _ := partMap["image_url"].(string)
	return isEmptyBase64DataURI(imageURL)
}

func isEmptyBase64DataURI(raw string) bool {
	if !strings.HasPrefix(raw, "data:") {
		return false
	}
	rest := strings.TrimPrefix(raw, "data:")
	semicolonIdx := strings.Index(rest, ";")
	if semicolonIdx < 0 {
		return false
	}
	rest = rest[semicolonIdx+1:]
	if !strings.HasPrefix(rest, "base64,") {
		return false
	}
	return strings.TrimSpace(strings.TrimPrefix(rest, "base64,")) == ""
}

// openAIParsedRequestBodyCache binds a parsed map written by getOpenAIRequestBodyMap
// to the exact body bytes it came from.
type openAIParsedRequestBodyCache struct {
	bodyHash uint64
	bodyLen  int
	reqBody  map[string]any
}

func getOpenAIRequestBodyMap(c *gin.Context, body []byte) (map[string]any, error) {
	bodyHash := xxhash.Sum64(body)
	bodyLen := len(body)
	if c != nil {
		if cached, ok := c.Get(OpenAIParsedRequestBodyKey); ok {
			switch v := cached.(type) {
			case openAIParsedRequestBodyCache:
				// Reuse only a map parsed from these exact bytes. Failover or model
				// mapping may hand a different body to the same gin.Context.
				if v.reqBody != nil && v.bodyLen == bodyLen && v.bodyHash == bodyHash {
					return v.reqBody, nil
				}
			case map[string]any:
				// Caller-injected maps keep their existing trusted-cache semantics.
				if v != nil {
					return v, nil
				}
			}
		}
	}

	var reqBody map[string]any
	if err := json.Unmarshal(body, &reqBody); err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}
	if c != nil {
		c.Set(OpenAIParsedRequestBodyKey, openAIParsedRequestBodyCache{bodyHash: bodyHash, bodyLen: bodyLen, reqBody: reqBody})
	}
	return reqBody, nil
}

func releaseOpenAIParsedRequestBody(c *gin.Context) {
	if c == nil {
		return
	}
	delete(c.Keys, OpenAIParsedRequestBodyKey)
}

func extractOpenAIReasoningEffort(reqBody map[string]any, requestedModel string) *string {
	if value, present := getOpenAIReasoningEffortFromReqBody(reqBody, requestedModel); present {
		if value == "" {
			return nil
		}
		return &value
	}

	value := deriveOpenAIReasoningEffortFromModel(requestedModel)
	if value == "" {
		return nil
	}
	return &value
}

func normalizeOpenAIReasoningEffort(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return ""
	}

	// Normalize separators for "x-high"/"x_high" variants.
	value = strings.NewReplacer("-", "", "_", "", " ", "").Replace(value)

	switch value {
	case "none", "minimal":
		return ""
	case "low", "medium", "high":
		return value
	case "xhigh", "extrahigh", "max":
		return "xhigh"
	default:
		// Only store known effort levels for now to keep UI consistent.
		return ""
	}
}

// normalizeOpenAIReasoningEffortForModel keeps the explicit "max" effort
// distinct from xhigh for model families whose upstream scale publishes max.
// Other models retain the historical collapse so upstreams that do not publish
// max keep receiving a value they accept.
func normalizeOpenAIReasoningEffortForModel(raw, model string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "max") && supportsOpenAIReasoningEffortMax(model) {
		return "max"
	}
	return normalizeOpenAIReasoningEffort(raw)
}

// supportsOpenAIReasoningEffortMax reports model families whose upstream scale
// has a distinct max level. Other models keep the legacy max -> xhigh behavior.
func supportsOpenAIReasoningEffortMax(model string) bool {
	if isOpenAIGPT6AstraModel(model) || isOpenAIGPT56Model(model) {
		return true
	}

	normalized := strings.ToLower(lastOpenAIModelSegment(model))
	normalized = strings.ReplaceAll(normalized, "_", "-")
	switch {
	case strings.HasPrefix(normalized, "deepseek-v4"):
		return true
	case strings.HasPrefix(normalized, "glm-"):
		return true
	case isKimiFamilyModel(lastOpenAIModelSegment(model)):
		return true
	default:
		return false
	}
}

// isOpenAIGPT56Model reports whether the model belongs to one of the GPT-5.6
// families that publish a max reasoning effort (sol/terra/luna), including
// version suffixes and provider-prefixed spellings.
func isOpenAIGPT6AstraModel(model string) bool {
	normalized := canonicalizeOpenAIModelAliasSpelling(model)
	return normalized == "gpt-6" || normalized == "gpt-6-astra"
}

func isOpenAIGPT56Model(model string) bool {
	normalized := canonicalizeOpenAIModelAliasSpelling(model)
	for _, prefix := range []string{"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"} {
		if normalized == prefix || strings.HasPrefix(normalized, prefix+"-") {
			return true
		}
	}
	return false
}
