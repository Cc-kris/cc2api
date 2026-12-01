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

// Non-context passthrough 400s collapse into the generic sanitized envelope,
// structured type/code/param included: the upstream body never reaches the
// caller. The header policy still applies: only a legal Retry-After is copied,
// and auth or cookie headers never reach the client.
func TestV06AC116StructuredNonContext400UsesGenericEnvelope(t *testing.T) {
	future := time.Now().UTC().Add(time.Hour).Format(http.TimeFormat)
	body := `{"error":{"type":"invalid_request_error","code":"bad_value","param":"input[0].tools","message":"fixture rejected field"}}`
	for _, tt := range []struct {
		name, retryAfter, wantRetry string
	}{
		{"legal seconds", "17", "17"},
		{"legal http date", future, future},
		{"zero seconds", "0", ""},
		{"negative seconds", "-1", ""},
		{"overflow seconds", "18446744073709551616", ""},
		{"past http date", "Wed, 01 Jan 2020 00:00:00 GMT", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			response := &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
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
			reqBody := []byte(`{"model":"gpt-5.2","stream":false,"instructions":"fixture instructions","input":"hello"}`)
			result, err := svc.Forward(c.Request.Context(), c, account, reqBody)
			require.Error(t, err)
			require.Nil(t, result)
			require.Len(t, upstream.requests, 1)

			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			require.Equal(t, tt.wantRetry, rec.Header().Get("Retry-After"))
			for _, header := range []string{"Set-Cookie", "WWW-Authenticate", "Authorization"} {
				require.Empty(t, rec.Header().Values(header))
			}
			require.True(t, gjson.ValidBytes(rec.Body.Bytes()))
			require.JSONEq(t, `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`, rec.Body.String())
			for _, leaked := range []string{"bad_value", "input[0].tools", "fixture rejected field"} {
				require.NotContains(t, rec.Body.String(), leaked)
			}
		})
	}
}

// Compact SSE clients keep their existing priority: the passthrough 400 still
// terminates as a single response.failed event instead of the generic JSON
// envelope, while the same header filtering applies.
func TestV06AC116StructuredNonContext400CompactSSEStillWins(t *testing.T) {
	const body = `{"error":{"type":"invalid_request_error","code":"bad_value","param":"input[0].tools","message":"fixture rejected field"}}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	MarkOpenAICompactClientStream(c)
	response := &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
	response.Header.Set("Retry-After", "17")
	response.Header.Set("Set-Cookie", "private=fixture")
	response.Header.Set("Authorization", "Bearer fixture")
	defer response.Body.Close()
	upstream := &httpUpstreamRecorder{resp: response}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture-token"},
		Extra:       map[string]any{"openai_passthrough": true},
	}
	reqBody := []byte(`{"model":"gpt-5.2","stream":true,"instructions":"fixture instructions","input":"hello"}`)
	result, err := svc.Forward(c.Request.Context(), c, account, reqBody)
	require.Error(t, err)
	require.Nil(t, result)
	require.Len(t, upstream.requests, 1)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.failed"))
	require.Contains(t, rec.Body.String(), `"bad_value"`)
	require.Contains(t, rec.Body.String(), "fixture rejected field")
	require.Empty(t, rec.Header().Get("Retry-After"))
	for _, header := range []string{"Set-Cookie", "Authorization"} {
		require.Empty(t, rec.Header().Values(header))
	}
}

// The context-window special case survives the collapse: a structured 400 whose
// message names the context window keeps the 400 and the fixed explanation,
// never the generic envelope and never the provider's own text.
func TestV06AC116StructuredContextWindow400KeepsFixedExplanation(t *testing.T) {
	const body = `{"error":{"type":"invalid_request_error","code":"bad_value","param":"input","message":"input exceeds the context window: fixture-secret-window-detail"}}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	response := &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
	response.Header.Set("Retry-After", "17")
	response.Header.Set("Set-Cookie", "private=fixture")
	defer response.Body.Close()
	upstream := &httpUpstreamRecorder{resp: response}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "fixture-token"},
		Extra:       map[string]any{"openai_passthrough": true},
	}
	reqBody := []byte(`{"model":"gpt-5.2","stream":false,"instructions":"fixture instructions","input":"hello"}`)
	result, err := svc.Forward(c.Request.Context(), c, account, reqBody)
	require.Error(t, err)
	require.Nil(t, result)
	require.Len(t, upstream.requests, 1)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "17", rec.Header().Get("Retry-After"))
	require.Empty(t, rec.Header().Values("Set-Cookie"))
	require.JSONEq(t, `{"error":{"type":"upstream_error","message":"The input exceeds the context window"}}`, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "fixture-secret-window-detail")
	require.NotContains(t, rec.Body.String(), "bad_value")
}
