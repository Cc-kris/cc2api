// Package service provides business logic and domain services for the application.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/shopspring/decimal"
)

type Account struct {
	ID          int64
	Name        string
	Notes       *string
	Platform    string
	Type        string
	Credentials map[string]any
	Extra       map[string]any
	// Compact admin rows carry safe metadata while Credentials remains nil.
	OllamaCloudUsageEligible     bool
	OllamaCloudSessionConfigured bool
	OpenCodeGoUsageEligible      *bool `json:"-"`
	ProxyID                      *int64
	// ProxyFallbackOriginID is the proxy the account was moved off by expiry fallback.
	ProxyFallbackOriginID *int64
	Concurrency           int
	Priority              int
	// RateMultiplier 账号计费倍率（>=0，允许 0 表示该账号计费为 0）。
	// 使用指针用于兼容旧版本调度缓存（Redis）中缺字段的情况：nil 表示按 1.0 处理。
	RateMultiplier *float64
	// UpstreamCostMultiplier is the local procurement-cost fallback. It is not
	// the account billing multiplier and is never synchronized from upstream.
	UpstreamCostMultiplier          *decimal.Decimal
	UpstreamCostMultiplierUpdatedAt *time.Time
	UpstreamCostMultiplierChangeID  *int64
	UpstreamCostMultiplierSource    string
	CurrentFinanceProfileID         *int64
	FinanceCostMode                 string
	FinanceProtocolVersionID        *int64
	FinanceProtocolConfig           *FinanceProtocolConfig
	LoadFactor                      *int // 调度负载因子；nil 表示使用 Concurrency
	Status                          string
	ErrorMessage                    string
	LastUsedAt                      *time.Time
	ExpiresAt                       *time.Time
	AutoPauseOnExpired              bool
	CreatedAt                       time.Time
	UpdatedAt                       time.Time

	Schedulable bool

	RateLimitedAt    *time.Time
	RateLimitResetAt *time.Time
	OverloadUntil    *time.Time

	TempUnschedulableUntil  *time.Time
	TempUnschedulableReason string

	SessionWindowStart  *time.Time
	SessionWindowEnd    *time.Time
	SessionWindowStatus string

	ParentAccountID *int64
	QuotaDimension  string

	Proxy         *Proxy
	AccountGroups []AccountGroup
	GroupIDs      []int64
	Groups        []*Group

	// model_mapping 热路径缓存（非持久化字段）
	modelMappingCache               map[string]string
	modelMappingCacheReady          bool
	modelMappingCacheCredentialsPtr uintptr
	modelMappingCacheRawPtr         uintptr
	modelMappingCacheRawLen         int
	modelMappingCacheRawSig         uint64
	modelMappingCacheRuntimeVersion uint64
	modelMappingCacheShared         bool

	// header_overrides hot-path cache.
	headerOverrideCache               map[string]string
	headerOverrideCacheReady          bool
	headerOverrideCacheCredentialsPtr uintptr
	headerOverrideCacheRawPtr         uintptr
	headerOverrideCacheRawLen         int
	headerOverrideCacheRawSig         uint64
}

const (
	TempUnschedScopeAccount = "account"
	TempUnschedScopeModel   = "model"
)

const (
	QuotaDimensionGlobal = "global"
	QuotaDimensionSpark  = "spark"
)

func normalizeTempUnschedScope(scope string) string {
	if strings.TrimSpace(scope) == TempUnschedScopeModel {
		return TempUnschedScopeModel
	}
	return TempUnschedScopeAccount // Existing rules must retain their account-wide semantics.
}

// accountListSkipGroupsKey marks a list request that only needs account rows.
// The admin lite list renders group membership from group ids resolved on the
// client, so the repository skips the group graph for it.
type accountListSkipGroupsKey struct{}

// ContextWithAccountListSkipGroups returns a context that makes account list
// conversions omit the groups, group ids and account_groups graphs.
func ContextWithAccountListSkipGroups(ctx context.Context) context.Context {
	return context.WithValue(ctx, accountListSkipGroupsKey{}, true)
}

// AccountListSkipsGroups reports whether account list conversions should omit
// the group graphs for this context.
func AccountListSkipsGroups(ctx context.Context) bool {
	skip, _ := ctx.Value(accountListSkipGroupsKey{}).(bool)
	return skip
}

type TempUnschedulableRule struct {
	Scope           string   `json:"scope,omitempty"`
	ErrorCode       int      `json:"error_code"`
	Keywords        []string `json:"keywords"`
	DurationMinutes int      `json:"duration_minutes"`
	Description     string   `json:"description"`
}

func (a *Account) IsActive() bool {
	return a.Status == StatusActive
}

// BillingRateMultiplier 返回账号计费倍率。
// - nil 表示未配置/旧缓存缺字段，按 1.0 处理
// - 允许 0，表示该账号计费为 0
// - 负数属于非法数据，出于安全考虑按 1.0 处理
func (a *Account) BillingRateMultiplier() float64 {
	if a == nil || a.RateMultiplier == nil {
		return 1.0
	}
	if *a.RateMultiplier < 0 {
		return 1.0
	}
	return *a.RateMultiplier
}

func (a *Account) EffectiveLoadFactor() int {
	if a == nil {
		return 1
	}
	if a.LoadFactor != nil && *a.LoadFactor > 0 {
		return *a.LoadFactor
	}
	if a.Concurrency > 0 {
		return a.Concurrency
	}
	return 1
}

// IsShadow 检查该账户是否为影子账户（有父账户）。
func (a *Account) IsShadow() bool {
	return a != nil && a.ParentAccountID != nil
}

// IsCredentialShadow 检查该账户是否为凭证影子账户。
// 凭证影子指 quota_dimension 为 'spark' 的影子账户，
// 其实际凭证来自父账户，仅用于独立配额追踪。
func (a *Account) IsCredentialShadow() bool {
	return a != nil && a.ParentAccountID != nil && a.QuotaDimension == QuotaDimensionSpark
}

// QuotaDimensionOrDefault 返回 quota_dimension 字段的值，
// 若为空字符串则返回默认值 'global'。
func (a *Account) QuotaDimensionOrDefault() string {
	if a == nil || a.QuotaDimension == "" {
		return QuotaDimensionGlobal
	}
	return a.QuotaDimension
}

func (a *Account) IsSchedulable() bool {
	if !a.IsActive() || !a.Schedulable {
		return false
	}
	now := time.Now()
	if a.AutoPauseOnExpired && a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) {
		return false
	}
	if a.OverloadUntil != nil && now.Before(*a.OverloadUntil) {
		return false
	}
	if a.RateLimitResetAt != nil && now.Before(*a.RateLimitResetAt) {
		return false
	}
	if a.TempUnschedulableUntil != nil && now.Before(*a.TempUnschedulableUntil) {
		return false
	}
	if a.SupportsAccountQuota() && a.IsQuotaExceeded() {
		return false
	}
	if a.IsCNQuotaExhausted() {
		return false
	}
	return true
}

// IsCNQuotaExhausted disables domestic OpenAI-compatible accounts only when a
// fresh, explicit quota snapshot says no balance remains. Unknown, failed and
// stale snapshots are intentionally schedulable so a transient probe failure
// cannot turn into a false zero-balance outage.
func (a *Account) IsCNQuotaExhausted() bool {
	if a == nil || !isDomesticOpenAICompatiblePlatform(a.Platform) || a.Extra == nil {
		return false
	}
	snapshot := decodeCNQuotaSnapshot(a.Extra[CNQuotaSnapshotExtraKey])
	return cnProviderSnapshotBlocksScheduling(snapshot, time.Now())
}

// IsMiniMax 报告账号是否属于 MiniMax 平台。
func (a *Account) IsMiniMax() bool {
	return a != nil && a.Platform == PlatformMiniMax
}

// IsCNProvider 报告账号是否属于国产供应商（kimi/zhipu/deepseek/minimax）。
// 余额不足、配额耗尽等可恢复状态走 ratelimit_cn_providers.go 的临时冷却路径。
func (a *Account) IsCNProvider() bool {
	return a != nil && isDomesticOpenAICompatiblePlatform(a.Platform)
}

func parseQuotaSnapshotNumber(value any) (float64, bool) { //nolint:unused // local-fork helper retained from earlier upstream syncs; re-wiring is out of scope for the lint fix
	switch n := value.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		v, err := n.Float64()
		return v, err == nil
	case string:
		v, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return v, err == nil
	default:
		return 0, false
	}
}

func (a *Account) IsRateLimited() bool {
	if a.RateLimitResetAt == nil {
		return false
	}
	return time.Now().Before(*a.RateLimitResetAt)
}

func (a *Account) IsOverloaded() bool {
	if a.OverloadUntil == nil {
		return false
	}
	return time.Now().Before(*a.OverloadUntil)
}

func (a *Account) IsOAuth() bool {
	return a.Type == AccountTypeOAuth || a.Type == AccountTypeSetupToken
}

// IsPrivacySet 检查账号的 privacy 是否已成功设置。
// OpenAI: privacy_mode == "training_off"
// Antigravity: privacy_mode == "privacy_set"
// 其他平台: 无 privacy 概念，始终返回 true
func (a *Account) IsPrivacySet() bool {
	switch a.Platform {
	case PlatformOpenAI:
		return a.getExtraString("privacy_mode") == PrivacyModeTrainingOff
	case PlatformAntigravity:
		return a.getExtraString("privacy_mode") == AntigravityPrivacySet
	default:
		return true
	}
}

func (a *Account) IsGemini() bool {
	return a.Platform == PlatformGemini
}

func (a *Account) GeminiOAuthType() string {
	if a.Platform != PlatformGemini || a.Type != AccountTypeOAuth {
		return ""
	}
	oauthType := strings.TrimSpace(a.GetCredential("oauth_type"))
	if oauthType == "" && strings.TrimSpace(a.GetCredential("project_id")) != "" {
		return "code_assist"
	}
	return oauthType
}

func (a *Account) GeminiTierID() string {
	tierID := strings.TrimSpace(a.GetCredential("tier_id"))
	return tierID
}

func (a *Account) IsGeminiCodeAssist() bool {
	if a.Platform != PlatformGemini || a.Type != AccountTypeOAuth {
		return false
	}
	oauthType := a.GeminiOAuthType()
	if oauthType == "" {
		return strings.TrimSpace(a.GetCredential("project_id")) != ""
	}
	return oauthType == "code_assist"
}

func (a *Account) IsGeminiGoogleOne() bool {
	return a != nil && a.Platform == PlatformGemini && a.Type == AccountTypeOAuth && a.GeminiOAuthType() == "google_one"
}

// IsGeminiThirdPartyAPIKey reports whether a Gemini API Key account points at a
// non-Google base URL. Such upstreams carry no AI Studio tier or daily quota.
func (a *Account) IsGeminiThirdPartyAPIKey() bool {
	return a != nil && a.Platform == PlatformGemini && a.Type == AccountTypeAPIKey &&
		!isOfficialGeminiAPIBaseURL(a.GetCredential("base_url"))
}

func (a *Account) CanGetUsage() bool {
	return a.Type == AccountTypeOAuth
}

func (a *Account) GetCredential(key string) string {
	if a.Credentials == nil {
		return ""
	}
	v, ok := a.Credentials[key]
	if !ok || v == nil {
		return ""
	}

	// 支持多种类型（兼容历史数据中 expires_at 等字段可能是数字或字符串）
	switch val := v.(type) {
	case string:
		return val
	case json.Number:
		// GORM datatypes.JSONMap 使用 UseNumber() 解析，数字类型为 json.Number
		return val.String()
	case float64:
		// JSON 解析后数字默认为 float64
		return strconv.FormatInt(int64(val), 10)
	case int64:
		return strconv.FormatInt(val, 10)
	case int:
		return strconv.Itoa(val)
	default:
		return ""
	}
}

// GetCredentialAsTime 解析凭证中的时间戳字段，支持多种格式
// 兼容以下格式：
//   - RFC3339 字符串: "2025-01-01T00:00:00Z"
//   - Unix 时间戳字符串: "1735689600"
//   - Unix 时间戳数字: 1735689600 (float64/int64/json.Number)
func (a *Account) GetCredentialAsTime(key string) *time.Time {
	s := a.GetCredential(key)
	if s == "" {
		return nil
	}
	// 尝试 RFC3339 格式
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t
	}
	// 尝试 Unix 时间戳（纯数字字符串）
	if ts, err := strconv.ParseInt(s, 10, 64); err == nil {
		t := time.Unix(ts, 0)
		return &t
	}
	return nil
}

// GetCredentialAsInt64 解析凭证中的 int64 字段
// 用于读取 _token_version 等内部字段
func (a *Account) GetCredentialAsInt64(key string) int64 {
	if a == nil || a.Credentials == nil {
		return 0
	}
	val, ok := a.Credentials[key]
	if !ok || val == nil {
		return 0
	}
	switch v := val.(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return i
		}
	}
	return 0
}

func (a *Account) IsTempUnschedulableEnabled() bool {
	if a.Credentials == nil {
		return false
	}
	raw, ok := a.Credentials["temp_unschedulable_enabled"]
	if !ok || raw == nil {
		return false
	}
	enabled, ok := raw.(bool)
	return ok && enabled
}

func (a *Account) GetTempUnschedulableRules() []TempUnschedulableRule {
	if a.Credentials == nil {
		return nil
	}
	raw, ok := a.Credentials["temp_unschedulable_rules"]
	if !ok || raw == nil {
		return nil
	}

	arr, ok := raw.([]any)
	if !ok {
		return nil
	}

	rules := make([]TempUnschedulableRule, 0, len(arr))
	for _, item := range arr {
		entry, ok := item.(map[string]any)
		if !ok || entry == nil {
			continue
		}

		rule := TempUnschedulableRule{
			ErrorCode:       parseTempUnschedInt(entry["error_code"]),
			Keywords:        parseTempUnschedStrings(entry["keywords"]),
			DurationMinutes: parseTempUnschedInt(entry["duration_minutes"]),
			Description:     parseTempUnschedString(entry["description"]),
			Scope:           normalizeTempUnschedScope(parseTempUnschedString(entry["scope"])),
		}

		if rule.ErrorCode <= 0 || rule.DurationMinutes <= 0 || len(rule.Keywords) == 0 {
			continue
		}

		rules = append(rules, rule)
	}

	return rules
}

func parseTempUnschedString(value any) string {
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func parseTempUnschedStrings(value any) []string {
	if value == nil {
		return nil
	}

	var raw []string
	switch v := value.(type) {
	case []string:
		raw = v
	case []any:
		raw = make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	default:
		return nil
	}

	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeAccountNotes(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func parseTempUnschedInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return int(i)
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return i
		}
	}
	return 0
}

const (
	// OpenAICompactModeAuto follows compact-probe results when deciding compact eligibility.
	OpenAICompactModeAuto = "auto"
	// OpenAICompactModeForceOn always treats the account as compact-supported.
	OpenAICompactModeForceOn = "force_on"
	// OpenAICompactModeForceOff always treats the account as compact-unsupported.
	OpenAICompactModeForceOff = "force_off"
)

func normalizeOpenAICompactMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case OpenAICompactModeForceOn:
		return OpenAICompactModeForceOn
	case OpenAICompactModeForceOff:
		return OpenAICompactModeForceOff
	default:
		return OpenAICompactModeAuto
	}
}

func stringMappingFromRaw(raw any) map[string]string {
	switch mapping := raw.(type) {
	case map[string]any:
		if len(mapping) == 0 {
			return nil
		}
		result := make(map[string]string, len(mapping))
		for key, value := range mapping {
			if str, ok := value.(string); ok {
				result[key] = str
			}
		}
		if len(result) == 0 {
			return nil
		}
		return result
	case map[string]string:
		if len(mapping) == 0 {
			return nil
		}
		result := make(map[string]string, len(mapping))
		for key, value := range mapping {
			result[key] = value
		}
		return result
	default:
		return nil
	}
}

// Account snapshots are copied by value, so a mutex cannot live inside Account.
// Stripe by object identity to protect only lazy model-mapping cache operations;
// immutable prepared copies retain their existing cached mapping fast path.
var accountModelMappingLocks [64]sync.Mutex

func (a *Account) modelMappingLock() *sync.Mutex {
	return &accountModelMappingLocks[(reflect.ValueOf(a).Pointer()>>4)%uintptr(len(accountModelMappingLocks))]
}

func (a *Account) GetModelMapping() map[string]string {
	mu := a.modelMappingLock()
	mu.Lock()
	defer mu.Unlock()
	return a.getModelMappingLocked()
}

func (a *Account) getModelMappingLocked() map[string]string {
	var runtimeOptions xai.ModelMappingOptions
	var runtimeVersion uint64
	if a.Platform == domain.PlatformGrok {
		runtimeOptions, runtimeVersion = xai.RuntimeModelMappingState()
	}
	credentialsPtr := mapPtr(a.Credentials)
	rawMapping, _ := a.Credentials["model_mapping"].(map[string]any)
	rawPtr := mapPtr(rawMapping)
	rawLen := len(rawMapping)
	rawSig := uint64(0)
	rawSigReady := false

	if a.modelMappingCacheReady &&
		a.modelMappingCacheCredentialsPtr == credentialsPtr &&
		a.modelMappingCacheRawPtr == rawPtr &&
		a.modelMappingCacheRawLen == rawLen &&
		a.modelMappingCacheRuntimeVersion == runtimeVersion {
		if a.modelMappingCacheShared {
			return a.modelMappingCache
		}
		rawSig = modelMappingSignature(rawMapping)
		rawSigReady = true
		if a.modelMappingCacheRawSig == rawSig {
			return a.modelMappingCache
		}
	}

	mapping := a.resolveModelMapping(rawMapping, runtimeOptions)
	if !rawSigReady {
		rawSig = modelMappingSignature(rawMapping)
	}

	a.modelMappingCache = mapping
	a.modelMappingCacheReady = true
	a.modelMappingCacheCredentialsPtr = credentialsPtr
	a.modelMappingCacheRawPtr = rawPtr
	a.modelMappingCacheRawLen = rawLen
	a.modelMappingCacheRawSig = rawSig
	a.modelMappingCacheRuntimeVersion = runtimeVersion
	a.modelMappingCacheShared = false
	return mapping
}

func (a *Account) resolveModelMapping(rawMapping map[string]any, runtimeOptions xai.ModelMappingOptions) map[string]string {
	if a.Credentials == nil {
		if a.IsGeminiGoogleOne() {
			return geminicli.GoogleOneModelMapping()
		}
		// Antigravity 平台使用默认映射
		if a.Platform == domain.PlatformAntigravity {
			return domain.DefaultAntigravityModelMapping
		}
		if a.Platform == domain.PlatformGrok {
			return xai.ModelMappingWithOptions(runtimeOptions)
		}
		// Bedrock 默认映射由 forwardBedrock 统一处理（需配合 region prefix 调整）
		return nil
	}
	if len(rawMapping) == 0 {
		if a.IsGeminiGoogleOne() {
			return geminicli.GoogleOneModelMapping()
		}
		// Antigravity 平台使用默认映射
		if a.Platform == domain.PlatformAntigravity {
			return domain.DefaultAntigravityModelMapping
		}
		if a.Platform == domain.PlatformGrok {
			return xai.ModelMappingWithOptions(runtimeOptions)
		}
		return nil
	}

	result := make(map[string]string)
	for k, v := range rawMapping {
		if s, ok := v.(string); ok {
			result[k] = s
		}
	}
	if len(result) > 0 {
		if a.Platform == domain.PlatformAntigravity {
			ensureAntigravityDefaultPassthroughs(result, antigravityDefaultPassthroughModels)
		}
		return result
	}

	// Antigravity 平台使用默认映射
	if a.IsGeminiGoogleOne() {
		return geminicli.GoogleOneModelMapping()
	}
	if a.Platform == domain.PlatformAntigravity {
		return domain.DefaultAntigravityModelMapping
	}
	if a.Platform == domain.PlatformGrok {
		return xai.ModelMappingWithOptions(runtimeOptions)
	}
	return nil
}

func mapPtr(m map[string]any) uintptr {
	if m == nil {
		return 0
	}
	return reflect.ValueOf(m).Pointer()
}

const (
	modelMappingSignatureFNVOffset = 14695981039346656037
	modelMappingSignatureFNVPrime  = 1099511628211
)

// modelMappingSignature 计算原始映射内容的进程内校验值，与 map 遍历顺序无关且不分配内存。
// 每个条目把 key、分隔字节 0 与 value（string 写其字节，其它类型写标记字节 1）
// 放进同一个 FNV-1a 哈希并经 fmix64 收尾，再对所有条目求和；
// key 与 value 同在一个条目哈希里，交换两个 key 的 value 会改变结果。
func modelMappingSignature(rawMapping map[string]any) uint64 {
	if len(rawMapping) == 0 {
		return 0
	}
	var sum uint64
	for k, v := range rawMapping {
		h := uint64(modelMappingSignatureFNVOffset)
		h = fnv1aString(h, k)
		h = fnv1aByte(h, 0)
		if s, ok := v.(string); ok {
			h = fnv1aString(h, s)
		} else {
			h = fnv1aByte(h, 1)
		}
		sum += fmix64(h)
	}
	return sum
}

func fnv1aString(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= modelMappingSignatureFNVPrime
	}
	return h
}

func fnv1aByte(h uint64, b byte) uint64 {
	h ^= uint64(b)
	h *= modelMappingSignatureFNVPrime
	return h
}

// fmix64 是 MurmurHash3 的 64 位收尾函数，使条目哈希各位充分混合后再求和。
func fmix64(h uint64) uint64 {
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

// antigravityDefaultPassthroughModels 是 Antigravity 显式 model_mapping 运行时补齐的默认透传条目：
// 让新模型发布前保存的映射也能调用这些模型（上游 account.go:792-812）。
// gemini-4-argon 不在这里：它的简称要映射到 -high，由迁移 221 补。
var antigravityDefaultPassthroughModels = []string{
	"gemini-3-flash",
	"gemini-3.1-pro-high",
	"gemini-3.1-pro-low",
	"gemini-3.6-flash",
	"gemini-3.6-flash-high",
	"gemini-3.6-flash-low",
	"gemini-3.6-flash-medium",
	"gemini-3.6-flash-tiered",
	"gemini-3.7-flash",
	"gemini-3.7-flash-high",
	"gemini-3.7-flash-low",
	"gemini-3.7-flash-medium",
	"gemini-3.7-flash-tiered",
	"gemini-3.8-flash",
	"gemini-3.8-flash-high",
	"gemini-3.8-flash-low",
	"gemini-3.8-flash-medium",
	"gemini-3.8-flash-tiered",
}

// isAntigravityInjectedDefaultPassthrough 判断 GetModelMapping 中的 key→target 是否仅由
// resolveModelMapping 运行时补齐（管理员未写入 credentials.model_mapping）。
// 上游用于模型目录同步时跳过运行时补的条目；CCAI 暂无该调用方，先移植判定（V02-T21）。
func (a *Account) isAntigravityInjectedDefaultPassthrough(key, target string) bool {
	if a == nil || a.Platform != domain.PlatformAntigravity || key != target || !slices.Contains(antigravityDefaultPassthroughModels, key) {
		return false
	}
	rawMapping, _ := a.Credentials["model_mapping"].(map[string]any)
	hasExplicitEntry := false
	for _, v := range rawMapping {
		if _, ok := v.(string); ok {
			hasExplicitEntry = true
			break
		}
	}
	if !hasExplicitEntry {
		// 空映射走默认目录，不做运行时补齐。
		return false
	}
	_, configured := rawMapping[key].(string)
	return !configured
}

func ensureAntigravityDefaultPassthrough(mapping map[string]string, model string) {
	if mapping == nil || model == "" {
		return
	}
	if _, exists := mapping[model]; exists {
		return
	}
	for pattern := range mapping {
		if matchWildcard(pattern, model) {
			return
		}
	}
	mapping[model] = model
}

func ensureAntigravityDefaultPassthroughs(mapping map[string]string, models []string) {
	for _, model := range models {
		ensureAntigravityDefaultPassthrough(mapping, model)
	}
}

func normalizeRequestedModelForLookup(platform, requestedModel string) string {
	trimmed := strings.TrimSpace(requestedModel)
	if trimmed == "" {
		return ""
	}
	if platform != PlatformGemini && platform != PlatformAntigravity {
		return trimmed
	}
	if trimmed == "gemini-3.1-pro-preview-customtools" {
		return "gemini-3.1-pro-preview"
	}
	return trimmed
}

func mappingSupportsRequestedModel(mapping map[string]string, requestedModel string) bool {
	if requestedModel == "" {
		return false
	}
	if _, exists := mapping[requestedModel]; exists {
		return true
	}
	for pattern := range mapping {
		if matchWildcard(pattern, requestedModel) {
			return true
		}
	}
	return false
}

func resolveRequestedModelInMapping(mapping map[string]string, requestedModel string) (mappedModel string, matched bool) {
	if requestedModel == "" {
		return "", false
	}
	if mappedModel, exists := mapping[requestedModel]; exists {
		return mappedModel, true
	}
	return matchWildcardMappingResult(mapping, requestedModel)
}

// IsModelSupported 检查账号能否承接该模型：model_mapping（支持通配符，未配置则允许所有）
// 并且最终上游模型不是 ChatGPT 订阅已退役的模型（V02-T18，上游 26aab6dc0）。
// 需要 compact 语义的调用点直接用 supportsOpenAIRequestModel(a, m, requireCompact)。
func (a *Account) IsModelSupported(requestedModel string) bool {
	return supportsOpenAIRequestModel(a, requestedModel, false)
}

// isModelMappingSupported 是 CCAI 原来的 IsModelSupported 函数体：只看 model_mapping。
// 不带上游的 OAuth 可服务模型、DeepSeek 白名单分支（属于别的需求）。
func (a *Account) isModelMappingSupported(requestedModel string) bool {
	mapping := a.GetModelMapping()
	if len(mapping) == 0 {
		if a.Platform == PlatformDeepSeek {
			// DeepSeek 空映射不是“允许所有”：未知模型透传只会得到上游 404/400
			// 并误触发模型冷却，因此按官方名单精确匹配。
			return isDeepseekServableModel(requestedModel)
		}
		return true // 无映射 = 允许所有
	}
	if mappingSupportsRequestedModel(mapping, requestedModel) {
		return true
	}
	normalized := normalizeRequestedModelForLookup(a.Platform, requestedModel)
	return normalized != requestedModel && mappingSupportsRequestedModel(mapping, normalized)
}

// GetMappedModel 获取映射后的模型名（支持通配符，最长优先匹配）
// 如果未配置 mapping，返回原始模型名
func (a *Account) GetMappedModel(requestedModel string) string {
	mappedModel, _ := a.ResolveMappedModel(requestedModel)
	return mappedModel
}

// ResolveMappedModel 获取映射后的模型名，并返回是否命中了账号级映射。
// matched=true 表示命中了精确映射或通配符映射，即使映射结果与原模型名相同。
func (a *Account) ResolveMappedModel(requestedModel string) (mappedModel string, matched bool) {
	mapping := a.GetModelMapping()
	if len(mapping) == 0 {
		return requestedModel, false
	}
	if mappedModel, matched := resolveRequestedModelInMapping(mapping, requestedModel); matched {
		return mappedModel, true
	}
	normalized := normalizeRequestedModelForLookup(a.Platform, requestedModel)
	if normalized != requestedModel {
		if mappedModel, matched := resolveRequestedModelInMapping(mapping, normalized); matched {
			return mappedModel, true
		}
	}
	return requestedModel, false
}

// GetOpenAICompactMode returns the compact routing mode for an OpenAI account.
// Missing or invalid values fall back to "auto".
func (a *Account) GetOpenAICompactMode() string {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return OpenAICompactModeAuto
	}
	mode, _ := a.Extra["openai_compact_mode"].(string)
	return normalizeOpenAICompactMode(mode)
}

// OpenAICompactSupportKnown reports whether compact capability is known for this
// account and, when known, whether it is supported.
func (a *Account) OpenAICompactSupportKnown() (supported bool, known bool) {
	if a == nil || !a.IsOpenAI() {
		return false, false
	}

	switch a.GetOpenAICompactMode() {
	case OpenAICompactModeForceOn:
		return true, true
	case OpenAICompactModeForceOff:
		return false, true
	}

	if a.Extra == nil {
		return false, false
	}
	supported, ok := a.Extra["openai_compact_supported"].(bool)
	if !ok {
		return false, false
	}
	return supported, true
}

// AllowsOpenAICompact reports whether the account may be considered for compact
// requests. Unknown capability remains allowed to avoid breaking older accounts
// before an explicit probe has been run.
func (a *Account) AllowsOpenAICompact() bool {
	if a == nil || !a.IsOpenAI() {
		return false
	}
	supported, known := a.OpenAICompactSupportKnown()
	if !known {
		return true
	}
	return supported
}

// GetCompactModelMapping returns compact-only model remapping configuration.
// This mapping is intended for /responses/compact only and does not affect
// normal /responses traffic.
func (a *Account) GetCompactModelMapping() map[string]string {
	if a == nil || a.Credentials == nil {
		return nil
	}
	return stringMappingFromRaw(a.Credentials["compact_model_mapping"])
}

// ResolveCompactMappedModel resolves compact-only model remapping and reports
// whether a compact-specific mapping rule matched.
func (a *Account) ResolveCompactMappedModel(requestedModel string) (mappedModel string, matched bool) {
	mapping := a.GetCompactModelMapping()
	if len(mapping) == 0 {
		return requestedModel, false
	}
	if mappedModel, matched := resolveRequestedModelInMapping(mapping, requestedModel); matched {
		return mappedModel, true
	}
	return requestedModel, false
}

func (a *Account) GetBaseURL() string {
	if a.Type != AccountTypeAPIKey {
		return ""
	}
	baseURL := a.GetCredential("base_url")
	if baseURL == "" {
		// TypeSafe keys must never fall back to the Anthropic host.
		if a.Platform == PlatformTypeSafe {
			return typesafe.DefaultBaseURL
		}
		return "https://api.anthropic.com"
	}
	if a.Platform == PlatformAntigravity {
		return strings.TrimRight(baseURL, "/") + "/antigravity"
	}
	return baseURL
}

func (a *Account) IsTypeSafe() bool {
	return a != nil && a.Platform == PlatformTypeSafe
}

func (a *Account) GetTypeSafeBaseURL() string {
	if a == nil || !a.IsTypeSafe() || a.Type != AccountTypeAPIKey {
		return ""
	}
	baseURL := strings.TrimRight(strings.TrimSpace(a.GetCredential("base_url")), "/")
	// The System One path already carries /v1; accept a base URL pasted with it.
	if len(baseURL) >= 3 && strings.EqualFold(baseURL[len(baseURL)-3:], "/v1") {
		baseURL = strings.TrimRight(baseURL[:len(baseURL)-3], "/")
	}
	if baseURL == "" {
		return typesafe.DefaultBaseURL
	}
	return baseURL
}

func (a *Account) GetTypeSafeAPIKey() string {
	if a == nil || !a.IsTypeSafe() || a.Type != AccountTypeAPIKey {
		return ""
	}
	return strings.TrimSpace(a.GetCredential("api_key"))
}

// GetGeminiBaseURL 返回 Gemini 兼容端点的 base URL。
// Antigravity 平台的 APIKey 账号自动拼接 /antigravity。
func (a *Account) GetGeminiBaseURL(defaultBaseURL string) string {
	baseURL := strings.TrimSpace(a.GetCredential("base_url"))
	if baseURL == "" {
		return defaultBaseURL
	}
	if a.Platform == PlatformAntigravity && a.Type == AccountTypeAPIKey {
		return strings.TrimRight(baseURL, "/") + "/antigravity"
	}
	return baseURL
}

func (a *Account) GetExtraString(key string) string {
	if a.Extra == nil {
		return ""
	}
	if v, ok := a.Extra[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func (a *Account) GetClaudeUserID() string {
	if v := strings.TrimSpace(a.GetExtraString("claude_user_id")); v != "" {
		return v
	}
	if v := strings.TrimSpace(a.GetExtraString("anthropic_user_id")); v != "" {
		return v
	}
	if v := strings.TrimSpace(a.GetCredential("claude_user_id")); v != "" {
		return v
	}
	if v := strings.TrimSpace(a.GetCredential("anthropic_user_id")); v != "" {
		return v
	}
	return ""
}

// matchAntigravityWildcard 通配符匹配（仅支持末尾 *）
// 用于 model_mapping 的通配符匹配
func matchAntigravityWildcard(pattern, str string) bool {
	if strings.HasSuffix(pattern, "*") {
		prefix := pattern[:len(pattern)-1]
		return strings.HasPrefix(str, prefix)
	}
	return pattern == str
}

// matchWildcard 通用通配符匹配（仅支持末尾 *）
// 复用 Antigravity 的通配符逻辑，供其他平台使用
func matchWildcard(pattern, str string) bool {
	return matchAntigravityWildcard(pattern, str)
}

func matchWildcardMappingResult(mapping map[string]string, requestedModel string) (string, bool) {
	// 收集所有匹配的 pattern，按长度降序排序（最长优先）
	type patternMatch struct {
		pattern string
		target  string
	}
	var matches []patternMatch

	for pattern, target := range mapping {
		if matchWildcard(pattern, requestedModel) {
			matches = append(matches, patternMatch{pattern, target})
		}
	}

	if len(matches) == 0 {
		return requestedModel, false // 无匹配，返回原始模型名
	}

	// 按 pattern 长度降序排序
	sort.Slice(matches, func(i, j int) bool {
		if len(matches[i].pattern) != len(matches[j].pattern) {
			return len(matches[i].pattern) > len(matches[j].pattern)
		}
		return matches[i].pattern < matches[j].pattern
	})

	return matches[0].target, true
}

func (a *Account) IsCustomErrorCodesEnabled() bool {
	if a.Type != AccountTypeAPIKey || a.Credentials == nil {
		return false
	}
	if v, ok := a.Credentials["custom_error_codes_enabled"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// IsPoolMode 检查 API Key 账号是否启用池模式。
// 池模式下，上游错误不标记本地账号状态，而是在同一账号上重试。
func (a *Account) IsPoolMode() bool {
	if !a.IsAPIKeyOrBedrock() || a.Credentials == nil {
		return false
	}
	if v, ok := a.Credentials["pool_mode"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

const (
	defaultPoolModeRetryCount = 2
	maxPoolModeRetryCount     = 10
)

// GetPoolModeRetryCount 返回池模式同账号重试次数。
// 未配置或配置非法时回退为默认值 2；小于 0 按 0 处理；过大则截断到 10。
func (a *Account) GetPoolModeRetryCount() int {
	if a == nil || !a.IsPoolMode() || a.Credentials == nil {
		return defaultPoolModeRetryCount
	}
	raw, ok := a.Credentials["pool_mode_retry_count"]
	if !ok || raw == nil {
		return defaultPoolModeRetryCount
	}
	count := parsePoolModeRetryCount(raw)
	if count < 0 {
		return 0
	}
	if count > maxPoolModeRetryCount {
		return maxPoolModeRetryCount
	}
	return count
}

func parsePoolModeRetryCount(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return int(i)
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return i
		}
	}
	return defaultPoolModeRetryCount
}

// defaultPoolModeRetryableStatusCodes 池模式下默认触发同账号重试的状态码。
// 未在 Account.Credentials 中显式配置 pool_mode_retry_status_codes 时使用。
var defaultPoolModeRetryableStatusCodes = []int{400, 401, 403, 429, 502, 503, 504, 529}

// isPoolModeRetryableStatus 池模式下应触发同账号重试的状态码（默认列表）。
func isPoolModeRetryableStatus(statusCode int) bool {
	for _, c := range defaultPoolModeRetryableStatusCodes {
		if c == statusCode {
			return true
		}
	}
	return false
}

// GetPoolModeRetryStatusCodes 返回账号自定义的池模式同账号重试状态码列表。
//
// 返回值语义：
//   - nil：未配置 → 调用方应回退到本地宽默认状态码列表
//   - 长度为 0 的切片：管理员显式置空 → 关闭按状态码触发的同账号重试
//   - 非空切片：去重、过滤为合法 HTTP 状态码（100-599）后的覆盖列表
func (a *Account) GetPoolModeRetryStatusCodes() []int {
	if a == nil || a.Credentials == nil {
		return nil
	}
	raw, ok := a.Credentials["pool_mode_retry_status_codes"]
	if !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		if typed, isInts := raw.([]int); isInts {
			arr = make([]any, len(typed))
			for i, code := range typed {
				arr[i] = code
			}
		} else {
			return nil
		}
	}
	seen := make(map[int]struct{}, len(arr))
	codes := make([]int, 0, len(arr))
	for _, v := range arr {
		var code int
		switch n := v.(type) {
		case float64:
			if n < 100 || n > 599 || n != float64(int(n)) {
				continue
			}
			code = int(n)
		case int:
			code = n
		case int64:
			code = int(n)
		case json.Number:
			i, err := n.Int64()
			if err != nil {
				continue
			}
			code = int(i)
		case string:
			i, err := strconv.Atoi(strings.TrimSpace(n))
			if err != nil {
				continue
			}
			code = i
		default:
			continue
		}
		if code < 100 || code > 599 {
			continue
		}
		if _, exists := seen[code]; exists {
			continue
		}
		seen[code] = struct{}{}
		codes = append(codes, code)
	}
	sort.Ints(codes)
	return codes
}

// IsPoolModeRetryableStatus 在账号上下文中判断给定状态码是否应触发同账号重试。
// 若账号未配置 pool_mode_retry_status_codes，则回退到默认列表。
func (a *Account) IsPoolModeRetryableStatus(statusCode int) bool {
	codes := a.GetPoolModeRetryStatusCodes()
	if codes == nil {
		return isPoolModeRetryableStatus(statusCode)
	}
	for _, c := range codes {
		if c == statusCode {
			return true
		}
	}
	return false
}

func (a *Account) GetCustomErrorCodes() []int {
	if a.Credentials == nil {
		return nil
	}
	raw, ok := a.Credentials["custom_error_codes"]
	if !ok || raw == nil {
		return nil
	}
	if arr, ok := raw.([]any); ok {
		result := make([]int, 0, len(arr))
		for _, v := range arr {
			if f, ok := v.(float64); ok {
				result = append(result, int(f))
			}
		}
		return result
	}
	return nil
}

func (a *Account) ShouldHandleErrorCode(statusCode int) bool {
	if !a.IsCustomErrorCodesEnabled() {
		return true
	}
	codes := a.GetCustomErrorCodes()
	if len(codes) == 0 {
		return true
	}
	for _, code := range codes {
		if code == statusCode {
			return true
		}
	}
	return false
}

func (a *Account) IsInterceptWarmupEnabled() bool {
	if a.Credentials == nil {
		return false
	}
	if v, ok := a.Credentials["intercept_warmup_requests"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

func (a *Account) IsBedrock() bool {
	return a.Platform == PlatformAnthropic && a.Type == AccountTypeBedrock
}

func (a *Account) IsBedrockAPIKey() bool {
	return a.IsBedrock() && a.GetCredential("auth_mode") == "apikey"
}

// IsAPIKeyOrBedrock 返回账号类型是否支持池模式等特性（账号配额判定见 SupportsAccountQuota）
func (a *Account) IsAPIKeyOrBedrock() bool {
	return a.Type == AccountTypeAPIKey || a.Type == AccountTypeBedrock
}

// AccountTypeSupportsQuota 返回账号类型是否支持账号配额（quota_limit 及日/周额度、quota_used 累加、超限停调度）。
// 在 apikey/bedrock 之外额外放开 Vertex service_account；池模式等其它特性仍只看 IsAPIKeyOrBedrock。
func AccountTypeSupportsQuota(accountType string) bool {
	switch strings.ToLower(accountType) {
	case AccountTypeAPIKey, AccountTypeBedrock, AccountTypeServiceAccount:
		return true
	}
	return false
}

// SupportsAccountQuota 返回账号是否支持账号配额，类型集合见 AccountTypeSupportsQuota。
func (a *Account) SupportsAccountQuota() bool {
	return AccountTypeSupportsQuota(a.Type)
}

func (a *Account) IsOpenAI() bool {
	return a.Platform == PlatformOpenAI
}

func (a *Account) IsSeedace() bool {
	return a.Platform == PlatformSeedace
}

func (a *Account) IsAnthropic() bool {
	return a.Platform == PlatformAnthropic
}

func (a *Account) IsOpenAIOAuth() bool {
	return a.IsOpenAI() && a.Type == AccountTypeOAuth
}

// IsOpenAIOAuthLike 判断是否为 OpenAI 的 OAuth 类账号（上游 account.go:1472-1474）。
// SetupToken 与 OAuth 共用 ChatGPT/Codex 推理协议，但不参与可刷新的 OAuth 凭证生命周期。
func (a *Account) IsOpenAIOAuthLike() bool {
	return a != nil && a.IsOpenAI() && (a.Type == AccountTypeOAuth || a.Type == AccountTypeSetupToken)
}

// UsesOpenAICodexProtocol 表示该账号在 OpenAI 网关上走 ChatGPT/Codex 推理协议。
// 保留隐式平台的 OAuth 历史路由，同时把 OpenAI SetupToken 纳入同一协议。
func (a *Account) UsesOpenAICodexProtocol() bool {
	return a != nil && (a.Type == AccountTypeOAuth || a.IsOpenAIOAuthLike())
}

func (a *Account) IsOpenAIApiKey() bool {
	return a.IsOpenAI() && a.Type == AccountTypeAPIKey
}

func (a *Account) IsSeedaceAPIKey() bool {
	return a.IsSeedace() && a.Type == AccountTypeAPIKey
}

func (a *Account) GetSeedaceBaseURL() string {
	if !a.IsSeedaceAPIKey() {
		return ""
	}
	baseURL := strings.TrimSpace(a.GetCredential("base_url"))
	if baseURL == "" {
		return "https://ai.silkroadai.io/v1"
	}
	return strings.TrimRight(baseURL, "/")
}

func (a *Account) GetSeedaceAPIKey() string {
	if !a.IsSeedaceAPIKey() {
		return ""
	}
	return strings.TrimSpace(a.GetCredential("api_key"))
}

func (a *Account) IsSeedaceURLRelayEnabled() bool {
	if !a.IsSeedaceAPIKey() || a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["url_relay_enabled"]; ok {
		switch value := v.(type) {
		case bool:
			return value
		case string:
			return strings.EqualFold(strings.TrimSpace(value), "true")
		}
	}
	return false
}

const (
	AccountModePayG   = "payg"
	AccountModeCoding = "coding"
	AccountModeGo     = "go"
	AccountModeZen    = "zen"
)

func (a *Account) GetAccountMode() string {
	if a != nil && a.GetCredential("account_mode") == AccountModeCoding {
		return AccountModeCoding
	}
	return AccountModePayG
}

// codingPlanBaseURL reads the original URL, before gateway normalization can
// remove trailing slashes or otherwise turn a rejected path into an official one.
func (a *Account) codingPlanBaseURL() string {
	protocol := a.GetOpenAIAPIProtocol()
	if protocol == OpenAIAPIProtocolResponses && a.Platform != PlatformDeepSeek && !a.UsesNativeResponsesForDomesticProvider() {
		protocol = OpenAIAPIProtocolChat
	}
	if protocol != OpenAIAPIProtocolAdaptive {
		if urls, ok := a.Credentials[openAIAPIBaseURLsCredential].(map[string]any); ok {
			if base, ok := urls[protocol].(string); ok && base != "" {
				return base
			}
		}
	}
	if base := a.GetCredential("base_url"); base != "" {
		return base
	}
	if urls, ok := a.Credentials[openAIAPIBaseURLsCredential].(map[string]any); ok {
		for _, key := range []string{OpenAIAPIProtocolChat, OpenAIAPIProtocolAnthropic} {
			if base, ok := urls[key].(string); ok && base != "" {
				return base
			}
		}
	}
	return a.defaultOpenAIBaseURL()
}

// GetCodingPlanProvider only recognizes official endpoints. Relay keys must
// never be sent to a vendor simply because the URL contains its name.
func (a *Account) GetCodingPlanProvider() string {
	if a == nil || a.Type != AccountTypeAPIKey {
		return ""
	}
	if a.IsOpenCodeGoPlan() {
		return PlatformOpenCodeGo
	}
	if !a.IsCNProvider() || a.GetAccountMode() != AccountModeCoding {
		return ""
	}
	base := a.codingPlanBaseURL()
	if a.Platform == PlatformKimi && isKimiCodingBaseURL(base) {
		return PlatformKimi
	}
	if a.Platform == PlatformZhipu {
		parsed, ok := officialCodingURL(base, "open.bigmodel.cn", "api.z.ai")
		if ok {
			switch parsed.EscapedPath() {
			case "/api/coding/paas/v4", "/api/coding/paas/v4/":
				return PlatformZhipu
			}
		}
	}
	if a.Platform == PlatformMiniMax && isMiniMaxCodingBaseURL(base) {
		return PlatformMiniMax
	}
	return ""
}

func isMiniMaxCodingBaseURL(baseURL string) bool {
	parsed, ok := officialCodingURL(baseURL, "api.minimaxi.com", "api.minimax.io")
	if !ok {
		return false
	}
	switch parsed.EscapedPath() {
	case "", "/", "/v1", "/v1/", "/anthropic", "/anthropic/", "/anthropic/v1", "/anthropic/v1/":
		return true
	default:
		return false
	}
}

func officialCodingURL(baseURL string, hosts ...string) (*url.URL, bool) {
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" ||
		parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(baseURL, "#") {
		return nil, false
	}
	for _, host := range hosts {
		if strings.EqualFold(parsed.Host, host) || strings.EqualFold(parsed.Host, host+":443") {
			return parsed, true
		}
	}
	return nil, false
}

func isKimiCodingBaseURL(baseURL string) bool {
	parsed, ok := officialCodingURL(baseURL, "api.kimi.com", "api.kimi.ai")
	if !ok {
		return false
	}
	switch parsed.EscapedPath() {
	case "/coding", "/coding/", "/coding/v1", "/coding/v1/":
		return true
	default:
		return false
	}
}

func (a *Account) GetOpenAIBaseURL() string {
	if a == nil || !a.IsOpenAICompatible() {
		return ""
	}
	if a.Type == AccountTypeAPIKey {
		if baseURL := a.GetOpenAIBaseURLForProtocol(a.GetOpenAIAPIProtocol()); baseURL != "" {
			return baseURL
		}
	}
	return a.defaultOpenAIBaseURL()
}

// Keep gateway defaults and built-in quota selection on the same account plan.
func (a *Account) defaultOpenAIBaseURL() string {
	if baseURL := a.defaultProviderBaseURL(OpenAIAPIProtocolChat); baseURL != "" {
		return baseURL
	}
	return "https://api.openai.com"
}

const (
	OpenAIAPIProtocolAdaptive   = "adaptive"
	OpenAIAPIProtocolChat       = "chat_completions"
	OpenAIAPIProtocolAnthropic  = "anthropic"
	OpenAIAPIProtocolResponses  = "responses"
	openAIAPIBaseURLsCredential = "api_base_urls"
	openAIAPIProtocolCredential = "api_protocol"
)

func (a *Account) GetOpenAIAPIProtocol() string {
	if a == nil || !a.IsOpenAICompatibleAPIKey() {
		return OpenAIAPIProtocolAdaptive
	}
	switch strings.ToLower(strings.TrimSpace(a.GetCredential(openAIAPIProtocolCredential))) {
	case OpenAIAPIProtocolChat, OpenAIAPIProtocolAnthropic, OpenAIAPIProtocolResponses:
		return strings.ToLower(strings.TrimSpace(a.GetCredential(openAIAPIProtocolCredential)))
	default:
		return OpenAIAPIProtocolAdaptive
	}
}

// resolveMultiProtocolBaseURL 按统一优先级解析多协议账号目标协议的上游基址：
// api_base_urls[protocol] > 账号显式 base_url > provider profile 默认端点。
// 保证各 Base URL Getter 对同一账号同一协议返回一致上游，绝不忽略显式 base_url 回落官方地址。
func (a *Account) resolveMultiProtocolBaseURL(protocol string) string {
	if a == nil {
		return ""
	}
	if a.Credentials != nil {
		if raw, ok := a.Credentials[openAIAPIBaseURLsCredential].(map[string]any); ok {
			if value, ok := raw[protocol].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimRight(strings.TrimSpace(value), "/")
			}
		}
		if baseURL := strings.TrimSpace(a.GetCredential("base_url")); baseURL != "" {
			return strings.TrimRight(baseURL, "/")
		}
	}
	if baseURL := a.defaultProviderBaseURL(protocol); baseURL != "" {
		return strings.TrimRight(baseURL, "/")
	}
	return ""
}

func (a *Account) GetOpenAIBaseURLForProtocol(protocol string) string {
	if a == nil || a.Credentials == nil {
		return ""
	}
	if baseURL := a.resolveMultiProtocolBaseURL(protocol); baseURL != "" {
		return baseURL
	}
	return a.defaultOpenAIBaseURL()
}

// GetAPIProtocol 返回多协议 API Key 供应商账号的上游 API 协议（存储于 credentials.api_protocol）。
// 按模型分流的供应商缺失时默认 adaptive；单一厂商缺失或与能力不匹配时默认 chat_completions。
func (a *Account) GetAPIProtocol() string {
	if a == nil || !a.IsMultiProtocolAPIKey() {
		return APIProtocolChatCompletions
	}
	switch strings.ToLower(strings.TrimSpace(a.GetCredential(openAIAPIProtocolCredential))) {
	case APIProtocolAdaptive:
		return APIProtocolAdaptive
	case APIProtocolAnthropic:
		return APIProtocolAnthropic
	case APIProtocolResponses:
		if a.SupportsNativeCNResponses() {
			return APIProtocolResponses
		}
	case APIProtocolChatCompletions:
		return APIProtocolChatCompletions
	}
	if a.routesByModel() {
		return APIProtocolAdaptive
	}
	return APIProtocolChatCompletions
}

// IsAdaptiveAPIProtocol 报告多协议供应商账号是否处于 adaptive 动态分流模式。
func (a *Account) IsAdaptiveAPIProtocol() bool {
	return a != nil && a.IsMultiProtocolAPIKey() && a.GetAPIProtocol() == APIProtocolAdaptive
}

// IsAnthropicProtocol 报告多协议供应商账号是否固定以原生 Anthropic 协议接入上游。
func (a *Account) IsAnthropicProtocol() bool {
	return a != nil && a.IsMultiProtocolAPIKey() && a.GetAPIProtocol() == APIProtocolAnthropic
}

// GetCNProtocolBaseURL 返回多协议供应商指定协议的上游 base URL。
// 严格遵循统一优先级：api_base_urls[protocol] > 账号显式 base_url > provider profile 默认端点。
// 未配置显式地址且该模式不支持此协议时返回空串。
func (a *Account) GetCNProtocolBaseURL(protocol string) string {
	if a == nil || !a.IsMultiProtocolAPIKey() {
		return ""
	}
	return a.resolveMultiProtocolBaseURL(protocol)
}

// GetOpenAIFormatBaseURL 返回供 OpenAI 格式端点（/v1/models、/v1/chat/completions 等）
// 使用的 base。对多协议账号（adaptive / anthropic / chat_completions）按统一优先级
// api_base_urls.chat_completions > base_url > profile 默认端点解析，避免 adaptive 模式下
// api_base_urls.chat_completions 被通用 base_url 遮蔽。
func (a *Account) GetOpenAIFormatBaseURL() string {
	if a == nil {
		return ""
	}
	if a.IsMultiProtocolAPIKey() {
		switch a.GetOpenAIAPIProtocol() {
		case OpenAIAPIProtocolAdaptive, OpenAIAPIProtocolAnthropic, OpenAIAPIProtocolChat:
			if baseURL := a.resolveMultiProtocolBaseURL(APIProtocolChatCompletions); baseURL != "" {
				return baseURL
			}
		}
	}
	return a.GetOpenAIBaseURL()
}

// GetOpenAIProtocolAPIKey 返回 OpenAI 协议族或多协议 API Key 供应商账号的 api_key 凭据。
func (a *Account) GetOpenAIProtocolAPIKey() string {
	if a == nil {
		return ""
	}
	if a.IsMultiProtocolAPIKey() {
		if a.Type != AccountTypeAPIKey {
			return ""
		}
		return strings.TrimSpace(a.GetCredential("api_key"))
	}
	return a.GetOpenAIApiKey()
}

// GetAnthropicProtocolBaseURL returns the upstream base used by the native
// Anthropic gateway (/v1/messages and count_tokens). For multi-protocol API-key
// accounts in adaptive or anthropic protocol, an explicit api_base_urls.anthropic
// entry wins, followed by base_url, then the provider profile default Anthropic
// endpoint. Every other account keeps GetBaseURL, so the generic base_url
// fallback is unchanged.
func (a *Account) GetAnthropicProtocolBaseURL() string {
	if a == nil {
		return ""
	}
	if a.IsOpenAICompatibleAPIKey() && a.IsMultiProtocolAPIKey() {
		switch a.GetOpenAIAPIProtocol() {
		case OpenAIAPIProtocolAdaptive, OpenAIAPIProtocolAnthropic:
			if baseURL := a.resolveMultiProtocolBaseURL(OpenAIAPIProtocolAnthropic); baseURL != "" {
				return baseURL
			}
		}
	}
	return a.GetBaseURL()
}

// UsesNativeResponsesForDomesticProvider 报告国产账号是否走供应商原生 Responses
// 端点。支持原生 Responses 的供应商（由 provider profile 声明，如 DeepSeek 与 Kimi）
// 仅当 protocol 为 responses/adaptive 且显式配置了 responses 基址时启用，其余账号保持原行为。
func (a *Account) UsesNativeResponsesForDomesticProvider() bool {
	if a == nil || a.Credentials == nil {
		return false
	}
	if !a.SupportsNativeCNResponses() {
		return false
	}
	protocol := a.GetOpenAIAPIProtocol()
	return (protocol == OpenAIAPIProtocolAdaptive || protocol == OpenAIAPIProtocolResponses) && hasProtocolBaseURL(a.Credentials, OpenAIAPIProtocolResponses)
}

func ValidateDomesticOpenAIAccountCredentials(platform, accountType string, credentials map[string]any) error {
	if !isDomesticOpenAICompatiblePlatform(platform) {
		return nil
	}
	if accountType != AccountTypeAPIKey {
		return fmt.Errorf("%s accounts must use api key authentication", platform)
	}
	protocol := OpenAIAPIProtocolAdaptive
	if value, ok := credentials[openAIAPIProtocolCredential].(string); ok && strings.TrimSpace(value) != "" {
		protocol = strings.ToLower(strings.TrimSpace(value))
	}
	if protocol != OpenAIAPIProtocolAdaptive && protocol != OpenAIAPIProtocolChat && protocol != OpenAIAPIProtocolAnthropic && protocol != OpenAIAPIProtocolResponses {
		return fmt.Errorf("unsupported api_protocol %q", protocol)
	}
	// A fixed protocol is an explicit contract: its selected endpoint must be
	// present in api_base_urls. The legacy generic base_url remains valid only
	// for adaptive accounts, where the gateway chooses a controlled default or
	// a protocol-specific override.
	selectedProtocol := protocol
	// Kimi and MiniMax use their explicit Responses endpoint when configured.
	// Legacy Kimi/MiniMax accounts and Zhipu continue to require the Chat endpoint for the bridge.
	if protocol == OpenAIAPIProtocolResponses && platform != PlatformDeepSeek &&
		((platform != PlatformKimi && platform != PlatformMiniMax) || !hasProtocolBaseURL(credentials, OpenAIAPIProtocolResponses)) {
		selectedProtocol = OpenAIAPIProtocolChat
	}
	if protocol != OpenAIAPIProtocolAdaptive && !hasProtocolBaseURL(credentials, selectedProtocol) {
		return fmt.Errorf("%s endpoint is required for api_protocol=%s", selectedProtocol, protocol)
	}
	return nil
}

func stringCredential(credentials map[string]any, key string) string { //nolint:unused // local-fork helper retained from earlier upstream syncs; re-wiring is out of scope for the lint fix
	value, _ := credentials[key].(string)
	return value
}

func hasProtocolBaseURL(credentials map[string]any, protocol string) bool {
	raw, ok := credentials[openAIAPIBaseURLsCredential].(map[string]any)
	if !ok {
		return false
	}
	value, _ := raw[protocol].(string)
	return strings.TrimSpace(value) != ""
}

// OpenAIStructuredOutputMode controls compatibility handling for JSON Schema
// response formats on OpenAI-compatible API-key upstreams.
const (
	OpenAIStructuredOutputModeExtraKey       = "structured_output_mode"
	OpenAIStructuredOutputModeNative         = "native"
	OpenAIStructuredOutputModeForceNonStrict = "force_non_strict"
)

// GetOpenAIStructuredOutputMode returns the account-scoped structured-output
// compatibility mode. Missing or invalid values preserve native behavior.
func (a *Account) GetOpenAIStructuredOutputMode() string {
	if a == nil || !a.IsOpenAIApiKey() || a.Extra == nil {
		return OpenAIStructuredOutputModeNative
	}
	mode, ok := a.Extra[OpenAIStructuredOutputModeExtraKey].(string)
	if !ok {
		return OpenAIStructuredOutputModeNative
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case OpenAIStructuredOutputModeForceNonStrict:
		return OpenAIStructuredOutputModeForceNonStrict
	default:
		return OpenAIStructuredOutputModeNative
	}
}

func (a *Account) GetOpenAIAccessToken() string {
	if !a.IsOpenAI() {
		return ""
	}
	return a.GetCredential("access_token")
}

func (a *Account) GetOpenAIRefreshToken() string {
	if !a.IsOpenAIOAuth() {
		return ""
	}
	return a.GetCredential("refresh_token")
}

func (a *Account) GetOpenAIIDToken() string {
	if !a.IsOpenAIOAuth() {
		return ""
	}
	return a.GetCredential("id_token")
}

func (a *Account) GetOpenAIApiKey() string {
	if !a.IsOpenAICompatibleAPIKey() {
		return ""
	}
	return strings.TrimSpace(a.GetCredential("api_key"))
}

func (a *Account) GetOpenAIUserAgent() string {
	if !a.IsOpenAI() {
		return ""
	}
	return a.GetCredential("user_agent")
}

func (a *Account) GetChatGPTAccountID() string {
	if !a.IsOpenAIOAuthLike() {
		return ""
	}
	return a.GetCredential("chatgpt_account_id")
}

func (a *Account) IsChatGPTAccountFedRAMP() bool {
	if !a.IsOpenAIOAuthLike() || a.Credentials == nil {
		return false
	}
	v, ok := a.Credentials["chatgpt_account_is_fedramp"]
	if !ok || v == nil {
		return false
	}
	switch value := v.(type) {
	case bool:
		return value
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		return err == nil && parsed
	case json.Number:
		parsed, err := strconv.ParseBool(value.String())
		return err == nil && parsed
	case float64:
		return value != 0
	case int:
		return value != 0
	case int64:
		return value != 0
	default:
		return false
	}
}

func (a *Account) GetOpenAIDeviceID() string {
	if !a.IsOpenAIOAuth() {
		return ""
	}
	return strings.TrimSpace(a.GetExtraString("openai_device_id"))
}

func (a *Account) GetOpenAISessionID() string {
	if !a.IsOpenAIOAuth() {
		return ""
	}
	return strings.TrimSpace(a.GetExtraString("openai_session_id"))
}

func (a *Account) SupportsOpenAIImageCapability(capability OpenAIImagesCapability) bool {
	if !a.IsOpenAI() {
		return false
	}
	switch capability {
	case OpenAIImagesCapabilityAPIKey:
		// 兼容平台（如 Gemini）生图模型只能经 OpenAI API Key 直通上游；
		// OAuth/SetupToken 走 Responses 原生链路，无法承载这些模型。
		return a.Type == AccountTypeAPIKey
	case OpenAIImagesCapabilityBasic, OpenAIImagesCapabilityNative:
		return a.Type == AccountTypeOAuth || a.Type == AccountTypeSetupToken || a.Type == AccountTypeAPIKey
	default:
		return true
	}
}

// SupportsOpenAIImageRequest validates both the account transport capability
// and the final model produced by account-level mapping. API-key accounts must
// keep an image model after mapping; OAuth accounts implement Images through
// the Responses bridge and therefore do not apply this model constraint.
// Arbitrary third-party image model names stay eligible (self-hosted and relay
// upstreams use their own names), but a mapping that resolves to a known OpenAI
// text/chat model must not receive image requests.
func (a *Account) SupportsOpenAIImageRequest(capability OpenAIImagesCapability, requestedModel string) bool {
	if !a.SupportsOpenAIImageCapability(capability) {
		return false
	}
	mappedModel := strings.TrimSpace(a.GetMappedModel(requestedModel))
	// 账号级模型映射命中兼容图片模型时同样必须在映射后重算能力：
	// 原生 OAuth/SetupToken 链路不能承载这类模型，只能由 API Key 直通。
	if a.Type != AccountTypeAPIKey && isGeminiCompatibleImageModel(mappedModel) {
		return false
	}
	if capability == "" || a.Type == AccountTypeOAuth {
		return true
	}
	if a.Type != AccountTypeAPIKey {
		return false
	}
	return mappedModel != "" && !isOpenAITextGenerationModelName(mappedModel)
}

func (a *Account) GetChatGPTUserID() string {
	if !a.IsOpenAIOAuth() {
		return ""
	}
	return a.GetCredential("chatgpt_user_id")
}

func (a *Account) GetOpenAIOrganizationID() string {
	if !a.IsOpenAIOAuth() {
		return ""
	}
	return a.GetCredential("organization_id")
}

func (a *Account) GetOpenAITokenExpiresAt() *time.Time {
	if !a.IsOpenAIOAuth() {
		return nil
	}
	return a.GetCredentialAsTime("expires_at")
}

func (a *Account) IsOpenAITokenExpired() bool {
	expiresAt := a.GetOpenAITokenExpiresAt()
	if expiresAt == nil {
		return false
	}
	return time.Now().Add(60 * time.Second).After(*expiresAt)
}

// IsMixedSchedulingEnabled 检查 antigravity 账户是否启用混合调度
// 启用后可参与 anthropic/gemini 分组的账户调度
func (a *Account) IsMixedSchedulingEnabled() bool {
	if a.Platform != PlatformAntigravity {
		return false
	}
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["mixed_scheduling"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// IsOveragesEnabled 检查 Antigravity 账号是否启用 AI Credits 超量请求。
func (a *Account) IsOveragesEnabled() bool {
	if a.Platform != PlatformAntigravity {
		return false
	}
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["allow_overages"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// IsOpenAIPassthroughEnabled 返回 OpenAI 账号是否启用"自动透传（仅替换认证）"。
//
// 新字段：accounts.extra.openai_passthrough。
// 兼容字段：accounts.extra.openai_oauth_passthrough（历史 OAuth 开关）。
// 字段缺失或类型不正确时，按 false（关闭）处理。
func (a *Account) IsOpenAIPassthroughEnabled() bool {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return false
	}
	if enabled, ok := a.Extra["openai_passthrough"].(bool); ok {
		return enabled
	}
	if enabled, ok := a.Extra["openai_oauth_passthrough"].(bool); ok {
		return enabled
	}
	return false
}

// IsOpenAIResponsesWebSocketV2Enabled 返回 OpenAI 账号是否开启 Responses WebSocket v2。
//
// 分类型新字段：
// - OAuth 账号：accounts.extra.openai_oauth_responses_websockets_v2_enabled
// - API Key 账号：accounts.extra.openai_apikey_responses_websockets_v2_enabled
//
// 兼容字段：
// - accounts.extra.responses_websockets_v2_enabled
// - accounts.extra.openai_ws_enabled（历史开关）
//
// 优先级：
// 1. 按账号类型读取分类型字段
// 2. 分类型字段缺失时，回退兼容字段
func (a *Account) IsOpenAIResponsesWebSocketV2Enabled() bool {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return false
	}
	if a.IsOpenAIOAuthLike() {
		if enabled, ok := a.Extra["openai_oauth_responses_websockets_v2_enabled"].(bool); ok {
			return enabled
		}
	}
	if a.IsOpenAIApiKey() {
		if enabled, ok := a.Extra["openai_apikey_responses_websockets_v2_enabled"].(bool); ok {
			return enabled
		}
	}
	if enabled, ok := a.Extra["responses_websockets_v2_enabled"].(bool); ok {
		return enabled
	}
	if enabled, ok := a.Extra["openai_ws_enabled"].(bool); ok {
		return enabled
	}
	return false
}

const (
	OpenAIWSIngressModeOff         = "off"
	OpenAIWSIngressModeShared      = "shared"
	OpenAIWSIngressModeDedicated   = "dedicated"
	OpenAIWSIngressModeCtxPool     = "ctx_pool"
	OpenAIWSIngressModePassthrough = "passthrough"
	OpenAIWSIngressModeHTTPBridge  = "http_bridge"
)

func normalizeOpenAIWSIngressMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case OpenAIWSIngressModeOff:
		return OpenAIWSIngressModeOff
	case OpenAIWSIngressModeCtxPool:
		return OpenAIWSIngressModeCtxPool
	case OpenAIWSIngressModePassthrough:
		return OpenAIWSIngressModePassthrough
	case OpenAIWSIngressModeHTTPBridge:
		return OpenAIWSIngressModeHTTPBridge
	case OpenAIWSIngressModeShared:
		return OpenAIWSIngressModeShared
	case OpenAIWSIngressModeDedicated:
		return OpenAIWSIngressModeDedicated
	default:
		return ""
	}
}

func normalizeOpenAIWSIngressDefaultMode(mode string) string {
	if normalized := normalizeOpenAIWSIngressMode(mode); normalized != "" {
		if normalized == OpenAIWSIngressModeShared || normalized == OpenAIWSIngressModeDedicated {
			return OpenAIWSIngressModeCtxPool
		}
		return normalized
	}
	return OpenAIWSIngressModeCtxPool
}

// ResolveOpenAIResponsesWebSocketV2Mode 返回账号在 WSv2 ingress 下的有效模式（off/ctx_pool/passthrough）。
//
// 优先级：
// 1. 分类型 mode 新字段（string）
// 2. 分类型 enabled 旧字段（bool）
// 3. 兼容 enabled 旧字段（bool）
// 4. defaultMode（非法时回退 ctx_pool）
func (a *Account) ResolveOpenAIResponsesWebSocketV2Mode(defaultMode string) string {
	resolvedDefault := normalizeOpenAIWSIngressDefaultMode(defaultMode)
	if a == nil || !a.IsOpenAI() {
		return OpenAIWSIngressModeOff
	}
	if a.Extra == nil {
		return resolvedDefault
	}

	resolveModeString := func(key string) (string, bool) {
		raw, ok := a.Extra[key]
		if !ok {
			return "", false
		}
		mode, ok := raw.(string)
		if !ok {
			return "", false
		}
		normalized := normalizeOpenAIWSIngressMode(mode)
		if normalized == "" {
			return "", false
		}
		return normalized, true
	}
	resolveBoolMode := func(key string) (string, bool) {
		raw, ok := a.Extra[key]
		if !ok {
			return "", false
		}
		enabled, ok := raw.(bool)
		if !ok {
			return "", false
		}
		if enabled {
			return OpenAIWSIngressModeCtxPool, true
		}
		return OpenAIWSIngressModeOff, true
	}

	if a.IsOpenAIOAuthLike() {
		if mode, ok := resolveModeString("openai_oauth_responses_websockets_v2_mode"); ok {
			return mode
		}
		if mode, ok := resolveBoolMode("openai_oauth_responses_websockets_v2_enabled"); ok {
			return mode
		}
	}
	if a.IsOpenAIApiKey() {
		if mode, ok := resolveModeString("openai_apikey_responses_websockets_v2_mode"); ok {
			return mode
		}
		if mode, ok := resolveBoolMode("openai_apikey_responses_websockets_v2_enabled"); ok {
			return mode
		}
	}
	if mode, ok := resolveBoolMode("responses_websockets_v2_enabled"); ok {
		return mode
	}
	if mode, ok := resolveBoolMode("openai_ws_enabled"); ok {
		return mode
	}
	// 兼容旧值：shared/dedicated 语义都归并到 ctx_pool。
	if resolvedDefault == OpenAIWSIngressModeShared || resolvedDefault == OpenAIWSIngressModeDedicated {
		return OpenAIWSIngressModeCtxPool
	}
	return resolvedDefault
}

// IsOpenAIWSForceHTTPEnabled 返回账号级"强制 HTTP"开关。
// 字段：accounts.extra.openai_ws_force_http。
func (a *Account) IsOpenAIWSForceHTTPEnabled() bool {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra["openai_ws_force_http"].(bool)
	return ok && enabled
}

// IsOpenAIResponsesFlattenNamespacesEnabled 返回账号级"摊平 Codex namespace 工具"开关。
// 字段：accounts.extra.openai_responses_flatten_namespaces，缺省 false（原样保留）。
//
// namespace 是 Codex 后端定义的私有扩展，OAuth 出口恒为 chatgpt.com/backend-api/codex
// （buildUpstreamRequest 只对 API Key 账号取 base_url），即定义方本身，因此默认保留。
// 该开关只为把流量转发到不认识 namespace 的兼容上游的部署保留退路：打开后恢复
// 旧版本的摊平行为。仅对 OpenAI OAuth 账号有效。
func (a *Account) IsOpenAIResponsesFlattenNamespacesEnabled() bool {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra["openai_responses_flatten_namespaces"].(bool)
	return ok && enabled
}

// IsOpenAIWSAllowStoreRecoveryEnabled 返回账号级 store 恢复开关。
// 字段：accounts.extra.openai_ws_allow_store_recovery。
func (a *Account) IsOpenAIWSAllowStoreRecoveryEnabled() bool {
	if a == nil || !a.IsOpenAI() || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra["openai_ws_allow_store_recovery"].(bool)
	return ok && enabled
}

// IsOpenAIOAuthPassthroughEnabled 兼容旧接口，等价于 OAuth 账号的 IsOpenAIPassthroughEnabled。
func (a *Account) IsOpenAIOAuthPassthroughEnabled() bool {
	return a != nil && a.IsOpenAIOAuth() && a.IsOpenAIPassthroughEnabled()
}

// IsAnthropicAPIKeyPassthroughEnabled 返回 Anthropic API Key 账号是否启用"自动透传（仅替换认证）"。
// 字段：accounts.extra.anthropic_passthrough。
// 字段缺失或类型不正确时，按 false（关闭）处理。
func (a *Account) IsAnthropicAPIKeyPassthroughEnabled() bool {
	if a == nil || a.Platform != PlatformAnthropic || a.Type != AccountTypeAPIKey || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra["anthropic_passthrough"].(bool)
	return ok && enabled
}

// WebSearch 模拟三态常量
const (
	WebSearchModeDefault  = "default"  // 跟随渠道配置
	WebSearchModeEnabled  = "enabled"  // 强制开启
	WebSearchModeDisabled = "disabled" // 强制关闭
)

// GetWebSearchEmulationMode 返回账号的 WebSearch 模拟模式。
// 三态：default（跟随渠道）/ enabled（强制开启）/ disabled（强制关闭）。
// 兼容旧 bool 值：true→enabled, false→default（并记录 debug 日志）。
func (a *Account) GetWebSearchEmulationMode() string {
	// OpenAI API Key 账号会经 /v1/messages 进来；其上游（如 DeepSeek 的
	// Chat Completions）没有 web_search 工具。
	if a == nil || a.Type != AccountTypeAPIKey || a.Extra == nil || (a.Platform != PlatformAnthropic && a.Platform != PlatformOpenAI) {
		return WebSearchModeDefault
	}
	raw := a.Extra[featureKeyWebSearchEmulation]
	// Tolerant: legacy bool values (pre-migration or stale writes)
	if b, ok := raw.(bool); ok {
		slog.Debug("legacy bool web_search_emulation value", "account_id", a.ID, "value", b)
		if b {
			return WebSearchModeEnabled
		}
		return WebSearchModeDefault
	}
	mode, ok := raw.(string)
	if !ok {
		return WebSearchModeDefault
	}
	switch mode {
	case WebSearchModeEnabled, WebSearchModeDisabled:
		return mode
	default:
		return WebSearchModeDefault
	}
}

// IsCodexCLIOnlyEnabled 返回 OpenAI OAuth 账号是否启用"仅允许 Codex 官方客户端"。
// 字段：accounts.extra.codex_cli_only。
// 字段缺失或类型不正确时，按 false（关闭）处理。
func (a *Account) IsCodexCLIOnlyEnabled() bool {
	if a == nil || !a.IsOpenAIOAuth() || a.Extra == nil {
		return false
	}
	enabled, ok := a.Extra["codex_cli_only"].(bool)
	return ok && enabled
}

// WindowCostSchedulability 窗口费用调度状态
type WindowCostSchedulability int

const (
	// WindowCostSchedulable 可正常调度
	WindowCostSchedulable WindowCostSchedulability = iota
	// WindowCostStickyOnly 仅允许粘性会话
	WindowCostStickyOnly
	// WindowCostNotSchedulable 完全不可调度
	WindowCostNotSchedulable
)

// IsAnthropicOAuthOrSetupToken 判断是否为 Anthropic OAuth 或 SetupToken 类型账号
// 仅这两类账号支持 5h 窗口额度控制和会话数量控制
func (a *Account) IsAnthropicOAuthOrSetupToken() bool {
	return a.Platform == PlatformAnthropic && (a.Type == AccountTypeOAuth || a.Type == AccountTypeSetupToken)
}

// IsTLSFingerprintEnabled 检查是否启用 TLS 指纹伪装
// 仅适用于 Anthropic OAuth/SetupToken 类型账号
// 启用后将模拟 Claude Code (Node.js) 客户端的 TLS 握手特征
func (a *Account) IsTLSFingerprintEnabled() bool {
	// 仅支持 Anthropic OAuth/SetupToken 账号
	if !a.IsAnthropicOAuthOrSetupToken() {
		return false
	}
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["enable_tls_fingerprint"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// GetTLSFingerprintProfileID 获取账号绑定的 TLS 指纹模板 ID
// 返回 0 表示未绑定（使用内置默认 profile）
func (a *Account) GetTLSFingerprintProfileID() int64 {
	if a.Extra == nil {
		return 0
	}
	v, ok := a.Extra["tls_fingerprint_profile_id"]
	if !ok {
		return 0
	}
	switch id := v.(type) {
	case float64:
		return int64(id)
	case int64:
		return id
	case int:
		return int64(id)
	case json.Number:
		if i, err := id.Int64(); err == nil {
			return i
		}
	}
	return 0
}

// GetUserMsgQueueMode 获取用户消息队列模式
// "serialize" = 串行队列, "throttle" = 软性限速, "" = 未设置（使用全局配置）
func (a *Account) GetUserMsgQueueMode() string {
	if a.Extra == nil {
		return ""
	}
	// 优先读取新字段 user_msg_queue_mode（白名单校验，非法值视为未设置）
	if mode, ok := a.Extra["user_msg_queue_mode"].(string); ok && mode != "" {
		if mode == config.UMQModeSerialize || mode == config.UMQModeThrottle {
			return mode
		}
		return "" // 非法值 fallback 到全局配置
	}
	// 向后兼容: user_msg_queue_enabled: true → "serialize"
	if enabled, ok := a.Extra["user_msg_queue_enabled"].(bool); ok && enabled {
		return config.UMQModeSerialize
	}
	return ""
}

// IsSessionIDMaskingEnabled 检查是否启用会话ID伪装
// 仅适用于 Anthropic OAuth/SetupToken 类型账号
// 启用后将在一段时间内（15分钟）固定 metadata.user_id 中的 session ID，
// 使上游认为请求来自同一个会话
func (a *Account) IsSessionIDMaskingEnabled() bool {
	if !a.IsAnthropicOAuthOrSetupToken() {
		return false
	}
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["session_id_masking_enabled"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// IsCustomBaseURLEnabled 检查是否启用自定义 base URL 中继转发
// 仅适用于 Anthropic OAuth/SetupToken 类型账号
func (a *Account) IsCustomBaseURLEnabled() bool {
	if !a.IsAnthropicOAuthOrSetupToken() {
		return false
	}
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["custom_base_url_enabled"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// GetCustomBaseURL 返回自定义中继服务的 base URL
func (a *Account) GetCustomBaseURL() string {
	return a.GetExtraString("custom_base_url")
}

// IsCacheTTLOverrideEnabled 检查是否启用缓存 TTL 强制替换
// 仅适用于 Anthropic OAuth/SetupToken 类型账号
// 启用后将所有 cache creation tokens 归入指定的 TTL 类型（5m 或 1h）
func (a *Account) IsCacheTTLOverrideEnabled() bool {
	if !a.IsAnthropicOAuthOrSetupToken() {
		return false
	}
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra["cache_ttl_override_enabled"]; ok {
		if enabled, ok := v.(bool); ok {
			return enabled
		}
	}
	return false
}

// GetCacheTTLOverrideTarget 获取缓存 TTL 强制替换的目标类型
// 返回 "5m" 或 "1h"，默认 "5m"
func (a *Account) GetCacheTTLOverrideTarget() string {
	if a.Extra == nil {
		return "5m"
	}
	if v, ok := a.Extra["cache_ttl_override_target"]; ok {
		if target, ok := v.(string); ok && (target == "5m" || target == "1h") {
			return target
		}
	}
	return "5m"
}

// GetQuotaLimit 获取 API Key 账号的配额限制（美元）
// 返回 0 表示未启用
func (a *Account) GetQuotaLimit() float64 {
	return a.getExtraFloat64("quota_limit")
}

// GetQuotaUsed 获取 API Key 账号的已用配额（美元）
func (a *Account) GetQuotaUsed() float64 {
	return a.getExtraFloat64("quota_used")
}

// GetQuotaDailyLimit 获取日额度限制（美元），0 表示未启用
func (a *Account) GetQuotaDailyLimit() float64 {
	return a.getExtraFloat64("quota_daily_limit")
}

// GetQuotaDailyUsed 获取当日已用额度（美元）
func (a *Account) GetQuotaDailyUsed() float64 {
	return a.getExtraFloat64("quota_daily_used")
}

// GetQuotaWeeklyLimit 获取周额度限制（美元），0 表示未启用
func (a *Account) GetQuotaWeeklyLimit() float64 {
	return a.getExtraFloat64("quota_weekly_limit")
}

// GetQuotaWeeklyUsed 获取本周已用额度（美元）
func (a *Account) GetQuotaWeeklyUsed() float64 {
	return a.getExtraFloat64("quota_weekly_used")
}

// getExtraFloat64 从 Extra 中读取指定 key 的 float64 值
func (a *Account) getExtraFloat64(key string) float64 {
	if a.Extra == nil {
		return 0
	}
	if v, ok := a.Extra[key]; ok {
		return parseExtraFloat64(v)
	}
	return 0
}

// getExtraTime 从 Extra 中读取 RFC3339 时间戳
func (a *Account) getExtraTime(key string) time.Time {
	if a.Extra == nil {
		return time.Time{}
	}
	if v, ok := a.Extra[key]; ok {
		if s, ok := v.(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				return t
			}
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

// getExtraBool 从 Extra 中读取指定 key 的 bool 值
func (a *Account) getExtraBool(key string) bool {
	if a.Extra == nil {
		return false
	}
	if v, ok := a.Extra[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

// getExtraString 从 Extra 中读取指定 key 的字符串值
func (a *Account) getExtraString(key string) string {
	if a.Extra == nil {
		return ""
	}
	if v, ok := a.Extra[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// getExtraStringDefault 从 Extra 中读取指定 key 的字符串值，不存在时返回 defaultVal
func (a *Account) getExtraStringDefault(key, defaultVal string) string {
	if v := a.getExtraString(key); v != "" {
		return v
	}
	return defaultVal
}

// getExtraInt 从 Extra 中读取指定 key 的 int 值
func (a *Account) getExtraInt(key string) int {
	if a.Extra == nil {
		return 0
	}
	if v, ok := a.Extra[key]; ok {
		return int(parseExtraFloat64(v))
	}
	return 0
}

// GetQuotaDailyResetMode 获取日额度重置模式："rolling"（默认）或 "fixed"
func (a *Account) GetQuotaDailyResetMode() string {
	if m := a.getExtraString("quota_daily_reset_mode"); m == "fixed" {
		return "fixed"
	}
	return "rolling"
}

// GetQuotaDailyResetHour 获取固定重置的小时（0-23），默认 0
func (a *Account) GetQuotaDailyResetHour() int {
	return a.getExtraInt("quota_daily_reset_hour")
}

// GetQuotaWeeklyResetMode 获取周额度重置模式："rolling"（默认）或 "fixed"
func (a *Account) GetQuotaWeeklyResetMode() string {
	if m := a.getExtraString("quota_weekly_reset_mode"); m == "fixed" {
		return "fixed"
	}
	return "rolling"
}

// GetQuotaWeeklyResetDay 获取固定重置的星期几（0=周日, 1=周一, ..., 6=周六），默认 1（周一）
func (a *Account) GetQuotaWeeklyResetDay() int {
	if a.Extra == nil {
		return 1
	}
	if _, ok := a.Extra["quota_weekly_reset_day"]; !ok {
		return 1
	}
	return a.getExtraInt("quota_weekly_reset_day")
}

// GetQuotaWeeklyResetHour 获取周配额固定重置的小时（0-23），默认 0
func (a *Account) GetQuotaWeeklyResetHour() int {
	return a.getExtraInt("quota_weekly_reset_hour")
}

// GetQuotaResetTimezone 获取固定重置的时区名（IANA），默认 "UTC"
func (a *Account) GetQuotaResetTimezone() string {
	if tz := a.getExtraString("quota_reset_timezone"); tz != "" {
		return tz
	}
	return "UTC"
}

// --- Quota Notification Getters ---

// QuotaNotifyConfig returns the notify configuration for a given quota dimension.
// dim must be one of quotaDimDaily, quotaDimWeekly, quotaDimTotal.
func (a *Account) QuotaNotifyConfig(dim string) (enabled bool, threshold float64, thresholdType string) {
	enabled = a.getExtraBool("quota_notify_" + dim + "_enabled")
	threshold = a.getExtraFloat64("quota_notify_" + dim + "_threshold")
	thresholdType = a.getExtraStringDefault("quota_notify_"+dim+"_threshold_type", thresholdTypeFixed)
	return
}

func (a *Account) GetQuotaNotifyDailyEnabled() bool {
	e, _, _ := a.QuotaNotifyConfig(quotaDimDaily)
	return e
}

func (a *Account) GetQuotaNotifyDailyThreshold() float64 {
	_, t, _ := a.QuotaNotifyConfig(quotaDimDaily)
	return t
}

func (a *Account) GetQuotaNotifyDailyThresholdType() string {
	_, _, tt := a.QuotaNotifyConfig(quotaDimDaily)
	return tt
}

func (a *Account) GetQuotaNotifyWeeklyEnabled() bool {
	e, _, _ := a.QuotaNotifyConfig(quotaDimWeekly)
	return e
}

func (a *Account) GetQuotaNotifyWeeklyThreshold() float64 {
	_, t, _ := a.QuotaNotifyConfig(quotaDimWeekly)
	return t
}

func (a *Account) GetQuotaNotifyWeeklyThresholdType() string {
	_, _, tt := a.QuotaNotifyConfig(quotaDimWeekly)
	return tt
}

func (a *Account) GetQuotaNotifyTotalEnabled() bool {
	e, _, _ := a.QuotaNotifyConfig(quotaDimTotal)
	return e
}

func (a *Account) GetQuotaNotifyTotalThreshold() float64 {
	_, t, _ := a.QuotaNotifyConfig(quotaDimTotal)
	return t
}

func (a *Account) GetQuotaNotifyTotalThresholdType() string {
	_, _, tt := a.QuotaNotifyConfig(quotaDimTotal)
	return tt
}

// nextFixedDailyReset 计算在 after 之后的下一个每日固定重置时间点
func nextFixedDailyReset(hour int, tz *time.Location, after time.Time) time.Time {
	t := after.In(tz)
	today := time.Date(t.Year(), t.Month(), t.Day(), hour, 0, 0, 0, tz)
	if !after.Before(today) {
		return today.AddDate(0, 0, 1)
	}
	return today
}

// lastFixedDailyReset 计算 now 之前最近一次的每日固定重置时间点
func lastFixedDailyReset(hour int, tz *time.Location, now time.Time) time.Time {
	t := now.In(tz)
	today := time.Date(t.Year(), t.Month(), t.Day(), hour, 0, 0, 0, tz)
	if now.Before(today) {
		return today.AddDate(0, 0, -1)
	}
	return today
}

// nextFixedWeeklyReset 计算在 after 之后的下一个每周固定重置时间点
// day: 0=Sunday, 1=Monday, ..., 6=Saturday
func nextFixedWeeklyReset(day, hour int, tz *time.Location, after time.Time) time.Time {
	t := after.In(tz)
	todayReset := time.Date(t.Year(), t.Month(), t.Day(), hour, 0, 0, 0, tz)
	currentDay := int(todayReset.Weekday())

	daysForward := (day - currentDay + 7) % 7
	if daysForward == 0 && !after.Before(todayReset) {
		daysForward = 7
	}
	return todayReset.AddDate(0, 0, daysForward)
}

// lastFixedWeeklyReset 计算 now 之前最近一次的每周固定重置时间点
func lastFixedWeeklyReset(day, hour int, tz *time.Location, now time.Time) time.Time {
	t := now.In(tz)
	todayReset := time.Date(t.Year(), t.Month(), t.Day(), hour, 0, 0, 0, tz)
	currentDay := int(todayReset.Weekday())

	daysBack := (currentDay - day + 7) % 7
	if daysBack == 0 && now.Before(todayReset) {
		daysBack = 7
	}
	return todayReset.AddDate(0, 0, -daysBack)
}

// isFixedDailyPeriodExpired 检查日配额是否在固定时间模式下已过期
func (a *Account) isFixedDailyPeriodExpired(periodStart time.Time) bool {
	if periodStart.IsZero() {
		return true
	}
	tz, err := time.LoadLocation(a.GetQuotaResetTimezone())
	if err != nil {
		tz = time.UTC
	}
	lastReset := lastFixedDailyReset(a.GetQuotaDailyResetHour(), tz, time.Now())
	return periodStart.Before(lastReset)
}

// isFixedWeeklyPeriodExpired 检查周配额是否在固定时间模式下已过期
func (a *Account) isFixedWeeklyPeriodExpired(periodStart time.Time) bool {
	if periodStart.IsZero() {
		return true
	}
	tz, err := time.LoadLocation(a.GetQuotaResetTimezone())
	if err != nil {
		tz = time.UTC
	}
	lastReset := lastFixedWeeklyReset(a.GetQuotaWeeklyResetDay(), a.GetQuotaWeeklyResetHour(), tz, time.Now())
	return periodStart.Before(lastReset)
}

// ComputeQuotaResetAt 根据当前配置计算并填充 extra 中的 quota_daily_reset_at / quota_weekly_reset_at。
func ComputeQuotaResetAt(extra map[string]any) {
	computeQuotaWindows(extra, nil, time.Now())
}

// HasFixedQuotaWindow 判断是否启用了固定日或周配额。
func (a *Account) HasFixedQuotaWindow() bool {
	return (a.GetQuotaDailyResetMode() == "fixed" && a.GetQuotaDailyLimit() > 0) ||
		(a.GetQuotaWeeklyResetMode() == "fixed" && a.GetQuotaWeeklyLimit() > 0)
}

// NormalizeFixedQuotaWindows 按新配置归一固定窗口。创建时 current 为输入本身，
// 更新时使用已存用量与起点，避免旧请求覆盖当前窗口内的新用量。
func NormalizeFixedQuotaWindows(extra, current map[string]any, now time.Time) {
	computeQuotaWindows(extra, &Account{Extra: current}, now)
}

func computeQuotaWindows(extra map[string]any, current *Account, now time.Time) {
	if extra == nil {
		return
	}
	config := Account{Extra: extra}
	tz, err := time.LoadLocation(config.GetQuotaResetTimezone())
	if err != nil {
		tz = time.UTC
	}

	normalize := func(startKey, usedKey string, start time.Time) {
		if current.getExtraTime(startKey).Before(start) {
			extra[startKey] = start.UTC().Format(time.RFC3339)
			extra[usedKey] = 0.0
			return
		}
		extra[startKey] = current.Extra[startKey]
		if used, ok := current.Extra[usedKey]; ok {
			extra[usedKey] = used
		} else {
			delete(extra, usedKey)
		}
	}

	// 日配额固定重置时间
	if mode, _ := extra["quota_daily_reset_mode"].(string); mode == "fixed" {
		hour := int(parseExtraFloat64(extra["quota_daily_reset_hour"]))
		if hour < 0 || hour > 23 {
			hour = 0
		}
		if current != nil && config.GetQuotaDailyLimit() > 0 {
			normalize("quota_daily_start", "quota_daily_used", lastFixedDailyReset(hour, tz, now))
		}
		resetAt := nextFixedDailyReset(hour, tz, now)
		extra["quota_daily_reset_at"] = resetAt.UTC().Format(time.RFC3339)
	} else {
		delete(extra, "quota_daily_reset_at")
	}

	// 周配额固定重置时间
	if mode, _ := extra["quota_weekly_reset_mode"].(string); mode == "fixed" {
		day := 1 // 默认周一
		if d, ok := extra["quota_weekly_reset_day"]; ok {
			day = int(parseExtraFloat64(d))
		}
		if day < 0 || day > 6 {
			day = 1
		}
		hour := int(parseExtraFloat64(extra["quota_weekly_reset_hour"]))
		if hour < 0 || hour > 23 {
			hour = 0
		}
		if current != nil && config.GetQuotaWeeklyLimit() > 0 {
			normalize("quota_weekly_start", "quota_weekly_used", lastFixedWeeklyReset(day, hour, tz, now))
		}
		resetAt := nextFixedWeeklyReset(day, hour, tz, now)
		extra["quota_weekly_reset_at"] = resetAt.UTC().Format(time.RFC3339)
	} else {
		delete(extra, "quota_weekly_reset_at")
	}
}

// ValidateQuotaResetConfig 校验配额固定重置时间配置的合法性
func ValidateQuotaResetConfig(extra map[string]any) error {
	if extra == nil {
		return nil
	}
	// 校验时区
	if tz, ok := extra["quota_reset_timezone"].(string); ok && tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return errors.New("invalid quota_reset_timezone: must be a valid IANA timezone name")
		}
	}
	// 日配额重置模式
	if mode, ok := extra["quota_daily_reset_mode"].(string); ok {
		if mode != "rolling" && mode != "fixed" {
			return errors.New("quota_daily_reset_mode must be 'rolling' or 'fixed'")
		}
	}
	// 日配额重置小时
	if v, ok := extra["quota_daily_reset_hour"]; ok {
		hour := int(parseExtraFloat64(v))
		if hour < 0 || hour > 23 {
			return errors.New("quota_daily_reset_hour must be between 0 and 23")
		}
	}
	// 周配额重置模式
	if mode, ok := extra["quota_weekly_reset_mode"].(string); ok {
		if mode != "rolling" && mode != "fixed" {
			return errors.New("quota_weekly_reset_mode must be 'rolling' or 'fixed'")
		}
	}
	// 周配额重置星期几
	if v, ok := extra["quota_weekly_reset_day"]; ok {
		day := int(parseExtraFloat64(v))
		if day < 0 || day > 6 {
			return errors.New("quota_weekly_reset_day must be between 0 (Sunday) and 6 (Saturday)")
		}
	}
	// 周配额重置小时
	if v, ok := extra["quota_weekly_reset_hour"]; ok {
		hour := int(parseExtraFloat64(v))
		if hour < 0 || hour > 23 {
			return errors.New("quota_weekly_reset_hour must be between 0 and 23")
		}
	}
	return nil
}

// GetUpstreamPrepaidAmount 获取池模式上游预存余额（美元）。
// 该值代表当前剩余金额，会在账号产生花费后实时扣减。
func (a *Account) GetUpstreamPrepaidAmount() float64 {
	return a.getExtraFloat64("upstream_prepaid_amount")
}

// GetUpstreamWarningAmount 已废弃：上游预警金额功能已移除，旧数据不再生效。
func (a *Account) GetUpstreamWarningAmount() float64 {
	return 0
}

// IsUpstreamPrepaidNotifyEnabled 已废弃：上游预警邮件通知已移除，旧数据不再生效。
func (a *Account) IsUpstreamPrepaidNotifyEnabled() bool {
	return false
}

// HasUpstreamPrepaidBalance 检查账号是否启用池模式上游预存余额扣减。
func (a *Account) HasUpstreamPrepaidBalance() bool {
	return a != nil && a.IsPoolMode() && a.GetUpstreamPrepaidAmount() > 0
}

// HasAnyQuotaLimit 检查是否配置了任一维度的配额限制或池模式上游预存余额。
func (a *Account) HasAnyQuotaLimit() bool {
	return a.GetQuotaLimit() > 0 || a.GetQuotaDailyLimit() > 0 || a.GetQuotaWeeklyLimit() > 0 || a.HasUpstreamPrepaidBalance()
}

// isPeriodExpired 检查指定周期（自 periodStart 起经过 dur）是否已过期
func isPeriodExpired(periodStart time.Time, dur time.Duration) bool {
	if periodStart.IsZero() {
		return true // 从未使用过，视为过期（下次 increment 会初始化）
	}
	return time.Since(periodStart) >= dur
}

// IsDailyQuotaPeriodExpired 检查日配额周期是否已过期（用于显示层判断是否需要将 used 归零）
func (a *Account) IsDailyQuotaPeriodExpired() bool {
	start := a.getExtraTime("quota_daily_start")
	if a.GetQuotaDailyResetMode() == "fixed" {
		return a.isFixedDailyPeriodExpired(start)
	}
	return isPeriodExpired(start, 24*time.Hour)
}

// IsWeeklyQuotaPeriodExpired 检查周配额周期是否已过期（用于显示层判断是否需要将 used 归零）
func (a *Account) IsWeeklyQuotaPeriodExpired() bool {
	start := a.getExtraTime("quota_weekly_start")
	if a.GetQuotaWeeklyResetMode() == "fixed" {
		return a.isFixedWeeklyPeriodExpired(start)
	}
	return isPeriodExpired(start, 7*24*time.Hour)
}

// IsQuotaExceeded 检查 API Key 账号配额是否已超限（任一维度超限即返回 true）
func (a *Account) IsQuotaExceeded() bool {
	// 总额度
	if limit := a.GetQuotaLimit(); limit > 0 && a.GetQuotaUsed() >= limit {
		return true
	}
	// 日额度（周期过期视为未超限，下次 increment 会重置）
	if limit := a.GetQuotaDailyLimit(); limit > 0 {
		start := a.getExtraTime("quota_daily_start")
		var expired bool
		if a.GetQuotaDailyResetMode() == "fixed" {
			expired = a.isFixedDailyPeriodExpired(start)
		} else {
			expired = isPeriodExpired(start, 24*time.Hour)
		}
		if !expired && a.GetQuotaDailyUsed() >= limit {
			return true
		}
	}
	// 周额度
	if limit := a.GetQuotaWeeklyLimit(); limit > 0 {
		start := a.getExtraTime("quota_weekly_start")
		var expired bool
		if a.GetQuotaWeeklyResetMode() == "fixed" {
			expired = a.isFixedWeeklyPeriodExpired(start)
		} else {
			expired = isPeriodExpired(start, 7*24*time.Hour)
		}
		if !expired && a.GetQuotaWeeklyUsed() >= limit {
			return true
		}
	}
	return false
}

// GetWindowCostLimit 获取 5h 窗口费用阈值（美元）
// 返回 0 表示未启用
func (a *Account) GetWindowCostLimit() float64 {
	if a.Extra == nil {
		return 0
	}
	if v, ok := a.Extra["window_cost_limit"]; ok {
		return parseExtraFloat64(v)
	}
	return 0
}

// GetWindowCostStickyReserve 获取粘性会话预留额度（美元）
// 默认值为 10
func (a *Account) GetWindowCostStickyReserve() float64 {
	if a.Extra == nil {
		return 10.0
	}
	if v, ok := a.Extra["window_cost_sticky_reserve"]; ok {
		val := parseExtraFloat64(v)
		if val > 0 {
			return val
		}
	}
	return 10.0
}

// GetMaxSessions 获取最大并发会话数
// 返回 0 表示未启用
func (a *Account) GetMaxSessions() int {
	if a.Extra == nil {
		return 0
	}
	if v, ok := a.Extra["max_sessions"]; ok {
		return parseExtraInt(v)
	}
	return 0
}

// GetSessionIdleTimeoutMinutes 获取会话空闲超时分钟数
// 默认值为 5 分钟
func (a *Account) GetSessionIdleTimeoutMinutes() int {
	if a.Extra == nil {
		return 5
	}
	if v, ok := a.Extra["session_idle_timeout_minutes"]; ok {
		val := parseExtraInt(v)
		if val > 0 {
			return val
		}
	}
	return 5
}

// GetBaseRPM 获取基础 RPM 限制
// 返回 0 表示未启用（负数视为无效配置，按 0 处理）
func (a *Account) GetBaseRPM() int {
	if a.Extra == nil {
		return 0
	}
	if v, ok := a.Extra["base_rpm"]; ok {
		val := parseExtraInt(v)
		if val > 0 {
			return val
		}
	}
	return 0
}

// GetRPMStrategy 获取 RPM 策略
// "tiered" = 三区模型（默认）, "sticky_exempt" = 粘性豁免
func (a *Account) GetRPMStrategy() string {
	if a.Extra == nil {
		return "tiered"
	}
	if v, ok := a.Extra["rpm_strategy"]; ok {
		if s, ok := v.(string); ok && s == "sticky_exempt" {
			return "sticky_exempt"
		}
	}
	return "tiered"
}

// GetRPMStickyBuffer 获取 RPM 粘性缓冲数量
// Cache-driven: buffer = concurrency + maxSessions（覆盖幽灵窗口 + 稳态会话需求）
// floor = baseRPM / 5（向后兼容 maxSessions=0 且 concurrency=0 场景）
func (a *Account) GetRPMStickyBuffer() int {
	if a.Extra == nil {
		return 0
	}

	// 手动 override 最高优先级
	if v, ok := a.Extra["rpm_sticky_buffer"]; ok {
		val := parseExtraInt(v)
		if val > 0 {
			return val
		}
	}

	base := a.GetBaseRPM()
	if base <= 0 {
		return 0
	}

	// Cache-driven buffer = concurrency + maxSessions
	conc := a.Concurrency
	if conc < 0 {
		conc = 0
	}
	sess := a.GetMaxSessions()
	if sess < 0 {
		sess = 0
	}

	buffer := conc + sess

	// floor: 向后兼容
	floor := base / 5
	if floor < 1 {
		floor = 1
	}
	if buffer < floor {
		buffer = floor
	}

	return buffer
}

// CheckRPMSchedulability 根据当前 RPM 计数检查调度状态
// 复用 WindowCostSchedulability 三态：Schedulable / StickyOnly / NotSchedulable
func (a *Account) CheckRPMSchedulability(currentRPM int) WindowCostSchedulability {
	baseRPM := a.GetBaseRPM()
	if baseRPM <= 0 {
		return WindowCostSchedulable
	}

	if currentRPM < baseRPM {
		return WindowCostSchedulable
	}

	strategy := a.GetRPMStrategy()
	if strategy == "sticky_exempt" {
		return WindowCostStickyOnly // 粘性豁免无红区
	}

	// tiered: 黄区 + 红区
	buffer := a.GetRPMStickyBuffer()
	if currentRPM < baseRPM+buffer {
		return WindowCostStickyOnly
	}
	return WindowCostNotSchedulable
}

// CheckWindowCostSchedulability 根据当前窗口费用检查调度状态
// - 费用 < 阈值: WindowCostSchedulable（可正常调度）
// - 费用 >= 阈值 且 < 阈值+预留: WindowCostStickyOnly（仅粘性会话）
// - 费用 >= 阈值+预留: WindowCostNotSchedulable（不可调度）
func (a *Account) CheckWindowCostSchedulability(currentWindowCost float64) WindowCostSchedulability {
	limit := a.GetWindowCostLimit()
	if limit <= 0 {
		return WindowCostSchedulable
	}

	if currentWindowCost < limit {
		return WindowCostSchedulable
	}

	stickyReserve := a.GetWindowCostStickyReserve()
	if currentWindowCost < limit+stickyReserve {
		return WindowCostStickyOnly
	}

	return WindowCostNotSchedulable
}

// GetCurrentWindowStartTime 获取当前有效的窗口开始时间
// 逻辑：
// 1. 如果窗口未过期（SessionWindowEnd 存在且在当前时间之后），使用记录的 SessionWindowStart
// 2. 否则（窗口过期或未设置），使用新的预测窗口开始时间（从当前整点开始）
func (a *Account) GetCurrentWindowStartTime() time.Time {
	now := time.Now()

	// 窗口未过期，使用记录的窗口开始时间
	if a.SessionWindowStart != nil && a.SessionWindowEnd != nil && now.Before(*a.SessionWindowEnd) {
		return *a.SessionWindowStart
	}

	// 窗口已过期或未设置，预测新的窗口开始时间（从当前整点开始）
	// 与 ratelimit_service.go 中 UpdateSessionWindow 的预测逻辑保持一致
	return time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, now.Location())
}

// parseExtraFloat64 从 extra 字段解析 float64 值
func parseExtraFloat64(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return f
		}
	}
	return 0
}

// parseExtraInt 从 extra 字段解析 int 值
// ParseExtraInt 从 extra 字段的 any 值解析为 int。
// 支持 int, int64, float64, json.Number, string 类型，无法解析时返回 0。
func ParseExtraInt(value any) int {
	return parseExtraInt(value)
}

func parseExtraInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return int(i)
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return i
		}
	}
	return 0
}

// PrepareSharedSnapshot parses model mappings before publishing an immutable
// snapshot master. Callers receive top-level copies and must never mutate shared
// credentials, Extra, or nested collections in place.
func (a *Account) PrepareSharedSnapshot() {
	if a == nil {
		return
	}
	a.GetModelMapping()
	a.modelMappingCacheShared = true
}
