package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCompositeReasoningEffortPolicy(t *testing.T) {
	groupID := int64(1208)
	group := &service.Group{
		ID:                          groupID,
		Platform:                    service.PlatformComposite,
		MaxReasoningEffort:          "medium",
		MaxReasoningEffortOverLimit: service.ReasoningEffortOverLimitDeny,
		ReasoningEffortMappings: []service.ReasoningEffortMapping{
			{From: "max", To: "low"},
		},
	}
	key := &service.APIKey{ID: 811, UserID: 812, User: &service.User{ID: 812, Status: service.StatusActive}, GroupID: &groupID, Group: group}

	openAIContext := service.WithCompositeRouteDecision(context.Background(), groupID, "my-gpt", service.CompositeRouteDecision{
		Matched:        true,
		TargetPlatform: service.PlatformOpenAI,
		UpstreamModel:  "gpt-5.4",
	})
	max, mappings, overLimit, ok := openAIReasoningEffortPolicyForRequest(openAIContext, key)
	require.True(t, ok)
	require.Equal(t, "medium", max)
	require.Equal(t, group.ReasoningEffortMappings, mappings)
	require.Equal(t, service.ReasoningEffortOverLimitDeny, overLimit)

	deniedBody := []byte(`{"model":"my-gpt","reasoning":{"effort":"high"}}`)
	_, changed, err := service.ApplyOpenAIReasoningEffortPolicy(deniedBody, max, mappings, overLimit)
	var overLimitErr *service.ReasoningEffortOverLimitError
	require.True(t, errors.As(err, &overLimitErr))
	require.False(t, changed)
	require.Equal(t, "high", overLimitErr.Requested)
	require.Equal(t, "medium", overLimitErr.Max)

	downgraded, changed, err := service.ApplyOpenAIReasoningEffortPolicy(deniedBody, max, mappings, service.ReasoningEffortOverLimitDowngrade)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "medium", gjson.GetBytes(downgraded, "reasoning.effort").String())

	t.Run("OpenAI ingress denies before forwarding", func(t *testing.T) {
		cfg := &config.Config{RunMode: config.RunModeSimple}
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		upstream := newStreamBillingUpstream(nil)
		account := passthroughAPIKeyAccount(813, 0, map[string]any{"api_protocol": "responses"})
		gateway := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
			nil, nil, nil, nil, nil, nil, cfg, nil, nil,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
			service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
		for _, tc := range []struct{ path, body, protocol string }{
			{"/v1/responses", `{"model":"my-gpt","input":"hello","stream":true,"reasoning":{"effort":"high"}}`, ""},
			{"/v1/chat/completions", `{"model":"my-gpt","messages":[{"role":"user","content":"hello"}],"reasoning_effort":"high"}`, ""},
			{"/v1/messages", `{"model":"gpt-5.4","max_tokens":128,"messages":[{"role":"user","content":"hello"}],"output_config":{"effort":"high"}}`, "responses"},
			{"/v1/messages", `{"model":"gpt-5.4","max_tokens":128,"messages":[{"role":"user","content":"hello"}],"output_config":{"effort":"high"}}`, "chat_completions"},
		} {
			t.Run(tc.path+tc.protocol, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)).WithContext(openAIContext)
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID})
				switch tc.path {
				case "/v1/responses":
					h.Responses(c)
				case "/v1/chat/completions":
					h.ChatCompletions(c)
				default:
					account.Extra["openai_responses_mode"] = "force_" + tc.protocol
					_, err := gateway.ForwardAsAnthropic(withOpenAIReasoningEffortPolicyForRequest(openAIContext, key), c, &account, []byte(tc.body), "", "")
					require.ErrorAs(t, err, new(*service.ReasoningEffortOverLimitError))
				}
				require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				require.Equal(t, service.OpsClientBusinessLimitedReasonLocalPolicyDenied, service.OpsClientBusinessLimitedReason(c))
				require.Empty(t, upstream.requests)
			})
		}
	})

	t.Run("Anthropic Messages preserves reasoning fields", func(t *testing.T) {
		account := newStreamBillingAccount(814, 0, 1)
		h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
			account.ID: {{body: continuationCompletedAttemptSSE()}},
		})
		t.Cleanup(h.cleanup)
		h.group.Platform = service.PlatformComposite
		h.group.MaxReasoningEffort = "medium"
		h.group.MaxReasoningEffortOverLimit = service.ReasoningEffortOverLimitDeny
		body := `{"model":"claude-sonnet-4-6","stream":true,"max_tokens":8192,"messages":[{"role":"user","content":"hello"}],"reasoning":{"effort":"high"},"thinking":{"type":"enabled","budget_tokens":4096},"output_config":{"effort":"high"}}`
		ctx := context.WithValue(context.Background(), ctxkey.Group, h.group)
		ctx = service.WithCompositeRouteDecision(ctx, h.group.ID, "claude-sonnet-4-6", service.CompositeRouteDecision{Matched: true, TargetPlatform: service.PlatformAnthropic, UpstreamModel: "claude-sonnet-4-6"})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
		h.handler.Messages(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, h.upstream.requests, 1)
		require.Equal(t, body, string(h.upstream.requests[0].body))
	})

	mappedBody := []byte(`{"model":"my-gpt","reasoning_effort":"max"}`)
	mapped, changed, err := service.ApplyOpenAIReasoningEffortPolicy(mappedBody, max, mappings, service.ReasoningEffortOverLimitDowngrade)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "low", gjson.GetBytes(mapped, "reasoning_effort").String())

	noReasoning := []byte(`{"model":"my-gpt","input":"hello"}`)
	unchanged, changed, err := service.ApplyOpenAIReasoningEffortPolicy(noReasoning, max, mappings, overLimit)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, noReasoning, unchanged)

	anthropicContext := service.WithCompositeRouteDecision(context.Background(), groupID, "my-gpt", service.CompositeRouteDecision{
		Matched:        true,
		TargetPlatform: service.PlatformAnthropic,
		UpstreamModel:  "claude-sonnet-4-5",
	})
	_, _, _, ok = openAIReasoningEffortPolicyForRequest(anthropicContext, key)
	require.False(t, ok)
	anthropicBody := []byte(`{"model":"my-gpt","thinking":{"type":"enabled","budget_tokens":4096},"output_config":{"effort":"high"}}`)
	unchangedAnthropic, changed, err := service.ApplyOpenAIReasoningEffortPolicyFromContext(
		withOpenAIReasoningEffortPolicyForRequest(anthropicContext, key), anthropicBody,
	)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, anthropicBody, unchangedAnthropic)

	ordinaryOpenAI := &service.APIKey{Group: &service.Group{
		Platform:                    service.PlatformOpenAI,
		MaxReasoningEffort:          "medium",
		MaxReasoningEffortOverLimit: service.ReasoningEffortOverLimitDeny,
	}}
	_, _, _, ok = openAIReasoningEffortPolicyForRequest(context.Background(), ordinaryOpenAI)
	require.True(t, ok)

	nonComposite := &service.APIKey{Group: &service.Group{
		Platform:           service.PlatformAnthropic,
		MaxReasoningEffort: "medium",
	}}
	_, _, _, ok = openAIReasoningEffortPolicyForRequest(openAIContext, nonComposite)
	require.False(t, ok)
}
