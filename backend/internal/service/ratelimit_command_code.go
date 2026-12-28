package service

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Command Code 用量超限的响应式处理，依据官方错误说明
// （https://commandcode.ai/docs/troubleshooting/errors）：
//
//   - Rate limit：短时间请求过多，很快恢复，走默认 429 逻辑；
//   - Usage exceeded，三种来源：
//     1. 5 小时 / 每周滚动窗口用满，文案如
//     "You've reached your 5-hour usage limit. Resets in 2h 41m (3:00 PM)"；
//     2. 月度积分耗尽；
//     3. 组织为成员设的花费上限，分成员总额度与成员某个模型的额度两种，后者文案如
//     "You've reached the $10.00/mo spending limit your organization set for GLM-5. It resets in 3 days."
//
// 文档没有给出状态码与响应体结构，因此按文案分类，402 / 403 / 429 同样处理；
// 页面路径中的 usage_exceeded 可能是错误码，一并识别。未识别的错误交回默认逻辑。
//
// 窗口用满写带原因的临时停调（而非 SetRateLimited）：充值积分不受滚动窗口限制，
// 额度探测发现充值积分后只清除这一类停调（见 clearCommandCodeWindowCooldown）。

type commandCodeUsageErrorKind int

const (
	commandCodeUsageErrorNone commandCodeUsageErrorKind = iota
	// commandCodeUsageWindowLimit 滚动窗口用满：冷却到窗口重置。
	commandCodeUsageWindowLimit
	// commandCodeUsageCreditsExhausted 积分耗尽：可恢复停调，积分恢复后自动恢复。
	commandCodeUsageCreditsExhausted
	// commandCodeUsageSpendLimit 组织花费上限：模型级只限当前模型，成员总额度按账号冷却。
	commandCodeUsageSpendLimit
)

const (
	// commandCodeUsageLimitReason 是窗口用满临时停调的原因前缀，充值后据此只清除这一类停调。
	commandCodeUsageLimitReason = "command_code_usage_limit"
	commandCodeSpendLimitReason = "command_code_spend_limit"
	// 从文案解析出的重置时长上限：窗口最长为每周，花费上限最长按月。
	commandCodeMaxWindowCooldown     = 8 * 24 * time.Hour
	commandCodeMaxSpendLimitCooldown = 32 * 24 * time.Hour
	// commandCodeAccountSpendLimitRecheck 是账号级花费上限（或作用域不明）的最长冷却：
	// 管理员可能随时调高上限，到期后由下一次请求重新确认。
	commandCodeAccountSpendLimitRecheck = time.Hour
	// commandCodeWindowLimitFallbackCooldown 是已识别窗口用满但响应与快照均无重置时间时的
	// 有上限临时冷却，避免交回通用 403 永久禁用账号。
	commandCodeWindowLimitFallbackCooldown = time.Hour
)

var (
	// 锚定完整结构化错误消息模板，拒绝引号包装、请求参数回显、metadata 或非 JSON 响应。
	commandCodeSpendLimitPattern = regexp.MustCompile(
		`(?i)^(?:you(?:'ve| have) reached (?:the [^\n"']+? )?spending limit(?: your organization set(?:\s+for\s+([^\s."'][^."'\n]*))?)?|(?:organization\s+)?spending limit(?:\s+your organization set(?:\s+for\s+([^\s."'][^."'\n]*))?)?(?:\s+(?:reached|exceeded))?)\.?(?:\s*(?:it\s+)?resets in\s+[^"'\n]+)?\.?$`,
	)
	commandCodeModelSpendLimitPattern = regexp.MustCompile(`(?i)spending limit your organization set for\s+([^\s."'][^."'\n]*)`)
	commandCodeWindowLimitPattern     = regexp.MustCompile(
		`(?i)^you(?:'ve| have) reached your(?:\s+(?:5-hour|5\s*hour|weekly|monthly))?\s+usage limit\.?(?:\s*(?:it\s+)?resets in\s+[^"'\n]+)?\.?$`,
	)
	commandCodeCreditsExhaustedPattern = regexp.MustCompile(
		`(?i)^(?:insufficient\s+(?:credits?|balance)|out of credits|no credits left|monthly credits (?:spent|exhausted)|usage exceeded|余额不足|balance is not enough|no enough balance)(?:\b[^"'\n]{0,80})?\.?$`,
	)

	openCodeGoUsageLimitResetPattern        = regexp.MustCompile(`(?i)\bresets\s+in\s+`)
	openCodeGoUsageLimitDurationPartPattern = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*(s|sec|secs|second|seconds|m|min|mins|minute|minutes|h|hr|hrs|hour|hours|d|day|days|w|week|weeks)\b`)
)

// parseOpenCodeGoUsageLimitResetDuration 解析 "Resets in 2h 41m" / "resets in 3 days" 等人类可读时长。
func parseOpenCodeGoUsageLimitResetDuration(message string) time.Duration {
	resetPrefix := openCodeGoUsageLimitResetPattern.FindStringIndex(message)
	if resetPrefix == nil {
		return 0
	}

	remainder := message[resetPrefix[1]:]
	var total time.Duration
	for {
		remainder = strings.TrimSpace(remainder)
		matches := openCodeGoUsageLimitDurationPartPattern.FindStringSubmatchIndex(remainder)
		if matches == nil {
			break
		}

		value, err := strconv.ParseFloat(remainder[matches[2]:matches[3]], 64)
		if err != nil || value <= 0 {
			return 0
		}

		unit := openCodeGoUsageLimitDurationUnit(remainder[matches[4]:matches[5]])
		if unit <= 0 {
			return 0
		}

		const maxDuration = time.Duration(1<<63 - 1)
		if value >= float64(maxDuration)/float64(unit) {
			return 0
		}
		part := time.Duration(value * float64(unit))
		if part <= 0 || total > maxDuration-part {
			return 0
		}
		total += part
		remainder = remainder[matches[1]:]
	}

	return total
}

func openCodeGoUsageLimitDurationUnit(raw string) time.Duration {
	switch strings.ToLower(raw) {
	case "s", "sec", "secs", "second", "seconds":
		return time.Second
	case "m", "min", "mins", "minute", "minutes":
		return time.Minute
	case "h", "hr", "hrs", "hour", "hours":
		return time.Hour
	case "d", "day", "days":
		return 24 * time.Hour
	case "w", "week", "weeks":
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}

// cnQuotaHasMonthlyWindow 报告供应商的额度快照是否含月度窗口。
func cnQuotaHasMonthlyWindow(provider string) bool {
	return provider == PlatformCommandCode || provider == PlatformCline
}

// cnProviderQuotaSnapshotReset 从账号额度快照中取最早的未来窗口重置时间。
// Command Code 有充值积分时跳过窗口检查，返回 nil。
func cnProviderQuotaSnapshotReset(account *Account, now time.Time) *time.Time {
	if account == nil || len(account.Extra) == 0 {
		return nil
	}
	switch {
	case account.IsCommandCode():
		// 有充值积分时上游跳过窗口检查，429 与窗口无关。
		if !commandCodeWindowsBinding(account.Extra) {
			return nil
		}
	case account.IsCNProvider() && account.GetAccountMode() == AccountModeCoding:
	default:
		return nil
	}
	provider := account.Platform
	suffixes := []string{cnExtraSuffix5hReset, cnExtraSuffixWeeklyReset}
	if cnQuotaHasMonthlyWindow(provider) {
		suffixes = append(suffixes, cnExtraSuffixMonthlyReset)
	}
	var earliest *time.Time
	consider := func(ts *time.Time) {
		if ts == nil || !ts.After(now) {
			return
		}
		if earliest == nil || ts.Before(*earliest) {
			copyTS := *ts
			earliest = &copyTS
		}
	}
	for _, suffix := range suffixes {
		consider(parseSchedulingResetAt(account.Extra[cnExtraKey(provider, suffix)]))
	}
	if earliest == nil {
		if raw := account.Extra[CNQuotaSnapshotExtraKey]; raw != nil {
			if snap := decodeCNQuotaSnapshot(raw); snap != nil {
				for _, tier := range snap.Tiers {
					consider(tier.ResetAt)
				}
			}
		}
	}
	return earliest
}

// commandCodeSpendLimitIsModelScoped 报告已验证花费上限错误消息是否只针对单个模型。
func commandCodeSpendLimitIsModelScoped(message string) bool {
	match := commandCodeModelSpendLimitPattern.FindStringSubmatch(strings.TrimSpace(message))
	if match == nil {
		return false
	}
	target := strings.ToLower(strings.TrimSpace(match[1]))
	return target != "" && !strings.HasPrefix(target, "you")
}

// parseCommandCodeUsageError 严格从合法 JSON 的 error 对象中提取错误分类与对应的已验证错误消息。
// 不扫描全响应 body、metadata、root 请求回显字段或非法 JSON；后续 reset 时长与模型范围
// 必须只从返回的已验证消息解析。
func parseCommandCodeUsageError(body []byte) (commandCodeUsageErrorKind, string) {
	if !gjson.ValidBytes(body) {
		return commandCodeUsageErrorNone, ""
	}
	errObj := gjson.GetBytes(body, "error")
	if !errObj.IsObject() {
		return commandCodeUsageErrorNone, ""
	}

	var errType, errCode string
	if v := errObj.Get("type"); v.Type == gjson.String {
		errType = strings.ToLower(strings.TrimSpace(v.String()))
	}
	if v := errObj.Get("code"); v.Type == gjson.String {
		errCode = strings.ToLower(strings.TrimSpace(v.String()))
	}

	var messages []string
	for _, path := range []string{"message", "details.message"} {
		if v := errObj.Get(path); v.Type == gjson.String {
			if trimmed := strings.TrimSpace(v.String()); trimmed != "" {
				messages = append(messages, trimmed)
			}
		}
	}

	// 普通频率限制不应被当成用量窗口/积分耗尽。
	if errType == "rate_limit" || errType == "rate_limit_error" || errCode == "rate_limit" || errCode == "rate_limit_error" {
		return commandCodeUsageErrorNone, ""
	}

	// 1. 优先按已验证消息识别具体子类型（花费上限 > 滚动窗口 > 积分耗尽），
	//    因为 usage_exceeded 错误类型同时覆盖三者。
	for _, msg := range messages {
		if commandCodeSpendLimitPattern.MatchString(msg) {
			return commandCodeUsageSpendLimit, msg
		}
		if commandCodeWindowLimitPattern.MatchString(msg) {
			return commandCodeUsageWindowLimit, msg
		}
	}
	for _, msg := range messages {
		if commandCodeCreditsExhaustedPattern.MatchString(msg) {
			return commandCodeUsageCreditsExhausted, msg
		}
	}

	// 2. 仅当未提供非空错误消息时，才允许按结构化 error.type / error.code 兜底；
	//    若携带了非空消息但未命中任何官方锚定模板（如带回显或未知文案的 usage_exceeded），
	//    一律拒绝返回 commandCodeUsageErrorNone，防止误判为积分不足。
	if len(messages) == 0 {
		switch {
		case errType == "insufficient_credits" || errType == "insufficient_credit" ||
			errType == "insufficient_balance" || errType == "out_of_credits" || errType == "usage_exceeded" ||
			errCode == "insufficient_credits" || errCode == "insufficient_credit" ||
			errCode == "insufficient_balance" || errCode == "out_of_credits" || errCode == "usage_exceeded":
			return commandCodeUsageCreditsExhausted, ""
		}
	}
	return commandCodeUsageErrorNone, ""
}

func classifyCommandCodeUsageError(body []byte) commandCodeUsageErrorKind {
	kind, _ := parseCommandCodeUsageError(body)
	return kind
}

// commandCodeResetAt 仅从已验证错误消息中解析 "Resets in 2h 41m" / "resets in 3 days"；
// 无法解析或超过 maxWait 时返回 nil。
func commandCodeResetAt(message string, now time.Time, maxWait time.Duration) *time.Time {
	after := parseOpenCodeGoUsageLimitResetDuration(message)
	if after <= 0 || after > maxWait {
		return nil
	}
	until := now.Add(after).UTC().Truncate(time.Microsecond)
	return &until
}

// handleCommandCodeUsageError 处理已识别的 Command Code 用量超限；handled=false 时由
// 调用方继续走默认逻辑。shouldDisable 与同类状态码的既有口径一致：429 不置位；
// 只限单个模型或正充值积分忽略窗口限额时也不置位，避免调用方把整个账号拉黑。
//
// 已识别为可恢复限额错误时（即使缺 reset 或持久化失败），handled 始终为 true，
// 绝不交回通用 403 鉴权错误分支将账号永久 SetError。
func (s *RateLimitService) handleCommandCodeUsageError(
	ctx context.Context,
	account *Account,
	statusCode int,
	responseBody []byte,
	upstreamMsg string,
) (handled, shouldDisable bool) {
	accountWide := statusCode != http.StatusTooManyRequests
	now := time.Now().UTC().Truncate(time.Microsecond)
	kind, limitMessage := parseCommandCodeUsageError(responseBody)
	switch kind {
	case commandCodeUsageWindowLimit:
		// 有正充值积分时账号不受滚动窗口约束：绝不触发窗口停调，但返回 handled=true
		// 防止 402/403 落入通用余额不足或永久鉴权错误分支。
		if !commandCodeWindowsBinding(account.Extra) {
			slog.Info("command_code_window_limit_ignored_purchased_credits",
				"account_id", account.ID, "status_code", statusCode)
			return true, false
		}
		until := commandCodeResetAt(limitMessage, now, commandCodeMaxWindowCooldown)
		if until == nil {
			until = cnProviderQuotaSnapshotReset(account, now)
		}
		if until == nil {
			fallback := now.Add(commandCodeWindowLimitFallbackCooldown)
			until = &fallback
		}
		untilUTC := until.UTC().Truncate(time.Microsecond)
		reason := commandCodeUsageLimitReason
		if msg := strings.TrimSpace(upstreamMsg); msg != "" {
			reason += ": " + msg
		}
		s.notifyAccountSchedulingBlocked(account, untilUTC, commandCodeUsageLimitReason)
		if err := s.accountRepo.SetTempUnschedulable(ctx, account.ID, untilUTC, reason); err != nil {
			slog.Warn("command_code_usage_limit_set_failed", "account_id", account.ID, "status_code", statusCode, "error", err)
			return true, accountWide
		}
		slog.Info("command_code_usage_limit", "account_id", account.ID, "status_code", statusCode, "reset_at", untilUTC)
		return true, accountWide
	case commandCodeUsageCreditsExhausted:
		s.handleCNProviderInsufficientBalance(ctx, account, upstreamMsg)
		return true, accountWide
	case commandCodeUsageSpendLimit:
		return true, s.handleCommandCodeSpendLimit(ctx, account, statusCode, limitMessage, now)
	default:
		return false, false
	}
}

// handleCommandCodeSpendLimit 处理组织花费上限：文案指明模型且请求模型已知时只限该
// 模型，冷却到文案中的重置时间；成员总额度或作用域不明时整个账号冷却，但最长
// commandCodeAccountSpendLimitRecheck，避免管理员调高上限后账号仍停用数天，也不会
// 因累积 403 被永久禁用。
func (s *RateLimitService) handleCommandCodeSpendLimit(ctx context.Context, account *Account, statusCode int, limitMessage string, now time.Time) (shouldDisable bool) {
	reset := commandCodeResetAt(limitMessage, now, commandCodeMaxSpendLimitCooldown)
	modelKey := upstreamErrorModel(ctx, account)
	if modelKey != "" && commandCodeSpendLimitIsModelScoped(limitMessage) {
		until := reset
		if until == nil {
			fallback, ok := s.get429FallbackCooldown(ctx, account)
			if !ok || fallback <= 0 {
				fallback = time.Duration(defaultRateLimit429CooldownSeconds) * time.Second
			}
			next := now.Add(fallback).UTC().Truncate(time.Microsecond)
			until = &next
		}
		if err := persistAccountModelRateLimit(ctx, s.accountRepo, account.ID, modelKey, *until, commandCodeSpendLimitReason); err != nil {
			slog.Warn("command_code_spend_limit_set_failed", "account_id", account.ID, "model", modelKey, "error", err)
		} else {
			setAccountModelRateLimitSnapshot(account, modelKey, *until, commandCodeSpendLimitReason, now)
			s.notifyModelCooldownPersisted(ctx, account.ID)
		}
		slog.Info("command_code_spend_limit", "account_id", account.ID, "model", modelKey, "status_code", statusCode, "reset_at", until.UTC())
		return false
	}
	until := now.Add(commandCodeAccountSpendLimitRecheck).UTC().Truncate(time.Microsecond)
	if reset != nil && reset.Before(until) {
		until = reset.UTC().Truncate(time.Microsecond)
	}
	s.notifyAccountSchedulingBlocked(account, until, commandCodeSpendLimitReason)
	if err := s.accountRepo.SetTempUnschedulable(ctx, account.ID, until, commandCodeSpendLimitReason); err != nil {
		slog.Warn("command_code_spend_limit_set_failed", "account_id", account.ID, "error", err)
	}
	slog.Info("command_code_spend_limit", "account_id", account.ID, "status_code", statusCode, "until", until)
	return statusCode != http.StatusTooManyRequests
}
