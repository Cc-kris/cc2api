package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	grokUsageFailoverModel = "grok-4.5"
	grokUsageFailoverHost  = "grok-usage-fixture.invalid"
)

// The fixture returns detail-only usage until an account with real aggregate
// usage is selected. No network transport is used.
type grokUsageFailoverUpstream struct {
	t          *testing.T
	validID    int64
	wireModel  string
	commitText bool
	calls      []int64
	request    *gin.Context
}

func (u *grokUsageFailoverUpstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls = append(u.calls, id)
	require.False(u.t, u.request.Writer.Written(), "detail-only frames must not commit the client response before failover")
	require.Empty(u.t, proxy)
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, "https://"+grokUsageFailoverHost+"/v1/chat/completions", req.URL.String())
	require.Equal(u.t, "Bearer fixture-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
	require.Equal(u.t, "text/event-stream", req.Header.Get("Accept"))
	body, err := io.ReadAll(req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	require.True(u.t, gjson.GetBytes(body, "stream_options.include_usage").Bool())
	require.Equal(u.t, u.wireModel, gjson.GetBytes(body, "model").String())
	response := fmt.Sprintf("data: {\"id\":\"detail-only-%d\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}],\"usage\":{\"prompt_tokens_details\":{\"image_tokens\":99}}}\n\n", id, u.wireModel)
	if id == u.validID {
		response = fmt.Sprintf("data: {\"id\":\"chatcmpl-good\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":\"success-text\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3}}\n\n", u.wireModel)
	} else if u.commitText {
		response = fmt.Sprintf("data: {\"id\":\"chatcmpl-partial\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":\"live content\"}}]}\n\n", u.wireModel) + response
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response + "data: [DONE]\n\n"))}, nil
}

func (u *grokUsageFailoverUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestGrokChatDetailOnlyUsageRespectsCommitBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const firstID, secondID = 54601, 54602
	for _, tc := range []struct {
		name       string
		validID    int64
		compatible bool
		channel    bool
		commitText bool
	}{
		{name: "second account completes", validID: secondID},
		{name: "both accounts lack aggregate usage"},
		{name: "live content prevents replay to a valid backup", validID: secondID, commitText: true},
		{name: "compatible mapped alias fails over", validID: secondID, compatible: true},
		{name: "compatible mapped alias fails closed", compatible: true},
		{name: "channel mapped alias fails closed", compatible: true, channel: true},
		{name: "channel mapped alias fails over", validID: secondID, compatible: true, channel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			platform, clientModel, wireModel := service.PlatformGrok, grokUsageFailoverModel, grokUsageFailoverModel
			if tc.compatible {
				platform, clientModel, wireModel = service.PlatformOpenAI, "vendor/grok-4.5", "private-alias"
			}
			group := &service.Group{ID: 54600, Platform: platform, Status: service.StatusActive}
			accounts := make([]service.Account, 0, 2)
			for priority, id := range []int64{firstID, secondID} {
				account := service.Account{
					ID: id, GroupIDs: []int64{group.ID}, Platform: platform, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority,
					Credentials: map[string]any{"api_key": "fixture-" + strconv.FormatInt(id, 10), "base_url": "https://" + grokUsageFailoverHost},
				}
				if tc.compatible {
					if !tc.channel {
						account.Credentials["model_mapping"] = map[string]any{clientModel: wireModel}
					}
					account.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)}
				}
				accounts = append(accounts, account)
			}
			usage := &streamBillingUsageLogRepo{}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+clientModel+`","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: 54603, GroupID: &group.ID, Group: group, User: &service.User{ID: 54604, Status: service.StatusActive},
			})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 54604})
			upstream := &grokUsageFailoverUpstream{t: t, validID: tc.validID, wireModel: wireModel, commitText: tc.commitText, request: c}
			var channelSvc *service.ChannelService
			if tc.channel {
				channelSvc = service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{
					channels: []service.Channel{{
						ID: 54610, Name: "grok-alias-channel", Status: service.StatusActive, GroupIDs: []int64{group.ID},
						ModelMapping: map[string]map[string]string{service.PlatformOpenAI: {clientModel: wireModel}},
					}},
					groupPlatforms: map[int64]string{group.ID: service.PlatformOpenAI},
				}, nil, nil, nil)
			}
			svc := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, channelSvc, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			h.ChatCompletions(c)

			if tc.commitText {
				require.Equal(t, []int64{firstID}, upstream.calls)
				require.Equal(t, http.StatusOK, rec.Code, "status was already committed with live content")
				require.Equal(t, 1, strings.Count(rec.Body.String(), "live content"))
				require.NotContains(t, rec.Body.String(), "success-text")
				require.NotContains(t, rec.Body.String(), "[DONE]")
				require.Empty(t, usage.snapshot())
				return
			}
			require.Equal(t, []int64{firstID, secondID}, upstream.calls)
			require.NotContains(t, rec.Body.String(), "detail-only-")
			if tc.validID == 0 {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.Equal(t, "grok_missing_usage", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				require.NotContains(t, rec.Body.String(), "[DONE]")
				require.Empty(t, usage.snapshot())
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, 1, strings.Count(rec.Body.String(), "success-text"))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, tc.validID, logs[0].AccountID)
			require.Equal(t, 12, logs[0].InputTokens)
			require.Equal(t, 3, logs[0].OutputTokens)
		})
	}
}
