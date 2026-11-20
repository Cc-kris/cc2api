package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 本文件补充 V06-AC146 的流式协议证据：正常流的 SSE 帧格式、
// 图片输入边界。上游为进程内合成 transport，不访问网络，也不使用真实凭据。

const ac146StreamModel = "gemini-3.1-pro-high"

const ac146StreamTextChunk = `data: {"response":{"responseId":"stream-fixture","candidates":[{"content":{"parts":[{"text":"Hel"}]}}]}}` + "\n\n"

const ac146StreamFinalChunk = `data: {"response":{"responseId":"stream-fixture","candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}` + "\n\n"

// ac146StreamServe 复用 AC146 handler 夹具的请求构造方式，返回响应记录器与上游桩。
func ac146StreamServe(t *testing.T, path string, handle func(*GatewayHandler, *gin.Context), steps []streamBillingUpstreamStep, body string) (*httptest.ResponseRecorder, *streamBillingHarness, *ac146AntigravityUpstream) {
	t.Helper()
	return ac146ServeWithModelMapping(t, path, handle, steps, body, map[string]any{ac146StreamModel: ac146StreamModel})
}

func ac146ServeWithModelMapping(t *testing.T, path string, handle func(*GatewayHandler, *gin.Context), steps []streamBillingUpstreamStep, body string, modelMapping map[string]any) (*httptest.ResponseRecorder, *streamBillingHarness, *ac146AntigravityUpstream) {
	t.Helper()
	account := newStreamBillingAccount(1471, 0, 1)
	account.Platform, account.Type = service.PlatformAntigravity, service.AccountTypeOAuth
	account.Credentials = map[string]any{
		"access_token":  "synthetic-ac146-access-token",
		"project_id":    "fixture-project",
		"model_mapping": modelMapping,
	}
	h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
		account.ID: steps,
	})
	t.Cleanup(h.cleanup)
	h.group.Platform = service.PlatformAntigravity
	provider := service.NewAntigravityTokenProvider(nil, nil, nil)
	upstream := &ac146AntigravityUpstream{streamBillingUpstream: h.upstream}
	settings := service.NewSettingService(nil, nil)
	h.handler.antigravityGatewayService = service.NewAntigravityGatewayService(nil, nil, nil, provider, nil, upstream, settings, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.apiKey.Group)
	c.Request = req.WithContext(context.WithValue(ctx, ctxkey.RequestID, "ac146-stream-client-request"))
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	handle(h.handler, c)
	return w, h, upstream
}

// requireExactSSEFrames 断言 body 是若干完整帧：每帧以单个空行结束，且没有多余空白行。
func requireExactSSEFrames(t *testing.T, body string) []string {
	t.Helper()
	require.True(t, strings.HasSuffix(body, "\n\n"), "stream must end with a blank line: %q", body)
	require.NotContains(t, strings.TrimSuffix(body, "\n\n"), "\n\n\n", "no extra blank line between frames")
	frames := strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n")
	for _, frame := range frames {
		require.True(t, strings.HasPrefix(frame, "data: ") || strings.HasPrefix(frame, "event: "), "unexpected frame prefix: %q", frame)
	}
	return frames
}

func TestV06AC146AntigravityCompatNormalStreamFraming(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("chat completions emits data frames and one DONE", func(t *testing.T) {
		steps := []streamBillingUpstreamStep{{body: ac146StreamTextChunk + ac146StreamFinalChunk}}
		w, h, upstream := ac146StreamServe(t, "/v1/chat/completions", (*GatewayHandler).ChatCompletions, steps,
			`{"model":"`+ac146StreamModel+`","stream":true,"messages":[{"role":"user","content":"hello"}]}`)

		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
		frames := requireExactSSEFrames(t, w.Body.String())
		require.Equal(t, "data: [DONE]", frames[len(frames)-1], "[DONE] must be the terminal frame")
		require.Equal(t, 1, strings.Count(w.Body.String(), "data: [DONE]"))

		var text strings.Builder
		for _, frame := range frames[:len(frames)-1] {
			payload := strings.TrimPrefix(frame, "data: ")
			require.True(t, gjson.Valid(payload), "frame payload must be JSON: %q", payload)
			require.Equal(t, "chat.completion.chunk", gjson.Get(payload, "object").String())
			text.WriteString(gjson.Get(payload, "choices.0.delta.content").String())
		}
		require.Equal(t, "Hello", text.String(), "streamed deltas must concatenate to the upstream text")
		require.Equal(t, []string{"/v1internal:streamGenerateContent"}, upstream.paths)
		require.Equal(t, 1, h.upstream.callCount(1471))
		_, billingCalls := h.billing.snapshot()
		require.Equal(t, 1, billingCalls)
	})

	t.Run("responses emits paired event and data frames", func(t *testing.T) {
		steps := []streamBillingUpstreamStep{{body: ac146StreamTextChunk + ac146StreamFinalChunk}}
		w, h, _ := ac146StreamServe(t, "/v1/responses", (*GatewayHandler).Responses, steps,
			`{"model":"`+ac146StreamModel+`","stream":true,"input":"hello"}`)

		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		// 每个 Responses 事件是一个块：第一行 event:，第二行 data:，块之间仅一个空行。
		blocks := requireExactSSEFrames(t, w.Body.String())
		for i, block := range blocks {
			lines := strings.Split(block, "\n")
			require.Len(t, lines, 2, "block %d must be exactly event and data lines: %q", i, block)
			require.True(t, strings.HasPrefix(lines[0], "event: "), "block %d must start with event:", i)
			require.True(t, strings.HasPrefix(lines[1], "data: "), "block %d must carry data:", i)
			require.True(t, gjson.Valid(strings.TrimPrefix(lines[1], "data: ")), "block %d payload must be JSON", i)
		}
		require.Contains(t, w.Body.String(), "event: response.completed")
		_, billingCalls := h.billing.snapshot()
		require.Equal(t, 1, billingCalls)
	})
}

func TestV06AC146AntigravityCompatImageInputBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const dataURL = "data:image/png;base64,aVZCT1J3MEtHZ29BQUFBTlNVaEVVZ0FBQUFFQUFBQUJDQVlBQUFBZjhPbkFBQUFBQ2tsRVFWUjQydw=="
	const imageRequest = `{"model":"` + ac146StreamModel + `","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"` + dataURL + `"}}]}]}`

	w, h, upstream := ac146StreamServe(t, "/v1/chat/completions", (*GatewayHandler).ChatCompletions,
		[]streamBillingUpstreamStep{{body: ac146StreamTextChunk + ac146StreamFinalChunk}}, imageRequest)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"/v1internal:streamGenerateContent"}, upstream.paths)

	// 上游收到的是 Gemini 形式的 inlineData，且 base64 载荷与客户端 data URL 一致；
	// 客户端的 image_url 形式不得原样透传到上游。
	require.Len(t, h.upstream.requests, 1)
	upstreamBody := string(h.upstream.requests[0].body)
	require.Contains(t, upstreamBody, `"inlineData"`)
	require.Contains(t, upstreamBody, `"mimeType":"image/png"`)
	require.Contains(t, upstreamBody, "aVZCT1J3MEtHZ29BQUFBTlNVaEVVZ0FBQUFFQUFBQUJDQVlBQUFBZjhPbkFBQUFBQ2tsRVFWUjQydw==")
	require.NotContains(t, upstreamBody, "image_url")
	require.NotContains(t, upstreamBody, "data:image/png;base64")

	frames := requireExactSSEFrames(t, w.Body.String())
	require.Equal(t, "data: [DONE]", frames[len(frames)-1])
	_, billingCalls := h.billing.snapshot()
	require.Equal(t, 1, billingCalls, "image request must bill exactly once")
}

func TestV06AC146AntigravityCompatResponsesImageInputBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const dataURL = "data:image/png;base64,aVZCT1J3MEtHZ29BQUFBTlNVaEVVZ0FBQUFFQUFBQUJDQVlBQUFBZjhPbkFBQUFBQ2tsRVFWUjQydw=="
	const imageRequest = `{"model":"` + ac146StreamModel + `","stream":true,"input":[{"role":"user","content":[{"type":"input_text","text":"describe"},{"type":"input_image","image_url":"` + dataURL + `"}]}]}`

	w, h, upstream := ac146StreamServe(t, "/v1/responses", (*GatewayHandler).Responses,
		[]streamBillingUpstreamStep{{body: ac146StreamTextChunk + ac146StreamFinalChunk}}, imageRequest)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"/v1internal:streamGenerateContent"}, upstream.paths)

	// Responses input_image 必须转换为 Gemini inlineData，base64 载荷与客户端一致，
	// 客户端的 input_image 与 data URL 形式都不得原样透传到上游。
	require.Len(t, h.upstream.requests, 1)
	upstreamBody := string(h.upstream.requests[0].body)
	require.Contains(t, upstreamBody, `"inlineData"`)
	require.Contains(t, upstreamBody, `"mimeType":"image/png"`)
	require.Contains(t, upstreamBody, "aVZCT1J3MEtHZ29BQUFBTlNVaEVVZ0FBQUFFQUFBQUJDQVlBQUFBZjhPbkFBQUFBQ2tsRVFWUjQydw==")
	require.NotContains(t, upstreamBody, "input_image")
	require.NotContains(t, upstreamBody, "data:image/png;base64")

	blocks := requireExactSSEFrames(t, w.Body.String())
	for i, block := range blocks {
		lines := strings.Split(block, "\n")
		require.Len(t, lines, 2, "block %d must be exactly event and data lines: %q", i, block)
		require.True(t, strings.HasPrefix(lines[0], "event: "), "block %d must start with event:", i)
		require.True(t, strings.HasPrefix(lines[1], "data: "), "block %d must carry data:", i)
	}
	require.Contains(t, w.Body.String(), "event: response.completed")
	_, billingCalls := h.billing.snapshot()
	require.Equal(t, 1, billingCalls, "responses image request must bill exactly once")
}

func TestV06AC146AntigravityCompatResponsesUsesMappedReasoningPolicy(t *testing.T) {
	// All cases send the same client model and sampling values. Only the account's
	// mapping and the presence of mixed declarations change between cases.
	const clientModel = "gemini-2.5-flash"
	const request = `{"model":"` + clientModel + `","input":"hello","max_output_tokens":512,"temperature":0.25,"top_p":0.75`
	const mixedTools = `,"tools":[{"type":"function","name":"fixture_function","parameters":{"type":"object","properties":{}}},{"type":"web_search"}]`
	for _, tc := range []struct {
		name, mappedModel, tools, wantGeneration string
	}{
		{"reasoning_without_tools", ac146StreamModel, "", `{"maxOutputTokens":512}`},
		{"reasoning_with_mixed_tools", ac146StreamModel, mixedTools, `{"maxOutputTokens":512}`},
		{"ordinary_model_retains_sampling", clientModel, "", `{"maxOutputTokens":512,"temperature":0.25,"topP":0.75}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The upstream returns only a text completion; it never executes a tool.
			steps := []streamBillingUpstreamStep{{body: ac146StreamFinalChunk}}
			w, h, upstream := ac146ServeWithModelMapping(t, "/v1/responses", (*GatewayHandler).Responses, steps,
				request+tc.tools+"}", map[string]any{clientModel: tc.mappedModel})
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, "lo", gjson.GetBytes(w.Body.Bytes(), "output.0.content.0.text").String())
			require.Equal(t, []string{"/v1internal:streamGenerateContent"}, upstream.paths)
			require.Len(t, h.upstream.requests, 1)
			wire := gjson.ParseBytes(h.upstream.requests[0].body)
			require.Equal(t, tc.mappedModel, wire.Get("model").String())
			require.JSONEq(t, tc.wantGeneration, wire.Get("request.generationConfig").Raw)

			toolConfig := wire.Get("request.toolConfig")
			tools := wire.Get("request.tools")
			if tc.tools == "" {
				require.False(t, toolConfig.Exists(), "must omit toolConfig rather than send an empty object")
				require.False(t, tools.Exists())
				return
			}
			require.Equal(t, gjson.True, toolConfig.Get("includeServerSideToolInvocations").Type)
			require.Len(t, tools.Array(), 2)
			require.Equal(t, "fixture_function", tools.Get("0.functionDeclarations.0.name").String())
			require.True(t, tools.Get("1.googleSearch").IsObject())
		})
	}
}
