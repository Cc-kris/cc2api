package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC116SanitizedPassthroughError(t *testing.T) {
	future := time.Now().UTC().Add(time.Hour).Format(http.TimeFormat)
	for _, tt := range []struct {
		name, retryAfter, wantRetry string
		status, wantStatus          int
		body                        string
	}{
		{"unauthorized", "17", "17", 401, 502, `{"error":{"message":"private fixture detail"}}`},
		{"forbidden", future, future, 403, 502, `{"error":{"message":"private fixture detail"}}`},
		{"plain bad request", "-1", "", 400, 400, `private fixture detail`},
		{"overflow", "18446744073709551616", "", 429, 429, `{"error":{"message":"private fixture detail"}}`},
		{"message only bad request", "Wed, 01 Jan 2020 00:00:00 GMT", "", 400, 400, `{"error":{"message":"private fixture detail"}}`},
		{"structured context window", "17", "17", 400, 400, `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","param":"input","message":"private fixture detail"}}`},
		{"message only context window", "", "", 400, 400, `{"error":{"message":"maximum context length: private fixture detail"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			response := &http.Response{StatusCode: tt.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tt.body))}
			response.Header.Set("Retry-After", tt.retryAfter)
			response.Header.Set("Set-Cookie", "private=fixture")
			response.Header.Set("WWW-Authenticate", "private fixture challenge")
			response.Header.Set("Authorization", "Bearer fixture")
			defer response.Body.Close()
			upstream := &httpUpstreamRecorder{resp: response}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"access_token": "fixture-token"},
				Extra:       map[string]any{"openai_passthrough": true},
			}
			if tt.status == http.StatusTooManyRequests {
				// Capacity errors fail over at Forward. Exercise the writer directly
				// here only to verify its overflow handling.
				err := svc.handleErrorResponsePassthrough(c.Request.Context(), response, c, account, nil)
				require.Error(t, err)
			} else {
				body := []byte(`{"model":"gpt-5.2","stream":false,"instructions":"fixture instructions","input":"hello"}`)
				result, err := svc.Forward(c.Request.Context(), c, account, body)
				require.Error(t, err)
				require.Nil(t, result)
				require.Len(t, upstream.requests, 1)
			}
			require.Equal(t, tt.wantStatus, rec.Code)
			require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			require.Equal(t, tt.wantRetry, rec.Header().Get("Retry-After"))
			for _, header := range []string{"Set-Cookie", "WWW-Authenticate", "Authorization"} {
				require.Empty(t, rec.Header().Values(header))
			}
			require.True(t, gjson.ValidBytes(rec.Body.Bytes()))
			require.Equal(t, "upstream_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
			require.NotContains(t, rec.Body.String(), "private fixture detail")
			if strings.HasSuffix(tt.name, "context window") {
				require.JSONEq(t, `{"error":{"type":"upstream_error","message":"The input exceeds the context window"}}`, rec.Body.String())
			}
		})
	}
}
