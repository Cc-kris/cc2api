//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIChatAC148BoundedStructuredInputFallback(t *testing.T) {
	const (
		base       = "https://compat.fixture.invalid/api/v4"
		original   = `{"model":"fixture-chat","messages":[{"role":"user","content":"hello"}],"stream":false}`
		mapped     = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":false}`
		invalid    = `{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`
		validation = `{"error":{"message":"1 validation error: [{'type':'string_type','loc':('body','input','str'),'msg':'Input should be a valid string'}]"}}`
		partial    = `{"output":[{"type":"message","content":[{"type":"output_text","text":"partial"}]}],"error":{"code":"invalid_type","param":"input","message":"Expected a string, but got an array instead."}}`
		success    = `{"id":"chatcmpl_fixture","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	)
	for _, tc := range []struct {
		name, first string
		wantRetry   bool
		secondError bool
	}{
		{"invalid_type", invalid, true, false},
		{"validation_list", validation, true, false},
		{"second_rejection_stops", invalid, true, true},
		{"partial_output_stops", partial, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(original)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(original))
			response := func(status int, payload string) *http.Response {
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}
			}
			second := response(http.StatusOK, success)
			if tc.secondError {
				second = response(http.StatusBadRequest, invalid)
			}
			upstream := &httpUpstreamRecorder{
				responses: []*http.Response{response(http.StatusBadRequest, tc.first), second},
				resp:      response(http.StatusTeapot, `{}`),
			}
			account := rawChatCompletionsTestAccount()
			account.Credentials["base_url"] = base
			account.Credentials["model_mapping"] = map[string]any{"fixture-chat": "gpt-5.4"}
			account.Extra = map[string]any{
				openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
				openai_compat.ExtraKeyResponsesSupported: true,
			}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, body, "", "")

			wantCalls := 1
			if tc.wantRetry {
				wantCalls = 2
			}
			require.Len(t, upstream.requests, wantCalls)
			require.Equal(t, base+"/responses", upstream.requests[0].URL.String())
			require.True(t, gjson.GetBytes(upstream.bodies[0], "input").IsArray())
			require.Equal(t, "gpt-5.4", gjson.GetBytes(upstream.bodies[0], "model").String())
			require.Equal(t, original, string(body))
			if tc.wantRetry {
				require.Equal(t, base+"/chat/completions", upstream.requests[1].URL.String())
				require.JSONEq(t, mapped, string(upstream.bodies[1]))
			}
			if !tc.wantRetry || tc.secondError {
				require.Error(t, err)
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "ok", gjson.Get(rec.Body.String(), "choices.0.message.content").String())
			require.Equal(t, 3, result.Usage.InputTokens)
			require.Equal(t, 2, result.Usage.OutputTokens)
		})
	}
}

func TestOpenAIChatAC148CommittedDownstreamSSENoReplay(t *testing.T) {
	const (
		base     = "https://compat.fixture.invalid/api/v4"
		original = `{"model":"fixture-chat","messages":[{"role":"user","content":"hello"}],"stream":true}`
		invalid  = `{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`
		prefix   = "data: {\"id\":\"chatcmpl_prefix\"}\n\n"
	)
	body := []byte(original)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(original))
	// Commit the downstream SSE stream before the upstream 400 arrives.
	_, _ = c.Writer.WriteString(prefix)
	c.Writer.Flush()
	upstream := &httpUpstreamRecorder{
		resp: &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(invalid))},
	}
	account := rawChatCompletionsTestAccount()
	account.Credentials["base_url"] = base
	account.Credentials["model_mapping"] = map[string]any{"fixture-chat": "gpt-5.4"}
	account.Extra = map[string]any{
		openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
		openai_compat.ExtraKeyResponsesSupported: true,
	}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, body, "", "")

	// Committed output must not trigger the chat-completions replay.
	require.Len(t, upstream.requests, 1)
	require.Equal(t, base+"/responses", upstream.requests[0].URL.String())
	require.Error(t, err)
	require.Nil(t, result)
	require.True(t, strings.HasPrefix(rec.Body.String(), prefix))
	require.Contains(t, rec.Body.String(), `"invalid_request_error"`)
	require.NotContains(t, rec.Body.String(), "[DONE]")
	require.NotContains(t, rec.Body.String(), `"ok"`)
}

func TestOpenAIChatAC148StreamingStructuredInputRejection(t *testing.T) {
	const (
		base     = "https://compat.fixture.invalid/api/v4"
		original = `{"model":"fixture-chat","messages":[{"role":"user","content":"hello"}],"stream":true}`
		invalid  = `{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`
		partial  = `{"output":[{"type":"message","content":[{"type":"output_text","text":"partial"}]}],"error":{"code":"invalid_type","param":"input","message":"Expected a string, but got an array instead."}}`
		stream   = "data: {\"id\":\"chatcmpl_fixture\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5.4\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"id\":\"chatcmpl_fixture\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5.4\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"
	)
	for _, tc := range []struct {
		name, first string
		wantRetry   bool
	}{
		{"invalid_type_retries_once_before_output", invalid, true},
		{"partial_output_no_replay", partial, false},
		{"duplicate_nested_param_no_replay", `{"error":{"code":"invalid_type","param":"input","param":"model","message":"Expected a string, but got an array instead."}}`, false},
		{"conflicting_root_param_no_replay", `{"param":"model","error":{"code":"invalid_type","param":"input","message":"Expected a string, but got an array instead."}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(original)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(original))
			response := func(status int, contentType, payload string) *http.Response {
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(payload))}
			}
			upstream := &httpUpstreamRecorder{
				responses: []*http.Response{
					response(http.StatusBadRequest, "application/json", tc.first),
					response(http.StatusOK, "text/event-stream", stream),
				},
				resp: response(http.StatusTeapot, "application/json", `{}`),
			}
			account := rawChatCompletionsTestAccount()
			account.Credentials["base_url"] = base
			account.Credentials["model_mapping"] = map[string]any{"fixture-chat": "gpt-5.4"}
			account.Extra = map[string]any{
				openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
				openai_compat.ExtraKeyResponsesSupported: true,
			}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, body, "", "")

			wantCalls := 1
			if tc.wantRetry {
				wantCalls = 2
			}
			require.Len(t, upstream.requests, wantCalls)
			require.Equal(t, base+"/responses", upstream.requests[0].URL.String())
			require.True(t, gjson.GetBytes(upstream.bodies[0], "input").IsArray())
			require.Equal(t, original, string(body))
			if !tc.wantRetry {
				require.Error(t, err)
				require.Nil(t, result)
				return
			}
			require.Equal(t, base+"/chat/completions", upstream.requests[1].URL.String())
			require.Equal(t, "gpt-5.4", gjson.GetBytes(upstream.bodies[1], "model").String())
			require.True(t, gjson.GetBytes(upstream.bodies[1], "stream").Bool())
			require.Equal(t, "hello", gjson.GetBytes(upstream.bodies[1], "messages.0.content").String())
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), `"ok"`)
			require.Contains(t, rec.Body.String(), "[DONE]")
		})
	}
}
