package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityAC143_ForwardUpstreamRecordsUnaryRequestIDWithoutEcho(t *testing.T) {
	const (
		model        = "claude-sonnet-4"
		customHeader = "X-Fixture-Upstream-Id"
		defaultID    = "fixture-default-id"
		customID     = "fixture-custom-id"
		request      = `{"model":"` + model + `","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
		response     = `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":17,"output_tokens":8,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}`
	)
	for _, tc := range []struct {
		name, selectedHeader, customValue, wantID string
	}{
		{"default", "", customID, defaultID},
		{"custom", customHeader, customID, customID},
		{"blank_custom_does_not_fall_back", customHeader, "   ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1/messages", strings.NewReader(request))
			headers := make(http.Header)
			headers.Set("Content-Type", "application/json")
			headers.Set("X-Request-Id", defaultID)
			headers.Set(customHeader, tc.customValue)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(strings.NewReader(response)),
			}}
			account := &Account{
				ID: 8, Platform: PlatformAntigravity, Type: AccountTypeUpstream, Concurrency: 1,
				Credentials: map[string]any{"base_url": "https://antigravity.fixture.invalid", "api_key": "fixture-only"},
			}
			if tc.selectedHeader != "" {
				account.Extra = map[string]any{AccountExtraUpstreamRequestIDHeader: tc.selectedHeader}
			}
			svc := &AntigravityGatewayService{httpUpstream: upstream}
			ctx := c.Request.Context()
			result, err := svc.ForwardUpstream(ctx, c, account, []byte(request))
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, http.MethodPost, upstream.requests[0].Method)
			require.Equal(t, "/v1/messages", upstream.requests[0].URL.Path)
			require.Equal(t, defaultID, result.UpstreamHeaders.Get("X-Request-Id"))
			require.Equal(t, tc.customValue, result.UpstreamHeaders.Get(customHeader))
			require.False(t, result.Stream)
			require.Equal(t, ClaudeUsage{InputTokens: 17, OutputTokens: 8, CacheReadInputTokens: 3, CacheCreationInputTokens: 2}, result.Usage)
			client := rec.Result()
			defer func() { _ = client.Body.Close() }()
			require.Equal(t, http.StatusOK, client.StatusCode)
			require.Equal(t, "application/json", client.Header.Get("Content-Type"))
			require.Empty(t, client.Header.Values("X-Request-Id"))
			require.Empty(t, client.Header.Values(customHeader))
			require.Equal(t, response, rec.Body.String())

			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			gateway := newUsageAuditGatewayServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{})
			require.NoError(t, gateway.RecordUsage(ctx, &RecordUsageInput{
				Result: result, APIKey: &APIKey{ID: 503}, User: &User{ID: 603}, Account: account,
			}))
			require.Equal(t, 1, usageRepo.calls)
			require.NotNil(t, usageRepo.lastLog)
			require.Equal(t, 17, usageRepo.lastLog.InputTokens)
			require.Equal(t, 8, usageRepo.lastLog.OutputTokens)
			require.Equal(t, 3, usageRepo.lastLog.CacheReadTokens)
			require.Equal(t, 2, usageRepo.lastLog.CacheCreationTokens)
			if tc.wantID == "" {
				require.Nil(t, usageRepo.lastLog.UpstreamRequestID)
			} else {
				require.NotNil(t, usageRepo.lastLog.UpstreamRequestID)
				require.Equal(t, tc.wantID, *usageRepo.lastLog.UpstreamRequestID)
			}
		})
	}
}
