package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityForwardUpstream_NonStreamResponseBodyLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		reqBody = `{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
	)
	newAccount := func() *Account {
		return &Account{
			ID:          88,
			Name:        "ag-upstream",
			Platform:    PlatformAntigravity,
			Type:        AccountTypeUpstream,
			Concurrency: 1,
			Credentials: map[string]any{
				"base_url": "https://antigravity.fixture.invalid",
				"api_key":  "fixture-only",
			},
		}
	}

	t.Run("accepts normal EOF response at exact configured limit", func(t *testing.T) {
		respBody := `{"type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":11,"output_tokens":5}}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))

		headers := http.Header{"Content-Type": []string{"application/json"}}
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     headers,
			Body:       io.NopCloser(strings.NewReader(respBody)),
		}}
		svc := &AntigravityGatewayService{
			httpUpstream: upstream,
			settingService: &SettingService{
				cfg: &config.Config{
					Gateway: config.GatewayConfig{
						UpstreamResponseReadMaxBytes: int64(len(respBody)),
					},
				},
			},
		}

		res, err := svc.ForwardUpstream(c.Request.Context(), c, newAccount(), []byte(reqBody))
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, respBody, rec.Body.String())
		require.Equal(t, 11, res.Usage.InputTokens)
		require.Equal(t, 5, res.Usage.OutputTokens)
	})

	t.Run("rejects oversized non-stream response with bounded error", func(t *testing.T) {
		respBody := `{"type":"message","content":[{"type":"text","text":"secret-oversized-payload-` + strings.Repeat("A", 128) + `"}]}`
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))

		headers := http.Header{"Content-Type": []string{"application/json"}}
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     headers,
			Body:       io.NopCloser(strings.NewReader(respBody)),
		}}
		svc := &AntigravityGatewayService{
			httpUpstream: upstream,
			settingService: &SettingService{
				cfg: &config.Config{
					Gateway: config.GatewayConfig{
						UpstreamResponseReadMaxBytes: int64(len(respBody) - 1),
					},
				},
			},
		}

		res, err := svc.ForwardUpstream(c.Request.Context(), c, newAccount(), []byte(reqBody))
		require.Error(t, err)
		require.ErrorIs(t, err, ErrUpstreamResponseBodyTooLarge)
		require.Nil(t, res)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Contains(t, rec.Body.String(), "Upstream response too large")
		require.NotContains(t, rec.Body.String(), "secret-oversized-payload")

		statusCode, exists := c.Get(OpsUpstreamStatusCodeKey)
		require.True(t, exists)
		require.Equal(t, http.StatusBadGateway, statusCode)
		errMsg, exists := c.Get(OpsUpstreamErrorMessageKey)
		require.True(t, exists)
		require.Equal(t, "upstream response too large", errMsg)
	})
}
