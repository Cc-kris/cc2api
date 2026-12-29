//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGatewayForwardAs_MarkResponseCommittedHelpers(t *testing.T) {
	t.Run("writeGatewayCCError_marks_committed", func(t *testing.T) {
		c, rec := newTransportErrorTestGin(t, "/v1/chat/completions")
		writeGatewayCCError(c, http.StatusBadRequest, "invalid_request_error", "bad input")
		require.True(t, IsResponseCommitted(c))
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("writeResponsesError_marks_committed", func(t *testing.T) {
		c, rec := newTransportErrorTestGin(t, "/v1/responses")
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "bad responses input")
		require.True(t, IsResponseCommitted(c))
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("gemini_compat_writeClaudeError_and_writeGoogleError_mark_committed", func(t *testing.T) {
		svc := &GeminiMessagesCompatService{}

		c1, rec1 := newTransportErrorTestGin(t, "/v1/messages")
		_ = svc.writeClaudeError(c1, http.StatusBadGateway, "upstream_error", "upstream err")
		require.True(t, IsResponseCommitted(c1))
		require.Equal(t, http.StatusBadGateway, rec1.Code)

		c2, rec2 := newTransportErrorTestGin(t, "/v1beta/models/gemini-2.5-flash:generateContent")
		_ = svc.writeGoogleError(c2, http.StatusBadGateway, "google err")
		require.True(t, IsResponseCommitted(c2))
		require.Equal(t, http.StatusBadGateway, rec2.Code)
	})

	t.Run("antigravity_writeClaudeError_writeMappedClaudeError_writeGoogleError_mark_committed", func(t *testing.T) {
		svc := &AntigravityGatewayService{}

		c1, rec1 := newTransportErrorTestGin(t, "/v1/messages")
		_ = svc.writeClaudeError(c1, http.StatusBadGateway, "upstream_error", "claude err")
		require.True(t, IsResponseCommitted(c1))
		require.Equal(t, http.StatusBadGateway, rec1.Code)

		c2, rec2 := newTransportErrorTestGin(t, "/v1/messages")
		_ = svc.writeMappedClaudeError(c2, &Account{ID: 1, Platform: PlatformAntigravity}, http.StatusBadRequest, "req-1", []byte(`{"error":{"message":"bad"}}`))
		require.True(t, IsResponseCommitted(c2))
		require.Equal(t, http.StatusBadRequest, rec2.Code)

		c3, rec3 := newTransportErrorTestGin(t, "/v1beta/models/gemini-2.5-flash:generateContent")
		_ = svc.writeGoogleError(c3, http.StatusBadGateway, "ag google err")
		require.True(t, IsResponseCommitted(c3))
		require.Equal(t, http.StatusBadGateway, rec3.Code)
	})
}

func TestOpsUpstream_TransportErrorClientDisconnectRecordsNoOpsEvent(t *testing.T) {
	cases := []struct {
		name           string
		cancelCtx      bool
		inErr          error
		wantOpsRecords bool
	}{
		{name: "direct_canceled_with_canceled_ctx", cancelCtx: true, inErr: context.Canceled, wantOpsRecords: false},
		{name: "wrapped_url_canceled_with_canceled_ctx", cancelCtx: true, inErr: &url.Error{Op: "Post", URL: "https://api.openai.com/v1/responses", Err: context.Canceled}, wantOpsRecords: false},
		{name: "canceled_err_on_live_ctx_still_records_ops", cancelCtx: false, inErr: context.Canceled, wantOpsRecords: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openaiTransportAccountRepoStub{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			c, rec := newTransportErrorTestGin(t, "/v1/responses")
			ctx := context.Background()
			if tc.cancelCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			account := &Account{ID: 501, Name: "oai-1", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}

			err := svc.handleOpenAIUpstreamTransportError(ctx, c, account, tc.inErr, false)
			require.ErrorIs(t, err, tc.inErr)
			var failoverErr *UpstreamFailoverError
			require.NotErrorAs(t, err, &failoverErr)
			require.Empty(t, repo.tempUnschedCalls)
			_, hasOps := c.Get(OpsUpstreamErrorsKey)
			require.Equal(t, tc.wantOpsRecords, hasOps)
			require.Empty(t, rec.Body.String())
		})
	}
}

func TestOpsUpstream_AntigravityCompatTransportErrorClientDisconnectWrites499(t *testing.T) {
	svc := &AntigravityGatewayService{}
	c, rec := newTransportErrorTestGin(t, "/v1/chat/completions")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = c.Request.WithContext(ctx)

	err := svc.handleAntigravityCompatTransportError(c, context.Canceled)
	require.ErrorContains(t, err, "Client disconnected before upstream response")
	require.Equal(t, antigravityStatusClientClosed, rec.Code)
}

func TestOpsUpstream_AntigravityWriteGoogleErrorClientClosedStatus(t *testing.T) {
	svc := &AntigravityGatewayService{}
	c, rec := newTransportErrorTestGin(t, "/v1beta/models/gemini-2.5-flash:generateContent")

	_ = svc.writeGoogleError(c, antigravityStatusClientClosed, "Client closed request")
	require.Equal(t, antigravityStatusClientClosed, rec.Code)
	require.True(t, IsResponseCommitted(c))

	var payload map[string]map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Equal(t, "CANCELLED", payload["error"]["status"])
}

func TestOpsUpstream_SanitizeOpsErrorBodyForQueueRedactsSecrets(t *testing.T) {
	raw := `{"error":{"message":"invalid key"},"api_key":"sk-super-secret-value","authorization":"Bearer secret-jwt-token"}`
	sanitized, truncated := SanitizeOpsErrorBodyForQueue(raw)
	require.False(t, truncated)
	require.NotContains(t, sanitized, "sk-super-secret-value")
	require.NotContains(t, sanitized, "secret-jwt-token")
	require.Contains(t, sanitized, "invalid key")
}
