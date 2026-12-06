package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac152ChatSpyUpstream is an in-process upstream. It records the wire request and
// answers with a Chat completion. It never opens a network connection.
type ac152ChatSpyUpstream struct {
	mu       sync.Mutex
	path     string
	host     string
	body     []byte
	requests int
	stream   bool
}

const ac152ChatCompletionJSON = `{"id":"chat_ac152","object":"chat.completion","model":"deepseek-v4-pro","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`

func (u *ac152ChatSpyUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests++
	if req != nil && req.URL != nil {
		u.path = req.URL.Path
		u.host = req.URL.Hostname()
	}
	if req != nil && req.Body != nil {
		u.body, _ = io.ReadAll(req.Body)
	}
	contentType, payload := "application/json", ac152ChatCompletionJSON
	if u.stream {
		contentType, payload = "text/event-stream", ac152ChatSSEStream
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}, nil
}

func (u *ac152ChatSpyUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

// TestV06AC152ChatHandlerDeepSeekRecordsRequestedMaxAudit drives the real Chat handler.
// The handler captures the inbound reasoning_effort, forwards it, stamps the audit fields and
// submits the usage record. The record reaches the in-memory usage-log spy because the handler
// has no worker pool and runs the record task inline. This test does no SQL.
// The audit value follows the model's published effort scale: DeepSeek V4 keeps max, while
// models without a max level (deepseek-reasoner) retain the historical max -> xhigh collapse.
func TestV06AC152ChatHandlerDeepSeekRecordsRequestedMaxAudit(t *testing.T) {
	for _, tc := range []struct {
		upstreamModel string
		wantAudit     string
	}{
		{upstreamModel: "deepseek-v4-pro", wantAudit: "max"},
		{upstreamModel: "deepseek-reasoner", wantAudit: "xhigh"},
	} {
		t.Run(tc.upstreamModel, func(t *testing.T) {
			const accountID = int64(15201)
			upstream := &ac152ChatSpyUpstream{}
			account := service.Account{
				ID: accountID, Platform: service.PlatformDeepSeek, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{
					"api_key":       "inert-ac152-key",
					"api_protocol":  service.OpenAIAPIProtocolChat,
					"api_base_urls": map[string]any{service.OpenAIAPIProtocolChat: "https://ac152-chat.invalid"},
					"model_mapping": map[string]any{"local-alias": tc.upstreamModel},
				},
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			usageRepo, billingRepo := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}}, usageRepo, billingRepo,
				nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billingCache,
				upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			group := &service.Group{ID: 15202, Hydrated: true, Platform: service.PlatformDeepSeek, Status: service.StatusActive, RateMultiplier: 1}
			user := &service.User{ID: 15203, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 15204, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"local-alias","messages":[{"role":"user","content":"synthetic input"}],"reasoning_effort":"max"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.ChatCompletions(c)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, 1, upstream.requests)
			require.Equal(t, "/v1/chat/completions", upstream.path)
			require.Equal(t, tc.upstreamModel, gjson.GetBytes(upstream.body, "model").String())
			require.Equal(t, "max", gjson.GetBytes(upstream.body, "reasoning_effort").String(), "wire must keep max")

			logs := usageRepo.snapshot()
			require.Len(t, logs, 1, "exactly one usage record per request")
			require.NotNil(t, logs[0].RequestedReasoningEffort)
			require.Equal(t, "max", *logs[0].RequestedReasoningEffort, "requested value captured from the inbound body")
			require.NotNil(t, logs[0].ReasoningEffort)
			require.Equal(t, tc.wantAudit, *logs[0].ReasoningEffort, "forward audit value follows the model effort scale")
		})
	}
}

const ac152ChatSSEStream = "data: {\"id\":\"chat_ac152_sse\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek-v4-pro\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
	"data: {\"id\":\"chat_ac152_sse\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek-v4-pro\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: {\"id\":\"chat_ac152_sse\",\"object\":\"chat.completion.chunk\",\"model\":\"deepseek-v4-pro\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2,\"total_tokens\":11}}\n\n" +
	"data: [DONE]\n\n"

// ac152ChatSSESpyUpstream records the wire request without opening a connection.
type ac152ChatSSESpyUpstream struct {
	mu       sync.Mutex
	path     string
	body     []byte
	requests int
	cleanEOF bool
}

func (u *ac152ChatSSESpyUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests++
	if req != nil && req.URL != nil {
		u.path = req.URL.Path
	}
	if req != nil && req.Body != nil {
		u.body, _ = io.ReadAll(req.Body)
	}
	payload := ac152ChatSSEStream
	if u.cleanEOF {
		payload = strings.TrimSuffix(payload, "data: [DONE]\n\n")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}, nil
}

func (u *ac152ChatSSESpyUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestV06AC152ChatHandlerDeepSeekStreamRecordsRequestedMaxAudit(t *testing.T) {
	for _, tc := range []struct {
		name, upstreamModel, wantAudit string
		cleanEOF                       bool
	}{
		{name: "deepseek-v4-pro", upstreamModel: "deepseek-v4-pro", wantAudit: "max"},
		{name: "deepseek-reasoner", upstreamModel: "deepseek-reasoner", wantAudit: "xhigh"},
		{name: "clean-eof-with-usage", upstreamModel: "deepseek-v4-pro", wantAudit: "max", cleanEOF: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const accountID = int64(15211)
			upstream := &ac152ChatSSESpyUpstream{cleanEOF: tc.cleanEOF}
			account := service.Account{
				ID: accountID, Platform: service.PlatformDeepSeek, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{
					"api_key":       "inert-ac152-key",
					"api_protocol":  service.OpenAIAPIProtocolChat,
					"api_base_urls": map[string]any{service.OpenAIAPIProtocolChat: "https://ac152-chat.invalid"},
					"model_mapping": map[string]any{"local-alias": tc.upstreamModel},
				},
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			usageRepo, billingRepo := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}}, usageRepo, billingRepo,
				nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billingCache,
				upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			group := &service.Group{ID: 15212, Hydrated: true, Platform: service.PlatformDeepSeek, Status: service.StatusActive, RateMultiplier: 1}
			user := &service.User{ID: 15213, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 15214, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
				strings.NewReader(`{"model":"local-alias","stream":true,"messages":[{"role":"user","content":"synthetic input"}],"reasoning_effort":"max"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.ChatCompletions(c)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
			require.Contains(t, recorder.Body.String(), `"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}`, "client must receive the genuine usage chunk")
			if tc.cleanEOF {
				require.NotContains(t, recorder.Body.String(), "data: [DONE]", "do not synthesize a terminal frame")
			} else {
				require.Equal(t, 1, strings.Count(recorder.Body.String(), "data: [DONE]"), "forward the upstream terminal once")
			}
			require.Equal(t, 1, upstream.requests)
			require.Equal(t, "/v1/chat/completions", upstream.path)
			require.Equal(t, tc.upstreamModel, gjson.GetBytes(upstream.body, "model").String())
			require.True(t, gjson.GetBytes(upstream.body, "stream").Bool(), "wire must stay streaming")
			require.True(t, gjson.GetBytes(upstream.body, "stream_options.include_usage").Bool(), "wire must request usage")
			require.Equal(t, "max", gjson.GetBytes(upstream.body, "reasoning_effort").String(), "wire must keep max")

			logs := usageRepo.snapshot()
			require.Len(t, logs, 1, "exactly one usage record per request")
			require.Equal(t, 9, logs[0].InputTokens, "input tokens from the genuine usage chunk")
			require.Equal(t, 2, logs[0].OutputTokens, "output tokens from the genuine usage chunk")
			require.NotNil(t, logs[0].RequestedReasoningEffort)
			require.Equal(t, "max", *logs[0].RequestedReasoningEffort, "requested value captured from the inbound body")
			require.NotNil(t, logs[0].ReasoningEffort)
			require.Equal(t, tc.wantAudit, *logs[0].ReasoningEffort, "forward audit value follows the model effort scale")
		})
	}
}

func TestV06AC152MessagesChatBridgeRecordsRequestedMaxAudit(t *testing.T) {
	for _, tc := range []struct {
		name, protocol    string
		stream, responses bool
		chatEndpoint      bool
		wantRejected      bool
	}{
		{name: "buffered inline", protocol: service.OpenAIAPIProtocolChat, chatEndpoint: true},
		{name: "streaming worker pool", protocol: service.OpenAIAPIProtocolChat, chatEndpoint: true, stream: true},
		{name: "Responses only buffered", protocol: service.OpenAIAPIProtocolResponses, responses: true, wantRejected: true},
		{name: "adaptive Responses only streaming", protocol: service.OpenAIAPIProtocolAdaptive, responses: true, stream: true, wantRejected: true},
		{name: "Responses account with explicit Chat URL", protocol: service.OpenAIAPIProtocolResponses, chatEndpoint: true, responses: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &ac152ChatSpyUpstream{stream: tc.stream}
			baseURLs := map[string]any{}
			if tc.chatEndpoint {
				baseURLs[service.OpenAIAPIProtocolChat] = "https://ac152-chat.invalid"
			}
			if tc.responses {
				baseURLs[service.OpenAIAPIProtocolResponses] = "https://ac152-responses.invalid"
			}
			account := service.Account{
				ID: 16101, Platform: service.PlatformDeepSeek, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{
					"api_key":       "inert-ac152-key",
					"api_protocol":  tc.protocol,
					"api_base_urls": baseURLs,
					"model_mapping": map[string]any{"local-alias": "deepseek-v4-pro"},
				},
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			usageRepo := &streamBillingUsageLogRepo{}
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}}, usageRepo, newStreamBillingRepo(),
				nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billingCache,
				upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			var pool *service.UsageRecordWorkerPool
			if tc.stream {
				pool = service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2})
				t.Cleanup(pool.Stop)
			}
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, pool, nil, nil, cfg)
			group := &service.Group{ID: 16102, Hydrated: true, Platform: service.PlatformDeepSeek, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true}
			user := &service.User{ID: 16103, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 16104, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			streamJSON := "false"
			if tc.stream {
				streamJSON = "true"
			}
			body := `{"model":"local-alias","max_tokens":64,"stream":` + streamJSON + `,"messages":[{"role":"user","content":"synthetic input"}],"output_config":{"effort":"max"}}`
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
			h.Messages(c)
			if tc.wantRejected {
				require.Zero(t, upstream.requests, "Messages must not send the account key to an implicit Chat host")
				require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
				require.Equal(t, "api_error", gjson.Get(rec.Body.String(), "error.type").String())
				require.Empty(t, usageRepo.snapshot())
				if pool != nil {
					pool.Stop()
					require.Zero(t, pool.Stats().SubmittedTasks)
				}
				return
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, upstream.requests)
			require.Equal(t, "ac152-chat.invalid", upstream.host)
			require.Equal(t, "/v1/chat/completions", upstream.path)
			require.Equal(t, "max", gjson.GetBytes(upstream.body, "reasoning_effort").String(), "deepseek-v4 keeps max on the wire")
			if pool != nil {
				pool.Stop()
				require.EqualValues(t, 1, pool.Stats().SubmittedTasks)
				require.EqualValues(t, 1, pool.Stats().SuccessfulTasks)
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
			}
			logs := usageRepo.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, 9, logs[0].InputTokens)
			require.Equal(t, 2, logs[0].OutputTokens)
			require.NotNil(t, logs[0].RequestedReasoningEffort)
			require.Equal(t, "max", *logs[0].RequestedReasoningEffort)
			require.NotNil(t, logs[0].ReasoningEffort)
			require.Equal(t, "max", *logs[0].ReasoningEffort)
		})
	}
}
