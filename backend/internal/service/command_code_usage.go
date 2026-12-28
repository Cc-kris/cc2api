package service

import (
	"bytes"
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

// Command Code 的积分与用量窗口来自 /alpha 下四个只读接口（官方 CLI /usage 同源，
// 社区插件实测复核），全部使用账号 API Key（Bearer）：
//
//	GET /alpha/whoami                          -> {user, org}；个人账户 org 为 null
//	GET /alpha/billing/credits[?orgId=]        -> {credits:{monthlyCredits, purchasedCredits, freeCredits},
//	                                               windowLimits:{limited, fiveHour, weekly}}
//	GET /alpha/billing/subscriptions[?orgId=]  -> {data:{planId, currentPeriodStart, currentPeriodEnd}}
//	GET /alpha/usage/summary[?orgId=][&since=] -> {totalCost, totalMonthlyCredits}
//
// 积分单位为美元。windowLimits 与 credits 平级；fiveHour / weekly 的 used、cap 为积分，
// resetAt 为 epoch 毫秒；limited=false（按量计费）时没有滚动窗口。月度窗口上游只给
// 剩余量（credits.monthlyCredits），上限按「本周期已用 + 剩余」还原。个人账户不能带
// orgId 参数（空值返回 400），只有组织账户才带。
//
// 订阅套餐的滚动窗口只限制套餐内积分：有充值积分时请求跳过窗口检查，此时窗口快照
// 不参与阈值停调与 429 冷却（见 commandCodeWindowsBinding），已有的窗口冷却在探测到
// 充值积分后解除（见 clearCommandCodeWindowCooldown）。

const (
	commandCodeAPIBase = "https://" + commandCodeAPIHost

	// commandCodeExtraSuffixPurchasedCredits 记录充值积分，供阈值停调与 429 冷却判断
	// 滚动窗口是否生效。
	commandCodeExtraSuffixPurchasedCredits = "purchased_credits"
)

var errCommandCodeInvalidResponse = errors.New("invalid command code usage response")

// commandCodePlanNames 与官方 CLI 的 planId 展示名一致；未收录的原样展示。
var commandCodePlanNames = map[string]string{
	"individual-go":       "Go",
	"individual-goat":     "GOAT",
	"individual-pro":      "Pro",
	"individual-pro-v1":   "Pro",
	"individual-provider": "Provider",
	"individual-max":      "Max",
	"individual-ultra":    "Ultra",
	"teams-pro":           "Teams Pro",
}

// commandCodeUsageSupported 报告账号能否查询 Command Code 用量：API Key 账号且推理
// 端点指向官方主机。自定义中转的 Key 不发往官方用量接口。
func (a *Account) commandCodeUsageSupported() bool {
	return a.IsCommandCode() && a.Type == AccountTypeAPIKey && isOfficialCommandCodeHost(a.GetOpenAIBaseURL())
}

// commandCodeNumber 兼容数字与数字字符串。
type commandCodeNumber float64

func (n *commandCodeNumber) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*n = 0
		return nil
	}
	if data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return err
		}
		*n = commandCodeNumber(v)
		return nil
	}
	var v float64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*n = commandCodeNumber(v)
	return nil
}

type commandCodeWindow struct {
	Used    commandCodeNumber `json:"used"`
	Cap     commandCodeNumber `json:"cap"`
	ResetAt commandCodeNumber `json:"resetAt"`
}

type commandCodeCredits struct {
	MonthlyCredits   commandCodeNumber `json:"monthlyCredits"`
	PurchasedCredits commandCodeNumber `json:"purchasedCredits"`
	FreeCredits      commandCodeNumber `json:"freeCredits"`
}

type commandCodeCreditsPayload struct {
	Credits      *commandCodeCredits `json:"credits"`
	WindowLimits struct {
		Limited  bool               `json:"limited"`
		FiveHour *commandCodeWindow `json:"fiveHour"`
		Weekly   *commandCodeWindow `json:"weekly"`
	} `json:"windowLimits"`
}

type commandCodeSubscriptionPayload struct {
	Data struct {
		PlanID             string `json:"planId"`
		CurrentPeriodStart string `json:"currentPeriodStart"`
		CurrentPeriodEnd   string `json:"currentPeriodEnd"`
	} `json:"data"`
}

type commandCodeSummaryPayload struct {
	TotalCost           *commandCodeNumber `json:"totalCost"`
	TotalMonthlyCredits *commandCodeNumber `json:"totalMonthlyCredits"`
}

// commandCodeUsage 是一次取数的汇总；subscription / summary 取数失败时为 nil，并置
// periodFetchFailed：此时无从判断月度窗口是否存在，不能当作没有月度窗口。
type commandCodeUsage struct {
	credits           commandCodeCreditsPayload
	subscription      *commandCodeSubscriptionPayload
	summary           *commandCodeSummaryPayload
	periodFetchFailed bool
}

// commandCodeHTTPError 是 /alpha 接口的非 2xx 响应。
type commandCodeHTTPError struct {
	status int
	body   string
}

func (e *commandCodeHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.status, e.body)
}

func (e *commandCodeHTTPError) unauthorized() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
}

func isCommandCodeAuthError(err error) bool {
	var httpErr *commandCodeHTTPError
	return errors.As(err, &httpErr) && httpErr.unauthorized()
}

type commandCodeUsageClient struct {
	cfg          *config.Config
	httpUpstream HTTPUpstream
	tlsProfile   *tlsfingerprint.Profile
	account      *Account
	apiKey       string
	proxyURL     string
}

func newCommandCodeUsageClient(cfg *config.Config, httpUpstream HTTPUpstream, tlsProfile *tlsfingerprint.Profile, account *Account, proxyURL string) *commandCodeUsageClient {
	return &commandCodeUsageClient{
		cfg:          cfg,
		httpUpstream: httpUpstream,
		tlsProfile:   tlsProfile,
		account:      account,
		apiKey:       strings.TrimSpace(account.GetOpenAIProtocolAPIKey()),
		proxyURL:     proxyURL,
	}
}

// get 请求一个 /alpha 接口并解码 JSON。
func (c *commandCodeUsageClient) get(ctx context.Context, path string, query url.Values, out any) error {
	target := commandCodeAPIBase + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	validatedURL, err := cnValidateProbeURL(c.cfg, target)
	if err != nil {
		return infraerrors.New(http.StatusForbidden, cnQuotaURLRejected, err.Error())
	}
	callCtx, cancel := context.WithTimeout(ctx, providerUsageUpstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(callCtx), http.MethodGet, validatedURL, nil)
	if err != nil {
		return infraerrors.Newf(http.StatusInternalServerError, "CN_QUOTA_REQUEST_BUILD_FAILED", "build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	c.account.ApplyHeaderOverrides(req.Header)

	resp, err := c.httpUpstream.DoWithTLS(req, c.proxyURL, c.account.ID, max(c.account.Concurrency, 1), c.tlsProfile)
	if err != nil {
		return fmt.Errorf("upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, providerUsageMaxBodyBytes+1))
	if err != nil {
		return fmt.Errorf("read upstream response failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &commandCodeHTTPError{status: resp.StatusCode, body: truncateProbeBody(string(body), 240)}
	}
	if len(body) > providerUsageMaxBodyBytes {
		return fmt.Errorf("%w: %s: response body exceeds %d bytes", errCommandCodeInvalidResponse, path, providerUsageMaxBodyBytes)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: %s: %v", errCommandCodeInvalidResponse, path, err)
	}
	return nil
}

// parseCommandCodeWhoamiOrgID 严格校验 /alpha/whoami 身份结构：
//   - 明确个人账号：根为 JSON 对象且显式包含 "org": null；
//   - 明确组织账号：根为 JSON 对象且 "org" 为对象并包含非空字符串 "id"；
//   - 缺失 "org"、根为 null、org 为空对象/空白 id 等均视为结构不完整，绝不回退个人钱包。
func parseCommandCodeWhoamiOrgID(raw json.RawMessage) (string, error) {
	if !gjson.ValidBytes(raw) {
		return "", fmt.Errorf("%w: /alpha/whoami: invalid json", errCommandCodeInvalidResponse)
	}
	parsed := gjson.ParseBytes(raw)
	if !parsed.IsObject() {
		return "", fmt.Errorf("%w: /alpha/whoami: expected object", errCommandCodeInvalidResponse)
	}
	org := parsed.Get("org")
	if !org.Exists() {
		return "", fmt.Errorf("%w: /alpha/whoami: missing org field", errCommandCodeInvalidResponse)
	}
	if org.Type == gjson.Null {
		return "", nil
	}
	if !org.IsObject() {
		return "", fmt.Errorf("%w: /alpha/whoami: invalid org field", errCommandCodeInvalidResponse)
	}
	id := org.Get("id")
	if id.Type != gjson.String || strings.TrimSpace(id.String()) == "" {
		return "", fmt.Errorf("%w: /alpha/whoami: missing org id", errCommandCodeInvalidResponse)
	}
	return strings.TrimSpace(id.String()), nil
}

// fetch 取积分与窗口；withPeriod 时再取订阅周期与本周期用量以还原月度窗口。
// whoami 用来取 orgId，任何失败或结构不完整都整体返回：无从判断是否组织账户时，
// 按个人账户查会把组织账号查成成员的个人钱包，并据此按余额停调。
func (c *commandCodeUsageClient) fetch(ctx context.Context, withPeriod bool) (*commandCodeUsage, error) {
	var rawWhoami json.RawMessage
	query := url.Values{}
	if err := c.get(ctx, "/alpha/whoami", nil, &rawWhoami); err != nil {
		return nil, err
	}
	orgID, err := parseCommandCodeWhoamiOrgID(rawWhoami)
	if err != nil {
		return nil, err
	}
	if orgID != "" {
		query.Set("orgId", orgID)
	}

	usage := &commandCodeUsage{}
	if err := c.get(ctx, "/alpha/billing/credits", query, &usage.credits); err != nil {
		return nil, err
	}
	if usage.credits.Credits == nil {
		return nil, fmt.Errorf("%w: credits missing", errCommandCodeInvalidResponse)
	}
	if !withPeriod {
		return usage, nil
	}

	var subscription commandCodeSubscriptionPayload
	if err := c.get(ctx, "/alpha/billing/subscriptions", query, &subscription); err != nil {
		if isCommandCodeAuthError(err) {
			return nil, err
		}
		slog.Warn("command_code_subscription_failed", "account_id", c.account.ID, "error", err)
		usage.periodFetchFailed = true
		return usage, nil
	}
	usage.subscription = &subscription
	periodStart := strings.TrimSpace(subscription.Data.CurrentPeriodStart)
	if periodStart == "" {
		return usage, nil
	}
	summaryQuery := url.Values{}
	for key, values := range query {
		summaryQuery[key] = values
	}
	summaryQuery.Set("since", periodStart)
	var summary commandCodeSummaryPayload
	if err := c.get(ctx, "/alpha/usage/summary", summaryQuery, &summary); err != nil {
		if isCommandCodeAuthError(err) {
			return nil, err
		}
		slog.Warn("command_code_usage_summary_failed", "account_id", c.account.ID, "error", err)
		usage.periodFetchFailed = true
		return usage, nil
	}
	usage.summary = &summary
	return usage, nil
}

func commandCodePercent(used, limit float64) float64 {
	percent := used / limit * 100
	if percent < 0 {
		percent = 0
	}
	return math.Round(percent*100) / 100
}

func commandCodeMillisToTime(ms int64) *time.Time {
	if ms <= 0 {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

func commandCodeParseResetTime(raw string) *time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			utc := parsed.UTC()
			return &utc
		}
	}
	return nil
}

// tiers 返回 5h / weekly（限额套餐）与月度窗口。
func (u *commandCodeUsage) tiers() []CNQuotaTier {
	var tiers []CNQuotaTier
	limits := u.credits.WindowLimits
	if limits.Limited {
		for _, item := range []struct {
			window string
			limit  *commandCodeWindow
		}{
			{window: "5h", limit: limits.FiveHour},
			{window: "weekly", limit: limits.Weekly},
		} {
			if item.limit == nil || item.limit.Cap <= 0 {
				continue
			}
			tiers = append(tiers, CNQuotaTier{
				Window:      item.window,
				UsedPercent: commandCodePercent(float64(item.limit.Used), float64(item.limit.Cap)),
				ResetAt:     commandCodeMillisToTime(int64(item.limit.ResetAt)),
			})
		}
	}
	if u.summary != nil && u.subscription != nil {
		used := 0.0
		switch {
		case u.summary.TotalMonthlyCredits != nil:
			used = float64(*u.summary.TotalMonthlyCredits)
		case u.summary.TotalCost != nil:
			used = float64(*u.summary.TotalCost)
		}
		if limit := used + float64(u.credits.Credits.MonthlyCredits); limit > 0 {
			tiers = append(tiers, CNQuotaTier{
				Window:      "monthly",
				UsedPercent: commandCodePercent(used, limit),
				ResetAt:     commandCodeParseResetTime(u.subscription.Data.CurrentPeriodEnd),
			})
		}
	}
	return tiers
}

func (u *commandCodeUsage) planName() string {
	if u.subscription == nil {
		return ""
	}
	planID := strings.TrimSpace(u.subscription.Data.PlanID)
	if name, ok := commandCodePlanNames[planID]; ok {
		return name
	}
	return planID
}

// totalCreditsUSD 返回可用积分合计（套餐剩余 + 充值 + 赠送，美元，保留 4 位小数）。
func (u *commandCodeUsage) totalCreditsUSD() float64 {
	credits := u.credits.Credits
	total := float64(credits.MonthlyCredits + credits.PurchasedCredits + credits.FreeCredits)
	return math.Round(total*10000) / 10000
}

// conditionalTempUnschedulableClearRepo 是可选扩展接口，供恢复探针按原因与截止时间
// 条件清除临时停调，避免并发期间写入的新非窗口停调被旧快照误清。
type conditionalTempUnschedulableClearRepo interface {
	ClearTempUnschedulableIfMatches(ctx context.Context, id int64, expectedReason string, expectedUntil time.Time) (bool, error)
}

// clearCommandCodeWindowCooldown 在探测到充值积分时解除窗口用满的临时停调：充值积分
// 不受滚动窗口限制，上游已允许继续请求。只按快照中的原因与截止时间条件清除
// commandCodeUsageLimitReason 前缀的停调，积分不足、花费上限、管理员规则以及
// 探测期间并发写入的新停调均不受影响。
func clearCommandCodeWindowCooldown(ctx context.Context, repo AccountRepository, account *Account, usage *commandCodeUsage, now time.Time) bool {
	if repo == nil || account == nil || usage == nil || usage.credits.Credits == nil || usage.credits.Credits.PurchasedCredits <= 0 {
		return false
	}
	if account.TempUnschedulableUntil == nil || !now.Before(*account.TempUnschedulableUntil) ||
		!strings.HasPrefix(account.TempUnschedulableReason, commandCodeUsageLimitReason) {
		return false
	}
	expectedReason := account.TempUnschedulableReason
	expectedUntil := account.TempUnschedulableUntil.UTC()
	if conditional, ok := repo.(conditionalTempUnschedulableClearRepo); ok {
		cleared, err := conditional.ClearTempUnschedulableIfMatches(ctx, account.ID, expectedReason, expectedUntil)
		if err != nil {
			slog.Warn("command_code_usage_limit_clear_failed", "account_id", account.ID, "error", err)
			return false
		}
		if !cleared {
			slog.Info("command_code_usage_limit_clear_skipped_changed", "account_id", account.ID)
			return false
		}
	} else {
		if latest, err := repo.GetByID(ctx, account.ID); err == nil && latest != nil {
			if latest.TempUnschedulableUntil == nil ||
				!latest.TempUnschedulableUntil.UTC().Equal(expectedUntil) ||
				latest.TempUnschedulableReason != expectedReason {
				slog.Info("command_code_usage_limit_clear_skipped_changed", "account_id", account.ID)
				return false
			}
		}
		if err := repo.ClearTempUnschedulable(ctx, account.ID); err != nil {
			slog.Warn("command_code_usage_limit_clear_failed", "account_id", account.ID, "error", err)
			return false
		}
	}
	account.TempUnschedulableUntil = nil
	account.TempUnschedulableReason = ""
	slog.Info("command_code_usage_limit_cleared", "account_id", account.ID,
		"purchased_credits", float64(usage.credits.Credits.PurchasedCredits))
	return true
}

// commandCodeWindowsBinding 报告账号快照中的滚动 / 月度窗口是否限制调度：
// 有充值积分时上游跳过窗口检查，窗口用满也不会被拒绝。
func commandCodeWindowsBinding(extra map[string]any) bool {
	purchased, ok := cnParseF64(extra[cnExtraKey(PlatformCommandCode, commandCodeExtraSuffixPurchasedCredits)])
	return !ok || purchased <= 0
}

// commandCodeUsageExtraUpdates 构造窗口 + 余额快照。缺席的窗口写 nil，避免套餐
// 变化后沿用旧快照；窗口尚未开始时没有重置时间，同样清掉上一个窗口的值；月度窗口
// 取数失败时保留旧快照；传 withTiers=false 时只写余额。
func commandCodeUsageExtraUpdates(usage *commandCodeUsage, tiers []CNQuotaTier, totalUSD float64, now time.Time, withTiers bool) map[string]any {
	balances := []CNProviderBalanceEntry{{Currency: "USD", Balance: totalUSD}}
	updates := cnBalanceExtraUpdates(PlatformCommandCode, totalUSD, "USD", balances, true, now)
	updates[cnExtraKey(PlatformCommandCode, commandCodeExtraSuffixPurchasedCredits)] = float64(usage.credits.Credits.PurchasedCredits)
	if !withTiers {
		return updates
	}
	maps.Copy(updates, cnQuotaExtraUpdates(PlatformCommandCode, tiers, now))
	present := make(map[string]CNQuotaTier, len(tiers))
	for _, tier := range tiers {
		present[tier.Window] = tier
	}
	for _, window := range []struct {
		name, used, reset string
	}{
		{"5h", cnExtraSuffix5hUsed, cnExtraSuffix5hReset},
		{"weekly", cnExtraSuffixWeeklyUsed, cnExtraSuffixWeeklyReset},
		{"monthly", cnExtraSuffixMonthlyUsed, cnExtraSuffixMonthlyReset},
	} {
		tier, ok := present[window.name]
		if !ok && window.name == "monthly" && usage.periodFetchFailed {
			continue
		}
		if !ok {
			updates[cnExtraKey(PlatformCommandCode, window.used)] = nil
		}
		if tier.ResetAt == nil {
			updates[cnExtraKey(PlatformCommandCode, window.reset)] = nil
		}
	}
	return updates
}

// fetchCommandCodeQuotaSnapshot 拉取 Command Code 积分与 5h/weekly/monthly 窗口，
// 生成统一快照与扁平 extra 更新；withPeriod=false 时只查 whoami + credits。
func (f *HTTPCNProviderQuotaFetcher) fetchCommandCodeQuotaSnapshot(ctx context.Context, account *Account, withPeriod bool) (*CNProviderQuotaSnapshot, error) {
	if account == nil || !account.commandCodeUsageSupported() {
		return nil, errors.New("command code usage is only available for api key accounts on the official host")
	}
	var profile *tlsfingerprint.Profile
	if f.tlsProfiles != nil {
		profile = f.tlsProfiles.ResolveTLSProfile(account)
	}
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	client := newCommandCodeUsageClient(f.cfg, f.httpUpstream, profile, account, proxyURL)
	if client.apiKey == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "CN_QUOTA_NO_APIKEY", "account api_key is empty")
	}
	now := time.Now().UTC()
	usage, err := client.fetch(ctx, withPeriod)
	if err != nil {
		if isCommandCodeAuthError(err) {
			var httpErr *commandCodeHTTPError
			_ = errors.As(err, &httpErr)
			return nil, fmt.Errorf("%w (HTTP %d)", errCNQuotaCredential, httpErr.status)
		}
		return nil, err
	}
	var tiers []CNQuotaTier
	if withPeriod {
		tiers = usage.tiers()
	}
	totalUSD := usage.totalCreditsUSD()
	avail := true
	snap := &CNProviderQuotaSnapshot{
		Source:    "command_code_usage",
		State:     "fresh",
		Available: &avail,
		Remaining: &totalUSD,
		Unit:      "USD",
		Balances:  []CNProviderBalanceEntry{{Currency: "USD", Balance: totalUSD}},
		Tiers:     tiers,
		FetchedAt: now,
	}
	snap.extraUpdates = commandCodeUsageExtraUpdates(usage, tiers, totalUSD, now, withPeriod)
	snap.commandCodeUsage = usage
	return snap, nil
}
