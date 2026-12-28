//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// clineTestAccount 只带 api_key：端点与测试模型全部来自 provider profile。
func clineTestAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Name:        "cline",
		Platform:    PlatformCline,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "cline_test_key", "api_protocol": APIProtocolAdaptive},
	}
}

// withClinePassSnapshot 模拟用量探测写入的 ClinePass 窗口快照。
func withClinePassSnapshot(account *Account, extra map[string]any) *Account {
	account.Extra = map[string]any{
		"cline_5h_used_percent":      10.0,
		"cline_weekly_used_percent":  20.0,
		"cline_monthly_used_percent": 30.0,
	}
	for key, value := range extra {
		account.Extra[key] = value
	}
	return account
}

func clineTestConfig() *config.Config {
	return &config.Config{
		Security: config.SecurityConfig{
			URLAllowlist: config.URLAllowlistConfig{
				Enabled:           false,
				AllowInsecureHTTP: true,
			},
		},
	}
}

func providerTestGinContext(path string, body []byte) *gin.Context {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c
}

func providerChatSSEResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n" +
				"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n",
		)),
	}
}

func providerResponsesSSEResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n",
		)),
	}
}

func providerAnthropicSSEResponse() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		)),
	}
}

func newProviderAccountTestService(account *Account, resp *http.Response) (*AccountTestService, *httpUpstreamRecorder) {
	upstream := &httpUpstreamRecorder{resp: resp}
	repo := &providerTestAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := NewAccountTestService(repo, nil, nil, nil, nil, upstream, clineTestConfig(), nil)
	return svc, upstream
}

type providerTestAccountRepo struct {
	AccountRepository
	accounts map[int64]*Account
}

func (r *providerTestAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	if acct, ok := r.accounts[id]; ok {
		return acct, nil
	}
	return nil, ErrAccountNotFound
}

func TestClineProfileSingleModeChatCompletionsOnly(t *testing.T) {
	profile := LookupProviderProfile(PlatformCline)
	require.NotNil(t, profile)
	require.Len(t, profile.Modes, 1)

	account := clineTestAccount(1)
	require.True(t, account.IsMultiProtocolAPIKey())
	require.True(t, account.RoutesProtocolByInbound())
	require.False(t, account.routesByModel())
	require.Equal(t, APIProtocolAdaptive, account.GetAPIProtocol())
	require.Equal(t, DefaultClineBaseURL, account.GetOpenAIBaseURL())
	require.False(t, account.SupportsNativeCNResponses())
	require.False(t, account.providerSupportsProtocol(APIProtocolAnthropic))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions))

	for _, inbound := range []string{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolAnthropic} {
		require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, inbound, "anthropic/claude-sonnet-4-6", nil), inbound)
	}

	require.False(t, account.clinePassSubscribed())
	require.Equal(t, DefaultClineTestModel, account.providerDefaultTestModel())
	subscribed := withClinePassSnapshot(clineTestAccount(2), nil)
	require.True(t, subscribed.clinePassSubscribed())
	require.Equal(t, DefaultClinePassTestModel, subscribed.providerDefaultTestModel())
	// 取消订阅后探测把窗口写成 nil。
	cancelled := withClinePassSnapshot(clineTestAccount(3), map[string]any{
		"cline_5h_used_percent":      nil,
		"cline_weekly_used_percent":  nil,
		"cline_monthly_used_percent": nil,
	})
	require.False(t, cancelled.clinePassSubscribed())
}

// 经真实三入口：Chat / Responses / Anthropic Messages 均转换或直通至 Chat Completions，
// 模型名带厂商前缀原样发往上游。
func TestClineGatewayForwardsToChatCompletions(t *testing.T) {
	const model = "anthropic/claude-sonnet-4-6"
	cases := []struct {
		name    string
		path    string
		body    string
		forward func(svc *OpenAIGatewayService, c *gin.Context, acct *Account, body []byte)
	}{
		{
			name: "chat_completions",
			path: "/v1/chat/completions",
			body: `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"stream":false}`,
			forward: func(svc *OpenAIGatewayService, c *gin.Context, acct *Account, body []byte) {
				_, _ = svc.ForwardAsChatCompletions(c.Request.Context(), c, acct, body, "", "")
			},
		},
		{
			name: "responses",
			path: "/v1/responses",
			body: `{"model":"` + model + `","input":"hi","stream":false}`,
			forward: func(svc *OpenAIGatewayService, c *gin.Context, acct *Account, body []byte) {
				_, _ = svc.Forward(c.Request.Context(), c, acct, body)
			},
		},
		{
			name: "messages",
			path: "/v1/messages",
			body: `{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":false}`,
			forward: func(svc *OpenAIGatewayService, c *gin.Context, acct *Account, body []byte) {
				_, _ = svc.ForwardAsAnthropic(c.Request.Context(), c, acct, body, "", "")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{err: errors.New("stop after capture")}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			body := []byte(tc.body)
			tc.forward(svc, providerTestGinContext(tc.path, body), clineTestAccount(3), body)

			require.NotEmpty(t, upstream.requests)
			lastReq := upstream.requests[len(upstream.requests)-1]
			require.Equal(t, "https://api.cline.bot/api/v1/chat/completions", lastReq.URL.String())
			require.Equal(t, "Bearer cline_test_key", lastReq.Header.Get("Authorization"))
			require.True(t, gjson.GetBytes(upstream.lastBody, "messages").Exists())
			require.Equal(t, model, gjson.GetBytes(upstream.lastBody, "model").String())
		})
	}
}

// 连接测试未指定模型时：订阅了 ClinePass 用订阅模型（不消耗积分），否则用按量模型；
// ClinePass 钱包冷却中也用按量模型；自适应与固定 Chat Completions 一致。
func TestAccountTestService_ClineDefaultTestModel(t *testing.T) {
	cases := []struct {
		subscribed  bool
		passCooling bool
		apiProtocol string
		want        string
	}{
		{false, false, "", DefaultClineTestModel},
		{true, false, "", DefaultClinePassTestModel},
		{false, false, APIProtocolChatCompletions, DefaultClineTestModel},
		{true, false, APIProtocolChatCompletions, DefaultClinePassTestModel},
		{true, true, "", DefaultClineTestModel},
	}
	for i, tc := range cases {
		account := clineTestAccount(int64(600 + i))
		if tc.subscribed {
			withClinePassSnapshot(account, nil)
		}
		if tc.passCooling {
			now := time.Now()
			setAccountModelRateLimitSnapshot(account, clinePassRateLimitKey, now.Add(time.Hour), clinePassLimitReason, now)
		}
		if tc.apiProtocol != "" {
			account.Credentials["api_protocol"] = tc.apiProtocol
		}
		svc, upstream := newProviderAccountTestService(account, providerChatSSEResponse())
		c, recorder := newTestContext()

		err := svc.TestAccountConnection(c, account.ID, "", "hi", AccountTestModeDefault)

		require.NoError(t, err, tc)
		require.Len(t, upstream.requests, 1, tc)
		require.Equal(t, "https://api.cline.bot/api/v1/chat/completions", upstream.requests[0].URL.String(), tc)
		require.Equal(t, tc.want, gjson.GetBytes(upstream.lastBody, "model").String(), tc)
		require.Contains(t, recorder.Body.String(), `"type":"test_complete"`, tc)
	}
}

// 响应体样例取自 Cline 客户端的判定文案与官方错误文档。
const (
	clineInsufficientCreditsBody = `{"error":{"code":"insufficient_credits","message":"Insufficient credits","details":{"current_balance":0}}}`
	clineSpendLimitBody          = `{"error":{"code":"SPEND_LIMIT_EXCEEDED","message":"Organization spend limit exceeded"}}`
	clineInferenceCapBody        = `{"error":{"code":"INFERENCE_CAP_ERROR","message":"Inference cap reached"}}`
	clinePass5hBody              = `{"error":{"code":429,"message":"You have reached your 5-hour ClinePass limit. Please try again later."}}`
	clinePassWeeklyBody          = `{"error":{"code":429,"message":"You have reached your weekly ClinePass limit. Please try again later."}}`
	clinePassMonthlyBody         = `{"error":{"code":429,"message":"You have reached your monthly ClinePass limit. Please try again later."}}`
	clineNotSubscribedBody       = `{"error":{"code":403,"message":"The user is not subscribed to required model plan"}}`
	clineOrgPassBody             = `{"error":{"code":403,"message":"Organization accounts cannot use individual model inference subscriptions"}}`
	clineFreeModelLimitBody      = `{"error":{"code":429,"message":"Free limit reached on model cline-free/kimi-k3. Try again in 3h 20m"}}`
	clineRateLimitBody           = `{"error":{"code":429,"message":"Rate limit exceeded"}}`
)

func TestClassifyClineError(t *testing.T) {
	cases := map[string]clineErrorKind{
		clineInsufficientCreditsBody: clineCreditsExhausted,
		clineSpendLimitBody:          clineSpendLimit,
		clineInferenceCapBody:        clineInferenceCap,
		clinePass5hBody:              clinePassLimit,
		clinePassWeeklyBody:          clinePassLimit,
		clineNotSubscribedBody:       clinePassUnavailable,
		clineOrgPassBody:             clinePassUnavailable,
		clineFreeModelLimitBody:      clineFreeModelLimit,
		clineRateLimitBody:           clineErrorNone,
		`{"error":{"message":"You have reached your limit. Please try again later."}}`: clineErrorNone,
	}
	for body, want := range cases {
		kind, _ := parseClineError([]byte(body))
		require.Equal(t, want, kind, body)
	}

	_, msg5h := parseClineError([]byte(clinePass5hBody))
	_, msgWeekly := parseClineError([]byte(clinePassWeeklyBody))
	_, msgMonthly := parseClineError([]byte(clinePassMonthlyBody))
	_, msgFree := parseClineError([]byte(clineFreeModelLimitBody))
	require.Equal(t, "5h", clinePassWindow(msg5h))
	require.Equal(t, "weekly", clinePassWindow(msgWeekly))
	require.Equal(t, "monthly", clinePassWindow(msgMonthly))
	require.Equal(t, 3*time.Hour+20*time.Minute, clineFreeModelResetAfter(msgFree))
	require.Zero(t, clineFreeModelResetAfter(`Free limit reached on model x. Try again in 3 weeks`))
}

// ClinePass 超限冷却到快照中该窗口的重置时间；没有可用快照时按窗口估计。
func TestClinePassLimitCooldown(t *testing.T) {
	now := time.Now()
	require.Equal(t, clineLimitRecheck, clinePassLimitCooldown(clineTestAccount(1), "5h", now))
	require.Equal(t, clinePassWeeklyRecheck, clinePassLimitCooldown(clineTestAccount(1), "weekly", now))
	require.Equal(t, clinePassMonthlyRecheck, clinePassLimitCooldown(clineTestAccount(1), "monthly", now))

	account := withClinePassSnapshot(clineTestAccount(2), map[string]any{
		"cline_weekly_reset_at": now.Add(50 * time.Hour).UTC().Format(time.RFC3339),
		"cline_5h_reset_at":     now.Add(-time.Minute).UTC().Format(time.RFC3339),
	})
	require.InDelta(t, (50 * time.Hour).Seconds(), clinePassLimitCooldown(account, "weekly", now).Seconds(), 1)
	require.Equal(t, clineLimitRecheck, clinePassLimitCooldown(account, "5h", now), "past reset falls back to the estimate")
}

// cline-pass/* 与其余付费模型各自落在钱包冷却键上，免费模型不属于任何钱包；调度按
// 请求模型检查所属钱包。
func TestClineWalletRateLimitKeys(t *testing.T) {
	require.Equal(t, clinePassRateLimitKey, clineWalletRateLimitKey("cline-pass/glm-5.3"))
	require.Equal(t, clinePassRateLimitKey, clineWalletRateLimitKey(" Cline-Pass/GLM-5.3 "))
	require.Equal(t, clineCreditsRateLimitKey, clineWalletRateLimitKey("deepseek/deepseek-v4-flash"))
	require.Empty(t, clineWalletRateLimitKey("cline-free/kimi-k3"))
	require.Empty(t, clineWalletRateLimitKey(""))

	account := clineTestAccount(1)
	setAccountModelRateLimitSnapshot(account, clinePassRateLimitKey, time.Now().Add(time.Hour), clinePassLimitReason, time.Now())
	ctx := context.Background()
	require.True(t, account.isModelRateLimitedWithContext(ctx, "cline-pass/glm-5.3"))
	require.Greater(t, account.GetModelRateLimitRemainingTimeWithContext(ctx, "cline-pass/glm-5.3"), time.Duration(0))
	require.False(t, account.isModelRateLimitedWithContext(ctx, "deepseek/deepseek-v4-flash"))
	require.False(t, account.isModelRateLimitedWithContext(ctx, "cline-free/kimi-k3"))

	setAccountModelRateLimitSnapshot(account, clineCreditsRateLimitKey, time.Now().Add(time.Hour), clineCreditsReason, time.Now())
	require.True(t, account.isModelRateLimitedWithContext(ctx, "deepseek/deepseek-v4-flash"))
	require.False(t, account.isModelRateLimitedWithContext(ctx, "cline-free/kimi-k3"))
	require.Equal(t, clineCreditsReason, account.modelRateLimitReason(clineCreditsRateLimitKey))

	// 其他平台不受 Cline 钱包键影响。
	other := &Account{Platform: PlatformDeepSeek, Extra: account.Extra}
	require.False(t, other.isModelRateLimitedWithContext(ctx, "cline-pass/glm-5.3"))
}

// 已识别的错误只冷却请求模型所属的钱包（或免费模型本身），不停整个账号、不置 error。
func TestHandleUpstreamError_ClineCoolsDownWallet(t *testing.T) {
	paid := "deepseek/deepseek-v4-flash"
	pass := "cline-pass/glm-5.3"
	now := time.Now()
	snapshot := withClinePassSnapshot(clineTestAccount(1), map[string]any{
		"cline_5h_reset_at": now.Add(2 * time.Hour).UTC().Format(time.RFC3339),
	})
	cases := []struct {
		name    string
		account *Account
		model   string
		status  int
		body    string
		scope   string
		wait    time.Duration
		reason  string
	}{
		{"pass weekly", clineTestAccount(10), pass, http.StatusTooManyRequests, clinePassWeeklyBody, clinePassRateLimitKey, clinePassWeeklyRecheck, clinePassLimitReason},
		{"pass 5h from snapshot", snapshot, pass, http.StatusTooManyRequests, clinePass5hBody, clinePassRateLimitKey, 2 * time.Hour, clinePassLimitReason},
		{"not subscribed", clineTestAccount(11), pass, http.StatusForbidden, clineNotSubscribedBody, clinePassRateLimitKey, clineLimitRecheck, clinePassUnavailableReason},
		{"credits", clineTestAccount(12), paid, http.StatusPaymentRequired, clineInsufficientCreditsBody, clineCreditsRateLimitKey, cnBalanceCheckCooldown(nil), clineCreditsReason},
		{"spend limit", clineTestAccount(14), paid, http.StatusTooManyRequests, clineSpendLimitBody, clineCreditsRateLimitKey, clineLimitRecheck, clineSpendLimitReason},
		{"inference cap on paid model", clineTestAccount(15), paid, http.StatusTooManyRequests, clineInferenceCapBody, clineCreditsRateLimitKey, clineLimitRecheck, clineInferenceCapReason},
		{"inference cap on pass model", clineTestAccount(16), pass, http.StatusTooManyRequests, clineInferenceCapBody, clinePassRateLimitKey, clineLimitRecheck, clineInferenceCapReason},
		{"unknown model uses the error's wallet", clineTestAccount(17), "", http.StatusForbidden, clineOrgPassBody, clinePassRateLimitKey, clineLimitRecheck, clinePassUnavailableReason},
		{"free model", clineTestAccount(18), "cline-free/kimi-k3", http.StatusTooManyRequests, clineFreeModelLimitBody, "cline-free/kimi-k3", 3*time.Hour + 20*time.Minute, clineFreeModelLimitReason},
	}
	for _, tc := range cases {
		repo := &commandCodeRateLimitRepo{}
		var reqModel []string
		if tc.model != "" {
			reqModel = []string{tc.model}
		}

		shouldDisable := NewRateLimitService(repo, nil, &config.Config{}, nil, nil).HandleUpstreamError(
			context.Background(), tc.account, tc.status, http.Header{}, []byte(tc.body), reqModel...)

		require.False(t, shouldDisable, tc.name)
		require.Equal(t, 0, repo.tempCalls, tc.name)
		require.Equal(t, 0, repo.setErrorCalls, tc.name)
		require.Equal(t, 0, repo.rateLimitedCalls, tc.name)
		require.Len(t, repo.modelLimits, 1, tc.name)
		require.WithinDuration(t, time.Now().Add(tc.wait), repo.modelLimits[tc.scope], time.Minute, tc.name)
		require.True(t, strings.HasPrefix(repo.reasons[tc.scope], tc.reason), tc.name+": "+repo.reasons[tc.scope])
		require.True(t, tc.account.isRateLimitActiveForKey(tc.scope), tc.name)
	}

	// 普通频率限制交回默认 429 逻辑。
	plain := &commandCodeRateLimitRepo{}
	NewRateLimitService(plain, nil, &config.Config{}, nil, nil).HandleUpstreamError(
		context.Background(), clineTestAccount(30), http.StatusTooManyRequests, http.Header{}, []byte(clineRateLimitBody), paid)
	require.Empty(t, plain.modelLimits)
	require.Equal(t, 0, plain.tempCalls)
}

// clineModelLimitFailRepo 让钱包冷却写入失败。
type clineModelLimitFailRepo struct {
	commandCodeRateLimitRepo
}

func (r *clineModelLimitFailRepo) SetModelRateLimitWithReason(context.Context, int64, string, time.Time, string) error {
	return errors.New("db unavailable")
}

func (r *clineModelLimitFailRepo) SetModelRateLimit(context.Context, int64, string, time.Time) error {
	return errors.New("db unavailable")
}

// 积分冷却写入失败时 402 也不落入默认分支永久置 error：探测只覆盖激活账号，置 error 后
// 充值也无法自动恢复。
func TestHandleUpstreamError_Cline402KeepsAccountWhenCooldownWriteFails(t *testing.T) {
	for _, body := range []string{clineInsufficientCreditsBody, `{"error":{"message":"Payment required"}}`} {
		repo := &clineModelLimitFailRepo{}

		shouldDisable := NewRateLimitService(repo, nil, &config.Config{}, nil, nil).HandleUpstreamError(
			context.Background(), clineTestAccount(19), http.StatusPaymentRequired, http.Header{}, []byte(body), "deepseek/deepseek-v4-flash")

		require.False(t, shouldDisable, body)
		require.Equal(t, 0, repo.setErrorCalls, body)
		require.Equal(t, 0, repo.tempCalls, body)
	}
}

// clineAccountRepo 为余额 / 用量探测提供 Cline 账号，并记录写入。
type clineAccountRepo struct {
	AccountRepository
	accounts    []Account
	mu          sync.Mutex
	extraWrites map[int64][]map[string]any
	modelLimits map[int64]map[string]time.Time
	reasons     map[int64]map[string]string
	paused      []int64
}

func (r *clineAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			return &r.accounts[i], nil
		}
	}
	return nil, ErrAccountNotFound
}

func (r *clineAccountRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.extraWrites == nil {
		r.extraWrites = map[int64][]map[string]any{}
	}
	r.extraWrites[id] = append(r.extraWrites[id], updates)
	return nil
}

func (r *clineAccountRepo) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time) error {
	return r.SetModelRateLimitWithReason(context.Background(), id, scope, resetAt, "")
}

func (r *clineAccountRepo) findAccountLocked(id int64) *Account {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			return &r.accounts[i]
		}
	}
	return nil
}

func (r *clineAccountRepo) recordModelLimitLocked(id int64, scope string, resetAt time.Time, reason string, now time.Time) {
	if r.modelLimits == nil {
		r.modelLimits = map[int64]map[string]time.Time{}
		r.reasons = map[int64]map[string]string{}
	}
	if r.modelLimits[id] == nil {
		r.modelLimits[id] = map[string]time.Time{}
		r.reasons[id] = map[string]string{}
	}
	r.modelLimits[id][scope] = resetAt
	r.reasons[id][scope] = reason
	if acc := r.findAccountLocked(id); acc != nil {
		setAccountModelRateLimitSnapshot(acc, scope, resetAt, reason, now)
	}
}

func (r *clineAccountRepo) SetModelRateLimitWithReason(_ context.Context, id int64, scope string, resetAt time.Time, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recordModelLimitLocked(id, scope, resetAt, reason, time.Now())
	return nil
}

func (r *clineAccountRepo) SetModelRateLimitIfManageable(_ context.Context, id int64, scope string, resetAt time.Time, reason string, manageablePrefixes []string, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc := r.findAccountLocked(id); acc != nil {
		existingReset := acc.modelRateLimitResetAt(scope)
		if existingReset != nil && existingReset.After(now) {
			existingReason := acc.modelRateLimitReason(scope)
			manageable := false
			for _, prefix := range manageablePrefixes {
				if strings.HasPrefix(existingReason, prefix) {
					manageable = true
					break
				}
			}
			if !manageable {
				return false, nil
			}
		}
	}
	r.recordModelLimitLocked(id, scope, resetAt, reason, now)
	return true, nil
}

func (r *clineAccountRepo) ClearModelRateLimitIfMatches(_ context.Context, id int64, scope string, expectedReason string, expectedResetAt time.Time, clearAt time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc := r.findAccountLocked(id); acc != nil {
		existingReset := acc.modelRateLimitResetAt(scope)
		if existingReset == nil || !existingReset.UTC().Equal(expectedResetAt.UTC()) || acc.modelRateLimitReason(scope) != expectedReason {
			return false, nil
		}
	}
	r.recordModelLimitLocked(id, scope, clearAt, "", clearAt)
	return true, nil
}

func (r *clineAccountRepo) SetTempUnschedulable(_ context.Context, id int64, _ time.Time, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paused = append(r.paused, id)
	return nil
}

const (
	clineUsageLimitsPath = "/api/v1/users/me/plan/usage-limits"
	clineUsageLimitsBody = `{"data":{"limits":[{"type":"five_hour","percentUsed":12.5,"resetsAt":"2099-01-01T05:00:00.123456Z"},{"type":"weekly","percentUsed":40},{"type":"monthly","percentUsed":0}]},"success":true}`
)

func newClineAccountUpstream(usageLimits commandCodeAlphaResponse, balance string) *commandCodeAlphaUpstream {
	return &commandCodeAlphaUpstream{responses: map[string]commandCodeAlphaResponse{
		clineUsageLimitsPath:        usageLimits,
		"/api/v1/users/me":          {status: http.StatusOK, body: `{"success":true,"data":{"id":"u-1","email":"a@example.com"}}`},
		"/api/v1/users/u-1/balance": {status: http.StatusOK, body: balance},
	}}
}

func newClineQuotaService(repo AccountRepository, upstream HTTPUpstream, threshold float64) *CNProviderQuotaService {
	svc := NewCNProviderQuotaService(repo, NewHTTPCNProviderQuotaFetcher(upstream, clineTestConfig(), nil))
	svc.balanceThreshold = threshold
	return svc
}

// balance 是百万分之一积分（1 积分 = 1 美元），按 Cline 的展示精度保留 4 位小数。
func TestClineBalanceProbeConvertsMicrocredits(t *testing.T) {
	for _, tc := range []struct {
		balance string
		want    float64
	}{
		{`{"balance":12340000,"userId":"u-1"}`, 12.34},
		{`{"success":true,"data":{"balance":"500000","userId":"u-1"}}`, 0.5},
		{`{"balance":1234567,"userId":"u-1"}`, 1.2346},
	} {
		account := clineTestAccount(40)
		upstream := newClineAccountUpstream(commandCodeAlphaResponse{}, tc.balance)
		client := newClineAccountClient(clineTestConfig(), upstream, nil, account, "", "CN_BALANCE")

		usd, err := client.balance(context.Background())

		require.NoError(t, err)
		require.InDelta(t, tc.want, usd, 1e-9)
		require.Len(t, upstream.requests, 2)
		require.Equal(t, "Bearer cline_test_key", upstream.requests[0].Header.Get("Authorization"))
	}
}

func TestClineBalanceProbeFailures(t *testing.T) {
	account := clineTestAccount(41)
	upstream := &commandCodeAlphaUpstream{responses: map[string]commandCodeAlphaResponse{
		"/api/v1/users/me": {status: http.StatusUnauthorized, body: `{"error":"Unauthorized"}`},
	}}
	_, err := newClineAccountClient(clineTestConfig(), upstream, nil, account, "", "CN_BALANCE").balance(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "HTTP 401")

	envelope := &commandCodeAlphaUpstream{responses: map[string]commandCodeAlphaResponse{
		"/api/v1/users/me": {status: http.StatusOK, body: `{"success":false,"error":"token expired"}`},
	}}
	_, err = newClineAccountClient(clineTestConfig(), envelope, nil, account, "", "CN_BALANCE").balance(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "token expired")
}

// 余额与用量只查官方主机上的 API Key 账号：自定义中转的 Key 不发往官方账号接口。
func TestClineAccountAPIRequiresOfficialHost(t *testing.T) {
	official := clineTestAccount(50)
	require.True(t, official.clineAccountAPISupported())

	relay := clineTestAccount(52)
	relay.Credentials["base_url"] = "https://relay.example.com/v1"
	relay.Credentials["api_protocol"] = APIProtocolChatCompletions
	require.False(t, relay.clineAccountAPISupported())

	upstream := &commandCodeAlphaUpstream{}
	snap, err := newClineQuotaService(&clineAccountRepo{accounts: []Account{*relay}}, upstream, 0.5).GetSnapshot(context.Background(), relay, true)
	require.NoError(t, err)
	require.Equal(t, "unknown", snap.State)
	require.Empty(t, upstream.requests)
}

// 一次探测刷新 5h/7d/30d 三档窗口与积分余额，并经 AccountUsageService 返回三窗口；
// 两个钱包都可用时不写冷却。
func TestClineUsageProbeWritesWindowsAndBalance(t *testing.T) {
	account := clineTestAccount(60)
	repo := &clineAccountRepo{accounts: []Account{*account}}
	upstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, `{"success":true,"data":{"balance":12340000}}`)
	quotaSvc := newClineQuotaService(repo, upstream, 0.5)

	usageSvc := &AccountUsageService{accountRepo: repo}
	usageSvc.SetCNQuotaService(quotaSvc)
	usageSvc.SetCNBalanceService(NewCNProviderBalanceService(quotaSvc))

	info, err := usageSvc.GetUsage(context.Background(), account.ID, true)

	require.NoError(t, err)
	require.NotNil(t, info)
	require.Equal(t, "fresh", info.Source)
	require.NotNil(t, info.FiveHour)
	require.Equal(t, 12.5, info.FiveHour.Utilization)
	require.NotNil(t, info.FiveHour.ResetsAt)
	require.Equal(t, "2099-01-01T05:00:00Z", info.FiveHour.ResetsAt.UTC().Format(time.RFC3339))
	require.NotNil(t, info.SevenDay)
	require.Equal(t, 40.0, info.SevenDay.Utilization)
	require.NotNil(t, info.Monthly)
	require.Equal(t, 0.0, info.Monthly.Utilization)
	require.NotNil(t, info.CNProviderQuotaSnapshot)
	require.Len(t, info.CNProviderQuotaSnapshot.Tiers, 3)
	require.NotNil(t, info.CNProviderQuotaSnapshot.Remaining)
	require.InDelta(t, 12.34, *info.CNProviderQuotaSnapshot.Remaining, 1e-9)
	require.Equal(t, "Bearer cline_test_key", upstream.requests[0].Header.Get("Authorization"))

	written := repo.extraWrites[60][0]
	require.Equal(t, 12.5, written["cline_5h_used_percent"])
	require.Equal(t, "2099-01-01T05:00:00Z", written["cline_5h_reset_at"])
	require.Equal(t, 40.0, written["cline_weekly_used_percent"])
	require.Contains(t, written, "cline_weekly_reset_at")
	require.Nil(t, written["cline_weekly_reset_at"], "a window that has not started has no reset time")
	require.InDelta(t, 12.34, written["cline_balance"], 1e-9)
	require.Empty(t, repo.modelLimits)
}

// 窗口用满冷却 ClinePass 到重置时间；积分低于阈值冷却积分钱包；都不停整个账号。
func TestClineUsageProbeCoolsDownExhaustedWallets(t *testing.T) {
	resetAt := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	body := `{"data":{"limits":[{"type":"five_hour","percentUsed":30},{"type":"weekly","percentUsed":100,"resetsAt":"` +
		resetAt.Format(time.RFC3339) + `"}]},"success":true}`
	account := clineTestAccount(61)
	repo := &clineAccountRepo{accounts: []Account{*account}}
	upstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: body}, `{"success":true,"data":{"balance":200000}}`)

	_, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)

	require.NoError(t, err)
	require.True(t, repo.modelLimits[61][clinePassRateLimitKey].Equal(resetAt))
	require.Equal(t, clinePassLimitReason+": weekly window used up", repo.reasons[61][clinePassRateLimitKey])
	require.WithinDuration(t, time.Now().Add(cnBalanceCheckCooldown(nil)), repo.modelLimits[61][clineCreditsRateLimitKey], time.Minute)
	require.True(t, strings.HasPrefix(repo.reasons[61][clineCreditsRateLimitKey], clineCreditsLowReason), repo.reasons[61][clineCreditsRateLimitKey])
	require.Empty(t, repo.paused)
	require.True(t, account.isModelRateLimitedWithContext(context.Background(), "cline-pass/glm-5.3"))
	require.True(t, account.isModelRateLimitedWithContext(context.Background(), "deepseek/deepseek-v4-flash"))
	require.False(t, account.isModelRateLimitedWithContext(context.Background(), "cline-free/kimi-k3"))
}

// 没有订阅（404 或空列表）：清掉旧窗口快照，ClinePass 模型不调度到该账号。
func TestClineUsageProbeWithoutSubscription(t *testing.T) {
	for _, usage := range []commandCodeAlphaResponse{
		{status: http.StatusNotFound, body: `{"success":false,"error":"no plan history found for user"}`},
		{status: http.StatusOK, body: `{"success":true,"data":{"limits":[]}}`},
	} {
		account := withClinePassSnapshot(clineTestAccount(62), nil)
		repo := &clineAccountRepo{accounts: []Account{*account}}
		upstream := newClineAccountUpstream(usage, `{"success":true,"data":{"balance":5000000}}`)

		snap, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)

		require.NoError(t, err)
		require.Equal(t, "fresh", snap.State)
		require.Empty(t, snap.Tiers)
		written := repo.extraWrites[62][0]
		for _, key := range []string{"cline_5h_used_percent", "cline_weekly_used_percent", "cline_monthly_used_percent"} {
			require.Contains(t, written, key)
			require.Nil(t, written[key])
		}
		require.True(t, strings.HasPrefix(repo.reasons[62][clinePassRateLimitKey], clinePassUnavailableReason))
		require.NotContains(t, repo.modelLimits[62], clineCreditsRateLimitKey)
		require.False(t, account.clinePassSubscribed())
	}
}

// 数据显示钱包恢复可用时解除冷却；组织花费上限无从探测，不提前解除。
func TestClineUsageProbeClearsRecoveredWallets(t *testing.T) {
	for _, tc := range []struct {
		creditsReason string
		cleared       bool
	}{
		{clineCreditsReason + ": Insufficient credits", true},
		{clineCreditsLowReason + ": balance 0.1 USD below threshold 0.50", true},
		{clineSpendLimitReason + ": Organization spend limit exceeded", false},
	} {
		account := clineTestAccount(63)
		now := time.Now()
		setAccountModelRateLimitSnapshot(account, clinePassRateLimitKey, now.Add(6*time.Hour), clinePassLimitReason, now)
		setAccountModelRateLimitSnapshot(account, clineCreditsRateLimitKey, now.Add(time.Hour), tc.creditsReason, now)
		repo := &clineAccountRepo{accounts: []Account{*account}}
		upstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, `{"success":true,"data":{"balance":5000000}}`)

		_, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)

		require.NoError(t, err)
		require.False(t, repo.modelLimits[63][clinePassRateLimitKey].After(time.Now()), tc.creditsReason)
		_, touched := repo.modelLimits[63][clineCreditsRateLimitKey]
		require.Equal(t, tc.cleared, touched, tc.creditsReason)
		if tc.cleared {
			require.False(t, repo.modelLimits[63][clineCreditsRateLimitKey].After(time.Now()), tc.creditsReason)
		}
	}
}

// ClinePass 同样只解除探测能证明已恢复的冷却（窗口用满、未订阅）：组织账户、所需订阅
// 档位与推理额度上限反映不到用量接口里，提前解除会让每个检测周期都重放一次失败请求。
func TestClineUsageProbeClearsOnlyProvablePassCooldowns(t *testing.T) {
	balance := `{"success":true,"data":{"balance":5000000}}`
	for _, tc := range []struct {
		status  int
		body    string
		cleared bool
	}{
		{http.StatusTooManyRequests, clinePassWeeklyBody, true},
		{http.StatusForbidden, clineNotSubscribedBody, false},
		{http.StatusForbidden, clineOrgPassBody, false},
		{http.StatusTooManyRequests, clineInferenceCapBody, false},
	} {
		account := clineTestAccount(65)
		NewRateLimitService(&commandCodeRateLimitRepo{}, nil, &config.Config{}, nil, nil).HandleUpstreamError(
			context.Background(), account, tc.status, http.Header{}, []byte(tc.body), "cline-pass/glm-5.3")
		require.True(t, account.isRateLimitActiveForKey(clinePassRateLimitKey), tc.body)
		repo := &clineAccountRepo{accounts: []Account{*account}}
		upstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, balance)

		_, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)

		require.NoError(t, err)
		_, touched := repo.modelLimits[65][clinePassRateLimitKey]
		require.Equal(t, tc.cleared, touched, tc.body)
	}

	// 探测发现未订阅设的冷却，订阅后的下一次探测解除。
	account := clineTestAccount(66)
	repo := &clineAccountRepo{accounts: []Account{*account}}
	unsubscribed := newClineAccountUpstream(commandCodeAlphaResponse{
		status: http.StatusNotFound,
		body:   `{"success":false,"error":"no plan history found for user"}`,
	}, balance)
	_, err := newClineQuotaService(repo, unsubscribed, 0.5).GetSnapshot(context.Background(), account, true)
	require.NoError(t, err)
	require.True(t, repo.modelLimits[66][clinePassRateLimitKey].After(time.Now()))

	subscribed := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, balance)
	_, err = newClineQuotaService(repo, subscribed, 0.5).GetSnapshot(context.Background(), account, true)
	require.NoError(t, err)
	require.False(t, repo.modelLimits[66][clinePassRateLimitKey].After(time.Now()))
}

// 用量接口鉴权失败：返回失败状态，不写窗口快照、不动钱包冷却。
func TestClineUsageProbeAuthFailure(t *testing.T) {
	account := clineTestAccount(64)
	repo := &clineAccountRepo{accounts: []Account{*account}}
	upstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusUnauthorized, body: `{"error":"Unauthorized"}`}, `{}`)

	snap, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)

	require.ErrorIs(t, err, errCNQuotaCredential)
	require.Equal(t, "failed", snap.State)
	require.Empty(t, repo.modelLimits)
	if len(repo.extraWrites[64]) > 0 {
		_, wrote5h := repo.extraWrites[64][0]["cline_5h_used_percent"]
		require.False(t, wrote5h)
	}
}

// V11-AC09 反向：渠道监控必须拒绝 cline 平台。
func TestClineRejectedByChannelMonitorValidation(t *testing.T) {
	require.ErrorIs(t, validateProvider(PlatformCline), ErrChannelMonitorInvalidProvider)
	require.ErrorIs(t, monitorAccountQuotaCapability(clineTestAccount(70)), ErrChannelMonitorAccountNotSupportable)
	_, err := (&AccountUsageService{}).GetUsageForAccount(context.Background(), clineTestAccount(70))
	require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
}

// 探针遇到未过期的不可证实原因（组织花费上限 / 组织账号限制 / 推理额度上限）时，
// 既不覆盖该原因也不在随后恢复探针中误清除原始冷却。
func TestClineUsageProbeDoesNotOverwriteOrClearUnprovableReason(t *testing.T) {
	t.Run("credits spend limit preserved across low then healthy probes", func(t *testing.T) {
		account := clineTestAccount(71)
		now := time.Now().UTC().Truncate(time.Second)
		spendReset := now.Add(time.Hour)
		spendReason := clineSpendLimitReason + ": Organization spend limit exceeded"
		setAccountModelRateLimitSnapshot(account, clineCreditsRateLimitKey, spendReset, spendReason, now)
		repo := &clineAccountRepo{accounts: []Account{*account}}

		// 低余额探针不得把 cline_spend_limit 覆盖成 cline_credits_low。
		lowUpstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, `{"success":true,"data":{"balance":100000}}`)
		_, err := newClineQuotaService(repo, lowUpstream, 0.5).GetSnapshot(context.Background(), account, true)
		require.NoError(t, err)
		require.Empty(t, repo.modelLimits[71])
		require.Equal(t, spendReason, account.modelRateLimitReason(clineCreditsRateLimitKey))
		require.True(t, account.isRateLimitActiveForKey(clineCreditsRateLimitKey))

		// 随后正常余额探针也不得清除原本的 cline_spend_limit。
		okUpstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, `{"success":true,"data":{"balance":5000000}}`)
		_, err = newClineQuotaService(repo, okUpstream, 0.5).GetSnapshot(context.Background(), account, true)
		require.NoError(t, err)
		require.Empty(t, repo.modelLimits[71])
		require.Equal(t, spendReason, account.modelRateLimitReason(clineCreditsRateLimitKey))
		require.True(t, account.isRateLimitActiveForKey(clineCreditsRateLimitKey))
	})

	t.Run("pass unprovable reason preserved across exhausted then healthy probes", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{"org pass", http.StatusForbidden, clineOrgPassBody},
			{"not subscribed", http.StatusForbidden, clineNotSubscribedBody},
			{"inference cap", http.StatusTooManyRequests, clineInferenceCapBody},
		} {
			t.Run(tc.name, func(t *testing.T) {
				account := clineTestAccount(72)
				NewRateLimitService(&commandCodeRateLimitRepo{}, nil, &config.Config{}, nil, nil).HandleUpstreamError(
					context.Background(), account, tc.status, http.Header{}, []byte(tc.body), "cline-pass/glm-5.3")
				origReason := account.modelRateLimitReason(clinePassRateLimitKey)
				require.NotEmpty(t, origReason)
				repo := &clineAccountRepo{accounts: []Account{*account}}

				exhaustedBody := `{"data":{"limits":[{"type":"five_hour","percentUsed":100,"resetsAt":"2099-01-01T05:00:00Z"}]},"success":true}`
				exhaustedUpstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: exhaustedBody}, `{"success":true,"data":{"balance":5000000}}`)
				_, err := newClineQuotaService(repo, exhaustedUpstream, 0.5).GetSnapshot(context.Background(), account, true)
				require.NoError(t, err)
				require.NotContains(t, repo.modelLimits[72], clinePassRateLimitKey)
				require.Equal(t, origReason, account.modelRateLimitReason(clinePassRateLimitKey))

				okUpstream := newClineAccountUpstream(commandCodeAlphaResponse{status: http.StatusOK, body: clineUsageLimitsBody}, `{"success":true,"data":{"balance":5000000}}`)
				_, err = newClineQuotaService(repo, okUpstream, 0.5).GetSnapshot(context.Background(), account, true)
				require.NoError(t, err)
				require.NotContains(t, repo.modelLimits[72], clinePassRateLimitKey)
				require.Equal(t, origReason, account.modelRateLimitReason(clinePassRateLimitKey))
				require.True(t, account.isRateLimitActiveForKey(clinePassRateLimitKey))
			})
		}
	})
}

// 并发交错测试：探针飞行期间网关写入 cline_spend_limit，探针完成时无论试图清除还是设置，
// 条件保护都必须保留更新后的不可证实冷却。
func TestClineUsageProbeConcurrentGatewayLimitPreserved(t *testing.T) {
	t.Run("clear race does not wipe concurrent spend limit", func(t *testing.T) {
		account := clineTestAccount(73)
		now := time.Now().UTC().Truncate(time.Second)
		setAccountModelRateLimitSnapshot(account, clineCreditsRateLimitKey, now.Add(20*time.Minute), clineCreditsLowReason+": low", now)
		repo := &clineAccountRepo{accounts: []Account{*account}}

		entered := make(chan struct{})
		release := make(chan struct{})
		upstream := newClineAccountUpstream(commandCodeAlphaResponse{
			status: http.StatusOK,
			body:   clineUsageLimitsBody,
			onRequest: func(*http.Request) {
				close(entered)
				<-release
			},
		}, `{"success":true,"data":{"balance":5000000}}`)

		done := make(chan error, 1)
		go func() {
			_, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)
			done <- err
		}()

		<-entered
		spendReset := now.Add(time.Hour)
		spendReason := clineSpendLimitReason + ": org limit"
		require.NoError(t, repo.SetModelRateLimitWithReason(context.Background(), 73, clineCreditsRateLimitKey, spendReset, spendReason))
		close(release)

		require.NoError(t, <-done)
		stored, err := repo.GetByID(context.Background(), 73)
		require.NoError(t, err)
		require.Equal(t, spendReason, stored.modelRateLimitReason(clineCreditsRateLimitKey))
		require.True(t, stored.isRateLimitActiveForKey(clineCreditsRateLimitKey))
	})

	t.Run("set race does not overwrite concurrent spend limit", func(t *testing.T) {
		account := clineTestAccount(74)
		now := time.Now().UTC().Truncate(time.Second)
		repo := &clineAccountRepo{accounts: []Account{*account}}

		entered := make(chan struct{})
		release := make(chan struct{})
		upstream := newClineAccountUpstream(commandCodeAlphaResponse{
			status: http.StatusOK,
			body:   clineUsageLimitsBody,
			onRequest: func(*http.Request) {
				close(entered)
				<-release
			},
		}, `{"success":true,"data":{"balance":100000}}`)

		done := make(chan error, 1)
		go func() {
			_, err := newClineQuotaService(repo, upstream, 0.5).GetSnapshot(context.Background(), account, true)
			done <- err
		}()

		<-entered
		spendReset := now.Add(time.Hour)
		spendReason := clineSpendLimitReason + ": org limit"
		require.NoError(t, repo.SetModelRateLimitWithReason(context.Background(), 74, clineCreditsRateLimitKey, spendReset, spendReason))
		close(release)

		require.NoError(t, <-done)
		stored, err := repo.GetByID(context.Background(), 74)
		require.NoError(t, err)
		require.Equal(t, spendReason, stored.modelRateLimitReason(clineCreditsRateLimitKey))
		require.True(t, stored.isRateLimitActiveForKey(clineCreditsRateLimitKey))
	})
}

// 响应读取错误与超过 providerUsageMaxBodyBytes 的响应体必须显式报错，不能静默截断。
func TestClineAccountClientRejectsReadErrorAndOversizedBody(t *testing.T) {
	account := clineTestAccount(75)

	readErrUpstream := &commandCodeAlphaUpstream{responses: map[string]commandCodeAlphaResponse{
		clineUsageLimitsPath: {status: http.StatusOK, readErr: errors.New("connection reset")},
	}}
	_, _, err := newClineAccountClient(clineTestConfig(), readErrUpstream, nil, account, "", "CN_QUOTA").passLimits(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "connection reset")

	oversized := `{"success":true,"data":{"limits":[],"pad":"` + strings.Repeat("a", providerUsageMaxBodyBytes) + `"}}`
	oversizedUpstream := &commandCodeAlphaUpstream{responses: map[string]commandCodeAlphaResponse{
		clineUsageLimitsPath: {status: http.StatusOK, body: oversized},
	}}
	_, _, err = newClineAccountClient(clineTestConfig(), oversizedUpstream, nil, account, "", "CN_QUOTA").passLimits(context.Background())
	require.ErrorIs(t, err, errClineInvalidResponse)

	// 非 2xx 超限响应体也必须优先按超限拒绝（例如超限 404 不得被误判为未订阅）。
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		oversizedErrUpstream := &commandCodeAlphaUpstream{responses: map[string]commandCodeAlphaResponse{
			clineUsageLimitsPath: {status: status, body: strings.Repeat("x", providerUsageMaxBodyBytes+1)},
		}}
		_, _, err = newClineAccountClient(clineTestConfig(), oversizedErrUpstream, nil, account, "", "CN_QUOTA").passLimits(context.Background())
		require.ErrorIs(t, err, errClineInvalidResponse, status)
	}
}
