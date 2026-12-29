package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/shopspring/decimal"
)

// MaxUsageLogRequestIDRunes aligns with usage_logs.request_id and
// usage_upstream_attempts.request_id VARCHAR(64).
const MaxUsageLogRequestIDRunes = 64

// MaxUsageBillingDedupLegacyRequestIDRunes aligns with usage_billing_dedup.request_id
// and usage_billing_dedup_archive.request_id VARCHAR(255). Pre-upgrade committed rows
// may store a raw 65..255-rune request_id; dedup lookups check both the 64-rune
// normalized key and this legacy raw key when distinct.
const MaxUsageBillingDedupLegacyRequestIDRunes = 255

// NormalizeUsageLogRequestID trims whitespace and deterministically bounds
// request IDs exceeding maxRunes to <= maxRunes using a collision-resistant
// SHA-256 suffix ("<prefix>:<16-hex>"). Values already within maxRunes are
// returned unchanged after trimming.
func NormalizeUsageLogRequestID(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" || maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	h := hex.EncodeToString(sum[:8])
	if maxRunes <= len(h) {
		return h[:maxRunes]
	}
	prefixRunes := maxRunes - 1 - len(h)
	if prefixRunes <= 0 {
		return h
	}
	runes := []rune(s)
	return string(runes[:prefixRunes]) + ":" + h
}

// NormalizeUsageBillingRequestID returns the canonical <=64-rune billing dedup key
// and, when the trimmed raw key exceeded 64 runes but still fit in the legacy
// VARCHAR(255) usage_billing_dedup column, returns that raw key as legacy for
// backward-compatible deduplication lookups.
func NormalizeUsageBillingRequestID(raw string) (normalized, legacy string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	normalized = NormalizeUsageLogRequestID(trimmed, MaxUsageLogRequestIDRunes)
	if trimmed != normalized && utf8.RuneCountInString(trimmed) <= MaxUsageBillingDedupLegacyRequestIDRunes {
		return normalized, trimmed
	}
	return normalized, ""
}

func normalizeUsageBillingKeyPair(raw, existingLegacy string) (canonical, legacy string) {
	canonical, legacy = NormalizeUsageBillingRequestID(raw)
	if canonical == "" {
		return "", ""
	}
	if legacy != "" {
		return canonical, legacy
	}
	legacy = strings.TrimSpace(existingLegacy)
	if legacy == "" ||
		legacy == canonical ||
		utf8.RuneCountInString(legacy) > MaxUsageBillingDedupLegacyRequestIDRunes ||
		NormalizeUsageLogRequestID(legacy, MaxUsageLogRequestIDRunes) != canonical {
		return canonical, ""
	}
	return canonical, legacy
}

var ErrUsageBillingRequestIDRequired = errors.New("usage billing request_id is required")
var ErrUsageBillingRequestConflict = errors.New("usage billing request fingerprint conflict")
var ErrUsageBillingDedupCheckUnsupported = errors.New("usage billing dedup status lookup is not supported")

// UsageBillingCommand describes one billable request that must be applied at most once.
type UsageBillingCommand struct {
	RequestID string
	// LegacyRequestID 可选：当原始未归一化的 request_id 长度在 65..255 rune 之间时保留，
	// 供 Apply 写入 64-rune 规范键前兼容查询升级前已落账的 VARCHAR(255) 旧键，防止重试双扣。
	// 不参与指纹计算，新落库记录仍统一写入 64-rune 的 RequestID。
	LegacyRequestID    string
	APIKeyID           int64
	RequestFingerprint string
	RequestPayloadHash string

	UserID              int64
	AccountID           int64
	SubscriptionID      *int64
	AccountType         string
	Model               string
	ServiceTier         string
	ReasoningEffort     string
	BillingType         int8
	InputTokens         int
	OutputTokens        int
	CacheCreationTokens int
	CacheReadTokens     int
	ImageCount          int
	MediaType           string

	BalanceCost            float64
	SubscriptionCost       float64
	APIKeyQuotaCost        float64
	APIKeyRateLimitCost    float64
	AccountQuotaCost       float64
	FinanceBusinessType    string
	FinanceExcluded        bool
	FinanceExclusionReason string

	// MutexKey 可选：当非空时，Apply 在 SQL 事务首步执行
	// SELECT pg_advisory_xact_lock(hashtextextended($1, 0)) 获取事务级排他锁，
	// 串行化关联请求（如显式缓存全额创建与输入费补偿），消除 TOCTOU 双扣窗口。不参与指纹计算。
	MutexKey string
	// SkipIfAppliedRequestID 可选：当非空时，Apply 在获取事务级排他锁后的同一事务内查询
	// (SkipIfAppliedRequestID, APIKeyID) 是否已在 usage_billing_dedup（含归档表）落账；
	// 已落账则跳过本次扣费并返回 Applied=false, Duplicate=true, SkippedByPrerequisite=true。不参与指纹计算。
	SkipIfAppliedRequestID string
	// LegacySkipIfAppliedRequestID 可选：SkipIfAppliedRequestID 对应的 65..255 rune 原始旧键，
	// 用于在同事务前置查重时兼容升级前已落账的 VARCHAR(255) 旧键。不参与指纹计算。
	LegacySkipIfAppliedRequestID string
	// TxHook 可选：当非空且本次命令实际 Apply（Applied=true）时，在同一 SQL 事务内扣费之后、
	// Commit 之前执行；返回错误则整笔扣费事务原子回滚。不参与指纹计算。
	TxHook func(ctx context.Context, tx *sql.Tx) error
}

func (c *UsageBillingCommand) Normalize() {
	if c == nil {
		return
	}
	c.RequestID, c.LegacyRequestID = normalizeUsageBillingKeyPair(c.RequestID, c.LegacyRequestID)
	c.SkipIfAppliedRequestID, c.LegacySkipIfAppliedRequestID = normalizeUsageBillingKeyPair(c.SkipIfAppliedRequestID, c.LegacySkipIfAppliedRequestID)
	if strings.TrimSpace(c.RequestFingerprint) == "" {
		c.RequestFingerprint = buildUsageBillingFingerprint(c)
	}
	// 量化必须在指纹计算之后：指纹是请求幂等键，保持由原始金额派生可以避免
	// 升级前后同一 request_id 的重试算出不同指纹而被判为 fingerprint conflict。
	c.quantizeMonetaryFields()
}

// UsageBillingMonetaryScale 是所有计费金额的规范小数位数，
// 对齐 users.balance / api_keys.quota_used 的 NUMERIC(20,8)。
const UsageBillingMonetaryScale = 8

// quantizeMonetaryFields 把命令中的金额统一量化到 NUMERIC(20,8)，
// 使余额扣减、订阅用量、Key 配额、Key 限速用量、账号配额拿到同一个 8 位金额，
// 存储阶段不再各自舍入（PostgreSQL NUMERIC 为 half-away-from-zero）。
func (c *UsageBillingCommand) quantizeMonetaryFields() {
	c.BalanceCost = QuantizeUsageBillingAmount(c.BalanceCost)
	c.SubscriptionCost = QuantizeUsageBillingAmount(c.SubscriptionCost)
	c.APIKeyQuotaCost = QuantizeUsageBillingAmount(c.APIKeyQuotaCost)
	c.APIKeyRateLimitCost = QuantizeUsageBillingAmount(c.APIKeyRateLimitCost)
	c.AccountQuotaCost = QuantizeUsageBillingAmount(c.AccountQuotaCost)
}

// QuantizeUsageBillingAmount 把金额舍入到 UsageBillingMonetaryScale 位小数，
// 采用与 PostgreSQL NUMERIC 一致的 half-away-from-zero 规则。
// 走 decimal 而不是 math.Round(v*1e8)/1e8，避免乘除引入的二进制误差把边界值推错方向。
func QuantizeUsageBillingAmount(v float64) float64 {
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	quantized, _ := decimal.NewFromFloat(v).Round(UsageBillingMonetaryScale).Float64()
	return quantized
}

func buildUsageBillingFingerprint(c *UsageBillingCommand) string {
	if c == nil {
		return ""
	}
	raw := fmt.Sprintf(
		"%d|%d|%d|%s|%s|%s|%s|%d|%d|%d|%d|%d|%d|%s|%d|%0.10f|%0.10f|%0.10f|%0.10f|%0.10f",
		c.UserID,
		c.AccountID,
		c.APIKeyID,
		strings.TrimSpace(c.AccountType),
		strings.TrimSpace(c.Model),
		strings.TrimSpace(c.ServiceTier),
		strings.TrimSpace(c.ReasoningEffort),
		c.BillingType,
		c.InputTokens,
		c.OutputTokens,
		c.CacheCreationTokens,
		c.CacheReadTokens,
		c.ImageCount,
		strings.TrimSpace(c.MediaType),
		valueOrZero(c.SubscriptionID),
		c.BalanceCost,
		c.SubscriptionCost,
		c.APIKeyQuotaCost,
		c.APIKeyRateLimitCost,
		c.AccountQuotaCost,
	)
	if payloadHash := strings.TrimSpace(c.RequestPayloadHash); payloadHash != "" {
		raw += "|" + payloadHash
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func HashUsageRequestPayload(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func valueOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// AccountQuotaState holds the post-increment quota state returned by the DB transaction.
// All values are post-update (i.e., already include the increment).
type AccountQuotaState struct {
	TotalUsed   float64
	TotalLimit  float64
	DailyUsed   float64
	DailyLimit  float64
	WeeklyUsed  float64
	WeeklyLimit float64

	// Pool-mode upstream prepaid balance. UpstreamPrepaidAmount is the post-deduction
	// remaining amount in USD.
	UpstreamPrepaidAmount float64
}

type UsageBillingApplyResult struct {
	Applied                bool
	Duplicate              bool
	SkippedByPrerequisite  bool
	APIKeyQuotaExhausted   bool
	NewBalance             *float64           // post-deduction balance (nil = no balance deduction)
	QuotaState             *AccountQuotaState // post-increment quota state (nil = no quota increment)
	FinanceBusinessType    string
	PromotionCreditUsed    *decimal.Decimal
	FinanceExcluded        bool
	FinanceExclusionReason string
}

type UsageBillingRepository interface {
	Apply(ctx context.Context, cmd *UsageBillingCommand) (*UsageBillingApplyResult, error)
}

// UsageBillingDedupChecker 提供按 (request_id, api_key_id) 只读查询计费是否已落账的能力，
// 用于在原全额请求结果未知时避免盲目补扣导致的双扣或金额指纹冲突。
type UsageBillingDedupChecker interface {
	HasApplied(ctx context.Context, requestID string, apiKeyID int64) (bool, error)
}
