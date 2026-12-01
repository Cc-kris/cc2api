package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// T66 / AC150 Chat response.failed matrix on the real OpenAIGatewayService.
// Upstream is the in-process httpUpstreamRecorder; nothing opens a socket.
// Every expectation is the contract text (pre-output nil+typed failover,
// post-output result+error without replay), not the current behaviour.

const (
	ac150RoutingModel     = "gpt-5.4"
	ac150RoutingRequestID = "rid_ac150_chat_routing"
	ac150RoutingMessage   = "Upstream could not finish the response."
	ac150RoutingText      = "Visible partial text."
	ac150RoutingBody      = `{"model":"gpt-5.4","stream":%t,"messages":[{"role":"user","content":"AC150 chat routing synthetic"}]}`
	ac150RoutingCreated   = `data: {"type":"response.created","response":{"id":"resp_ac150_chat_routing","model":"gpt-5.4","status":"in_progress"}}` + "\n\n"
	ac150RoutingDelta     = `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Visible partial text."}` + "\n\n"
	ac150RoutingCompleted = `data: {"type":"response.completed","response":{"id":"resp_ac150_chat_routing","object":"response","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}` + "\n\n"
)

func ac150ChatRoutingFailedEvent(code string) string {
	return `{"type":"response.failed","response":{"id":"resp_ac150_chat_routing","object":"response","model":"gpt-5.4","status":"failed","output":[],"error":{"code":"` +
		code + `","message":"` + ac150RoutingMessage + `"},"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`
}

func ac150ChatRoutingFailedFrame(code string) string {
	return "data: " + ac150ChatRoutingFailedEvent(code) + "\n\n"
}

func ac150ChatRoutingUpstreamResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {ac150RoutingRequestID}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func ac150ChatRoutingService(upstream *httpUpstreamRecorder) *OpenAIGatewayService {
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}
	return &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
}

func ac150ChatRoutingAccount() *Account {
	return &Account{
		ID:          9801,
		Name:        "ac150-chat-routing",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}
}

func ac150ChatRoutingForward(t *testing.T, ctx context.Context, upstreamBody string, stream bool) (*OpenAIForwardResult, error, *httptest.ResponseRecorder, *httpUpstreamRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(strings.Replace(ac150RoutingBody, "%t", map[bool]string{true: "true", false: "false"}[stream], 1))
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body))).WithContext(ctx)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{ac150ChatRoutingUpstreamResponse(upstreamBody)}, resp: ac150ChatRoutingUpstreamResponse("")}
	svc := ac150ChatRoutingService(upstream)
	result, err := svc.ForwardAsChatCompletions(ctx, c, ac150ChatRoutingAccount(), body, "", "")
	return result, err, rec, upstream
}

// Pre-output: nothing is written, the result is nil, and the error is a typed
// failover carrying the exact upstream event and the unchanged message.
func TestAC150ChatRoutingPreOutputFailedReturnsNilTypedFailover(t *testing.T) {
	for _, tc := range []struct {
		name       string
		code       string
		stream     bool
		wantStatus int
	}{
		{name: "stream server_error is 502", code: "server_error", stream: true, wantStatus: http.StatusBadGateway},
		{name: "stream rate_limit is 429", code: "rate_limit_exceeded", stream: true, wantStatus: http.StatusTooManyRequests},
		{name: "buffered server_error is 502", code: "server_error", stream: false, wantStatus: http.StatusBadGateway},
		{name: "buffered rate_limit is 429", code: "rate_limit_exceeded", stream: false, wantStatus: http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := ac150ChatRoutingFailedEvent(tc.code)
			upstreamBody := ac150RoutingCreated + "data: " + failed + "\n\n"
			result, err, rec, upstream := ac150ChatRoutingForward(t, context.Background(), upstreamBody, tc.stream)

			require.Len(t, upstream.requests, 1, "service does not replay the failure itself")
			require.Nil(t, result)
			var failure *UpstreamFailoverError
			require.True(t, errors.As(err, &failure), "pre-output failed terminal must be a typed failover: %v", err)
			require.Equal(t, tc.wantStatus, failure.StatusCode)
			require.Equal(t, failed, string(failure.RawFailedEvent), "exact upstream event bytes kept")
			require.Equal(t, ac150RoutingMessage, gjson.GetBytes(failure.ResponseBody, "error.message").String())
			require.False(t, rec.Flushed)
			require.Empty(t, rec.Body.String(), "nothing reaches the client before output")
		})
	}
}

// Post-output: text was already written, so the result and the typed error are
// returned together, and the trailing response.completed is never replayed.
func TestAC150ChatRoutingStreamPostOutputFailedReturnsResultAndError(t *testing.T) {
	failed := ac150ChatRoutingFailedEvent("server_error")
	upstreamBody := ac150RoutingCreated + ac150RoutingDelta + "data: " + failed + "\n\n" + ac150RoutingCompleted
	result, err, rec, upstream := ac150ChatRoutingForward(t, context.Background(), upstreamBody, true)

	require.Len(t, upstream.requests, 1, "committed output is never replayed on another attempt")
	var failure *UpstreamFailoverError
	require.True(t, errors.As(err, &failure), "post-output failure still returns the typed error: %v", err)
	require.Equal(t, http.StatusBadGateway, failure.StatusCode)
	require.Equal(t, failed, string(failure.RawFailedEvent))
	require.Equal(t, ac150RoutingMessage, gjson.GetBytes(failure.ResponseBody, "error.message").String())
	require.NotNil(t, result, "post-output failure returns the forward result alongside the error")
	require.Equal(t, ac150RoutingRequestID, result.RequestID)
	require.True(t, result.Stream)

	wire := rec.Body.String()
	require.Equal(t, 1, strings.Count(wire, `"content":"`+ac150RoutingText+`"`), wire)
	require.NotContains(t, wire, `"finish_reason":"stop"`)
	require.NotContains(t, wire, "data: [DONE]")
	require.NotContains(t, wire, "response.completed")
	require.NotContains(t, wire, "response.failed")
}

// Normal completion is the control: one dispatch, no error, a finish chunk and DONE.
func TestAC150ChatRoutingNormalCompletionControl(t *testing.T) {
	t.Run("stream", func(t *testing.T) {
		result, err, rec, upstream := ac150ChatRoutingForward(t, context.Background(), ac150RoutingCreated+ac150RoutingDelta+ac150RoutingCompleted, true)
		require.Len(t, upstream.requests, 1)
		require.NoError(t, err)
		require.NotNil(t, result)
		wire := rec.Body.String()
		require.Contains(t, wire, `"finish_reason":"stop"`)
		require.Contains(t, wire, "data: [DONE]")
	})
	t.Run("buffered", func(t *testing.T) {
		result, err, rec, upstream := ac150ChatRoutingForward(t, context.Background(), ac150RoutingCreated+ac150RoutingDelta+ac150RoutingCompleted, false)
		require.Len(t, upstream.requests, 1)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, ac150RoutingText, gjson.Get(rec.Body.String(), "choices.0.message.content").String())
	})
}

// Content-policy refusal: the repo rule (isUserContentRejectionBody) says a
// moderation rejection is returned to the user and never sent to another account.
// The Chat adapter must therefore not produce a failover error for it.
func TestAC150ChatRoutingContentPolicyRefusalIsNotReplayed(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "buffered"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			upstreamBody := ac150RoutingCreated + ac150ChatRoutingFailedFrame("moderation_blocked")
			result, err, rec, upstream := ac150ChatRoutingForward(t, context.Background(), upstreamBody, stream)

			require.Len(t, upstream.requests, 1)
			require.Nil(t, result)
			require.Error(t, err)
			var failure *UpstreamFailoverError
			require.False(t, errors.As(err, &failure), "content rejection must not become a failover that switches accounts: %v", err)
			require.NotContains(t, rec.Body.String(), "data: [DONE]")
			require.NotContains(t, rec.Body.String(), `"finish_reason":"stop"`)
		})
	}
}

// Canceled client: the single attempt is not repeated and nothing is written.
func TestAC150ChatRoutingCanceledClientDoesNotReplay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	upstreamBody := ac150RoutingCreated + ac150ChatRoutingFailedFrame("server_error")
	_, err, rec, upstream := ac150ChatRoutingForward(t, ctx, upstreamBody, true)

	require.Len(t, upstream.requests, 1, "canceled client gets no second attempt")
	require.Error(t, err, "the single attempt still reports its failed terminal")
	var failure *UpstreamFailoverError
	require.True(t, errors.As(err, &failure), "the error stays the typed failover, not a replayed success: %v", err)
	require.NotContains(t, rec.Body.String(), "data: [DONE]")
	require.NotContains(t, rec.Body.String(), `"finish_reason":"stop"`)
}
