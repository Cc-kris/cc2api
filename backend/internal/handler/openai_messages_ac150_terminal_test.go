package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newAC150MessagesTestHarness(
	t *testing.T,
	accounts []service.Account,
	steps map[int64][]streamBillingUpstreamStep,
	rules *service.ErrorPassthroughService,
	maxSwitches int,
) (*OpenAIGatewayHandler, *streamBillingUpstream, *streamBillingUsageLogRepo, *streamBillingRepo, *service.APIKey, *service.User) {
	t.Helper()
	upstream := newStreamBillingUpstream(steps)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = maxSwitches
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, billing,
		nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billingCache,
		upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, rules, nil, cfg)
	group := &service.Group{ID: 15043, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true}
	user := &service.User{ID: 15044, Status: service.StatusActive, Concurrency: 1, Balance: 10}
	key := &service.APIKey{ID: 15045, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}
	return h, upstream, usage, billing, key, user
}

func TestOpenAIMessages_AC150PreOutputFailedSwitchesToBackup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID   = int64(15041)
		secondaryID = int64(15042)
		created     = `{"type":"response.created","response":{"id":"resp_msg_primary","model":"gpt-5.4","status":"in_progress"}}`
		failed      = `{"type":"response.failed","response":{"id":"resp_msg_primary","status":"failed","error":{"code":"rate_limit_exceeded","message":"Synthetic primary rate limit detail."},"usage":{"input_tokens":7,"output_tokens":2}}}`
		secCreated  = `{"type":"response.created","response":{"id":"resp_msg_backup","model":"gpt-5.4","status":"in_progress"}}`
		secDelta    = `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Recovered from backup."}`
		secDone     = `{"type":"response.completed","response":{"id":"resp_msg_backup","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Recovered from backup."}]}],"usage":{"input_tokens":15,"output_tokens":5,"total_tokens":20}}}`
	)

	for _, stream := range []bool{false, true} {
		name := "buffered"
		if stream {
			name = "streaming"
		}
		t.Run(name, func(t *testing.T) {
			primary := service.Account{
				ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-primary", "base_url": "https://ac150-msg.invalid"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
			}
			backup := primary
			backup.ID, backup.Priority = secondaryID, 1
			backup.Credentials = map[string]any{"api_key": "fixture-secondary", "base_url": "https://ac150-msg.invalid"}

			steps := map[int64][]streamBillingUpstreamStep{
				primaryID:   {{body: "data: " + created + "\n\nevent: response.failed\ndata: " + failed + "\n\n"}},
				secondaryID: {{body: "data: " + secCreated + "\n\ndata: " + secDelta + "\n\ndata: " + secDone + "\n\n"}},
			}
			h, upstream, usage, _, key, user := newAC150MessagesTestHarness(t, []service.Account{primary, backup}, steps, nil, 1)

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			reqBody := `{"model":"gpt-5.4","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"synthetic input"}]}`
			if stream {
				reqBody = `{"model":"gpt-5.4","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"synthetic input"}]}`
			}
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.Messages(c)

			require.Len(t, upstream.requests, 2, "pre-output response.failed must fail over to backup")
			require.Equal(t, primaryID, upstream.requests[0].accountID)
			require.Equal(t, secondaryID, upstream.requests[1].accountID)
			require.Equal(t, http.StatusOK, recorder.Code)
			wire := recorder.Body.String()
			require.NotContains(t, wire, "Synthetic primary rate limit detail.")
			if stream {
				require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
				require.Contains(t, wire, "Recovered from backup.")
				require.Equal(t, 1, strings.Count(wire, "event: message_stop\n"))
			} else {
				require.True(t, gjson.Valid(wire), "buffered reply must be valid JSON: %q", wire)
				require.Equal(t, "Recovered from backup.", gjson.Get(wire, "content.0.text").String())
			}
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, secondaryID, logs[0].AccountID)
			require.Equal(t, 15, logs[0].InputTokens)
			require.Equal(t, 5, logs[0].OutputTokens)
		})
	}
}

func TestOpenAIMessages_AC150WritesOneErrorAfterText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		text        = "Visible partial Messages text."
		message     = "Synthetic upstream Messages rate limit detail."
		created     = `{"type":"response.created","response":{"id":"resp_msg_fixture","model":"gpt-5.4","status":"in_progress"}}`
		delta       = `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + text + `"}`
		failed      = `{"type":"response.failed","response":{"id":"resp_msg_fixture","status":"failed","error":{"code":"rate_limit_exceeded","message":"` + message + `"},"usage":{"input_tokens":7,"output_tokens":2}}}`
		completed   = `{"type":"response.completed","response":{"id":"resp_msg_fixture","status":"completed","output":[]}}`
		primaryID   = int64(15051)
		secondaryID = int64(15052)
	)
	for _, tc := range []struct {
		name        string
		passthrough bool
		wantType    string
		wantMessage string
	}{
		{"default error is sanitized", false, "rate_limit_error", "Upstream rate limit exceeded, please retry later"},
		{"matching rule exposes permitted message once", true, "upstream_error", message},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rules *service.ErrorPassthroughService
			if tc.passthrough {
				rules = service.NewErrorPassthroughService(ac150ChatRuleRepository{rule: &model.ErrorPassthroughRule{
					ID: 1, Name: "allow fixture error detail", Enabled: true, Platforms: []string{service.PlatformOpenAI},
					ErrorCodes: []int{http.StatusTooManyRequests}, Keywords: []string{"rate_limit_exceeded"}, MatchMode: model.MatchModeAll,
					PassthroughCode: true, PassthroughBody: true,
				}}, nil)
			}
			primary := service.Account{
				ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-primary", "base_url": "https://ac150-msg.invalid"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
			}
			backup := primary
			backup.ID, backup.Priority = secondaryID, 1
			backup.Credentials = map[string]any{"api_key": "fixture-secondary", "base_url": "https://ac150-msg.invalid"}

			steps := map[int64][]streamBillingUpstreamStep{
				primaryID:   {{body: "data: " + created + "\n\ndata: " + delta + "\n\nevent: response.failed\ndata: " + failed + "\n\ndata: " + completed + "\n\n"}},
				secondaryID: {{body: "data: " + completed + "\n\n"}},
			}
			h, upstream, usage, billing, key, user := newAC150MessagesTestHarness(t, []service.Account{primary, backup}, steps, rules, 1)

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5.4","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"synthetic input"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.Messages(c)

			require.Len(t, upstream.requests, 1, "committed output cannot be retried")
			require.Equal(t, primaryID, upstream.requests[0].accountID)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.True(t, recorder.Flushed)
			require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
			wire := recorder.Body.String()
			require.Contains(t, wire, text)
			require.NotContains(t, wire, "response.failed")
			require.NotContains(t, wire, "event: message_stop\n")
			require.NotContains(t, wire, `"stop_reason":"end_turn"`)
			require.Equal(t, 1, strings.Count(wire, "event: error\n"), "exactly one Anthropic error event must terminate the stream: %s", wire)

			frames := strings.Split(strings.TrimSuffix(wire, "\n\n"), "\n\n")
			lastFrame := frames[len(frames)-1]
			require.True(t, strings.HasPrefix(lastFrame, "event: error\ndata: "), "last frame must be error event: %q", lastFrame)
			errJSON := strings.TrimPrefix(lastFrame, "event: error\ndata: ")
			require.True(t, gjson.Valid(errJSON))
			require.Equal(t, "error", gjson.Get(errJSON, "type").String())
			require.Equal(t, tc.wantType, gjson.Get(errJSON, "error.type").String())
			require.Equal(t, tc.wantMessage, gjson.Get(errJSON, "error.message").String())
			require.Equal(t, message, c.GetString(service.OpsUpstreamErrorMessageKey))
			require.Empty(t, usage.snapshot())
			_, applyCalls := billing.snapshot()
			require.Zero(t, applyCalls)
		})
	}
}

func TestOpenAIMessages_AC150BufferedMissingTerminalWritesSingleJSON502(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const primaryID = int64(15061)
	primary := service.Account{
		ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-primary", "base_url": "https://ac150-msg.invalid"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}
	steps := map[int64][]streamBillingUpstreamStep{
		primaryID: {{body: "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_trunc\",\"status\":\"in_progress\"}}\n\n"}},
	}
	h, upstream, usage, billing, key, user := newAC150MessagesTestHarness(t, []service.Account{primary}, steps, nil, 0)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5.4","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"synthetic input"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

	h.Messages(c)

	require.Len(t, upstream.requests, 1)
	require.Equal(t, http.StatusBadGateway, recorder.Code)
	wire := recorder.Body.String()
	require.True(t, gjson.Valid(wire), "buffered missing terminal must produce exactly one valid JSON error, got: %q", wire)
	require.NotContains(t, wire, "event: error")
	require.Equal(t, "error", gjson.Get(wire, "type").String())
	require.Empty(t, usage.snapshot())
	_, applyCalls := billing.snapshot()
	require.Zero(t, applyCalls)
}
