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

type ac150ChatRuleRepository struct {
	service.ErrorPassthroughRepository
	rule *model.ErrorPassthroughRule
}

func (r ac150ChatRuleRepository) List(context.Context) ([]*model.ErrorPassthroughRule, error) {
	return []*model.ErrorPassthroughRule{r.rule}, nil
}

func TestOpenAIChatCompletions_AC150WritesOneErrorAfterText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		text        = "Visible partial text."
		message     = "Synthetic upstream rate limit detail."
		created     = `{"type":"response.created","response":{"id":"resp_chat_fixture","model":"gpt-5.4","status":"in_progress"}}`
		delta       = `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + text + `"}`
		failed      = `{"type":"response.failed","response":{"id":"resp_chat_fixture","status":"failed","error":{"code":"rate_limit_exceeded","message":"` + message + `"},"usage":{"input_tokens":7,"output_tokens":2}}}`
		completed   = `{"type":"response.completed","response":{"id":"resp_chat_fixture","status":"completed","output":[]}}`
		primaryID   = int64(15021)
		secondaryID = int64(15022)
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
			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				primaryID:   {{body: "data: " + created + "\n\ndata: " + delta + "\n\nevent: response.failed\ndata: " + failed + "\n\ndata: " + completed + "\n\n"}},
				secondaryID: {{body: "data: " + completed + "\n\n"}},
			})
			account := service.Account{
				ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-primary", "base_url": "https://ac150-chat.invalid"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
			}
			backup := account
			backup.ID, backup.Priority = secondaryID, 1
			backup.Credentials = map[string]any{"api_key": "fixture-secondary", "base_url": "https://ac150-chat.invalid"}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Gateway.MaxAccountSwitches = 1
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account, backup}}, usage, billing,
				nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billingCache,
				upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, rules, nil, cfg)
			group := &service.Group{ID: 15023, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
			user := &service.User{ID: 15024, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 15025, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"synthetic input"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
			h.ChatCompletions(c)

			require.Len(t, upstream.requests, 1, "committed output cannot be retried")
			require.Equal(t, primaryID, upstream.requests[0].accountID)
			require.Equal(t, "/v1/responses", upstream.requests[0].path)
			require.Equal(t, http.StatusOK, recorder.Code, "HTTP status committed with the delta")
			require.True(t, recorder.Flushed)
			require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
			wire := recorder.Body.String()
			frames := strings.Split(strings.TrimSuffix(wire, "\n\n"), "\n\n")
			var deltas []string
			errorFrames := 0
			for i, frame := range frames {
				payload, ok := strings.CutPrefix(strings.TrimPrefix(frame, "event: error\n"), "data: ")
				require.True(t, ok, "unexpected SSE frame: %q", frame)
				require.True(t, gjson.Valid(payload), "neither [DONE] nor a non-JSON payload is allowed: %q", payload)
				event := gjson.Parse(payload)
				if errObj := event.Get("error"); errObj.Exists() {
					errorFrames++
					require.Equal(t, len(frames)-1, i, "error must terminate the stream")
					require.Equal(t, tc.wantType, errObj.Get("type").String())
					require.Equal(t, tc.wantMessage, errObj.Get("message").String())
					continue
				}
				for _, choice := range event.Get("choices").Array() {
					require.Equal(t, gjson.Null, choice.Get("finish_reason").Type, "no successful finish after failure")
					if content := choice.Get("delta.content").String(); content != "" {
						deltas = append(deltas, content)
					}
				}
			}
			require.Equal(t, []string{text}, deltas)
			require.Equal(t, 1, errorFrames)
			require.NotContains(t, wire, "response.failed", "the raw Responses event is not a Chat frame")
			require.Equal(t, message, c.GetString(service.OpsUpstreamErrorMessageKey), "the original detail remains available internally")
			require.Empty(t, usage.snapshot())
			_, applyCalls := billing.snapshot()
			require.Zero(t, applyCalls)
		})
	}
}
