package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/tidwall/gjson"
)

// Cline 积分余额与 ClinePass 用量来自账号接口（Cline 控制台与客户端同源），账号 API Key
// 可直接访问（Bearer <key>；实测带 workos: 前缀反而 401）：
//
//	GET /api/v1/users/me                     -> {id, email, ...}
//	GET /api/v1/users/{id}/balance           -> {balance, userId}
//	GET /api/v1/users/me/plan/usage-limits   -> {limits:[{type, percentUsed, resetsAt?}]}
//
// 响应包在 {success, error, data} 信封里。balance 单位为百万分之一积分（1 积分 =
// 1 美元；Cline CLI 的 normalizeCreditBalance 除以 1e6，扩展先除 100 再除 10000），
// 按 Cline 的展示精度保留 4 位小数。usage-limits 的 type 为 five_hour / weekly /
// monthly（套餐里对应最近 5 小时 / 7 天 / 30 天的滚动用量上限），percentUsed 为 0-100，
// 窗口未开始时没有 resetsAt；未订阅时返回 404（no plan history found for user）或空列表。

const (
	clineAPIBase                 = "https://" + clineAPIHost
	providerUsageUpstreamTimeout = 15 * time.Second
	providerUsageMaxBodyBytes    = 1 << 20

	cnExtraSuffix5hUsed       = "5h_used_percent"
	cnExtraSuffix5hReset      = "5h_reset_at"
	cnExtraSuffixWeeklyUsed   = "weekly_used_percent"
	cnExtraSuffixWeeklyReset  = "weekly_reset_at"
	cnExtraSuffixMonthlyUsed  = "monthly_used_percent"
	cnExtraSuffixMonthlyReset = "monthly_reset_at"

	cnBalanceExtraSuffixBalance   = "balance"
	cnBalanceExtraSuffixCurrency  = "balance_currency"
	cnBalanceExtraSuffixAvailable = "balance_available"
	cnBalanceExtraSuffixUpdated   = "balance_updated_at"
	cnBalanceExtraSuffixBalances  = "balances"
	cnBalanceExtraSuffixLow       = "balance_low"

	clineCreditsLowReason = "cline_credits_low"
	// clinePassNoSubscriptionReason 是探测发现未订阅时的原因；与请求侧的未订阅 / 组织账户
	// 共用 clinePassUnavailableReason 前缀，单独区分出探测能证明已恢复的这一种。
	clinePassNoSubscriptionReason = clinePassUnavailableReason + ": no ClinePass subscription"
)

func cnExtraKey(provider, suffix string) string {
	return provider + "_" + suffix
}

func cnParseF64(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case float32:
		f := float64(v)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func cnQuotaExtraUpdates(provider string, tiers []CNQuotaTier, _ time.Time) map[string]any {
	updates := make(map[string]any, len(tiers)*2)
	for _, tier := range tiers {
		var usedSuffix, resetSuffix string
		switch tier.Window {
		case "5h":
			usedSuffix, resetSuffix = cnExtraSuffix5hUsed, cnExtraSuffix5hReset
		case "weekly":
			usedSuffix, resetSuffix = cnExtraSuffixWeeklyUsed, cnExtraSuffixWeeklyReset
		case "monthly":
			usedSuffix, resetSuffix = cnExtraSuffixMonthlyUsed, cnExtraSuffixMonthlyReset
		default:
			continue
		}
		updates[cnExtraKey(provider, usedSuffix)] = tier.UsedPercent
		if tier.ResetAt != nil {
			updates[cnExtraKey(provider, resetSuffix)] = tier.ResetAt.UTC().Format(time.RFC3339)
		}
	}
	return updates
}

func cnBalanceExtraUpdates(provider string, balance float64, currency string, balances []CNProviderBalanceEntry, available bool, now time.Time) map[string]any {
	balanceUpdates := make([]any, 0, len(balances))
	for _, entry := range balances {
		balanceUpdates = append(balanceUpdates, map[string]any{
			"currency": entry.Currency,
			"balance":  entry.Balance,
		})
	}
	return map[string]any{
		cnExtraKey(provider, cnBalanceExtraSuffixBalance):   balance,
		cnExtraKey(provider, cnBalanceExtraSuffixCurrency):  currency,
		cnExtraKey(provider, cnBalanceExtraSuffixAvailable): available,
		cnExtraKey(provider, cnBalanceExtraSuffixUpdated):   now.UTC().Format(time.RFC3339),
		cnExtraKey(provider, cnBalanceExtraSuffixBalances):  balanceUpdates,
		cnExtraKey(provider, cnBalanceExtraSuffixLow):       false,
	}
}

func truncateProbeBody(raw string, maxLen int) string {
	raw = strings.TrimSpace(raw)
	if len(raw) <= maxLen {
		return raw
	}
	return raw[:maxLen]
}

var errClineInvalidResponse = errors.New("invalid cline account response")

// clineHTTPError 是账号接口的非 2xx 响应。
type clineHTTPError struct {
	status int
	body   string
}

func (e *clineHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.status, e.body)
}

func (e *clineHTTPError) unauthorized() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
}

type clineAccountClient struct {
	cfg          *config.Config
	httpUpstream HTTPUpstream
	tlsProfile   *tlsfingerprint.Profile
	account      *Account
	apiKey       string
	proxyURL     string
	errPrefix    string
}

func newClineAccountClient(cfg *config.Config, httpUpstream HTTPUpstream, tlsProfile *tlsfingerprint.Profile, account *Account, proxyURL, errPrefix string) *clineAccountClient {
	return &clineAccountClient{
		cfg:          cfg,
		httpUpstream: httpUpstream,
		tlsProfile:   tlsProfile,
		account:      account,
		apiKey:       strings.TrimSpace(account.GetOpenAIProtocolAPIKey()),
		proxyURL:     proxyURL,
		errPrefix:    errPrefix,
	}
}

// get 请求一个账号接口，返回拆掉 {success, error, data} 信封后的 JSON。
func (c *clineAccountClient) get(ctx context.Context, path string) (gjson.Result, error) {
	validatedURL, err := cnValidateProbeURL(c.cfg, clineAPIBase+path)
	if err != nil {
		return gjson.Result{}, infraerrors.New(http.StatusForbidden, c.errPrefix+"_URL_REJECTED", err.Error())
	}
	callCtx, cancel := context.WithTimeout(ctx, providerUsageUpstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(callCtx), http.MethodGet, validatedURL, nil)
	if err != nil {
		return gjson.Result{}, infraerrors.Newf(http.StatusInternalServerError, c.errPrefix+"_REQUEST_BUILD_FAILED", "build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	c.account.ApplyHeaderOverrides(req.Header)

	resp, err := c.httpUpstream.DoWithTLS(req, c.proxyURL, c.account.ID, max(c.account.Concurrency, 1), c.tlsProfile)
	if err != nil {
		return gjson.Result{}, fmt.Errorf("upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, providerUsageMaxBodyBytes+1))
	if err != nil {
		return gjson.Result{}, fmt.Errorf("read upstream response failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return gjson.Result{}, &clineHTTPError{status: resp.StatusCode, body: truncateProbeBody(string(body), 240)}
	}
	if len(body) > providerUsageMaxBodyBytes {
		return gjson.Result{}, fmt.Errorf("%w: %s: response body exceeds %d bytes", errClineInvalidResponse, path, providerUsageMaxBodyBytes)
	}
	if !gjson.ValidBytes(body) {
		return gjson.Result{}, fmt.Errorf("%w: %s", errClineInvalidResponse, path)
	}
	parsed := gjson.ParseBytes(body)
	if success := parsed.Get("success"); success.Exists() {
		if !success.Bool() {
			return gjson.Result{}, &clineHTTPError{status: resp.StatusCode, body: truncateProbeBody(parsed.Get("error").String(), 240)}
		}
		return parsed.Get("data"), nil
	}
	return parsed, nil
}

// balance 查询积分余额（美元）。
func (c *clineAccountClient) balance(ctx context.Context) (float64, error) {
	me, err := c.get(ctx, "/api/v1/users/me")
	if err != nil {
		return 0, err
	}
	userID := strings.TrimSpace(me.Get("id").String())
	if userID == "" {
		return 0, fmt.Errorf("%w: missing user id", errClineInvalidResponse)
	}
	balance, err := c.get(ctx, "/api/v1/users/"+url.PathEscape(userID)+"/balance")
	if err != nil {
		return 0, err
	}
	micro := balance.Get("balance")
	if !micro.Exists() || (micro.Type != gjson.Number && micro.Type != gjson.String) {
		return 0, fmt.Errorf("%w: missing balance", errClineInvalidResponse)
	}
	val, ok := cnParseF64(micro.Value())
	if !ok {
		return 0, fmt.Errorf("%w: invalid balance", errClineInvalidResponse)
	}
	return math.Round(val/100) / 10000, nil
}

// passLimits 查询 ClinePass 三档窗口（5h / weekly / monthly）；subscribed=false 表示没有订阅。
func (c *clineAccountClient) passLimits(ctx context.Context) (tiers []CNQuotaTier, subscribed bool, err error) {
	data, err := c.get(ctx, "/api/v1/users/me/plan/usage-limits")
	if err != nil {
		var httpErr *clineHTTPError
		if errors.As(err, &httpErr) && httpErr.status == http.StatusNotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	limits := data.Get("limits")
	if !limits.IsArray() {
		return nil, false, fmt.Errorf("%w: missing limits", errClineInvalidResponse)
	}
	windows := map[string]string{"five_hour": "5h", "weekly": "weekly", "monthly": "monthly"}
	for _, item := range limits.Array() {
		window, ok := windows[strings.ToLower(strings.TrimSpace(item.Get("type").String()))]
		used := item.Get("percentUsed")
		if !ok || used.Type != gjson.Number {
			continue
		}
		tier := CNQuotaTier{Window: window, UsedPercent: used.Float()}
		if resetRaw := strings.TrimSpace(item.Get("resetsAt").String()); resetRaw != "" {
			if resetAt, parseErr := time.Parse(time.RFC3339Nano, resetRaw); parseErr == nil {
				utc := resetAt.UTC()
				tier.ResetAt = &utc
			}
		}
		tiers = append(tiers, tier)
	}
	return tiers, len(tiers) > 0, nil
}

// fetchClineQuotaSnapshot 拉取 ClinePass 5h/7d/30d 窗口与积分余额，并生成快照与扁平 extra 更新。
// 余额查询失败不影响窗口结果。
func (f *HTTPCNProviderQuotaFetcher) fetchClineQuotaSnapshot(ctx context.Context, account *Account) (*CNProviderQuotaSnapshot, error) {
	if account == nil || !account.clineAccountAPISupported() {
		return nil, errors.New("cline usage is only available for api key accounts on the official host")
	}
	var profile *tlsfingerprint.Profile
	if f.tlsProfiles != nil {
		profile = f.tlsProfiles.ResolveTLSProfile(account)
	}
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	client := newClineAccountClient(f.cfg, f.httpUpstream, profile, account, proxyURL, "CN_QUOTA")
	if client.apiKey == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "CN_QUOTA_NO_APIKEY", "account api_key is empty")
	}
	now := time.Now().UTC()
	tiers, subscribed, err := client.passLimits(ctx)
	if err != nil {
		var httpErr *clineHTTPError
		if errors.As(err, &httpErr) && httpErr.unauthorized() {
			return nil, fmt.Errorf("%w (HTTP %d)", errCNQuotaCredential, httpErr.status)
		}
		return nil, err
	}

	extraUpdates := buildClineUsageExtraUpdates(tiers, nil, now)
	snap := &CNProviderQuotaSnapshot{
		Source:    "cline_usage_limits",
		State:     "fresh",
		Tiers:     tiers,
		FetchedAt: now,
	}
	var balanceUSD *float64
	if usd, balErr := client.balance(ctx); balErr != nil {
		slog.Warn("cline_balance_probe_failed", "account_id", account.ID, "error", balErr)
	} else {
		balanceUSD = &usd
		avail := true
		snap.Remaining = &usd
		snap.Unit = "USD"
		snap.Available = &avail
		snap.Balances = []CNProviderBalanceEntry{{Currency: "USD", Balance: usd}}
		maps.Copy(extraUpdates, cnBalanceExtraUpdates(PlatformCline, usd, "USD", snap.Balances, true, now))
	}
	snap.extraUpdates = extraUpdates
	snap.clineSubscribed = &subscribed
	snap.clineBalanceUSD = balanceUSD
	return snap, nil
}

// buildClineUsageExtraUpdates 构造 Cline 窗口与余额的扁平 extra 更新：
// 缺席的窗口写 nil（取消订阅后不沿用旧快照）；窗口尚未开始时无重置时间，同样清掉旧值。
func buildClineUsageExtraUpdates(tiers []CNQuotaTier, balanceUSD *float64, now time.Time) map[string]any {
	updates := cnQuotaExtraUpdates(PlatformCline, tiers, now)
	present := make(map[string]CNQuotaTier, len(tiers))
	for _, tier := range tiers {
		present[tier.Window] = tier
	}
	for _, window := range []struct{ name, used, reset string }{
		{"5h", cnExtraSuffix5hUsed, cnExtraSuffix5hReset},
		{"weekly", cnExtraSuffixWeeklyUsed, cnExtraSuffixWeeklyReset},
		{"monthly", cnExtraSuffixMonthlyUsed, cnExtraSuffixMonthlyReset},
	} {
		tier, ok := present[window.name]
		if !ok {
			updates[cnExtraKey(PlatformCline, window.used)] = nil
		}
		if tier.ResetAt == nil {
			updates[cnExtraKey(PlatformCline, window.reset)] = nil
		}
	}
	if balanceUSD != nil {
		balances := []CNProviderBalanceEntry{{Currency: "USD", Balance: *balanceUSD}}
		maps.Copy(updates, cnBalanceExtraUpdates(PlatformCline, *balanceUSD, "USD", balances, true, now))
	}
	return updates
}

// clineWalletManageablePrefixes 返回探针可证实恢复、允许探针设置与清除的冷却原因前缀。
// 组织花费上限、推理额度上限、请求侧未订阅/组织账号限制无法通过用量接口证实，
// 探针既不能覆盖也不能提前解除仍处于有效期的此类冷却。
func clineWalletManageablePrefixes(scope string) []string {
	switch scope {
	case clinePassRateLimitKey:
		return []string{clinePassLimitReason, clinePassNoSubscriptionReason}
	case clineCreditsRateLimitKey:
		return []string{clineCreditsReason, clineCreditsLowReason}
	default:
		return nil
	}
}

func clineWalletReasonProbeManageable(scope, reason string) bool {
	for _, prefix := range clineWalletManageablePrefixes(scope) {
		if strings.HasPrefix(reason, prefix) {
			return true
		}
	}
	return false
}

// applyClineWallets 按探测结果设置或解除两个钱包的冷却：
//   - 设置与清除双向受约束：若当前钱包存在尚未过期的不可证实原因（如组织花费上限、
//     组织账号/订阅档位不足、推理额度上限），探针绝不覆盖该原因，避免后续正常探测
//     误清原始限制；
//   - ClinePass：未订阅，或有窗口用满（≥100%）时冷却到该窗口的重置时间；可用时只按
//     快照条件解除窗口用满与探针未订阅冷却；
//   - 积分：余额低于阈值（<=0 或 < threshold）时冷却，恢复后只按快照条件解除积分类冷却。
//
// 没有重置时间时冷却 cnBalanceCheckCooldown，由下一次探测续期或解除。
func (s *CNProviderQuotaService) applyClineWallets(ctx context.Context, account *Account, subscribed bool, tiers []CNQuotaTier, balanceUSD *float64, threshold float64, now time.Time) {
	if s == nil || account == nil {
		return
	}
	fallback := now.Add(cnBalanceCheckCooldown(nil))

	if until, reason := clinePassWalletState(subscribed, tiers, now, fallback); until != nil {
		s.setClineWalletLimitIfManageable(ctx, account, clinePassRateLimitKey, *until, reason, now)
	} else {
		s.clearClineWalletLimitIfManageable(ctx, account, clinePassRateLimitKey, now)
	}

	if balanceUSD == nil {
		return
	}
	if *balanceUSD <= 0 || *balanceUSD < threshold {
		s.setClineWalletLimitIfManageable(ctx, account, clineCreditsRateLimitKey, fallback,
			fmt.Sprintf("%s: balance %.4g USD below threshold %.2f", clineCreditsLowReason, *balanceUSD, threshold), now)
	} else {
		s.clearClineWalletLimitIfManageable(ctx, account, clineCreditsRateLimitKey, now)
	}
}

// clinePassWalletState 返回 ClinePass 钱包应冷却到的时间；nil 表示可用。
func clinePassWalletState(subscribed bool, tiers []CNQuotaTier, now, fallback time.Time) (*time.Time, string) {
	if !subscribed {
		return &fallback, clinePassNoSubscriptionReason
	}
	var until *time.Time
	var exhausted []string
	for _, tier := range tiers {
		if tier.UsedPercent < 100 {
			continue
		}
		exhausted = append(exhausted, tier.Window)
		resetAt := fallback
		if tier.ResetAt != nil && tier.ResetAt.After(now) && tier.ResetAt.Sub(now) <= clinePassMaxCooldown {
			resetAt = tier.ResetAt.UTC()
		}
		if until == nil || resetAt.After(*until) {
			u := resetAt
			until = &u
		}
	}
	if until == nil {
		return nil, ""
	}
	return until, clinePassLimitReason + ": " + strings.Join(exhausted, ", ") + " window used up"
}

// setClineWalletLimitIfManageable 仅在当前钱包无有效冷却或现有原因可被探针证实恢复时写入冷却。
func (s *CNProviderQuotaService) setClineWalletLimitIfManageable(ctx context.Context, account *Account, scope string, until time.Time, reason string, now time.Time) {
	existingReset := account.modelRateLimitResetAt(scope)
	if existingReset != nil && existingReset.After(now) && !clineWalletReasonProbeManageable(scope, account.modelRateLimitReason(scope)) {
		slog.Info("cline_wallet_limit_preserve_unprovable", "account_id", account.ID, "scope", scope)
		return
	}
	if s.accountRepo == nil {
		setAccountModelRateLimitSnapshot(account, scope, until, reason, now)
		return
	}
	if conditional, ok := s.accountRepo.(conditionalModelRateLimitRepo); ok {
		updated, err := conditional.SetModelRateLimitIfManageable(ctx, account.ID, scope, until, reason, clineWalletManageablePrefixes(scope), now)
		if err != nil {
			slog.Warn("cline_wallet_limit_set_failed", "account_id", account.ID, "scope", scope, "error", err)
			return
		}
		if !updated {
			slog.Info("cline_wallet_limit_preserve_concurrent", "account_id", account.ID, "scope", scope)
			return
		}
		setAccountModelRateLimitSnapshot(account, scope, until, reason, now)
		slog.Info("cline_wallet_limit", "account_id", account.ID, "scope", scope, "until", until.UTC(), "cleared", false)
		return
	}
	if err := persistAccountModelRateLimit(ctx, s.accountRepo, account.ID, scope, until, reason); err != nil {
		slog.Warn("cline_wallet_limit_set_failed", "account_id", account.ID, "scope", scope, "error", err)
		return
	}
	setAccountModelRateLimitSnapshot(account, scope, until, reason, now)
	slog.Info("cline_wallet_limit", "account_id", account.ID, "scope", scope, "until", until.UTC(), "cleared", false)
}

// clearClineWalletLimitIfManageable 仅在当前冷却原因可被探针证实恢复且 DB 状态仍与快照一致时解除冷却。
func (s *CNProviderQuotaService) clearClineWalletLimitIfManageable(ctx context.Context, account *Account, scope string, now time.Time) {
	existingReset := account.modelRateLimitResetAt(scope)
	if existingReset == nil || !existingReset.After(now) {
		return
	}
	existingReason := account.modelRateLimitReason(scope)
	if !clineWalletReasonProbeManageable(scope, existingReason) {
		return
	}
	if s.accountRepo == nil {
		setAccountModelRateLimitSnapshot(account, scope, now, "", now)
		return
	}
	if conditional, ok := s.accountRepo.(conditionalModelRateLimitRepo); ok {
		cleared, err := conditional.ClearModelRateLimitIfMatches(ctx, account.ID, scope, existingReason, *existingReset, now)
		if err != nil {
			slog.Warn("cline_wallet_limit_clear_failed", "account_id", account.ID, "scope", scope, "error", err)
			return
		}
		if !cleared {
			slog.Info("cline_wallet_limit_clear_skipped_changed", "account_id", account.ID, "scope", scope)
			return
		}
		setAccountModelRateLimitSnapshot(account, scope, now, "", now)
		slog.Info("cline_wallet_limit", "account_id", account.ID, "scope", scope, "until", now.UTC(), "cleared", true)
		return
	}
	if err := persistAccountModelRateLimit(ctx, s.accountRepo, account.ID, scope, now, ""); err != nil {
		slog.Warn("cline_wallet_limit_clear_failed", "account_id", account.ID, "scope", scope, "error", err)
		return
	}
	setAccountModelRateLimitSnapshot(account, scope, now, "", now)
	slog.Info("cline_wallet_limit", "account_id", account.ID, "scope", scope, "until", now.UTC(), "cleared", true)
}
