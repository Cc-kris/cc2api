//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokMappingSettingsApplyToSchedulingAndResponsesWire(t *testing.T) {
	prior := xai.RuntimeModelMappingOptions()
	t.Cleanup(func() { xai.SetRuntimeModelMappingOptions(prior) })
	ctx := context.Background()
	settingsService := NewSettingService(&grokMappingSettingsRepo{}, &config.Config{})
	require.NoError(t, settingsService.LoadGrokModelMappingSettings(ctx))

	implicit := Account{
		ID: 1, Type: AccountTypeAPIKey, Platform: PlatformGrok, Status: StatusActive,
		Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://api.x.ai/v1"},
	}
	explicit := implicit
	explicit.ID = 2
	explicit.Credentials = map[string]any{
		"api_key": "fixture-key", "base_url": "https://api.x.ai/v1",
		"model_mapping": map[string]any{"gpt-5": "grok-4.5"},
	}
	implicit.PrepareSharedSnapshot()
	explicit.PrepareSharedSnapshot()
	repo := &mockAccountRepoForPlatform{
		accounts:     []Account{implicit, explicit},
		accountsByID: map[int64]*Account{1: &implicit, 2: &explicit},
	}
	upstream := &httpUpstreamRecorder{}
	gateway := &OpenAIGatewayService{accountRepo: repo, httpUpstream: upstream}
	groupID := int64(9)

	assertRequest := func(model string, accountID int64, expectedWireModel string) {
		t.Helper()
		upstream.lastReq = nil
		excluded := map[int64]struct{}{2: {}}
		if accountID == 2 {
			excluded = map[int64]struct{}{1: {}}
		}
		selected, _, err := gateway.selectCompatiblePlatformAccount(ctx, &groupID, "", model, excluded, OpenAIEndpointCapabilityResponses, PlatformGrok)
		if expectedWireModel == "" {
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Nil(t, selected)
			require.Nil(t, upstream.lastReq)
			return
		}
		require.NoError(t, err)
		require.Equal(t, accountID, selected.Account.ID)
		defer selected.ReleaseFunc()
		body := []byte(`{"model":"` + model + `","input":"fixture","stream":false}`)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		upstream.resp = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"resp_fixture","object":"response","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`)),
		}
		_, err = gateway.Forward(ctx, c, selected.Account, body)
		require.NoError(t, err)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, expectedWireModel, gjson.GetBytes(upstream.lastBody, "model").String())
	}

	assertRequest("gpt-5", 1, "")
	assertRequest("claude-sonnet-4", 1, "")
	assertRequest("grok", 1, "grok-4.6")
	assertRequest("gpt-5", 2, "grok-4.5")

	settings := &SystemSettings{GrokCrossClientModelMapEnabled: true, GrokDefaultTextModel: "grok-4.7"}
	require.NoError(t, settingsService.UpdateSettings(ctx, settings))
	assertRequest("gpt-5", 1, "grok-4.7")
	assertRequest("claude-sonnet-4", 1, "grok-4.7")
	assertRequest("gpt-5", 2, "grok-4.5")

	settings.GrokCrossClientModelMapEnabled = false
	require.NoError(t, settingsService.UpdateSettings(ctx, settings))
	assertRequest("gpt-5", 1, "")
	assertRequest("grok", 1, "grok-4.7")
	assertRequest("gpt-5", 2, "grok-4.5")

}
