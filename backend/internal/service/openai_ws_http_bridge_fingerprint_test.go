package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestProxyOpenAIWSHTTPBridgeTurn_StagesCodexFingerprint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(account *Account) *http.Request {
		sse := `data: {"type":"response.completed","response":{"id":"resp_fp","model":"gpt-5.5","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sse)),
		}}
		svc := &OpenAIGatewayService{
			cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
			httpUpstream: upstream,
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		payload := []byte(`{"type":"response.create","model":"gpt-5.5","store":false,"input":"hi"}`)
		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(
			context.Background(), c, account, "test-token", payload, len(payload),
			"gpt-5.5", "", "", "", "", 1,
			func([]byte) error { return nil },
		)
		require.NoError(t, err)
		require.NotNil(t, upstream.lastReq)
		return upstream.lastReq
	}

	full := &Account{
		ID:       7101,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "test-token",
		},
		Extra: map[string]any{
			"codex_fingerprint_mode": "full",
			"codex_fingerprint_seed": "0b6a4c46-7d59-4c13-9e42-4f4b1c8f3a11",
		},
	}
	ids := resolveCodexFingerprintIDsFromRequest(full, nil)
	require.NotNil(t, ids)
	first := run(full)
	require.Equal(t, ids.sessionID, first.Header.Get("session_id"))
	require.Equal(t, ids.installationID, first.Header.Get("x-codex-installation-id"))
	// Every bridge request carries the same account-level session_id, keeping upstream cache routing stable.
	require.Equal(t, first.Header.Get("session_id"), run(full).Header.Get("session_id"))

	off := &Account{
		ID:          7102,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "test-token"},
		Extra:       map[string]any{"codex_fingerprint_mode": "off"},
	}
	require.Empty(t, run(off).Header.Get("session_id"), "accounts without convergence get no session_id")
}
