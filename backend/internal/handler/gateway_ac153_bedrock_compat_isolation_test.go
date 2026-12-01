package handler

// AC153: Bedrock CC 兼容开关是渠道级配置，但它的报文变换只适用于 Bedrock 方言的上游。
// 同组内换号到原生 Anthropic 账号时，必须从客户端原始请求重建正文与请求头，
// 不允许上一个 Bedrock 尝试的变换（anthropic_version / thinking 改写 / tool_use ID
// 清洗 / service_tier 删除 / anthropic-beta 过滤）残留在原生尝试上。
// 每次尝试同样从逻辑原输入重建，成功尝试提交的 wire body 不会成为下一次尝试的输入。

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	ac153CompatModel      = "claude-sonnet-5-5"
	ac153CompatNativeName = "claude-sonnet-5-5-native"
	ac153CompatBedrockID  = "us.anthropic.claude-sonnet-5-5-v1"
)

// ac153CompatClientBody carries fields the compat transform rewrites destructively:
// thinking (enabled -> adaptive on Sonnet 5.5), a tool_use id with illegal
// characters, service_tier (removed), and the anthropic-beta header/body token.
const ac153CompatClientBody = `{"model":"` + ac153CompatModel + `","max_tokens":4096,"stream":false,` +
	`"service_tier":"priority","thinking":{"type":"enabled","budget_tokens":1024},` +
	`"messages":[{"role":"user","content":"lookup"},` +
	`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_ac153.leak/1","name":"lookup","input":{"q":1}}]},` +
	`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ac153.leak/1","content":"ok"}]}]}`

const ac153CompatClientBeta = "context-management-2025-06-27, unsupported-fixture"

const ac153CompatNativeSuccess = `{"id":"msg_ac153_native","type":"message","role":"assistant","model":"` + ac153CompatNativeName + `","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":13,"output_tokens":4}}`

// ac153CompatWantNative 是客户端原始报文仅套用账号级模型映射后的原生线报文。
func ac153CompatWantNative() []byte {
	return bytes.Replace([]byte(ac153CompatClientBody), []byte(`"`+ac153CompatModel+`"`), []byte(`"`+ac153CompatNativeName+`"`), 1)
}

type ac153CompatCaptured struct {
	accountID int64
	path      string
	header    http.Header
	body      []byte
}

type ac153CompatRecordingUpstream struct {
	inner *streamBillingUpstream
	mu    sync.Mutex
	reqs  []ac153CompatCaptured
}

func (u *ac153CompatRecordingUpstream) record(req *http.Request, accountID int64) *http.Request {
	captured := ac153CompatCaptured{accountID: accountID}
	if req != nil {
		var body []byte
		if req.Body != nil {
			body, _ = io.ReadAll(req.Body)
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		captured.body = body
		captured.header = req.Header.Clone()
		if req.URL != nil {
			captured.path = req.URL.Path
		}
	}
	u.mu.Lock()
	u.reqs = append(u.reqs, captured)
	u.mu.Unlock()
	return req
}

func (u *ac153CompatRecordingUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	return u.inner.Do(u.record(req, accountID), proxyURL, accountID, concurrency)
}

func (u *ac153CompatRecordingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func (u *ac153CompatRecordingUpstream) snapshot() []ac153CompatCaptured {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]ac153CompatCaptured(nil), u.reqs...)
}

type ac153CompatChannelRepo struct {
	service.ChannelRepository
	channels       []service.Channel
	groupPlatforms map[int64]string
}

func (r *ac153CompatChannelRepo) ListAll(context.Context) ([]service.Channel, error) {
	return r.channels, nil
}

func (r *ac153CompatChannelRepo) GetGroupPlatforms(_ context.Context, ids []int64) (map[int64]string, error) {
	out := make(map[int64]string, len(ids))
	for _, id := range ids {
		if platform := r.groupPlatforms[id]; platform != "" {
			out[id] = platform
		}
	}
	return out, nil
}

// newAC153CompatHarness mirrors newStreamBillingHarnessWithRepositories but wires a
// real ChannelService with bedrock_cc_compat toggled and a header-recording upstream.
func newAC153CompatHarness(t *testing.T, anyError bool, compat any, accounts []*service.Account, steps map[int64][]streamBillingUpstreamStep) (*streamBillingHarness, *ac153CompatRecordingUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	groupID := int64(7001)
	for _, account := range accounts {
		account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: groupID}}
	}
	group := &service.Group{
		ID:                 groupID,
		Hydrated:           true,
		Platform:           service.PlatformAnthropic,
		Status:             service.StatusActive,
		RateMultiplier:     1,
		FailoverOnAnyError: anyError,
	}

	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxLineSize = 1 << 20
	cfg.Gateway.FailoverOnAnyError = anyError
	cfg.Gateway.FailoverSameAccountRetries = 0

	upstream := &ac153CompatRecordingUpstream{inner: newStreamBillingUpstream(steps)}

	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
	t.Cleanup(billingCacheSvc.Stop)

	features := map[string]any{"bedrock_cc_compat": compat}
	channelSvc := service.NewChannelService(&ac153CompatChannelRepo{
		channels: []service.Channel{{
			ID:             9101,
			Name:           "ac153-compat",
			Status:         service.StatusActive,
			GroupIDs:       []int64{groupID},
			FeaturesConfig: features,
		}},
		groupPlatforms: map[int64]string{groupID: service.PlatformAnthropic},
	}, nil, nil, nil)

	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
		nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, channelSvc, nil, nil, nil,
	)

	h := &GatewayHandler{
		gatewayService:      gwSvc,
		billingCacheService: billingCacheSvc,
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}), SSEPingFormatClaude, 0),
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 3,
		cfg:                      cfg,
	}

	apiKey := &service.APIKey{
		ID:      8001,
		UserID:  9001,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9001, Concurrency: 10, Balance: 10, Status: service.StatusActive},
		Group:   group,
	}
	return &streamBillingHarness{
		handler:  h,
		upstream: upstream.inner,
		group:    group,
		apiKey:   apiKey,
		accounts: accounts,
		cleanup:  func() {},
		usage:    usageRepo,
		billing:  billingRepo,
	}, upstream
}

// ac153CompatServe drives Messages with the fixture body/beta and returns the
// gin context so the post-request header state can be asserted.
func ac153CompatServe(t *testing.T, h *streamBillingHarness, body string, beta ...string) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, value := range beta {
		req.Header.Add("anthropic-beta", value)
	}
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "ac153-compat-isolation")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Messages(c)
	return rec, c
}

func ac153CompatAccounts(t *testing.T) (*service.Account, *service.Account) {
	t.Helper()
	bedrock := newStreamBillingAccount(7603, 0, 0)
	bedrock.Type = service.AccountTypeBedrock
	bedrock.Credentials = map[string]any{
		"auth_mode": "apikey", "api_key": "fixture-only", "aws_region": "us-east-1",
		"model_mapping": map[string]any{ac153CompatModel: ac153CompatBedrockID},
	}
	native := newStreamBillingAccount(7604, 0, 1)
	native.Credentials["base_url"] = "https://ac153-compat.invalid"
	native.Credentials["model_mapping"] = map[string]any{ac153CompatModel: ac153CompatNativeName}
	return bedrock, native
}

// requireAC153BedrockAttempt asserts the attempt really went through the Bedrock
// compat transform, so the native-side assertions cannot pass vacuously.
func requireAC153BedrockAttempt(t *testing.T, req ac153CompatCaptured, accountID int64) {
	t.Helper()
	require.Equal(t, accountID, req.accountID)
	require.Equal(t, "/model/"+ac153CompatBedrockID+"/invoke", req.path)
	require.Equal(t, "bedrock-2023-05-31", gjson.GetBytes(req.body, "anthropic_version").String(), "compat did not run: %s", req.body)
	require.Equal(t, "adaptive", gjson.GetBytes(req.body, "thinking.type").String())
	require.False(t, gjson.GetBytes(req.body, "thinking.budget_tokens").Exists())
	require.Equal(t, "toolu_ac153_leak_1", gjson.GetBytes(req.body, "messages.1.content.0.id").String())
	require.False(t, gjson.GetBytes(req.body, "service_tier").Exists())
	require.Empty(t, req.header.Values("anthropic-beta"))
}

// requireAC153NativeAttempt asserts the failover attempt is rebuilt from the
// client wire body: no Bedrock-only field, no compat rewrite, native model mapping only.
func requireAC153NativeAttempt(t *testing.T, req ac153CompatCaptured, accountID int64) {
	t.Helper()
	require.Equal(t, accountID, req.accountID, "failover did not reach the native account")
	require.Equal(t, "/v1/messages", req.path)
	require.Truef(t, bytes.Equal(ac153CompatWantNative(), req.body),
		"native retry body leaked attempt-1 transforms: anthropic_version=%q service_tier=%v thinking=%s budget_exists=%v tool_id=%q\nnative wire body: %s",
		gjson.GetBytes(req.body, "anthropic_version").String(),
		gjson.GetBytes(req.body, "service_tier").Exists(),
		gjson.GetBytes(req.body, "thinking.type").String(),
		gjson.GetBytes(req.body, "thinking.budget_tokens").Exists(),
		gjson.GetBytes(req.body, "messages.1.content.0.id").String(),
		req.body,
	)
}

func TestGatewayMessages_AC153BedrockCompatDoesNotLeakIntoNativeRetry(t *testing.T) {
	t.Run("503_then_native_retry", func(t *testing.T) {
		bedrock, native := ac153CompatAccounts(t)
		compat := map[string]any{service.PlatformAnthropic: true}
		h, upstream := newAC153CompatHarness(t, false, compat, []*service.Account{bedrock, native}, map[int64][]streamBillingUpstreamStep{
			bedrock.ID: {{status: http.StatusServiceUnavailable, body: `{"message":"fixture Bedrock rejection"}`}},
			native.ID:  {{body: ac153CompatNativeSuccess}},
		})
		t.Cleanup(h.cleanup)

		clientBetas := []string{ac153CompatClientBeta, "second-fixture"}
		rec, c := ac153CompatServe(t, h, ac153CompatClientBody, clientBetas...)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "msg_ac153_native", gjson.Get(rec.Body.String(), "id").String())

		reqs := upstream.snapshot()
		require.Len(t, reqs, 2, "expected bedrock attempt + native retry, got %d requests", len(reqs))
		requireAC153BedrockAttempt(t, reqs[0], bedrock.ID)
		requireAC153NativeAttempt(t, reqs[1], native.ID)

		// 请求头状态同样按尝试隔离：原生尝试结束后，入站 beta 头必须回到客户端原始值，
		// 而不是被 Bedrock 尝试的过滤结果删空。
		require.Equal(t, clientBetas, c.Request.Header.Values("anthropic-beta"))
	})

	t.Run("400_tool_use_then_native_retry", func(t *testing.T) {
		bedrock, native := ac153CompatAccounts(t)
		h, upstream := newAC153CompatHarness(t, false, true, []*service.Account{bedrock, native}, map[int64][]streamBillingUpstreamStep{
			bedrock.ID: {{status: http.StatusBadRequest, body: `{"type":"error","error":{"type":"invalid_request_error","message":"tool_use.id contains invalid characters"}}`}},
			native.ID:  {{body: ac153CompatNativeSuccess}},
		})
		t.Cleanup(h.cleanup)

		rec, c := ac153CompatServe(t, h, ac153CompatClientBody, ac153CompatClientBeta)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		reqs := upstream.snapshot()
		require.Len(t, reqs, 2, "400 tool_use rejection did not fail over")
		requireAC153BedrockAttempt(t, reqs[0], bedrock.ID)
		requireAC153NativeAttempt(t, reqs[1], native.ID)
		require.Equal(t, ac153CompatClientBeta, c.Request.Header.Get("anthropic-beta"))
	})

	t.Run("compat_off_control", func(t *testing.T) {
		// 对照组：相同夹具、渠道存在但开关关闭。原生重试报文必须与本用例的期望一致，
		// 从而证明上面的差异来自 compat 变换，而不是原生链路或 beta 策略本身。
		bedrock, native := ac153CompatAccounts(t)
		h, upstream := newAC153CompatHarness(t, false, false, []*service.Account{bedrock, native}, map[int64][]streamBillingUpstreamStep{
			bedrock.ID: {{status: http.StatusServiceUnavailable, body: `{"message":"fixture Bedrock rejection"}`}},
			native.ID:  {{body: ac153CompatNativeSuccess}},
		})
		t.Cleanup(h.cleanup)

		rec, c := ac153CompatServe(t, h, ac153CompatClientBody, ac153CompatClientBeta)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		reqs := upstream.snapshot()
		require.Len(t, reqs, 2)
		first, second := reqs[0], reqs[1]
		// anthropic_version 由 Bedrock 请求构造器自行注入，因此这里只用 compat 独有的变换做守卫。
		require.True(t, gjson.GetBytes(first.body, "service_tier").Exists(), "compat unexpectedly ran: %s", first.body)
		require.Equal(t, "toolu_ac153.leak/1", gjson.GetBytes(first.body, "messages.1.content.0.id").String())
		require.Equal(t, "enabled", gjson.GetBytes(first.body, "thinking.type").String())
		requireAC153NativeAttempt(t, second, native.ID)
		require.Equal(t, ac153CompatClientBeta, c.Request.Header.Get("anthropic-beta"))
	})
}

// 逻辑原输入的 usage 哈希不随 compat 变换漂移：同一条客户端请求，开关开/关时
// 记录的 RequestPayloadHash 必须相同，且等于客户端原文的哈希。
func TestGatewayMessages_AC153BedrockCompatUsageHashStaysOnLogicalInput(t *testing.T) {
	wantHash := service.HashUsageRequestPayload([]byte(ac153CompatClientBody))
	require.NotEmpty(t, wantHash)

	for _, compatOn := range []bool{true, false} {
		name := "compat_off"
		if compatOn {
			name = "compat_on"
		}
		t.Run(name, func(t *testing.T) {
			bedrock, native := ac153CompatAccounts(t)
			h, _ := newAC153CompatHarness(t, false, compatOn, []*service.Account{bedrock, native}, map[int64][]streamBillingUpstreamStep{
				bedrock.ID: {{status: http.StatusServiceUnavailable, body: `{"message":"fixture Bedrock rejection"}`}},
				native.ID:  {{body: ac153CompatNativeSuccess}},
			})
			t.Cleanup(h.cleanup)

			rec, _ := ac153CompatServe(t, h, ac153CompatClientBody, ac153CompatClientBeta)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			usage := h.usage.snapshot()
			require.Len(t, usage, 1)
			require.Equal(t, native.ID, usage[0].AccountID)

			applied, calls := h.billing.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, applied, 1)
			require.Equal(t, wantHash, applied[0].RequestPayloadHash)
		})
	}
}

func TestGatewayMessages_AC153ClaudeCacheBillingAfterBedrockFailover(t *testing.T) {
	bedrock, native := ac153CompatAccounts(t)
	success := strings.Replace(ac153CompatNativeSuccess, `"usage":{"input_tokens":13,"output_tokens":4}`, `"usage":{"input_tokens":13,"output_tokens":4,"cache_read_input_tokens":100,"cache_creation_input_tokens":30,"cache_creation":{"ephemeral_5m_input_tokens":10,"ephemeral_1h_input_tokens":20}}`, 1)
	h, upstream := newAC153CompatHarness(t, false, true, []*service.Account{bedrock, native}, map[int64][]streamBillingUpstreamStep{
		bedrock.ID: {{status: http.StatusServiceUnavailable, body: `{"message":"fixture Bedrock rejection"}`}},
		native.ID:  {{body: success}},
	})
	t.Cleanup(h.cleanup)

	rec, _ := ac153CompatServe(t, h, ac153CompatClientBody, ac153CompatClientBeta)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	requests := upstream.snapshot()
	require.Len(t, requests, 2)
	requireAC153BedrockAttempt(t, requests[0], bedrock.ID)
	requireAC153NativeAttempt(t, requests[1], native.ID)

	logs := h.waitBilling(t, 1)
	require.Len(t, logs, 1)
	entry := logs[0]
	require.Equal(t, native.ID, entry.AccountID)
	require.Equal(t, 13, entry.InputTokens)
	require.Equal(t, 4, entry.OutputTokens)
	require.Equal(t, 100, entry.CacheReadTokens)
	require.Equal(t, 30, entry.CacheCreationTokens)
	require.Equal(t, 10, entry.CacheCreation5mTokens)
	require.Equal(t, 20, entry.CacheCreation1hTokens)
	const wantCost = 13*2e-6 + 4*10e-6 + 100*0.2e-6 + 10*2.5e-6 + 20*4e-6
	require.InDelta(t, wantCost, entry.ActualCost, 1e-9)
	commands, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, commands, 1)
	require.Equal(t, native.ID, commands[0].AccountID)
	require.InDelta(t, wantCost, commands[0].BalanceCost, 1e-9)
	require.Equal(t, service.HashUsageRequestPayload([]byte(ac153CompatClientBody)), commands[0].RequestPayloadHash)
}

// 200 后断流不换号是现有行为：Bedrock 流在输出前中断时直接失败，不得落到原生账号，
// 开关开/关表现一致。
func TestGatewayMessages_AC153BedrockStreamFailureDoesNotFailOver(t *testing.T) {
	streamBody := `{"model":"` + ac153CompatModel + `","max_tokens":4096,"stream":true,` +
		`"service_tier":"priority","thinking":{"type":"enabled","budget_tokens":1024},` +
		`"messages":[{"role":"user","content":"lookup"}]}`
	nativeSSE := sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_ac153_native","model":"`+ac153CompatNativeName+`","usage":{"input_tokens":13,"output_tokens":1}}}`) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`) +
		sseEvent("message_stop", `{"type":"message_stop"}`)

	for _, tc := range []struct {
		name string
		on   bool
	}{{"compat_on", true}, {"compat_off", false}} {
		t.Run(tc.name, func(t *testing.T) {
			bedrock, native := ac153CompatAccounts(t)
			steps := map[int64][]streamBillingUpstreamStep{
				bedrock.ID: {{body: "", readErr: io.ErrUnexpectedEOF}},
				native.ID:  {{body: nativeSSE}},
			}
			h, upstream := newAC153CompatHarness(t, true, tc.on, []*service.Account{bedrock, native}, steps)
			t.Cleanup(h.cleanup)

			rec, _ := ac153CompatServe(t, h, streamBody, ac153CompatClientBeta)
			require.Equal(t, http.StatusBadGateway, rec.Code, "wire=%s", rec.Body.String())
			require.Equal(t, 1, h.upstream.callCount(bedrock.ID))
			require.Zero(t, h.upstream.callCount(native.ID), "pre-output Bedrock stream failure must not reach the native account")

			reqs := upstream.snapshot()
			require.Len(t, reqs, 1)
			if tc.on {
				require.Equal(t, "bedrock-2023-05-31", gjson.GetBytes(reqs[0].body, "anthropic_version").String(), "compat did not run: %s", reqs[0].body)
			}
		})
	}
}
