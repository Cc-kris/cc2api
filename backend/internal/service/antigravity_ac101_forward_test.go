//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityAC101_ForwardSonnet45WireNamesRecordRateKey(t *testing.T) {
	cases := []struct {
		name    string
		wire    string
		wantKey string
	}{
		{"canonical", "claude-sonnet-4-5", "claude-sonnet-4-5"},
		{"thinking_wire", "claude-sonnet-4-5-thinking", "claude-sonnet-4-5-thinking"},
		{"date_alias", "claude-sonnet-4-5-20250929", "claude-sonnet-4-5"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			reqBody, err := json.Marshal(map[string]any{
				"model":      tc.wire,
				"max_tokens": 16,
				"stream":     false,
				"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			})
			require.NoError(t, err)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody))

			// The upstream names the model it throttled. For the Sonnet 4.5 wires that is the mapped key.
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(ac101RateLimitBody(t, tc.wantKey))),
			}}
			repo := &stubAntigravityAccountRepo{}
			svc := &AntigravityGatewayService{
				accountRepo:    repo,
				settingService: NewSettingService(&antigravitySettingRepoStub{}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
				tokenProvider:  &AntigravityTokenProvider{},
				httpUpstream:   upstream,
			}
			account := &Account{
				ID:          101,
				Name:        "ac101-sonnet45",
				Platform:    PlatformAntigravity,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Concurrency: 1,
				Credentials: map[string]any{"access_token": "token", "project_id": "proj"},
			}

			result, err := svc.Forward(context.Background(), c, account, reqBody, false)
			require.Nil(t, result)
			require.Error(t, err)

			require.Len(t, upstream.requests, 1)
			require.Contains(t, string(upstream.lastBody), `"`+tc.wantKey+`"`)

			require.Len(t, repo.modelRateLimitCalls, 1)
			require.Equal(t, int64(101), repo.modelRateLimitCalls[0].accountID)
			require.Equal(t, tc.wantKey, repo.modelRateLimitCalls[0].modelKey)

			// The key written for the wire name must match the key the scheduler resolves for that wire name,
			// and must differ from the Sonnet 4.6 key.
			require.Equal(t, tc.wantKey, resolveFinalAntigravityModelKey(context.Background(), account, tc.wire))
			require.NotEqual(t, "claude-sonnet-4-6", resolveFinalAntigravityModelKey(context.Background(), account, tc.wire))
		})
	}
}
