//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func nativeAnthropicBridgeTestAccount(protocol string, rules []any) *Account {
	creds := map[string]any{
		"api_key":      "sk-bridge-key",
		"api_protocol": protocol,
		"api_base_urls": map[string]any{
			APIProtocolChatCompletions: "https://chat.bridge.example/v1",
			APIProtocolResponses:       "https://resp.bridge.example/v1",
			APIProtocolAnthropic:       "https://anth.bridge.example",
		},
	}
	if rules != nil {
		creds["protocol_rules"] = rules
	}
	return &Account{
		ID:          950,
		Platform:    PlatformKimi,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: creds,
	}
}

func nativeAnthropicBridgeGinCtx(path string, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

func nativeAnthropicSSEResp(sseBody string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"req-stream-1"}},
		Body:       io.NopCloser(strings.NewReader(sseBody)),
	}
}

func nativeAnthropicJSONResp(model string, usage apicompat.AnthropicUsage) *http.Response {
	payload, _ := json.Marshal(map[string]any{
		"id":          "msg_bridge_1",
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"content":     []map[string]any{{"type": "text", "text": "bridge-ok"}},
		"stop_reason": "end_turn",
		"usage": map[string]any{
			"input_tokens":                usage.InputTokens,
			"output_tokens":               usage.OutputTokens,
			"cache_read_input_tokens":     usage.CacheReadInputTokens,
			"cache_creation_input_tokens": usage.CacheCreationInputTokens,
		},
	})
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"req-json-1"}},
		Body:       io.NopCloser(bytes.NewReader(payload)),
	}
}

// P1-R2-01：验证 Responses→Anthropic 与 Chat→Anthropic 两条流式桥接的 6 种生命周期边界：
// 正常 message_stop、上游 error 事件、截断 EOF、空流、损坏 JSON、以及 context 取消。
func TestNativeAnthropicBridgeStreamingLifecycle(t *testing.T) {
	const (
		validSSE = "" +
			"event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"msg_s1","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":25,"output_tokens":0,"cache_read_input_tokens":75,"cache_creation_input_tokens":50}}}` + "\n\n" +
			"event: content_block_start\n" +
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
			"event: content_block_stop\n" +
			`data: {"type":"content_block_stop","index":0}` + "\n\n" +
			"event: message_delta\n" +
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":35,"cache_read_input_tokens":90}}` + "\n\n" +
			"event: message_stop\n" +
			`data: {"type":"message_stop"}` + "\n\n"

		errorAfterDeltaSSE = "" +
			"event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"msg_err","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
			"event: content_block_start\n" +
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n" +
			"event: error\n" +
			`data: {"type":"error","error":{"type":"overloaded_error","message":"Upstream overloaded"}}` + "\n\n"

		truncatedEOFSSE = "" +
			"event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"msg_trunc","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
			"event: content_block_start\n" +
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n"

		emptyPingOnlySSE = "event: ping\ndata: {\"type\":\"ping\"}\n\n"

		malformedJSONSSE = "" +
			"event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"msg_bad","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
			"event: content_block_delta\n" +
			"data: {not-valid-json\n\n"

		orphanMessageStopSSE = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

		trailingGarbageAfterStopSSE = validSSE +
			"event: content_block_delta\n" +
			"data: {corrupt-trailing-json\n\n" +
			"event: error\n" +
			`data: {"type":"error","error":{"type":"overloaded_error","message":"late error after stop"}}` + "\n\n"
	)

	type streamPath struct {
		name    string
		path    string
		body    []byte
		forward func(*OpenAIGatewayService, context.Context, *gin.Context, *Account, []byte) (*OpenAIForwardResult, error)
		isChat  bool
	}
	paths := []streamPath{
		{
			name: "responses_to_anthropic",
			path: "/v1/responses",
			body: []byte(`{"model":"kimi-k2","input":"hi","stream":true}`),
			forward: func(s *OpenAIGatewayService, ctx context.Context, c *gin.Context, a *Account, b []byte) (*OpenAIForwardResult, error) {
				return s.Forward(ctx, c, a, b)
			},
		},
		{
			name: "chat_to_anthropic",
			path: "/v1/chat/completions",
			body: []byte(`{"model":"kimi-k2","messages":[{"role":"user","content":"hi"}],"stream":true}`),
			forward: func(s *OpenAIGatewayService, ctx context.Context, c *gin.Context, a *Account, b []byte) (*OpenAIForwardResult, error) {
				return s.ForwardAsChatCompletions(ctx, c, a, b, "", "")
			},
			isChat: true,
		},
	}

	for _, sp := range paths {
		t.Run(sp.name, func(t *testing.T) {
			account := nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil)

			t.Run("message_stop_succeeds", func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: nativeAnthropicSSEResp(validSSE)}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				c, rec := nativeAnthropicBridgeGinCtx(sp.path, sp.body)

				res, err := sp.forward(svc, context.Background(), c, account, sp.body)
				require.NoError(t, err)
				require.NotNil(t, res)
				require.True(t, res.Stream)
				// InputTokens = 25 (non-cached) + 90 (reconciled cache_read) = 115
				require.Equal(t, OpenAIUsage{
					InputTokens:              115,
					OutputTokens:             35,
					CacheReadInputTokens:     90,
					CacheCreationInputTokens: 50,
				}, res.Usage)
				wire := rec.Body.String()
				if sp.isChat {
					require.Contains(t, wire, `"object":"chat.completion.chunk"`)
					require.Contains(t, wire, `"finish_reason":"stop"`)
					require.Contains(t, wire, "data: [DONE]\n\n")
				} else {
					require.Contains(t, wire, "event: response.completed\n")
					require.NotContains(t, wire, "event: response.failed\n")
				}
			})

			t.Run("trailing_garbage_after_valid_message_stop_ignored", func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: nativeAnthropicSSEResp(trailingGarbageAfterStopSSE)}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				c, rec := nativeAnthropicBridgeGinCtx(sp.path, sp.body)

				res, err := sp.forward(svc, context.Background(), c, account, sp.body)
				require.NoError(t, err, "valid message_stop must finalize once and ignore trailing garbage")
				require.NotNil(t, res)
				wire := rec.Body.String()
				if sp.isChat {
					require.Equal(t, 1, strings.Count(wire, "data: [DONE]\n\n"))
					require.NotContains(t, wire, `"error":`, "must never emit error frame after successful terminal")
				} else {
					require.Equal(t, 1, strings.Count(wire, "event: response.completed\n"))
					require.NotContains(t, wire, "event: response.failed\n", "must never emit response.failed after response.completed")
				}
			})

			t.Run("valid_message_stop_with_same_read_non_eof_error_single_terminal", func(t *testing.T) {
				// 模拟最后一次 Read 同时返回含合法 message_stop 的完整数据与非 EOF 错误，
				// 使 bufio.Scanner 在吐出 message_stop 时 scanner.Err() 已经非 nil；
				// 此时合法终态已成立，绝不能再追加错误事件导致“先成功再失败”双终态。
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: &sameReadErrorBody{
						data: []byte(validSSE),
						err:  errors.New("connection reset by peer"),
					},
				}
				upstream := &httpUpstreamRecorder{resp: resp}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				c, rec := nativeAnthropicBridgeGinCtx(sp.path, sp.body)

				res, err := sp.forward(svc, context.Background(), c, account, sp.body)
				require.NoError(t, err, "valid message_stop must not be overwritten by same-read trailing error")
				require.NotNil(t, res)
				wire := rec.Body.String()
				if sp.isChat {
					require.Equal(t, 1, strings.Count(wire, "data: [DONE]\n\n"))
					require.NotContains(t, wire, `"error":`)
				} else {
					require.Equal(t, 1, strings.Count(wire, "event: response.completed\n"))
					require.NotContains(t, wire, "event: response.failed\n")
				}
			})

			t.Run("precommitted_sse_first_event_failure_emits_sse_error_not_json", func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: nativeAnthropicSSEResp("")}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				c, rec := nativeAnthropicBridgeGinCtx(sp.path, sp.body)
				// 模拟排队心跳已提前提交 200 SSE 响应。
				c.Writer.Header().Set("Content-Type", "text/event-stream")
				_, _ = c.Writer.WriteString(": heartbeat\n\n")
				c.Writer.Flush()
				require.True(t, c.Writer.Written())

				res, err := sp.forward(svc, context.Background(), c, account, sp.body)
				require.Error(t, err)
				require.Nil(t, res)
				wire := rec.Body.String()
				require.NotContains(t, wire, "event: response.completed")
				require.NotContains(t, wire, "data: [DONE]")
				if sp.isChat {
					require.Contains(t, wire, `data: {"error":`, "pre-committed SSE must end with Chat SSE error frame, not bare JSON")
				} else {
					require.Contains(t, wire, "event: response.failed\n", "pre-committed SSE must end with response.failed SSE event, not bare JSON")
				}
			})

			for _, failCase := range []struct {
				name        string
				sse         string
				wantErrPart string
				wantCode    string
				uncommitted bool
				cancelCtx   bool
			}{
				{
					name:        "upstream_error_event",
					sse:         errorAfterDeltaSSE,
					wantErrPart: "overloaded_error",
					wantCode:    "overloaded_error",
				},
				{
					name:        "truncated_eof",
					sse:         truncatedEOFSSE,
					wantErrPart: "before message_stop",
					wantCode:    "stream_incomplete",
				},
				{
					name:        "empty_stream",
					sse:         "",
					wantErrPart: "without events",
					wantCode:    "server_error",
					uncommitted: true,
				},
				{
					name:        "ping_only_empty_stream",
					sse:         emptyPingOnlySSE,
					wantErrPart: "without events",
					wantCode:    "server_error",
					uncommitted: true,
				},
				{
					name:        "malformed_json",
					sse:         malformedJSONSSE,
					wantErrPart: "parse native Anthropic stream event",
					wantCode:    "stream_malformed_event",
				},
				{
					name:        "orphan_message_stop_without_message_start",
					sse:         orphanMessageStopSSE,
					wantErrPart: "without message_start",
					wantCode:    "stream_incomplete",
					uncommitted: true,
				},
				{
					name:        "context_cancelled",
					sse:         truncatedEOFSSE,
					wantErrPart: "context canceled",
					wantCode:    "request_cancelled",
					cancelCtx:   true,
					uncommitted: true,
				},
			} {
				t.Run(failCase.name, func(t *testing.T) {
					upstream := &httpUpstreamRecorder{resp: nativeAnthropicSSEResp(failCase.sse)}
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
					c, rec := nativeAnthropicBridgeGinCtx(sp.path, sp.body)

					ctx := context.Background()
					if failCase.cancelCtx {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}

					res, err := sp.forward(svc, ctx, c, account, sp.body)
					require.Error(t, err)
					require.Contains(t, err.Error(), failCase.wantErrPart)
					require.Nil(t, res, "failed stream must not return a fake successful result")

					wire := rec.Body.String()
					require.NotContains(t, wire, "event: response.completed", "must never synthesize response.completed on failure")
					require.NotContains(t, wire, "data: [DONE]", "must never emit [DONE] on failure")
					require.NotContains(t, wire, `"finish_reason":"stop"`, "must never synthesize finish_reason=stop on failure")
					if failCase.uncommitted {
						require.Equal(t, http.StatusBadGateway, rec.Code)
					} else if sp.isChat {
						require.Contains(t, wire, `"error":`)
						require.Contains(t, wire, failCase.wantCode)
					} else {
						require.Contains(t, wire, "event: response.failed\n")
						require.Contains(t, wire, failCase.wantCode)
					}
				})
			}
		})
	}
}

// P1-R2-02：验证 anthropicUsageToOpenAIUsage 与 OpenAIGatewayService.RecordUsage 计费链路直连，
// 覆盖无缓存、仅缓存读、仅缓存写、读写同时存在及流式 message_start/message_delta 合并，
// 确保普通输入 token 不被二次扣减归零。
func TestNativeAnthropicBridgeUsageBillingNoDoubleDeduction(t *testing.T) {
	// 构造确定性单价模型，方便验证实际输入 / 缓存读 / 缓存写 / 输出的每一项金额。
	pricing := &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"kimi-k2": {
				InputCostPerToken:           1e-6,   // $1 / 1M non-cached input
				OutputCostPerToken:          2e-6,   // $2 / 1M output
				CacheReadInputTokenCost:     0.1e-6, // $0.1 / 1M cache read
				CacheCreationInputTokenCost: 1.25e-6, // $1.25 / 1M cache write
			},
		},
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := NewBillingService(cfg, pricing)

	cases := []struct {
		name              string
		anthropicUsage    apicompat.AnthropicUsage
		wantOpenAIInput   int
		wantBilledInput   int
		wantBilledRead    int
		wantBilledWrite   int
		wantBilledOutput  int
	}{
		{
			name:             "no_cache",
			anthropicUsage:   apicompat.AnthropicUsage{InputTokens: 100, OutputTokens: 40},
			wantOpenAIInput:  100,
			wantBilledInput:  100,
			wantBilledOutput: 40,
		},
		{
			name:             "cache_read_only",
			anthropicUsage:   apicompat.AnthropicUsage{InputTokens: 20, OutputTokens: 40, CacheReadInputTokens: 80},
			wantOpenAIInput:  100,
			wantBilledInput:  20,
			wantBilledRead:   80,
			wantBilledOutput: 40,
		},
		{
			name:             "cache_write_only",
			anthropicUsage:   apicompat.AnthropicUsage{InputTokens: 20, OutputTokens: 40, CacheCreationInputTokens: 60},
			wantOpenAIInput:  20,
			wantBilledInput:  20,
			wantBilledWrite:  60,
			wantBilledOutput: 40,
		},
		{
			name:             "cache_read_and_write",
			anthropicUsage:   apicompat.AnthropicUsage{InputTokens: 20, OutputTokens: 40, CacheReadInputTokens: 80, CacheCreationInputTokens: 60},
			wantOpenAIInput:  100,
			wantBilledInput:  20,
			wantBilledRead:   80,
			wantBilledWrite:  60,
			wantBilledOutput: 40,
		},
	}

	for _, tc := range cases {
		for _, mode := range []string{"responses_json", "chat_json", "responses_stream", "chat_stream"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				var resp *http.Response
				if strings.HasSuffix(mode, "_json") {
					resp = nativeAnthropicJSONResp("kimi-k2", tc.anthropicUsage)
				} else {
					sse := fmt.Sprintf(
						"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_b\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"kimi-k2\",\"content\":[],\"usage\":{\"input_tokens\":%d,\"output_tokens\":0,\"cache_read_input_tokens\":%d,\"cache_creation_input_tokens\":%d}}}\n\n"+
							"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
							"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"+
							"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
							"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":%d}}\n\n"+
							"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
						tc.anthropicUsage.InputTokens,
						tc.anthropicUsage.CacheReadInputTokens,
						tc.anthropicUsage.CacheCreationInputTokens,
						tc.anthropicUsage.OutputTokens,
					)
					resp = nativeAnthropicSSEResp(sse)
				}

				upstream := &httpUpstreamRecorder{resp: resp}
				usageRepo := &captureOpenAIUsageLogRepo{}
				svc := &OpenAIGatewayService{
					cfg:             cfg,
					httpUpstream:    upstream,
					billingService:  billing,
					usageLogRepo:    usageRepo,
					deferredService: &DeferredService{},
				}
				acct := nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil)
				isStream := strings.HasSuffix(mode, "_stream")
				var (
					res *OpenAIForwardResult
					err error
				)
				if strings.HasPrefix(mode, "responses_") {
					body := []byte(fmt.Sprintf(`{"model":"kimi-k2","input":"hi","stream":%t}`, isStream))
					c, _ := nativeAnthropicBridgeGinCtx("/v1/responses", body)
					res, err = svc.Forward(context.Background(), c, acct, body)
				} else {
					body := []byte(fmt.Sprintf(`{"model":"kimi-k2","messages":[{"role":"user","content":"hi"}],"stream":%t}`, isStream))
					c, _ := nativeAnthropicBridgeGinCtx("/v1/chat/completions", body)
					res, err = svc.ForwardAsChatCompletions(context.Background(), c, acct, body, "", "")
				}
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, tc.wantOpenAIInput, res.Usage.InputTokens)
				require.Equal(t, tc.wantBilledRead, res.Usage.CacheReadInputTokens)
				require.Equal(t, tc.wantBilledWrite, res.Usage.CacheCreationInputTokens)
				require.Equal(t, tc.wantBilledOutput, res.Usage.OutputTokens)

				// 直连 OpenAIGatewayService.RecordUsage，验证落账的 InputTokens 未被重复扣减归零。
				err = svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
					Result:  res,
					APIKey:  &APIKey{ID: 1, UserID: 2},
					User:    &User{ID: 2, Balance: 100},
					Account: acct,
				})
				require.NoError(t, err)
				require.Len(t, usageRepo.logs, 1)
				logged := usageRepo.logs[0]
				require.Equal(t, tc.wantBilledInput, logged.InputTokens, "non-cached input tokens must not be double-deducted")
				require.Equal(t, tc.wantBilledRead, logged.CacheReadTokens)
				require.Equal(t, tc.wantBilledWrite, logged.CacheCreationTokens)
				require.Equal(t, tc.wantBilledOutput, logged.OutputTokens)
				wantCost := float64(tc.wantBilledInput)*1e-6 +
					float64(tc.wantBilledOutput)*2e-6 +
					float64(tc.wantBilledRead)*0.1e-6 +
					float64(tc.wantBilledWrite)*1.25e-6
				require.InDelta(t, wantCost, logged.TotalCost, 1e-12)
			})
		}
	}

	// 5. 流式 message_start + message_delta 增量更新直连 RecordUsage 落账校验。
	for _, streamKind := range []string{"responses_stream", "chat_stream"} {
		t.Run("stream_message_start_delta_update/"+streamKind, func(t *testing.T) {
			const sse = "" +
				"event: message_start\n" +
				`data: {"type":"message_start","message":{"id":"msg_delta","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":25,"output_tokens":0,"cache_read_input_tokens":75,"cache_creation_input_tokens":50}}}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":0}` + "\n\n" +
				"event: message_delta\n" +
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":35,"cache_read_input_tokens":90,"cache_creation_input_tokens":60}}` + "\n\n" +
				"event: message_stop\n" +
				`data: {"type":"message_stop"}` + "\n\n"

			upstream := &httpUpstreamRecorder{resp: nativeAnthropicSSEResp(sse)}
			usageRepo := &captureOpenAIUsageLogRepo{}
			svc := &OpenAIGatewayService{
				cfg:             cfg,
				httpUpstream:    upstream,
				billingService:  billing,
				usageLogRepo:    usageRepo,
				deferredService: &DeferredService{},
			}
			acct := nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil)
			var (
				res *OpenAIForwardResult
				err error
			)
			if streamKind == "responses_stream" {
				body := []byte(`{"model":"kimi-k2","input":"hi","stream":true}`)
				c, _ := nativeAnthropicBridgeGinCtx("/v1/responses", body)
				res, err = svc.Forward(context.Background(), c, acct, body)
			} else {
				body := []byte(`{"model":"kimi-k2","messages":[{"role":"user","content":"hi"}],"stream":true}`)
				c, _ := nativeAnthropicBridgeGinCtx("/v1/chat/completions", body)
				res, err = svc.ForwardAsChatCompletions(context.Background(), c, acct, body, "", "")
			}
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, OpenAIUsage{
				InputTokens:              115, // 25 non-cached + 90 cache_read
				OutputTokens:             35,
				CacheReadInputTokens:     90,
				CacheCreationInputTokens: 60,
			}, res.Usage)

			err = svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
				Result:  res,
				APIKey:  &APIKey{ID: 1, UserID: 2},
				User:    &User{ID: 2, Balance: 100},
				Account: acct,
			})
			require.NoError(t, err)
			require.Len(t, usageRepo.logs, 1)
			logged := usageRepo.logs[0]
			require.Equal(t, 25, logged.InputTokens)
			require.Equal(t, 90, logged.CacheReadTokens)
			require.Equal(t, 60, logged.CacheCreationTokens)
			require.Equal(t, 35, logged.OutputTokens)
			wantCost := 25*1e-6 + 35*2e-6 + 90*0.1e-6 + 60*1.25e-6
			require.InDelta(t, wantCost, logged.TotalCost, 1e-12)
		})
	}
}

type captureOpenAIUsageLogRepo struct {
	UsageLogRepository
	logs []*UsageLog
}

func (r *captureOpenAIUsageLogRepo) Create(_ context.Context, log *UsageLog) (bool, error) {
	r.logs = append(r.logs, log)
	return true, nil
}

// P1-R2-03：/v1/chat/completions 入口无论请求体为 Chat 还是 Responses 形状、无论固定
// api_protocol=anthropic 还是规则命中 anthropic，上游均保留完整输入且下游始终输出 Chat 协议。
func TestNativeAnthropicBridgeChatIngressResponsesShapeMatrix(t *testing.T) {
	const streamSSE = "" +
		"event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_cc","type":"message","role":"assistant","model":"kimi-anth-1","content":[],"usage":{"input_tokens":12,"output_tokens":0,"cache_read_input_tokens":8}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"chat-stream-ok"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":6}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	rule := []any{map[string]any{"pattern": "kimi-anth-*", "protocol": APIProtocolAnthropic}}

	cases := []struct {
		name          string
		protocol      string
		rules         []any
		body          string
		wantInputText string
		stream        bool
	}{
		{
			name:          "fixed_anthropic_chat_body_json",
			protocol:      APIProtocolAnthropic,
			body:          `{"model":"kimi-anth-1","stream":false,"messages":[{"role":"user","content":"fixed-chat-msg"}]}`,
			wantInputText: "fixed-chat-msg",
		},
		{
			name:          "fixed_anthropic_responses_shape_json",
			protocol:      APIProtocolAnthropic,
			body:          `{"model":"kimi-anth-1","stream":false,"input":"cursor-fixed-input"}`,
			wantInputText: "cursor-fixed-input",
		},
		{
			name:          "rule_anthropic_responses_shape_json",
			protocol:      APIProtocolAdaptive,
			rules:         rule,
			body:          `{"model":"kimi-anth-1","stream":false,"input":"cursor-rule-input"}`,
			wantInputText: "cursor-rule-input",
		},
		{
			name:          "rule_anthropic_responses_shape_stream",
			protocol:      APIProtocolAdaptive,
			rules:         rule,
			body:          `{"model":"kimi-anth-1","stream":true,"input":"cursor-stream-input"}`,
			wantInputText: "cursor-stream-input",
			stream:        true,
		},
		{
			name:          "rule_anthropic_chat_body_stream",
			protocol:      APIProtocolAdaptive,
			rules:         rule,
			body:          `{"model":"kimi-anth-1","stream":true,"messages":[{"role":"user","content":"rule-chat-stream"}]}`,
			wantInputText: "rule-chat-stream",
			stream:        true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resp *http.Response
			if tc.stream {
				resp = nativeAnthropicSSEResp(streamSSE)
			} else {
				resp = nativeAnthropicJSONResp("kimi-anth-1", apicompat.AnthropicUsage{InputTokens: 12, OutputTokens: 6, CacheReadInputTokens: 8})
			}
			upstream := &httpUpstreamRecorder{resp: resp}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			acct := nativeAnthropicBridgeTestAccount(tc.protocol, tc.rules)
			c, rec := nativeAnthropicBridgeGinCtx("/v1/chat/completions", []byte(tc.body))

			res, err := svc.ForwardAsChatCompletions(context.Background(), c, acct, []byte(tc.body), "", "")
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "https://anth.bridge.example/v1/messages", upstream.lastReq.URL.String())
			require.Contains(t, string(upstream.lastBody), tc.wantInputText, "upstream Anthropic request must preserve input text")
			require.True(t, gjson.GetBytes(upstream.lastBody, "messages").IsArray())
			require.Equal(t, OpenAIUsage{InputTokens: 20, OutputTokens: 6, CacheReadInputTokens: 8}, res.Usage)

			wire := rec.Body.String()
			if tc.stream {
				require.Contains(t, wire, `"object":"chat.completion.chunk"`)
				require.Contains(t, wire, "chat-stream-ok")
				require.Contains(t, wire, "data: [DONE]\n\n")
				require.NotContains(t, wire, "event: response.completed", "Chat ingress must never emit Responses SSE")
			} else {
				require.Equal(t, "chat.completion", gjson.Get(wire, "object").String(), "Chat ingress must emit Chat JSON, never Responses JSON")
				require.Equal(t, "bridge-ok", gjson.Get(wire, "choices.0.message.content").String())
			}
		})
	}
}

// P1-R2-03 尾项：非 failover 上游 HTTP 4xx/5xx 返回 OpenAI 错误信封，不泄漏 Anthropic 顶层 type:"error"。
func TestNativeAnthropicBridgeUpstreamHTTPErrorReturnsOpenAIEnvelope(t *testing.T) {
	account := nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil)

	for _, tc := range []struct {
		name           string
		status         int
		upstreamBody   string
		wantErrType    string
		wantErrMessage string
	}{
		{
			name:           "non_failover_400_anthropic_error",
			status:         http.StatusBadRequest,
			upstreamBody:   `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens must be positive"}}`,
			wantErrType:    "invalid_request_error",
			wantErrMessage: "max_tokens must be positive",
		},
		{
			name:           "non_failover_500_cyber_policy",
			status:         http.StatusInternalServerError,
			upstreamBody:   `{"type":"error","error":{"type":"api_error","code":"cyber_policy","message":"blocked by cyber policy"}}`,
			wantErrType:    "api_error",
			wantErrMessage: "blocked by cyber policy",
		},
	} {
		for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
			t.Run(tc.name+path, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(tc.upstreamBody)),
				}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				var (
					body []byte
					res  *OpenAIForwardResult
					err  error
				)
				if path == "/v1/responses" {
					body = []byte(`{"model":"kimi-k2","input":"hi","stream":false}`)
				} else {
					body = []byte(`{"model":"kimi-k2","messages":[{"role":"user","content":"hi"}],"stream":false}`)
				}
				c, rec := nativeAnthropicBridgeGinCtx(path, body)
				if path == "/v1/responses" {
					res, err = svc.Forward(context.Background(), c, account, body)
				} else {
					res, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
				}
				require.Error(t, err)
				require.Nil(t, res)
				require.Equal(t, tc.status, rec.Code)
				wire := rec.Body.String()
				require.False(t, gjson.Get(wire, "type").Exists(), "OpenAI client must not receive Anthropic top-level type:error")
				require.Equal(t, tc.wantErrType, gjson.Get(wire, "error.type").String())
				require.Contains(t, gjson.Get(wire, "error.message").String(), tc.wantErrMessage)
			})
		}
	}
}

// P1-R2-04：Responses→Anthropic、标准 Chat 携带 previous_response_id、以及冷目录聚合平台
// 在请求携带 previous_response_id 时均直接返回 400 且严格 0 次上游调用（含 0 次 /models 请求）。
func TestNativeAnthropicBridgeRejectsPreviousResponseID(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)
	rule := []any{map[string]any{"pattern": "kimi-anth-*", "protocol": APIProtocolAnthropic}}

	cases := []struct {
		name    string
		account *Account
		path    string
		body    string
		useChat bool
	}{
		{
			name:    "fixed_anthropic_responses",
			account: nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil),
			path:    "/v1/responses",
			body:    `{"model":"kimi-anth-1","input":"continue","previous_response_id":"resp_prev_1","stream":false}`,
		},
		{
			name:    "rule_routed_anthropic_responses",
			account: nativeAnthropicBridgeTestAccount(APIProtocolAdaptive, rule),
			path:    "/v1/responses",
			body:    `{"model":"kimi-anth-1","input":"continue","previous_response_id":"resp_prev_2","stream":false}`,
		},
		{
			name:    "chat_ingress_responses_shape_anthropic",
			account: nativeAnthropicBridgeTestAccount(APIProtocolAdaptive, rule),
			path:    "/v1/chat/completions",
			body:    `{"model":"kimi-anth-1","input":"continue","previous_response_id":"resp_prev_3","stream":false}`,
			useChat: true,
		},
		{
			name:    "standard_chat_messages_fixed_anthropic",
			account: nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil),
			path:    "/v1/chat/completions",
			body:    `{"model":"kimi-anth-1","messages":[{"role":"user","content":"continue"}],"previous_response_id":"resp_prev_4","stream":false}`,
			useChat: true,
		},
		{
			name:    "standard_chat_messages_rule_anthropic",
			account: nativeAnthropicBridgeTestAccount(APIProtocolAdaptive, rule),
			path:    "/v1/chat/completions",
			body:    `{"model":"kimi-anth-1","messages":[{"role":"user","content":"continue"}],"previous_response_id":"resp_prev_5","stream":false}`,
			useChat: true,
		},
		{
			name: "cold_catalog_aggregator_profile_rule_anthropic_zero_models_call",
			account: func() *Account {
				a := testCatalogAggregatorAccount(99101)
				a.Credentials["api_base_urls"] = map[string]any{
					APIProtocolChatCompletions: "https://cold-agg-1.example/v1",
					APIProtocolResponses:       "https://cold-agg-1.example/v1",
					APIProtocolAnthropic:       "https://cold-agg-1.example",
				}
				return a
			}(),
			path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-6","input":"continue","previous_response_id":"resp_prev_6","stream":false}`,
		},
		{
			name: "cold_catalog_aggregator_account_rule_anthropic_zero_models_call",
			account: func() *Account {
				a := testCatalogAggregatorAccount(99102)
				a.Credentials["api_base_urls"] = map[string]any{
					APIProtocolChatCompletions: "https://cold-agg-2.example/v1",
					APIProtocolResponses:       "https://cold-agg-2.example/v1",
					APIProtocolAnthropic:       "https://cold-agg-2.example",
				}
				a.Credentials["protocol_rules"] = []any{
					map[string]any{"pattern": "gpt-*", "protocol": APIProtocolAnthropic},
				}
				return a
			}(),
			path: "/v1/responses",
			body: `{"model":"gpt-5.5","input":"continue","previous_response_id":"resp_prev_7","stream":false}`,
		},
		{
			name: "cold_catalog_aggregator_standard_chat_zero_models_call",
			account: func() *Account {
				a := testCatalogAggregatorAccount(99103)
				a.Credentials["api_base_urls"] = map[string]any{
					APIProtocolChatCompletions: "https://cold-agg-3.example/v1",
					APIProtocolResponses:       "https://cold-agg-3.example/v1",
					APIProtocolAnthropic:       "https://cold-agg-3.example",
				}
				return a
			}(),
			path:    "/v1/chat/completions",
			body:    `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"continue"}],"previous_response_id":"resp_prev_8","stream":false}`,
			useChat: true,
		},
		{
			name: "cold_catalog_aggregator_static_responses_zero_models_call",
			account: func() *Account {
				a := testCatalogAggregatorAccount(99104)
				a.Credentials["api_base_urls"] = map[string]any{
					APIProtocolChatCompletions: "https://cold-agg-4.example/v1",
					APIProtocolResponses:       "https://cold-agg-4.example/v1",
					APIProtocolAnthropic:       "https://cold-agg-4.example",
				}
				return a
			}(),
			path: "/v1/responses",
			body: `{"model":"gpt-5.5","input":"continue","previous_response_id":"resp_prev_9","stream":false}`,
		},
		{
			name: "cold_catalog_aggregator_chat_responses_shape_static_responses_zero_models_call",
			account: func() *Account {
				a := testCatalogAggregatorAccount(99105)
				a.Credentials["api_base_urls"] = map[string]any{
					APIProtocolChatCompletions: "https://cold-agg-5.example/v1",
					APIProtocolResponses:       "https://cold-agg-5.example/v1",
					APIProtocolAnthropic:       "https://cold-agg-5.example",
				}
				return a
			}(),
			path:    "/v1/chat/completions",
			body:    `{"model":"gpt-5.5","input":"continue","previous_response_id":"resp_prev_10","stream":false}`,
			useChat: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			c, rec := nativeAnthropicBridgeGinCtx(tc.path, []byte(tc.body))

			var (
				res *OpenAIForwardResult
				err error
			)
			if tc.useChat {
				res, err = svc.ForwardAsChatCompletions(context.Background(), c, tc.account, []byte(tc.body), "", "")
			} else {
				res, err = svc.Forward(context.Background(), c, tc.account, []byte(tc.body))
			}
			require.Error(t, err)
			require.Nil(t, res)
			require.Empty(t, upstream.requests, "must reject previous_response_id with strictly 0 upstream calls (including /models)")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
			require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "previous_response_id is not supported")
		})
	}
}

type sameReadErrorBody struct {
	data []byte
	err  error
	done bool
}

func (r *sameReadErrorBody) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.data)
	return n, r.err
}

func (r *sameReadErrorBody) Close() error { return nil }

func TestNativeAnthropicBridgeMessageStopRequiresClosedFrame(t *testing.T) {
	prefix := "" +
		"event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_s2","type":"message","role":"assistant","model":"kimi-k2","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n"

	type streamPath struct {
		name    string
		path    string
		body    []byte
		forward func(*OpenAIGatewayService, context.Context, *gin.Context, *Account, []byte) (*OpenAIForwardResult, error)
		isChat  bool
	}
	paths := []streamPath{
		{
			name: "responses_to_anthropic",
			path: "/v1/responses",
			body: []byte(`{"model":"kimi-k2","input":"hi","stream":true}`),
			forward: func(s *OpenAIGatewayService, ctx context.Context, c *gin.Context, a *Account, b []byte) (*OpenAIForwardResult, error) {
				return s.Forward(ctx, c, a, b)
			},
		},
		{
			name: "chat_to_anthropic",
			path: "/v1/chat/completions",
			body: []byte(`{"model":"kimi-k2","messages":[{"role":"user","content":"hi"}],"stream":true}`),
			forward: func(s *OpenAIGatewayService, ctx context.Context, c *gin.Context, a *Account, b []byte) (*OpenAIForwardResult, error) {
				return s.ForwardAsChatCompletions(ctx, c, a, b, "", "")
			},
			isChat: true,
		},
	}

	cases := []struct {
		name          string
		gateway       config.GatewayConfig
		tail          string
		wantLimitErr  bool
		wantErrorCode string
	}{
		{
			name:          "unterminated_message_stop_eof_with_newline",
			tail:          "event: message_stop\ndata: {\"type\":\"message_stop\"}\n",
			wantErrorCode: "stream_incomplete",
		},
		{
			name:          "unterminated_message_stop_eof_no_newline",
			tail:          "event: message_stop\ndata: {\"type\":\"message_stop\"}",
			wantErrorCode: "stream_incomplete",
		},
		{
			name:          "message_stop_same_frame_exceeds_line_limit",
			gateway:       config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxLines: 4},
			tail:          "event: message_stop\ndata: {\"type\":\"message_stop\"}\n: extra1\n: extra2\n: extra3\n\n",
			wantLimitErr:  true,
			wantErrorCode: "response_too_large",
		},
		{
			name:          "message_stop_same_frame_exceeds_byte_limit",
			gateway:       config.GatewayConfig{MaxLineSize: 1 << 20, SSEEventMaxBytes: 512},
			tail:          "event: message_stop\ndata: {\"type\":\"message_stop\"}\n:" + strings.Repeat("x", 600) + "\n\n",
			wantLimitErr:  true,
			wantErrorCode: "response_too_large",
		},
	}

	account := nativeAnthropicBridgeTestAccount(APIProtocolAnthropic, nil)
	for _, sp := range paths {
		for _, tc := range cases {
			t.Run(sp.name+"/"+tc.name, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: nativeAnthropicSSEResp(prefix + tc.tail)}
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: tc.gateway}, httpUpstream: upstream}
				c, rec := nativeAnthropicBridgeGinCtx(sp.path, sp.body)

				res, err := sp.forward(svc, context.Background(), c, account, sp.body)
				require.Error(t, err)
				require.Nil(t, res)
				if tc.wantLimitErr {
					require.ErrorIs(t, err, errSSETransportLimit)
				}
				wire := rec.Body.String()
				require.NotContains(t, wire, "event: response.completed", "unclosed/oversized message_stop must never synthesize response.completed")
				require.NotContains(t, wire, "data: [DONE]", "unclosed/oversized message_stop must never emit [DONE]")
				if sp.isChat {
					require.Contains(t, wire, `"error":`)
					require.Contains(t, wire, tc.wantErrorCode)
				} else {
					require.Contains(t, wire, "event: response.failed\n")
					require.Contains(t, wire, tc.wantErrorCode)
				}
			})
		}
	}
}
