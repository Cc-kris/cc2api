package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T36 / AC102：一次正常成功的 Messages→Chat-only 流式请求中，
// 公开模型（客户端可见）、计费模型（定价依据）和上游模型（实际发给上游）
// 必须分别可观察，且该请求不得执行 OpenAI Fast policy。
//
// 复用共享的进程内合成上游：不建立任何网络连接，只捕获出站请求。
type t36AC102ModelCaptureUpstream struct {
	*streamBillingUpstream
	header http.Header
}

func (u *t36AC102ModelCaptureUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	u.header = req.Header.Clone()
	return u.streamBillingUpstream.Do(req, proxy, accountID, concurrency)
}

// t36AC102SSEValue 返回第一条给定事件类型的 data JSON。
func t36AC102SSEValue(t *testing.T, body, eventType string) gjson.Result {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data: ")
		if !ok || !gjson.Valid(data) {
			continue
		}
		event := gjson.Parse(data)
		if event.Get("type").String() == eventType {
			return event
		}
	}
	t.Fatalf("SSE event %q not found in: %s", eventType, body)
	return gjson.Result{}
}

func TestOpenAIMessagesAC102_T36NormalChatStreamKeepsModelAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		accountID = 10301
		groupID   = 10302
		userID    = 10304
		apiKeyID  = 10305
		// 公开模型是客户端请求名；计费/上游模型是分组 Messages 调度映射后的目标。
		publicModel = "claude-sonnet-4-5"
		mappedModel = "gpt-5.4"
	)
	group := &service.Group{
		ID: groupID, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		RateMultiplier: 1, AllowMessagesDispatch: true,
		MessagesDispatchModelConfig: service.OpenAIMessagesDispatchModelConfig{SonnetMappedModel: mappedModel},
	}
	account := service.Account{
		ID: accountID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic-key", "base_url": "https://upstream.example"},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions),
		},
	}
	upstream := &t36AC102ModelCaptureUpstream{streamBillingUpstream: newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
		accountID: {{body: ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n"}},
	})}
	usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
	t.Cleanup(billingCache.Stop)
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	// 策略仓库对 fast-policy 键返回 block 规则；Chat-only 路径若读取它就会留下计数。
	policyRepo := &ac102BlockingFastPolicyRepo{}
	settings := service.NewSettingService(policyRepo, cfg)
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
		usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
		nil, nil, nil, nil, settings, nil, nil,
	)
	handler := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages",
		strings.NewReader(`{"model":"`+publicModel+`","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	// 带 Fast beta 仍必须走普通 Chat 计费，不提升 priority，也不查询 Fast 策略。
	c.Request.Header.Set("anthropic-beta", "fast-mode-2026-02-01")
	user := &service.User{ID: userID, Balance: 10, Concurrency: 1, Status: service.StatusActive}
	key := &service.APIKey{ID: apiKeyID, UserID: userID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}
	c.Set(string(middleware.ContextKeyAPIKey), key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 1})

	handler.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
	require.NotContains(t, rec.Body.String(), "event: error")

	// 公开模型：客户端只看到请求时的模型名。
	require.Equal(t, publicModel, t36AC102SSEValue(t, rec.Body.String(), "message_start").Get("message.model").String())

	// 上游模型：合成上游只收到映射后的模型，且未携带 Fast 提升。
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
	upstreamBody := gjson.ParseBytes(upstream.requests[0].body)
	require.Equal(t, mappedModel, upstreamBody.Get("model").String())
	require.Equal(t, gjson.True, upstreamBody.Get("stream_options.include_usage").Type)
	require.False(t, upstreamBody.Get("service_tier").Exists(), "Chat-only Messages must not promote the Fast tier")
	require.Empty(t, upstream.header.Get("anthropic-beta"))
	require.Equal(t, "Bearer synthetic-key", upstream.header.Get("Authorization"))

	// Fast policy：block 规则一次都没有被读取。
	require.Zero(t, policyRepo.policyReads, "Chat-only Messages must not consult OpenAI Fast policy")

	// 计费模型：费用按映射模型 gpt-5.4 计价；用量日志分别保存三层模型归属。
	charges, calls := billing.snapshot()
	logs := usage.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, charges, 1)
	require.Len(t, logs, 1)
	log := logs[0]
	require.EqualValues(t, accountID, log.AccountID)
	require.Equal(t, publicModel, log.Model)
	require.Equal(t, publicModel, log.RequestedModel)
	require.NotNil(t, log.UpstreamModel)
	require.Equal(t, mappedModel, *log.UpstreamModel)
	require.Equal(t, EndpointMessages, requireAC102Endpoint(t, log.InboundEndpoint))
	require.Equal(t, EndpointChatCompletions, requireAC102Endpoint(t, log.UpstreamEndpoint))
	require.Equal(t, 900, log.InputTokens)
	require.Equal(t, 300, log.OutputTokens)
	require.Equal(t, 100, log.CacheReadTokens)
	const wantCost = 900*2.5e-6 + 300*15e-6 + 100*0.25e-6 // gpt-5.4 回退价，而非公开模型价
	require.InDelta(t, wantCost, log.ActualCost, 1e-12)
	require.InDelta(t, wantCost, charges[0].BalanceCost, 1e-12)
	require.Equal(t, log.RequestID, charges[0].RequestID)
	require.EqualValues(t, accountID, charges[0].AccountID)
}
