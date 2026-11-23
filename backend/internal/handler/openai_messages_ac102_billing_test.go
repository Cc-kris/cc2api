package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const ac102PartialTextSSE = `data: {"id":"chatcmpl-billing","choices":[{"delta":{"content":"visible text"}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-billing","choices":[{"delta":{"content":"more text"}}]}` + "\n\n"
const ac102PartialUsageSSE = `data: {"id":"chatcmpl-billing","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":100}}}` + "\n\n"
const ac102EmptyUsageSSE = `data: {"id":"chatcmpl-billing","choices":[],"usage":{}}` + "\n\n"

const ac102ToolStreamRequest = `{"model":"gpt-5.4","max_tokens":300,"stream":true,` +
	`"messages":[{"role":"user","content":"hello"}],` +
	`"tools":[{"name":"fixture_tool","input_schema":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}],` +
	`"tool_choice":{"type":"tool","name":"fixture_tool"}}`

const ac102ToolStreamSSE = `data: {"id":"chatcmpl-billing","choices":[{"index":0,"delta":{"content":"visible text"}}]}` + "\n\n" +
	`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_fixture","type":"function","function":{"name":"fixture_tool","arguments":"{\"q\":"}}]}}]}` + "\n\n" +
	`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ok\"}"}}]},"finish_reason":"length"}]}` + "\n\n" +
	ac102PartialUsageSSE + "data: [DONE]\n\n"

// Both a canceled request and a write failure with a still-live context must
// suppress the handler's fallback frame after an incomplete drain.
type ac102ClientWriter struct {
	*httptest.ResponseRecorder
	disconnect       func()
	writeFailure     bool
	gone             bool
	writesAfterGone  int
	flushesAfterGone int
}

func (w *ac102ClientWriter) Write(p []byte) (int, error) { return w.WriteString(string(p)) }

func (w *ac102ClientWriter) WriteString(s string) (int, error) {
	if w.gone {
		w.writesAfterGone++
		return 0, io.ErrClosedPipe
	}
	if w.writeFailure && strings.Contains(s, "more text") {
		w.gone = true
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.WriteString(s)
}

func (w *ac102ClientWriter) Flush() {
	if w.gone {
		w.flushesAfterGone++
		return
	}
	w.ResponseRecorder.Flush()
	if w.disconnect != nil && strings.Contains(w.Body.String(), "visible text") {
		w.gone = true
		w.disconnect()
	}
}

func TestOpenAIMessagesAC102_BillsOnlyObservedChatStreamUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name       string
		body       string
		readErr    error
		client     string
		wantError  bool
		wantBill   bool
		toolStream bool
	}{
		{"online read error", ac102PartialTextSSE + ac102PartialUsageSSE, io.ErrUnexpectedEOF, "online", true, true, false},
		{"canceled client then read error", ac102PartialTextSSE + ac102PartialUsageSSE, io.ErrUnexpectedEOF, "cancel", true, true, false},
		{"canceled client with empty usage before read error", ac102PartialTextSSE + ac102PartialUsageSSE + ac102EmptyUsageSSE, io.ErrUnexpectedEOF, "cancel", true, true, false},
		{"failed client write then read error", ac102PartialTextSSE + ac102PartialUsageSSE, io.ErrUnexpectedEOF, "write", true, true, false},
		{"online parse error", ac102PartialTextSSE + ac102PartialUsageSSE + "data: not-json\n\n", nil, "online", true, true, false},
		{"read error without usage", ac102PartialTextSSE, io.ErrUnexpectedEOF, "online", true, false, false},
		{"clean EOF without DONE", ac102PartialTextSSE + ac102PartialUsageSSE, nil, "online", false, true, false},
		{"failed client write but complete upstream", ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n", nil, "write", false, true, false},
		// Join successful public tool framing and the late usage charge in one handler request.
		{"successful tool stream", ac102ToolStreamSSE, nil, "online", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const primaryID, secondaryID int64 = 10201, 10202
			group := &service.Group{
				ID: 10203, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive,
				RateMultiplier: 1, AllowMessagesDispatch: true, FailoverOnAnyError: true,
			}
			account := func(id int64, priority int) service.Account {
				return service.Account{
					ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials: map[string]any{"api_key": "synthetic-key", "base_url": "https://upstream.example"},
					Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
				}
			}
			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				primaryID: {{body: tc.body, readErr: tc.readErr}},
			})
			billing, usage := newStreamBillingRepo(), &streamBillingUsageLogRepo{}
			cfg := &config.Config{}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.FailoverOnAnyError = true
			cfg.Gateway.FailoverSameAccountRetries = 1
			cfg.Gateway.MaxAccountSwitches = 2
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(billingCache.Stop)
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account(primaryID, 0), account(secondaryID, 1)}},
				usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
				nil, nil, nil, nil, nil, nil, nil,
			)
			handler := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			writer := &ac102ClientWriter{ResponseRecorder: httptest.NewRecorder(), writeFailure: tc.client == "write"}
			if tc.client == "cancel" {
				writer.disconnect = cancel
			}
			c, _ := gin.CreateTestContext(writer)
			requestBody := `{"model":"gpt-5.4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
			if tc.toolStream {
				requestBody = ac102ToolStreamRequest
			}
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(requestBody)).WithContext(ctx)
			user := &service.User{ID: 10204, Balance: 10, Concurrency: 1, Status: service.StatusActive}
			key := &service.APIKey{ID: 10205, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			handler.Messages(c)

			require.Equal(t, http.StatusOK, writer.Code)
			require.Contains(t, writer.Body.String(), "visible text")
			require.Equal(t, 1, upstream.callCount(primaryID), "no same-account replay")
			require.Zero(t, upstream.callCount(secondaryID), "no failover after output")
			ops, marked := service.GetOpsStreamError(c)
			require.Equal(t, tc.wantError, marked)
			if tc.wantError {
				require.Equal(t, "stream_usage_incomplete", ops.Code)
				require.Equal(t, http.StatusBadGateway, ops.IntendedStatus)
				require.True(t, ops.CountTowardsSLA)
			}
			if tc.client == "online" && tc.wantError {
				require.Equal(t, 1, strings.Count(writer.Body.String(), "event: error"))
			} else {
				require.NotContains(t, writer.Body.String(), "event: error")
			}
			if tc.client != "online" {
				require.True(t, writer.gone)
				require.Zero(t, writer.writesAfterGone)
				require.Zero(t, writer.flushesAfterGone)
			}
			if tc.client == "online" && !tc.wantError {
				require.Equal(t, 1, strings.Count(writer.Body.String(), "event: message_stop"))
			} else {
				require.NotContains(t, writer.Body.String(), "event: message_stop")
			}

			// The fixture uses the handler's synchronous fallback (no worker
			// pool), so a second submission cannot be hidden by a timing race.
			charges, calls := billing.snapshot()
			logs := usage.snapshot()
			if !tc.wantBill {
				require.Empty(t, charges)
				require.Zero(t, calls)
				require.Empty(t, logs)
				return
			}
			require.Equal(t, 1, calls)
			require.Len(t, charges, 1)
			require.Len(t, logs, 1)
			require.Equal(t, primaryID, logs[0].AccountID)
			require.Equal(t, EndpointMessages, requireAC102Endpoint(t, logs[0].InboundEndpoint))
			require.Equal(t, EndpointChatCompletions, requireAC102Endpoint(t, logs[0].UpstreamEndpoint))
			require.Equal(t, 900, logs[0].InputTokens)
			require.Equal(t, 300, logs[0].OutputTokens)
			require.Equal(t, 100, logs[0].CacheReadTokens)
			require.Len(t, logs[0].UpstreamAttempts, 1)
			attempt := logs[0].UpstreamAttempts[0]
			require.Equal(t, primaryID, attempt.AccountID)
			require.True(t, attempt.Billable)
			require.EqualValues(t, 900, attempt.InputTokens)
			require.EqualValues(t, 300, attempt.OutputTokens)
			require.EqualValues(t, 100, attempt.CacheReadTokens)
			const wantCost = 900*2.5e-6 + 300*15e-6 + 100*0.25e-6
			require.InDelta(t, wantCost, logs[0].ActualCost, 1e-12)
			require.InDelta(t, wantCost, charges[0].BalanceCost, 1e-12)
			if tc.toolStream {
				requireAC102SuccessfulToolStream(t, writer.ResponseRecorder, upstream)
				require.Equal(t, logs[0].RequestID, charges[0].RequestID)
				require.Equal(t, logs[0].AccountID, charges[0].AccountID)
				require.Equal(t, logs[0].InputTokens, charges[0].InputTokens)
				require.Equal(t, logs[0].OutputTokens, charges[0].OutputTokens)
				require.Equal(t, logs[0].CacheReadTokens, charges[0].CacheReadTokens)
			}
		})
	}
}

func requireAC102SuccessfulToolStream(t *testing.T, rec *httptest.ResponseRecorder, upstream *streamBillingUpstream) {
	t.Helper()
	require.Len(t, upstream.requests, 1)
	request := upstream.requests[0]
	require.Equal(t, "/v1/chat/completions", request.path)
	body := gjson.ParseBytes(request.body)
	require.Equal(t, gjson.True, body.Get("stream").Type)
	require.Equal(t, gjson.True, body.Get("stream_options.include_usage").Type)
	require.Equal(t, "function", body.Get("tools.0.type").String())
	require.Equal(t, "fixture_tool", body.Get("tools.0.function.name").String())
	require.Equal(t, "string", body.Get("tools.0.function.parameters.properties.q.type").String())
	require.JSONEq(t, `{"type":"function","function":{"name":"fixture_tool"}}`, body.Get("tool_choice").Raw)

	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	wantTypes := []string{
		"message_start", "content_block_start", "content_block_delta", "content_block_stop",
		"content_block_start", "content_block_delta", "content_block_delta", "content_block_stop",
		"message_delta", "message_stop",
	}
	blocks := strings.Split(strings.TrimSuffix(rec.Body.String(), "\n\n"), "\n\n")
	require.Len(t, blocks, len(wantTypes))
	events := make([]gjson.Result, len(blocks))
	for i, block := range blocks {
		line, data, ok := strings.Cut(block, "\n")
		require.True(t, ok, "SSE block %d: %s", i, block)
		require.Equal(t, "event: "+wantTypes[i], line)
		data, ok = strings.CutPrefix(data, "data: ")
		require.True(t, ok && gjson.Valid(data), "SSE block %d must have JSON data", i)
		events[i] = gjson.Parse(data)
		require.Equal(t, wantTypes[i], events[i].Get("type").String())
	}
	require.Equal(t, "gpt-5.4", events[0].Get("message.model").String())
	require.Equal(t, "visible text", events[2].Get("delta.text").String())
	require.Equal(t, "tool_use", events[4].Get("content_block.type").String())
	require.Equal(t, "call_fixture", events[4].Get("content_block.id").String())
	require.Equal(t, "fixture_tool", events[4].Get("content_block.name").String())
	for i := 4; i <= 7; i++ {
		require.EqualValues(t, 1, events[i].Get("index").Int(), "tool block index at frame %d", i)
	}
	require.Equal(t, "input_json_delta", events[5].Get("delta.type").String())
	require.Equal(t, "input_json_delta", events[6].Get("delta.type").String())
	require.JSONEq(t, `{"q":"ok"}`, events[5].Get("delta.partial_json").String()+events[6].Get("delta.partial_json").String())
	require.Equal(t, "max_tokens", events[8].Get("delta.stop_reason").String())
	require.EqualValues(t, 900, events[8].Get("usage.input_tokens").Int())
	require.EqualValues(t, 300, events[8].Get("usage.output_tokens").Int())
	require.EqualValues(t, 100, events[8].Get("usage.cache_read_input_tokens").Int())
}
