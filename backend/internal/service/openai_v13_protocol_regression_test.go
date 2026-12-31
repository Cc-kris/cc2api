package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ============================================================================
// Shared local helpers for V13 protocol regression suite
// ============================================================================

func v13AssertOpenAISSEFrames(t *testing.T, body string, expectedTypes []string) {
	t.Helper()
	var parser openAICompatSSEFrameParser
	var eventTypes []string
	for _, line := range strings.Split(body, "\n") {
		frame, ok := parser.AddLine(strings.TrimSuffix(line, "\r"))
		if !ok {
			continue
		}
		require.True(t, json.Valid([]byte(frame.Data)), "each downstream SSE frame must contain valid JSON")
		var event struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal([]byte(frame.Data), &event))
		if frame.EventType != "" {
			require.Equal(t, event.Type, frame.EventType)
		}
		eventTypes = append(eventTypes, event.Type)
	}
	if frame, ok := parser.Finish(); ok {
		require.True(t, json.Valid([]byte(frame.Data)))
		var event struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal([]byte(frame.Data), &event))
		eventTypes = append(eventTypes, event.Type)
	}
	require.Equal(t, expectedTypes, eventTypes)
}

func v13ConcatenatedJSONTestEvents(t *testing.T) (string, string, string) {
	t.Helper()
	const jsErrPos = 68106
	prefix := `{"type":"response.in_progress","response":{"id":"resp_large","status":"in_progress","instructions":"`
	suffix := `"},"sequence_number":1}`
	require.Less(t, len(prefix)+len(suffix), jsErrPos)
	largeInProgress := prefix + strings.Repeat("x", jsErrPos-len(prefix)-len(suffix)) + suffix
	outputItemAdded := `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]},"sequence_number":2}`
	completed := `{"type":"response.completed","response":{"id":"resp_large","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":9}},"sequence_number":3}`
	require.Len(t, largeInProgress, jsErrPos)
	require.True(t, json.Valid([]byte(largeInProgress)))
	return largeInProgress, outputItemAdded, completed
}

func v13NewWSv2TestService(captureConn *openAIWSCaptureConn) (*OpenAIGatewayService, *config.Config) {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})
	svc := &OpenAIGatewayService{
		cfg:              cfg,
		cache:            &stubGatewayCache{},
		httpUpstream:     &httpUpstreamRecorder{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		openaiWSPool:     pool,
		toolCorrector:    NewCodexToolCorrector(),
	}
	return svc, cfg
}

// ============================================================================
// V13-R04 (upstream 716fcc6f3d): WS v2 malformed typed/untyped/post-output
// ============================================================================

func v13RunWSv2MalformedBeforeOutput(t *testing.T, malformedMessage []byte) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	_, _, completed := v13ConcatenatedJSONTestEvents(t)
	outputTextDelta := `{"type":"response.output_text.delta","delta":"ok","sequence_number":3}`
	captureConn := &openAIWSCaptureConn{events: [][]byte{
		malformedMessage,
		[]byte(outputTextDelta),
		[]byte(completed),
	}}
	svc, _ := v13NewWSv2TestService(captureConn)
	account := &Account{
		ID:          401,
		Name:        "v13-ws-malformed-before",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	groupID := int64(1)
	c.Set("api_key", &APIKey{GroupID: &groupID})

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6-sol","stream":true,"input":"hello"}`))
	require.Error(t, err)
	var fallbackErr *openAIWSFallbackError
	require.ErrorAs(t, err, &fallbackErr)
	require.Equal(t, "invalid_event_json", fallbackErr.Reason)
	require.Nil(t, result)
	require.Empty(t, rec.Body.String())
	require.True(t, captureConn.closed)
}

func TestV13R04_OpenAIWSv2_RejectsMalformedTypedEventBeforeOutput(t *testing.T) {
	largeInProgress, _, _ := v13ConcatenatedJSONTestEvents(t)
	v13RunWSv2MalformedBeforeOutput(t, []byte(largeInProgress+"unexpected-tail"))
}

func TestV13R04_OpenAIWSv2_RejectsMalformedUntypedMessageBeforeOutput(t *testing.T) {
	v13RunWSv2MalformedBeforeOutput(t, []byte("not-json"))
}

func TestV13R04_OpenAIWSv2_RejectsMalformedEventAfterOutput(t *testing.T) {
	gin.SetMode(gin.TestMode)

	outputTextDelta := `{"type":"response.output_text.delta","delta":"ok","sequence_number":1}`
	malformedMessage := `{"type":"response.in_progress"}unexpected-tail`
	captureConn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(outputTextDelta),
		[]byte(malformedMessage),
	}}
	svc, _ := v13NewWSv2TestService(captureConn)
	account := &Account{
		ID:          402,
		Name:        "v13-ws-malformed-after",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	groupID := int64(1)
	c.Set("api_key", &APIKey{GroupID: &groupID})

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6-sol","stream":true,"input":"hello"}`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "after downstream output")
	var fallbackErr *openAIWSFallbackError
	require.False(t, errors.As(err, &fallbackErr), "post-output malformed event must not trigger account failover")
	require.Nil(t, result)
	require.True(t, captureConn.closed)
	require.Contains(t, rec.Body.String(), `"delta":"ok"`)
	require.NotContains(t, rec.Body.String(), "unexpected-tail")
	require.NotContains(t, rec.Body.String(), "response.in_progress")
	v13AssertOpenAISSEFrames(t, rec.Body.String(), []string{"response.output_text.delta"})
}

// ============================================================================
// V13-R09 (upstream a67b10f468): ParseGatewayRequest InputRaw & session hash
// ============================================================================

func TestV13R09_ParseGatewayRequest_ResponsesInputRaw(t *testing.T) {
	body := []byte(`{"model":"gpt-5.1","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	parsed, err := ParseGatewayRequest(body, "responses")
	require.NoError(t, err)
	require.NotEmpty(t, parsed.InputRaw)
	require.Empty(t, parsed.Messages)
	require.Equal(t, "hello", gjson.ParseBytes(parsed.InputRaw).Get("0.content.0.text").String())
}

func TestV13R09_GenerateSessionHash_ResponsesInputFallback(t *testing.T) {
	svc := &GatewayService{}
	ctx := &SessionContext{ClientIP: "1.2.3.4", UserAgent: "codex_cli_rs/0.1.0", APIKeyID: 1}

	parse := func(body string, sctx *SessionContext) *ParsedRequest {
		t.Helper()
		parsed, err := ParseGatewayRequest([]byte(body), "responses")
		require.NoError(t, err)
		parsed.SessionContext = sctx
		return parsed
	}

	t.Run("different input produces different hash", func(t *testing.T) {
		first := parse(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"help me with Go"}]}]}`, ctx)
		second := parse(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"help me with Python"}]}]}`, ctx)
		h1 := svc.GenerateSessionHash(first)
		h2 := svc.GenerateSessionHash(second)
		require.NotEmpty(t, h1)
		require.NotEmpty(t, h2)
		require.NotEqual(t, h1, h2)
	})

	t.Run("growing input keeps stable hash", func(t *testing.T) {
		round1 := parse(`{"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"Be concise."}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"help me with Go"}]}]}`, ctx)
		round2 := parse(`{"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"Be concise."}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"help me with Go"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Sure."}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"add tests"}]}]}`, ctx)
		h1 := svc.GenerateSessionHash(round1)
		h2 := svc.GenerateSessionHash(round2)
		require.NotEmpty(t, h1)
		require.Equal(t, h1, h2)
	})

	t.Run("messages path ignores responses input", func(t *testing.T) {
		first := parse(`{"messages":[{"role":"user","content":"hello"}],"input":"first"}`, ctx)
		second := parse(`{"messages":[{"role":"user","content":"hello"}],"input":"second"}`, ctx)
		require.Equal(t, svc.GenerateSessionHash(first), svc.GenerateSessionHash(second))
	})

	t.Run("does not override higher priority sources", func(t *testing.T) {
		metadata := "user_a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2_account__session_123e4567-e89b-12d3-a456-426614174000"
		parsed := parse(`{"metadata":{"user_id":"`+metadata+`"},"input":"hello"}`, ctx)
		require.Equal(t, "123e4567-e89b-12d3-a456-426614174000", svc.GenerateSessionHash(parsed))

		cacheBody := `{"system":[{"type":"text","text":"stable cache anchor","cache_control":{"type":"ephemeral"}}],"input":"hello"}`
		first := parse(cacheBody, ctx)
		second := parse(cacheBody, &SessionContext{ClientIP: "9.8.7.6", UserAgent: "other", APIKeyID: 2})
		require.Equal(t, svc.GenerateSessionHash(first), svc.GenerateSessionHash(second))
	})
}

// ============================================================================
// V13-R11 (upstream 25da02dddd): HTTP bridge full history no-dup & object input
// ============================================================================

func TestV13R11_HTTPBridge_ToolContextCoverageAndNoDuplicateReplay(t *testing.T) {
	t.Run("object tool output requires context replay", func(t *testing.T) {
		body := []byte(`{"input":{"type":"custom_tool_call_output","call_id":"call_a","output":"ok"}}`)
		cov := AnalyzeToolCallOutputContextCoverageBytes(body)
		require.True(t, cov.HasFunctionCallOutput)
		require.False(t, cov.ContextCoversAllCallIDs)
	})

	t.Run("replay input sequence does not accumulate full custom tool history", func(t *testing.T) {
		previousFull := []json.RawMessage{
			json.RawMessage(`{"type":"input_text","text":"stale"}`),
			json.RawMessage(`{"type":"custom_tool_call","id":"stale_item","call_id":"stale_call","name":"exec","input":"stale"}`),
		}
		currentPayload := []byte(`{"input":[
			{"type":"custom_tool_call","id":"item_1","call_id":"call_1","name":"exec","input":"pwd"},
			{"type":"custom_tool_call_output","call_id":"call_1","output":"/tmp"},
			{"type":"input_text","text":"continue"}
		]}`)

		for range 3 {
			items, exists, err := buildOpenAIWSReplayInputSequence(previousFull, true, currentPayload, false)
			require.NoError(t, err)
			require.True(t, exists)
			require.Len(t, items, 3)
			require.Equal(t, "custom_tool_call", gjson.GetBytes(items[0], "type").String())
			require.Equal(t, "call_1", gjson.GetBytes(items[0], "call_id").String())
			require.Equal(t, "custom_tool_call_output", gjson.GetBytes(items[1], "type").String())
			require.Equal(t, "call_1", gjson.GetBytes(items[1], "call_id").String())
			previousFull = append(items, json.RawMessage(`{"type":"custom_tool_call","id":"replayed_item","call_id":"replayed_call","name":"exec","input":"ignored"}`))
		}
	})

	t.Run("HTTP bridge full custom tool history without previous_response_id does not replay", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		completed := func(responseID, output string) string {
			return "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"" + responseID + "\",\"model\":\"gpt-5.1\",\"output\":" + output + ",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
		}
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(completed("resp_1", `[{"type":"custom_tool_call","id":"item_1","call_id":"call_1","name":"exec","input":"pwd"}]`)))},
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(completed("resp_2", `[]`)))},
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(completed("resp_3", `[]`)))},
		}}
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.OAuthEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
		cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		svc := &OpenAIGatewayService{
			cfg: cfg, httpUpstream: upstream, cache: &stubGatewayCache{},
			openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
		}
		account := &Account{
			ID: 9102, Name: "v13-oauth-full-ctx", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "test-token"}, Extra: map[string]any{"responses_websockets_v2_enabled": true},
			Concurrency: 1, Status: StatusActive, Schedulable: true,
		}

		errCh := make(chan error, 1)
		wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				errCh <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
			_, firstMessage, err := conn.Read(readCtx)
			cancelRead()
			if err != nil {
				errCh <- err
				return
			}
			rec := httptest.NewRecorder()
			ginCtx, _ := gin.CreateTestContext(rec)
			ginCtx.Request = r.Clone(r.Context())
			errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "test-token", firstMessage, nil)
		}))
		defer wsServer.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
		cancelDial()
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		writeAndRead := func(payload string) {
			writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
			require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(payload)))
			cancelWrite()
			readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
			_, event, readErr := clientConn.Read(readCtx)
			cancelRead()
			require.NoError(t, readErr)
			require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
		}

		writeAndRead(`{"type":"response.create","model":"gpt-5.1","input":"run pwd"}`)
		fullContext := `{"type":"response.create","model":"gpt-5.1","input":[{"type":"custom_tool_call","id":"item_1","call_id":"call_1","name":"exec","input":"pwd"},{"type":"custom_tool_call_output","call_id":"call_1","output":"/tmp"},{"role":"user","content":"continue"}]}`
		writeAndRead(fullContext)
		writeAndRead(fullContext)

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case proxyErr := <-errCh:
			require.NoError(t, proxyErr)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for websocket bridge proxy")
		}

		require.Len(t, upstream.bodies, 3)
		for _, body := range upstream.bodies[1:] {
			input := gjson.GetBytes(body, "input").Array()
			require.Len(t, input, 3)
			require.Equal(t, "custom_tool_call", input[0].Get("type").String())
			require.Equal(t, "call_1", input[0].Get("call_id").String())
			require.Equal(t, "custom_tool_call_output", input[1].Get("type").String())
			require.Equal(t, "call_1", input[1].Get("call_id").String())
		}
	})

	t.Run("HTTP bridge object tool output replays matching call", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		completed := func(responseID, output string) string {
			return "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"" + responseID + "\",\"model\":\"gpt-5.1\",\"output\":" + output + ",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
		}
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(completed("resp_1", `[{"type":"custom_tool_call","id":"item_1","call_id":"call_1","name":"exec","input":"pwd"}]`)))},
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(completed("resp_2", `[]`)))},
		}}
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.OAuthEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
		cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		svc := &OpenAIGatewayService{
			cfg: cfg, httpUpstream: upstream, cache: &stubGatewayCache{},
			openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
		}
		account := &Account{
			ID: 9103, Name: "v13-oauth-obj-output", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "test-token"}, Extra: map[string]any{"responses_websockets_v2_enabled": true},
			Concurrency: 1, Status: StatusActive, Schedulable: true,
		}

		errCh := make(chan error, 1)
		wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				errCh <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
			_, firstMessage, err := conn.Read(readCtx)
			cancelRead()
			if err != nil {
				errCh <- err
				return
			}
			rec := httptest.NewRecorder()
			ginCtx, _ := gin.CreateTestContext(rec)
			ginCtx.Request = r.Clone(r.Context())
			errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "test-token", firstMessage, nil)
		}))
		defer wsServer.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
		cancelDial()
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		writeAndRead := func(payload string) {
			writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
			require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(payload)))
			cancelWrite()
			readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
			_, event, readErr := clientConn.Read(readCtx)
			cancelRead()
			require.NoError(t, readErr)
			require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
		}

		writeAndRead(`{"type":"response.create","model":"gpt-5.1","input":"run pwd"}`)
		writeAndRead(`{"type":"response.create","model":"gpt-5.1","input":{"type":"custom_tool_call_output","call_id":"call_1","output":"/tmp"}}`)

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case proxyErr := <-errCh:
			require.NoError(t, proxyErr)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for websocket bridge proxy")
		}

		require.Len(t, upstream.bodies, 2)
		secondInput := gjson.GetBytes(upstream.bodies[1], "input").Array()
		require.Len(t, secondInput, 3)
		require.Equal(t, "custom_tool_call", secondInput[1].Get("type").String())
		require.Equal(t, "call_1", secondInput[1].Get("call_id").String())
		require.Equal(t, "custom_tool_call_output", secondInput[2].Get("type").String())
		require.Equal(t, "call_1", secondInput[2].Get("call_id").String())
	})
}

// ============================================================================
// V13-R15 (upstream b286cca0c4): concatenated JSON documents across HTTP/WS
// ============================================================================

func TestV13R15_ConcatenatedJSONDocuments_SyncAsyncPassthroughAndWSv2(t *testing.T) {
	runHTTP := func(t *testing.T, passthrough bool, streamDataIntervalTimeout int) {
		t.Helper()
		gin.SetMode(gin.TestMode)

		largeInProgress, outputItemAdded, completed := v13ConcatenatedJSONTestEvents(t)
		upstreamBody := strings.Join([]string{
			"event: response.in_progress",
			"data: " + largeInProgress + outputItemAdded,
			"",
			"event: response.completed",
			"data: " + completed,
			"",
		}, "\n")
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		svc := &OpenAIGatewayService{
			cfg: &config.Config{Gateway: config.GatewayConfig{
				MaxLineSize:               defaultMaxLineSize,
				StreamDataIntervalTimeout: streamDataIntervalTimeout,
			}},
			toolCorrector: NewCodexToolCorrector(),
		}
		account := &Account{ID: 1, Name: "test", Platform: PlatformOpenAI}

		var usage *OpenAIUsage
		var err error
		if passthrough {
			res, ferr := svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.6-sol", "gpt-5.6-sol")
			err = ferr
			if res != nil {
				usage = res.usage
			}
		} else {
			res, ferr := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.6-sol", "gpt-5.6-sol")
			err = ferr
			if res != nil {
				usage = res.usage
			}
		}
		require.NoError(t, err)
		require.NotNil(t, usage)
		require.Equal(t, 7, usage.InputTokens)
		require.Equal(t, 9, usage.OutputTokens)
		v13AssertOpenAISSEFrames(t, rec.Body.String(), []string{
			"response.in_progress",
			"response.output_item.added",
			"response.completed",
		})
	}

	t.Run("sync_scanner", func(t *testing.T) { runHTTP(t, false, 0) })
	t.Run("async_scanner", func(t *testing.T) { runHTTP(t, false, 30) })
	t.Run("passthrough", func(t *testing.T) { runHTTP(t, true, 0) })

	t.Run("rejects_over_16MiB_repair_limit", func(t *testing.T) {
		first := `{"type":"response.in_progress","padding":"` + strings.Repeat("x", 16*1024*1024) + `"}`
		second := `{"type":"response.completed"}`
		payload := first + second

		documents, repaired := splitOpenAIConcatenatedJSONDocuments([]byte(payload))
		require.False(t, repaired)
		require.Nil(t, documents)

		line := "data: " + payload
		scanner := bufio.NewScanner(strings.NewReader(line))
		scanner.Buffer(make([]byte, 1024), len(line)+1)
		docScanner := newOpenAISSEJSONDocumentScanner(scanner)
		require.True(t, docScanner.Scan())
		require.Equal(t, line, docScanner.Text())
		require.False(t, docScanner.Scan())
		require.NoError(t, docScanner.Err())
	})

	t.Run("wsv2_terminal_with_trailing_document_closes_conn", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		completed := `{"type":"response.completed","response":{"id":"resp_terminal_tail","usage":{"input_tokens":2,"output_tokens":1}}}`
		tail := `{"type":"error","error":{"type":"upstream_error","message":"tail"}}`
		captureConn := &openAIWSCaptureConn{events: [][]byte{[]byte(completed + tail)}}
		svc, _ := v13NewWSv2TestService(captureConn)
		account := &Account{
			ID: 403, Name: "v13-ws-terminal-tail", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test"},
			Extra:       map[string]any{"responses_websockets_v2_enabled": true},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		groupID := int64(1)
		c.Set("api_key", &APIKey{GroupID: &groupID})

		res, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6-sol","stream":true,"input":"hello"}`))
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, captureConn.closed, "WS message with trailing doc after terminal must not return to pool")
		v13AssertOpenAISSEFrames(t, rec.Body.String(), []string{"response.completed"})
	})
}

// ============================================================================
// V13-R16 (upstream 8a7269f539): post-output response.failed slimming
// ============================================================================

func TestV13R16_ResponseFailed_AfterOutputSanitizesVerbosePayload(t *testing.T) {
	longInstructions := strings.Repeat("You are GPT-5.1 running in the Codex CLI. ", 20)
	failedPayload := fmt.Sprintf(
		`{"type":"response.failed","response":{"id":"resp_failed","object":"response","created_at":1782446336,"status":"failed","instructions":%q,"output":[{"type":"message","content":[{"type":"output_text","text":"large"}]}],"usage":{"input_tokens":123,"output_tokens":0},"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model. Please adjust your input and try again."}}}`,
		longInstructions,
	)

	for _, passthrough := range []bool{false, true} {
		name := "streaming"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)

			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"X-Request-Id": []string{"rid-v13-r16"}},
				Body: io.NopCloser(strings.NewReader(strings.Join([]string{
					"event: response.created",
					`data: {"type":"response.created","response":{"id":"resp_failed"}}`,
					"",
					"event: response.output_text.delta",
					`data: {"type":"response.output_text.delta","delta":"partial"}`,
					"",
					"event: response.failed",
					"data: " + failedPayload,
					"",
				}, "\n"))),
			}

			var err error
			if passthrough {
				_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI, Name: "acc"}, time.Now(), "", "")
			} else {
				_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI, Name: "acc"}, time.Now(), "model", "model")
			}
			require.Error(t, err)

			body := rec.Body.String()
			require.Contains(t, body, "event: response.failed")
			require.Contains(t, body, "context_length_exceeded")
			require.Contains(t, body, "Your input exceeds the context window")
			require.NotContains(t, body, "You are GPT-5.1 running in the Codex CLI")
			require.NotContains(t, body, `"instructions"`)
			require.NotContains(t, body, `"output"`)
			require.NotContains(t, body, `"usage"`)
		})
	}
}

// ============================================================================
// V13-R17 (upstream b88f8e4c04 / 9461196864): Responses probe 5 cases
// ============================================================================

func TestV13R17_ResponsesCapabilityProbe(t *testing.T) {
	t.Run("decideResponsesProbeSupport", func(t *testing.T) {
		fnCall := []byte(`{"output":[{"type":"reasoning"},{"type":"function_call","name":"probe_ping"}]}`)
		reasoningOnly := []byte(`{"output":[{"type":"reasoning"}]}`)
		cases := []struct {
			name   string
			status int
			body   []byte
			want   bool
		}{
			{"404 endpoint absent", 404, fnCall, false},
			{"405 method not allowed", 405, fnCall, false},
			{"200 with function_call", 200, fnCall, true},
			{"200 reasoning only", 200, reasoningOnly, false},
			{"200 invalid json", 200, []byte("not-json"), false},
			{"200 no output field", 200, []byte(`{"status":"completed"}`), false},
			{"400 conservative true", 400, reasoningOnly, true},
			{"401 conservative true", 401, nil, true},
			{"500 conservative true", 500, nil, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				require.Equal(t, tc.want, decideResponsesProbeSupport(tc.status, tc.body))
			})
		}
	})

	t.Run("responsesProbeBodyHasFunctionCall", func(t *testing.T) {
		require.True(t, responsesProbeBodyHasFunctionCall([]byte(`{"output":[{"type":"function_call"}]}`)))
		require.True(t, responsesProbeBodyHasFunctionCall([]byte(`{"output":[{"type":"reasoning"},{"type":"function_call"}]}`)))
		require.False(t, responsesProbeBodyHasFunctionCall([]byte(`{"output":[{"type":"reasoning"}]}`)))
		require.False(t, responsesProbeBodyHasFunctionCall([]byte(`{"output":[]}`)))
		require.False(t, responsesProbeBodyHasFunctionCall([]byte(`{}`)))
		require.False(t, responsesProbeBodyHasFunctionCall([]byte(`garbage`)))
	})

	t.Run("selectResponsesProbeModel", func(t *testing.T) {
		require.Equal(t, openai.DefaultTestModel, selectResponsesProbeModel(&Account{}))
		acct := &Account{Credentials: map[string]any{
			"model_mapping": map[string]any{"client-b": "zeta-model", "client-a": "alpha-model"},
		}}
		require.Equal(t, "alpha-model", selectResponsesProbeModel(acct))
		acctWild := &Account{Credentials: map[string]any{
			"model_mapping": map[string]any{"a": "*", "b": "  ", "c": "real-model"},
		}}
		require.Equal(t, "real-model", selectResponsesProbeModel(acctWild))
		acctAllWild := &Account{Credentials: map[string]any{
			"model_mapping": map[string]any{"a": "gpt-*"},
		}}
		require.Equal(t, openai.DefaultTestModel, selectResponsesProbeModel(acctAllWild))
	})

	t.Run("selectResponsesProbeModel_prefers_general_text_model", func(t *testing.T) {
		account := &Account{Credentials: map[string]any{"model_mapping": map[string]any{
			"codex-auto-review": "codex-auto-review", "gpt-image-2": "gpt-image-2", "gpt-5.5": "gpt-5.5",
		}}}
		require.Equal(t, "gpt-5.5", selectResponsesProbeModel(account))
	})

	t.Run("model_unavailable_stays_unknown_inconclusive", func(t *testing.T) {
		for _, body := range []string{
			`{"error":{"type":"model_not_found","message":"Model codex-auto-review is not supported by any configured account in this group"}}`,
			`{"error":{"code":"model_not_available"}}`,
			`{"error":{"message":"The model missing does not exist"}}`,
		} {
			require.True(t, isResponsesProbeModelUnavailable(404, []byte(body)))
			updates := make(chan map[string]any, 1)
			account := Account{ID: 96, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test", "base_url": "https://upstream.example"}}
			repo := &snapshotUpdateAccountRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}, updateExtraCalls: updates}
			svc := &AccountTestService{accountRepo: repo, cfg: &config.Config{}, httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)),
			}}}
			svc.ProbeOpenAIAPIKeyResponsesSupport(context.Background(), account.ID)
			select {
			case <-updates:
				t.Fatal("model failure must not overwrite account endpoint capability")
			default:
			}
		}
		require.False(t, isResponsesProbeModelUnavailable(404, []byte("404 page not found")))
		require.False(t, decideResponsesProbeSupport(404, []byte("404 page not found")))
		require.False(t, decideResponsesProbeSupport(405, nil))
	})
}

// ============================================================================
// V13-R18 (upstream 32ea9cfe1f / 4db8402b50 / 9b5407449c): Content-Type & SSE->JSON
// ============================================================================

func TestV13R18_NonStreamContentTypeAndSSEToJSONTerminals(t *testing.T) {
	t.Run("API key valid JSON with wrong text/event-stream Content-Type keeps JSON usage", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		jsonBody := `{"id":"resp_json_first","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(jsonBody)),
		}
		account := &Account{ID: 1, Type: AccountTypeAPIKey}

		result, err := svc.handleNonStreamingResponse(context.Background(), resp, c, account, "gpt-5.4", "gpt-5.4")
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 8, result.InputTokens)
		require.Equal(t, 4, result.OutputTokens)
		require.Equal(t, "resp_json_first", gjson.Get(rec.Body.String(), "id").String())
	})

	t.Run("API key falls back to SSE body when Content-Type is application/json", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(strings.Join([]string{
				`data: {"type":"response.output_text.delta","delta":"hel"}`,
				`data: {"type":"response.output_text.delta","delta":"lo"}`,
				`data: {"type":"response.completed","response":{"id":"resp_api_key_sse","object":"response","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
				`data: [DONE]`,
			}, "\n"))),
		}
		account := &Account{ID: 1, Type: AccountTypeAPIKey}

		result, err := svc.handleNonStreamingResponse(context.Background(), resp, c, account, "gpt-5.4", "gpt-5.4")
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 3, result.InputTokens)
		require.Equal(t, 2, result.OutputTokens)
		require.NotContains(t, rec.Body.String(), "data:")
		require.Equal(t, "resp_api_key_sse", gjson.Get(rec.Body.String(), "id").String())
		require.Equal(t, "hello", gjson.Get(rec.Body.String(), "output.0.content.0.text").String())
	})

	runOAuthNonStream := func(t *testing.T, passthrough bool, header http.Header, sseBody string) (*httptest.ResponseRecorder, *httpUpstreamRecorder, *OpenAIForwardResult) {
		t.Helper()
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("Accept", "application/json")
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     header,
			Body:       io.NopCloser(strings.NewReader(sseBody)),
		}}
		cfg := &config.Config{}
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID: 77, Name: "v13-oauth-nonstream", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Concurrency: 1, Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"},
			Extra:       map[string]any{"openai_passthrough": passthrough},
		}
		res, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","instructions":"x","input":"hi","stream":false}`))
		require.NoError(t, err)
		require.NotNil(t, res)
		return rec, upstream, res
	}

	t.Run("OAuth without Content-Type header routes SSE to JSON", func(t *testing.T) {
		sse := "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_no_ct","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}` + "\n\n"
		for _, passthrough := range []bool{true, false} {
			rec, upstream, res := runOAuthNonStream(t, passthrough, http.Header{"x-request-id": []string{"rid-no-ct"}}, sse)
			require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool(), "passthrough=%v", passthrough)
			require.False(t, res.Stream, "passthrough=%v", passthrough)
			require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "passthrough=%v", passthrough)
			require.Equal(t, "resp_no_ct", gjson.GetBytes(rec.Body.Bytes(), "id").String())
		}
	})

	t.Run("incomplete, cancelled, and canceled terminals reconstruct JSON", func(t *testing.T) {
		cases := []struct {
			name   string
			status string
			sse    string
			reason string
		}{
			{
				name:   "incomplete",
				status: "incomplete",
				reason: "max_output_tokens",
				sse: "event: response.created\n" +
					`data: {"type":"response.created","response":{"id":"resp_inc","status":"in_progress","output":[]}}` + "\n\n" +
					"event: response.incomplete\n" +
					`data: {"type":"response.incomplete","response":{"id":"resp_inc","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hel"}]}],"usage":{"input_tokens":5,"output_tokens":16,"total_tokens":21}}}` + "\n\n",
			},
			{
				name:   "cancelled",
				status: "cancelled",
				sse: "event: response.cancelled\n" +
					`data: {"type":"response.cancelled","response":{"id":"resp_can1","object":"response","status":"cancelled","output":[],"usage":{"input_tokens":5,"output_tokens":0,"total_tokens":5}}}` + "\n\n",
			},
			{
				name:   "canceled",
				status: "canceled",
				sse: "event: response.canceled\n" +
					`data: {"type":"response.canceled","response":{"id":"resp_can2","object":"response","status":"canceled","output":[],"usage":{"input_tokens":5,"output_tokens":0,"total_tokens":5}}}` + "\n\n",
			},
		}
		for _, tc := range cases {
			for _, passthrough := range []bool{true, false} {
				rec, _, res := runOAuthNonStream(t, passthrough, http.Header{"Content-Type": []string{"text/event-stream"}}, tc.sse)
				require.False(t, res.Stream)
				require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "%s passthrough=%v", tc.name, passthrough)
				require.Equal(t, tc.status, gjson.GetBytes(rec.Body.Bytes(), "status").String(), "%s passthrough=%v", tc.name, passthrough)
				require.Equal(t, 5, res.Usage.InputTokens)
				if tc.reason != "" {
					require.Equal(t, tc.reason, gjson.GetBytes(rec.Body.Bytes(), "incomplete_details.reason").String())
				}
			}
		}
	})
}

// ============================================================================
// V13-R25 (upstream b6740c937f): previous_response strict match & single replay
// ============================================================================

func TestV13R25_PreviousResponse_StrictMatchAndSingleFullReplay(t *testing.T) {
	t.Run("strict unavailable recognition", func(t *testing.T) {
		body := []byte(`{"error":{"message":"previous_response_id is not available for this user","type":"invalid_request_error"}}`)
		require.True(t, isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, "", body))
		require.True(t, isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, "", []byte(`{"error":{"code":"previous_response_not_found","message":"previous response not found"}}`)))
		require.False(t, isOpenAICompatPreviousResponseNotFound(http.StatusForbidden, "", body))
		require.False(t, isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, "permission is not available for this user", nil))
		require.False(t, isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, "previous_response_id is not available for this project", nil))
	})

	t.Run("replays full paired tool history once without continuation", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid_prev_missing"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"previous_response_id is not available for this user","type":"invalid_request_error"}}`)),
			},
			openAICompatSSECompletedResponse("resp_replayed", "gpt-5.3-codex"),
		}}
		svc := &OpenAIGatewayService{
			httpUpstream: upstream,
			cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		}
		account := &Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
		}
		svc.bindOpenAICompatSessionResponseID(context.Background(), nil, account, "v13-stable-cache-key", "resp_missing")

		secondBody := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"first"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"lookup","input":{"q":"first"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"found"},{"type":"text","text":"second"}]}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}],"stream":false}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(secondBody))

		res, err := svc.ForwardAsAnthropic(context.Background(), c, account, secondBody, "v13-stable-cache-key", "gpt-5.3-codex")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstream.requests, 2)
		require.Equal(t, "resp_missing", gjson.GetBytes(upstream.bodies[0], "previous_response_id").String())
		require.False(t, gjson.GetBytes(upstream.bodies[1], "previous_response_id").Exists())
		// Verify full paired tool history is present on replay.
		replayJSON := string(upstream.bodies[1])
		require.Contains(t, replayJSON, `"type":"function_call"`)
		require.Contains(t, replayJSON, `"call_id":"call_1"`)
		require.Contains(t, replayJSON, `"type":"function_call_output"`)
		require.Contains(t, replayJSON, `"output":"found"`)
	})

	t.Run("retry failure does not loop past one replay", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		unavailable := func() *http.Response {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"previous_response_id is not available for this user","type":"invalid_request_error"}}`)),
			}
		}
		upstream := &httpUpstreamRecorder{responses: []*http.Response{unavailable(), unavailable()}}
		svc := &OpenAIGatewayService{
			httpUpstream: upstream,
			cfg:          &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
		}
		account := &Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
		}
		svc.bindOpenAICompatSessionResponseID(context.Background(), nil, account, "v13-noloop-key", "resp_missing")

		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":false}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

		_, _ = svc.ForwardAsAnthropic(context.Background(), c, account, body, "v13-noloop-key", "gpt-5.3-codex")
		require.Len(t, upstream.requests, 2)
		require.True(t, gjson.GetBytes(upstream.bodies[0], "previous_response_id").Exists())
		require.False(t, gjson.GetBytes(upstream.bodies[1], "previous_response_id").Exists())
	})
}

// ============================================================================
// V13-R26 (upstream 66808413df / b94e484e23): orphan calls & WS tools inherit
// ============================================================================

func TestV13R26_HistoricalOrphanCallsAndWSBridgeToolsInheritance(t *testing.T) {
	t.Run("filters historical orphan custom_tool_call while preserving paired and current orphan", func(t *testing.T) {
		previousOrphan := []json.RawMessage{
			json.RawMessage(`{"type":"input_text","text":"hello"}`),
			json.RawMessage(`{"type":"custom_tool_call","id":"item_orphan","call_id":"call_orphan","name":"exec","input":"pwd"}`),
		}
		items, exists, err := buildOpenAIWSReplayInputSequence(
			previousOrphan, true,
			[]byte(`{"previous_response_id":"resp_1","input":[{"role":"user","content":"continue"}]}`), true,
		)
		require.NoError(t, err)
		require.True(t, exists)
		require.Len(t, items, 2)
		require.Equal(t, "hello", gjson.GetBytes(items[0], "text").String())
		require.Equal(t, "user", gjson.GetBytes(items[1], "role").String())

		// item_reference does not complete a historical call.
		prevUnpaired := []json.RawMessage{
			json.RawMessage(`{"type":"custom_tool_call","id":"item_1","call_id":"call_1","name":"exec","input":"pwd"}`),
		}
		items, exists, err = buildOpenAIWSReplayInputSequence(
			prevUnpaired, true,
			[]byte(`{"previous_response_id":"resp_1","input":[{"type":"item_reference","id":"call_1"},{"role":"user","content":"continue"}]}`), true,
		)
		require.NoError(t, err)
		require.True(t, exists)
		require.Len(t, items, 2)
		require.Equal(t, "item_reference", gjson.GetBytes(items[0], "type").String())
		require.Equal(t, "user", gjson.GetBytes(items[1], "role").String())

		// Current turn orphan custom_tool_call is preserved.
		items, exists, err = buildOpenAIWSReplayInputSequence(
			[]json.RawMessage{json.RawMessage(`{"type":"input_text","text":"first"}`)}, true,
			[]byte(`{"previous_response_id":"resp_1","input":[{"type":"custom_tool_call","id":"item_live","call_id":"call_live","name":"exec","input":"pwd"}]}`), true,
		)
		require.NoError(t, err)
		require.True(t, exists)
		require.Len(t, items, 2)
		require.Equal(t, "custom_tool_call", gjson.GetBytes(items[1], "type").String())
		require.Equal(t, "call_live", gjson.GetBytes(items[1], "call_id").String())
	})

	t.Run("AdaptResponsesClientToolsWithInheritedMapping omits vs explicit empty tools", func(t *testing.T) {
		inherited := apicompat.ResponsesClientToolMapping{CustomTools: map[string]bool{"exec": true}}

		omittedToolsReq := map[string]any{
			"input": []any{
				map[string]any{"type": "custom_tool_call", "name": "exec", "call_id": "call_1", "input": "pwd"},
				map[string]any{"type": "custom_tool_call_output", "call_id": "call_1", "id": "ctco_1", "output": "ok"},
			},
		}
		mapping, changed, err := apicompat.AdaptResponsesClientToolsWithInheritedMapping(omittedToolsReq, inherited)
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, inherited, mapping)
		items := omittedToolsReq["input"].([]any)
		require.Equal(t, "function_call", items[0].(map[string]any)["type"])
		require.Equal(t, "function_call_output", items[1].(map[string]any)["type"])
		require.NotContains(t, items[1].(map[string]any), "id")

		explicitEmptyToolsReq := map[string]any{
			"tools": []any{},
			"input": []any{map[string]any{"type": "custom_tool_call", "name": "exec", "input": "pwd"}},
		}
		mapping, changed, err = apicompat.AdaptResponsesClientToolsWithInheritedMapping(explicitEmptyToolsReq, inherited)
		require.NoError(t, err)
		require.False(t, changed)
		require.Empty(t, mapping)
		require.Equal(t, "custom_tool_call", explicitEmptyToolsReq["input"].([]any)[0].(map[string]any)["type"])
	})

	t.Run("WS HTTP bridge reuses client tool mapping when follow-up omits tools", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		firstSSE := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_custom_first\",\"model\":\"gpt-5.6-sol\",\"output\":[{\"type\":\"function_call\",\"id\":\"fc_custom_1\",\"call_id\":\"call_custom_1\",\"name\":\"exec\",\"arguments\":\"{\\\"input\\\":\\\"pwd\\\"}\"}],\"usage\":{\"input_tokens\":9,\"output_tokens\":1}}}\n\n"
		secondSSE := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_custom_second\",\"model\":\"gpt-5.6-sol\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(firstSSE))},
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(secondSSE))},
		}}
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
		cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		svc := &OpenAIGatewayService{
			cfg: cfg, httpUpstream: upstream, cache: &stubGatewayCache{},
			openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
		}
		account := &Account{
			ID: 9101, Name: "v13-api-key-custom-followup", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "sk-upstream"}, Extra: map[string]any{"responses_websockets_v2_enabled": true},
			Concurrency: 1, Status: StatusActive, Schedulable: true,
		}

		errCh := make(chan error, 1)
		wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				errCh <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
			_, firstMessage, err := conn.Read(readCtx)
			cancelRead()
			if err != nil {
				errCh <- err
				return
			}
			rec := httptest.NewRecorder()
			ginCtx, _ := gin.CreateTestContext(rec)
			ginCtx.Request = r.Clone(r.Context())
			errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
		}))
		defer wsServer.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
		cancelDial()
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		sendAndRecv := func(payload string) []byte {
			wctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer wcancel()
			require.NoError(t, clientConn.Write(wctx, coderws.MessageText, []byte(payload)))
			rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer rcancel()
			_, event, rerr := clientConn.Read(rctx)
			require.NoError(t, rerr)
			return event
		}

		ev1 := sendAndRecv(`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"tools":[{"type":"custom","name":"exec"}],"input":"run pwd"}`)
		require.Equal(t, "response.completed", gjson.GetBytes(ev1, "type").String())
		ev1Out := gjson.GetBytes(ev1, "response.output.0")
		require.Equal(t, "custom_tool_call", ev1Out.Get("type").String())
		require.Equal(t, "ctc_custom_1", ev1Out.Get("id").String())
		require.Equal(t, "call_custom_1", ev1Out.Get("call_id").String())
		require.Equal(t, "exec", ev1Out.Get("name").String())
		require.Equal(t, "pwd", ev1Out.Get("input").String())
		require.False(t, ev1Out.Get("arguments").Exists())
		ev2 := sendAndRecv(`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"previous_response_id":"resp_custom_first","input":[{"type":"custom_tool_call_output","id":"ctco_client_output_1","call_id":"call_custom_1","output":"ok"}]}`)
		require.Equal(t, "response.completed", gjson.GetBytes(ev2, "type").String())

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case proxyErr := <-errCh:
			require.NoError(t, proxyErr)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for bridge")
		}

		require.Len(t, upstream.bodies, 2)
		firstTools := gjson.GetBytes(upstream.bodies[0], "tools").Array()
		require.Len(t, firstTools, 1)
		require.Equal(t, "function", firstTools[0].Get("type").String())
		secondTools := gjson.GetBytes(upstream.bodies[1], "tools").Array()
		require.Len(t, secondTools, 1)
		require.Equal(t, "function", secondTools[0].Get("type").String())
		require.Equal(t, "exec", secondTools[0].Get("name").String())
		secondInput := gjson.GetBytes(upstream.bodies[1], "input").Array()
		require.Len(t, secondInput, 3)
		require.Equal(t, "function_call", secondInput[1].Get("type").String())
		require.Equal(t, "function_call_output", secondInput[2].Get("type").String())
		require.False(t, secondInput[2].Get("id").Exists())
	})
}

// ============================================================================
// V13-R27 (upstream 81ac8ccd64 / 277aa1411d / cf6aa1a5c3): unary SSE terminal
// classification, end stream without EOF, context-window sanitization
// ============================================================================

type v13HangingSSEAfterTerminal struct {
	payload   []byte
	sent      bool
	release   chan struct{}
	closeOnce sync.Once
}

func (r *v13HangingSSEAfterTerminal) Read(data []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(data, r.payload), nil
	}
	<-r.release
	return 0, io.EOF
}

func (r *v13HangingSSEAfterTerminal) Close() error {
	r.closeOnce.Do(func() { close(r.release) })
	return nil
}

func TestV13R27_NonStreamingUnexpectedSSE_TerminalNoEOF_AndContextWindowSanitization(t *testing.T) {
	newCtx := func() (*gin.Context, *httptest.ResponseRecorder) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		return c, rec
	}
	newResp := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"rid-v13-r27"}},
		}
	}
	newAcct := func() *Account {
		return &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Name: "pool-account", Credentials: map[string]any{"pool_mode": true}}
	}
	sseFrame := func(eventType, data string) []byte {
		return []byte("event: " + eventType + "\ndata: " + data + "\n\ndata: [DONE]\n")
	}

	t.Run("capacity_and_unclassified_response_failed_failover_before_output", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		for _, data := range []string{
			`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model.","type":"invalid_request_error"}}`,
			`{"type":"response.failed","error":{"message":"upstream rejected request"}}`,
		} {
			c, rec := newCtx()
			res, err := svc.handleSSEToJSON(newResp(), c, sseFrame("response.failed", data), "model", "model", newAcct())
			require.Nil(t, res)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
		}

		// Passthrough path parity.
		c, rec := newCtx()
		res, err := svc.handlePassthroughSSEToJSON(newResp(), c, sseFrame("response.failed", `{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model.","type":"invalid_request_error"}}`), "model", "model", newAcct())
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Empty(t, rec.Body.String())
	})

	t.Run("non_retryable_and_committed_keep_protocol_error", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		for _, data := range []string{
			`{"type":"response.failed","error":{"type":"invalid_request_error","code":"invalid_request","message":"unknown parameter foo"}}`,
			`{"type":"response.failed","response":{"id":"resp_failed","status":"failed","output":[],"error":{"code":"upstream_error","message":"input exceeds the context window"}}}`,
			`{"type":"response.failed","error":{"type":"content_policy_violation","message":"blocked by our content policy"}}`,
		} {
			c, rec := newCtx()
			res, err := svc.handleSSEToJSON(newResp(), c, sseFrame("response.failed", data), "model", "model", newAcct())
			require.Nil(t, res)
			require.Error(t, err)
			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr))
			require.Equal(t, http.StatusBadGateway, rec.Code)
		}

		// Committed response never proposes failover and never writes a second response.
		c, rec := newCtx()
		MarkResponseCommitted(c)
		committedPayload := []byte(`{"type":"response.failed","error":{"message":"Selected model is at capacity. Please try a different model."}}`)
		require.Nil(t, svc.nonStreamingTerminalFailureFailover(c, newResp(), newAcct(), false, "response.failed", committedPayload, "Selected model is at capacity. Please try a different model."))
		res, err := svc.handleSSEToJSON(newResp(), c, sseFrame("response.failed", string(committedPayload)), "model", "model", newAcct())
		require.Nil(t, res)
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr))
		require.Empty(t, rec.Body.String(), "committed response must not write a second HTTP response")

		// Nil account proposes nothing.
		cNil, _ := newCtx()
		require.Nil(t, svc.nonStreamingTerminalFailureFailover(cNil, newResp(), nil, false, "response.failed", []byte(`{"type":"response.failed","error":{"message":"at capacity"}}`), "at capacity"))
	})

	t.Run("bare_error_uses_conservative_classifier", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: &config.Config{}}

		nonTransient := `{"type":"error","error":{"message":"upstream rejected request"}}`
		require.True(t, openAIStreamFailedEventShouldFailover([]byte(nonTransient), "upstream rejected request"))
		require.False(t, openAIUnarySSEBareErrorShouldFailover([]byte(nonTransient), "upstream rejected request"))

		c1, rec1 := newCtx()
		_, err1 := svc.handleSSEToJSON(newResp(), c1, sseFrame("error", nonTransient), "model", "model", newAcct())
		var fe1 *UpstreamFailoverError
		require.False(t, errors.As(err1, &fe1))
		require.Equal(t, http.StatusBadGateway, rec1.Code)

		transient := `{"type":"error","error":{"message":"Temporary upstream failure, please retry"}}`
		c2, _ := newCtx()
		_, err2 := svc.handleSSEToJSON(newResp(), c2, sseFrame("error", transient), "model", "model", newAcct())
		var fe2 *UpstreamFailoverError
		require.ErrorAs(t, err2, &fe2)
		require.False(t, c2.Writer.Written())
	})

	t.Run("streaming_terminal_event_ends_without_waiting_for_EOF", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		body := "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":7,\"output_tokens\":5}}}\n\n"
		reader := &v13HangingSSEAfterTerminal{payload: []byte(body), release: make(chan struct{})}
		t.Cleanup(func() { _ = reader.Close() })

		rec := &v13ThreadSafeRecorder{ResponseRecorder: httptest.NewRecorder()}
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
			StreamKeepaliveInterval:   1,
			StreamDataIntervalTimeout: 30,
			MaxLineSize:               defaultMaxLineSize,
		}}}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       reader,
		}

		type streamOut struct {
			res *openaiStreamingResult
			err error
		}
		doneCh := make(chan streamOut, 1)
		go func() {
			res, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, time.Now(), "gpt-5.4", "gpt-5.4")
			doneCh <- streamOut{res: res, err: err}
		}()

		select {
		case out := <-doneCh:
			require.NoError(t, out.err)
			require.NotNil(t, out.res)
			require.Equal(t, 7, out.res.usage.InputTokens)
			require.Equal(t, 5, out.res.usage.OutputTokens)
		case <-time.After(3 * time.Second):
			t.Fatal("stream did not end after terminal event; still waiting for upstream EOF")
		}
	})

	t.Run("context_window_passthrough_error_does_not_failover_and_sanitizes_envelope", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusBadRequest,
			Header: http.Header{
				"Content-Type": []string{"application/json"},
				"Set-Cookie":   []string{"secret=1"},
			},
			Body: io.NopCloser(strings.NewReader(`{"error":{"code":"context_length_exceeded","message":"secret-upstream.internal: Your input exceeds the context window of this model"}}`)),
		}}
		cfg := v13MessagesChatFallbackConfig()
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := v13MessagesChatFallbackBaseAccount()
		account.Extra = map[string]any{"openai_passthrough": true}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		res, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","stream":false,"input":"too long"}`))
		require.Error(t, err)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr), "deterministic context-window error must not failover")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "The input exceeds the context window", gjson.Get(rec.Body.String(), "error.message").String())
		require.NotContains(t, rec.Body.String(), "secret-upstream.internal")
		require.Empty(t, rec.Header().Get("Set-Cookie"))
	})
}

// ============================================================================
// V13-R29 (upstream 7918b1a9c5): response.failed semantic status passthrough
// ============================================================================

func TestV13R29_ResponseFailed_SemanticStatusPassthroughAndOps(t *testing.T) {
	bindRule := func(c *gin.Context, platform string, statusCode int, keyword string, responseCode int) {
		rule := &model.ErrorPassthroughRule{
			ID:              1,
			Name:            "v13-r29-status-rule",
			Enabled:         true,
			Priority:        1,
			Platforms:       []string{platform},
			ErrorCodes:      []int{statusCode},
			Keywords:        []string{keyword},
			MatchMode:       model.MatchModeAll,
			ResponseCode:    &responseCode,
			PassthroughBody: true,
		}
		epSvc := &ErrorPassthroughService{}
		epSvc.setLocalCache([]*model.ErrorPassthroughRule{rule})
		BindErrorPassthroughService(c, epSvc)
	}

	contextFailedSSE := "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"id":"resp_ctx","status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}}` + "\n\n"

	t.Run("chat_completions_matches_via_semantic_status", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":false}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		bindRule(c, PlatformOpenAI, http.StatusBadRequest, "context_length_exceeded", http.StatusBadRequest)

		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(contextFailedSSE)),
		}}
		svc := &OpenAIGatewayService{cfg: v13MessagesChatFallbackConfig(), httpUpstream: upstream}
		_, err := svc.ForwardAsChatCompletions(context.Background(), c, v13MessagesChatFallbackBaseAccount(), body, "", "")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "context window")
	})

	t.Run("messages_matches_via_semantic_status", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		body := []byte(`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":false}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		bindRule(c, PlatformOpenAI, http.StatusBadRequest, "context_length_exceeded", http.StatusBadRequest)

		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(contextFailedSSE)),
		}}
		svc := &OpenAIGatewayService{cfg: v13MessagesChatFallbackConfig(), httpUpstream: upstream}
		_, err := svc.ForwardAsAnthropic(context.Background(), c, v13MessagesChatFallbackBaseAccount(), body, "", "")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.NotEmpty(t, gjson.Get(rec.Body.String(), "error.message").String())
	})

	t.Run("responses_streaming_and_passthrough_record_ops_upstream_error_on_rule_hit", func(t *testing.T) {
		for _, passthrough := range []bool{false, true} {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			bindRule(c, PlatformOpenAI, http.StatusBadRequest, "context_length_exceeded", http.StatusBadRequest)

			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"rid-r29"}},
				Body:       io.NopCloser(strings.NewReader(contextFailedSSE)),
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
			acct := &Account{ID: 55, Platform: PlatformOpenAI, Name: "openai-r29"}

			var err error
			if passthrough {
				_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
			} else {
				_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
			}
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, rec.Code, "passthrough=%v", passthrough)

			opsVal, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok, "passthrough hit must record ops upstream error event (passthrough=%v)", passthrough)
			events, _ := opsVal.([]*OpsUpstreamErrorEvent)
			require.NotEmpty(t, events)
			require.Equal(t, http.StatusBadRequest, events[0].UpstreamStatusCode)
		}
	})

	t.Run("platform_grok_rule_matches_grok_and_not_openai", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		bindRule(c, PlatformGrok, http.StatusTooManyRequests, "rate_limit", http.StatusTooManyRequests)

		payload := []byte(`{"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded","message":"rate limit reached"}}}`)
		grokAcct := &Account{ID: 61, Platform: PlatformGrok, Name: "grok-acc"}
		openaiAcct := &Account{ID: 62, Platform: PlatformOpenAI, Name: "openai-acc"}

		_, openaiMatched := matchOpenAIResponseFailedRule(c, openaiAcct, false, "rid-o", payload)
		require.False(t, openaiMatched)

		match, grokMatched := matchOpenAIResponseFailedRule(c, grokAcct, false, "rid-g", payload)
		require.True(t, grokMatched)
		require.Equal(t, http.StatusTooManyRequests, match.status)
	})
}

// ============================================================================
// V13-R30 (upstream fa01aec80d): foreign model hyphenated prefix & bare protection
// ============================================================================

func TestV13R30_ForeignModelHyphenatedPrefixesAndBareNames(t *testing.T) {
	rejected := []string{
		"deepseek-chat",
		"DeepSeek-V4",
		"qwen-max",
		"qwen2-72b",
		"qwen3-235b-thinking",
		"qwen4-max",
		"llama-3.1",
		"llama2-70b",
		"llama3-8b",
		"moonshot-v1",
		"minimax-01",
		"mistral-large",
		"mixtral-8x7b",
	}
	for _, m := range rejected {
		require.False(t, isOpenAIOAuthServableModel(m), "foreign hyphenated model %q must be rejected", m)
	}

	allowed := []string{
		"deepseekcoder",
		"DeepThink-x",
		"qwenmodel",
		"llamacoder",
		"gpt-5.4",
		"gpt-5.3-codex",
	}
	for _, m := range allowed {
		require.True(t, isOpenAIOAuthServableModel(m), "bare/non-blacklisted model %q must be allowed", m)
	}
}

// ============================================================================
// V13-R31 (upstream 7a38c66214): count_tokens bridge & OAuth 401/403/404
// ============================================================================

func TestV13R31_CountTokens_BridgeAndOAuthProtocolized404(t *testing.T) {
	t.Run("APIKey_bridges_to_responses_input_tokens_and_returns_only_input_tokens", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := []byte(`{"model":"claude-sonnet-4-5","system":"You are helpful.","messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"object":"response.input_tokens","input_tokens":42}`)),
		}}
		svc := &OpenAIGatewayService{cfg: v13MessagesChatFallbackConfig(), httpUpstream: upstream}
		account := v13MessagesChatFallbackBaseAccount()
		account.Status = StatusActive
		account.Schedulable = true

		err := svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, "gpt-5.3-codex")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.JSONEq(t, `{"input_tokens":42}`, rec.Body.String())
		require.Equal(t, "http://upstream.example/v1/responses/input_tokens", upstream.lastReq.URL.String())
		require.True(t, gjson.GetBytes(upstream.lastBody, "input").Exists())
		require.False(t, gjson.GetBytes(upstream.lastBody, "messages").Exists())
	})

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(fmt.Sprintf("OAuth_%d_returns_protocolized_404_without_harming_account", status), func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := []byte(`{"model":"claude-opus-4-1","messages":[{"role":"user","content":"hello"}]}`)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")

			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: status,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"unsupported"}}`)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 202, Name: "v13-oauth-count-tokens", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Concurrency: 1, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"access_token": "oauth-token"},
			}

			err := svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, "gpt-5.4")
			require.NoError(t, err, "OAuth %d must not return an error that cools down or disables the account", status)
			require.Equal(t, http.StatusNotFound, rec.Code)
			require.Contains(t, rec.Body.String(), "Token counting is not supported for this OpenAI account type")
			require.Equal(t, StatusActive, account.Status)
			require.True(t, account.Schedulable)
		})
	}
}

// ============================================================================
// V13-R35 (local policy over 71aa6e3574): Antigravity explicit Sonnet 4.5 & rate limit
// ============================================================================

func TestV13R35_Antigravity_LocalSonnet45RoutingAndRateLimitAttribution(t *testing.T) {
	// Local CCAI contract: all three Sonnet 4.5 variants remain on 4.5 and are
	// never silently migrated to claude-sonnet-4-6.
	wantMapping := map[string]string{
		"claude-sonnet-4-5":          "claude-sonnet-4-5",
		"claude-sonnet-4-5-thinking": "claude-sonnet-4-5-thinking",
		"claude-sonnet-4-5-20250929": "claude-sonnet-4-5",
	}
	emptyAccount := &Account{Platform: PlatformAntigravity}
	for reqModel, want := range wantMapping {
		require.Equal(t, want, domain.DefaultAntigravityModelMapping[reqModel], "domain default mapping for %s", reqModel)
		require.Equal(t, want, mapAntigravityModel(emptyAccount, reqModel), "mapAntigravityModel for %s", reqModel)
	}

	// Explicit single-step account mapping stops at claude-sonnet-4-5.
	explicitAccount := &Account{
		Platform: PlatformAntigravity,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"custom-sonnet":     "claude-sonnet-4-5",
				"claude-sonnet-4-5": "claude-sonnet-4-6",
			},
		},
	}
	require.Equal(t, "claude-sonnet-4-5", mapAntigravityModel(explicitAccount, "custom-sonnet"))

	// model_rate_limit attribution: limiting claude-sonnet-4-5 affects
	// claude-sonnet-4-5 and claude-sonnet-4-5-20250929, NOT claude-sonnet-4-6;
	// limiting claude-sonnet-4-5-thinking isolates the thinking variant.
	future := time.Now().Add(10 * time.Minute).Format(time.RFC3339)
	sonnet45Limited := &Account{
		Platform: PlatformAntigravity,
		Extra: map[string]any{
			modelRateLimitsKey: map[string]any{
				"claude-sonnet-4-5": map[string]any{"rate_limit_reset_at": future},
			},
		},
	}
	require.True(t, sonnet45Limited.isModelRateLimitedWithContext(context.Background(), "claude-sonnet-4-5"))
	require.True(t, sonnet45Limited.isModelRateLimitedWithContext(context.Background(), "claude-sonnet-4-5-20250929"))
	require.False(t, sonnet45Limited.isModelRateLimitedWithContext(context.Background(), "claude-sonnet-4-6"))

	thinkingLimited := &Account{
		Platform: PlatformAntigravity,
		Extra: map[string]any{
			modelRateLimitsKey: map[string]any{
				"claude-sonnet-4-5-thinking": map[string]any{"rate_limit_reset_at": future},
			},
		},
	}
	require.True(t, thinkingLimited.isModelRateLimitedWithContext(context.Background(), "claude-sonnet-4-5-thinking"))
	require.False(t, thinkingLimited.isModelRateLimitedWithContext(context.Background(), "claude-sonnet-4-6"))
}

// ============================================================================
// V13-R37 (upstream 8b95dc94f8): OAuth legacy beta strip & caller beta preserve
// ============================================================================

func TestV13R37_OpenAIBuildUpstreamRequestOAuthResponsesPreservesCallerBeta(t *testing.T) {
	gin.SetMode(gin.TestMode)
	makeRequest := func(betaValues ...string) *gin.Context {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader([]byte(`{"model":"gpt-5.5","input":"hello"}`)))
		for _, value := range betaValues {
			c.Request.Header.Add("OpenAI-Beta", value)
		}
		return c
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	oauth := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"chatgpt_account_id": "chatgpt-acc"}}
	apiKey := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-api-key"}}

	t.Run("preserves caller multi-agent beta", func(t *testing.T) {
		c := makeRequest("responses_multi_agent=v1")
		req, err := svc.buildUpstreamRequest(c.Request.Context(), c, oauth, []byte(`{"model":"gpt-5.5","input":"hello"}`), "token", true, "", false)
		require.NoError(t, err)
		require.Equal(t, "responses_multi_agent=v1", req.Header.Get("OpenAI-Beta"))
	})

	t.Run("preserves mixed beta tokens and removes legacy token", func(t *testing.T) {
		c := makeRequest("responses_multi_agent=v1, responses=experimental", "future_feature=v2")
		req, err := svc.buildUpstreamRequest(c.Request.Context(), c, oauth, []byte(`{"model":"gpt-5.5","input":"hello"}`), "token", true, "", false)
		require.NoError(t, err)
		require.Equal(t, []string{"responses_multi_agent=v1", "future_feature=v2"}, req.Header.Values("OpenAI-Beta"))
	})

	t.Run("only legacy token leaves no empty header", func(t *testing.T) {
		c := makeRequest("responses=experimental")
		req, err := svc.buildUpstreamRequest(c.Request.Context(), c, oauth, []byte(`{"model":"gpt-5.5","input":"hello"}`), "token", true, "", false)
		require.NoError(t, err)
		require.Empty(t, req.Header.Values("OpenAI-Beta"))
	})

	t.Run("absent beta remains absent", func(t *testing.T) {
		c := makeRequest()
		req, err := svc.buildUpstreamRequest(c.Request.Context(), c, oauth, []byte(`{"model":"gpt-5.5","input":"hello"}`), "token", true, "", false)
		require.NoError(t, err)
		require.Empty(t, req.Header.Values("OpenAI-Beta"))
	})

	t.Run("api key remains caller controlled", func(t *testing.T) {
		c := makeRequest("responses=experimental, responses_multi_agent=v1")
		req, err := svc.buildUpstreamRequest(c.Request.Context(), c, apiKey, []byte(`{"model":"gpt-5.5","input":"hello"}`), "token", true, "", false)
		require.NoError(t, err)
		require.Equal(t, []string{"responses=experimental, responses_multi_agent=v1"}, req.Header.Values("OpenAI-Beta"))
	})

	t.Run("compact OAuth removes legacy token and preserves independent beta", func(t *testing.T) {
		c := makeRequest("responses=experimental, future_feature=v1")
		c.Request.URL.Path = "/v1/responses/compact"
		req, err := svc.buildUpstreamRequest(c.Request.Context(), c, oauth, []byte(`{"model":"gpt-5.5","input":"hello"}`), "token", false, "", false)
		require.NoError(t, err)
		require.Equal(t, "future_feature=v1", req.Header.Get("OpenAI-Beta"))
	})
}

// ============================================================================
// V13-R40 (upstream 2e31d8b702): allowed_tools preservation & reserved python
// ============================================================================

func TestV13R40_AllowedTools_ThreeGroups(t *testing.T) {
	t.Run("preserves valid allowed_tools in top_level and additional_tools", func(t *testing.T) {
		for _, placement := range []string{"top_level", "additional_tools"} {
			for _, mode := range []string{"auto", "required"} {
				t.Run(placement+"/"+mode, func(t *testing.T) {
					decision := map[string]any{"type": "function", "name": "ProbeAccept"}
					choice := map[string]any{
						"type":  "allowed_tools",
						"mode":  mode,
						"tools": []any{map[string]any{"type": "function", "name": "ProbeAccept"}},
					}
					tools := []any{
						map[string]any{"type": "function", "name": "ProbeBase"},
						map[string]any{"type": "web_search"},
						map[string]any{"type": "image_generation"},
					}
					input := []any{map[string]any{"type": "message", "role": "user", "content": "probe"}}
					if placement == "top_level" {
						tools = append(tools, decision)
					} else {
						input = append(input, map[string]any{
							"type": "additional_tools", "role": "developer", "tools": []any{decision},
						})
					}
					reqBody := map[string]any{"tools": tools, "input": input, "tool_choice": choice}
					before, err := json.Marshal(reqBody)
					require.NoError(t, err)
					reqBody["model"] = "gpt-6-astra"
					result := applyCodexOAuthTransform(reqBody, true, false)
					require.NoError(t, result.Error)
					after, err := json.Marshal(map[string]any{
						"tools": reqBody["tools"], "input": reqBody["input"], "tool_choice": reqBody["tool_choice"],
					})
					require.NoError(t, err)
					require.JSONEq(t, string(before), string(after))
				})
			}
		}
	})

	t.Run("invalid allowed_tools never degrades to auto", func(t *testing.T) {
		for _, choice := range []map[string]any{
			{"type": "allowed_tools"},
			{"type": "allowed_tools", "mode": "invalid", "tools": []any{}},
			{"type": "allowed_tools", "mode": "required", "tools": "invalid"},
			{"type": "allowed_tools", "mode": "required", "tools": []any{map[string]any{"type": "function", "name": "missing"}}},
		} {
			reqBody := map[string]any{"tool_choice": choice}
			require.False(t, normalizeCodexToolChoice(reqBody))
			require.Equal(t, choice, reqBody["tool_choice"])
		}
	})

	t.Run("reserved python reference is aliased alongside declaration with reverse map", func(t *testing.T) {
		declaration := map[string]any{"type": "function", "name": "python"}
		reference := map[string]any{"type": "function", "name": "python"}
		choice := map[string]any{"type": "allowed_tools", "mode": "required", "tools": []any{reference}}
		reqBody := map[string]any{
			"model": "gpt-6-astra", "tools": []any{declaration}, "tool_choice": choice,
		}
		result := applyCodexOAuthTransform(reqBody, true, false)
		require.NoError(t, result.Error)
		require.Equal(t, choice, reqBody["tool_choice"])
		require.Equal(t, codexPythonToolAlias, declaration["name"])
		require.Equal(t, codexPythonToolAlias, reference["name"])
		require.Equal(t, "python", result.ToolNameReverse[codexPythonToolAlias])
	})
}

// ============================================================================
// V13-R41 (upstream 10c8f523c4): automatic passthrough keeps reasoning.effort=none
// ============================================================================

func TestV13R41_NoneReasoningEffort_AutomaticPassthroughPreservesRequest(t *testing.T) {
	body := []byte(`{"model":"qwen3.8-27b","input":"hi","max_output_tokens":20,"reasoning":{"effort":"none"},"presence_penalty":1.5}`)

	t.Run("passthrough enabled preserves reasoning.effort=none", func(t *testing.T) {
		account := &Account{
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"base_url": "https://compat.example/v1",
			},
			Extra: map[string]any{"openai_passthrough": true},
		}
		got, changed, err := filterOpenAIResponsesNoneReasoningEffortForAccount(account, body)
		require.NoError(t, err)
		require.False(t, changed)
		require.JSONEq(t, string(body), string(got))
	})

	t.Run("non-passthrough custom compat upstream still strips reasoning.effort=none", func(t *testing.T) {
		account := &Account{
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"base_url": "https://compat.example/v1",
			},
		}
		got, changed, err := filterOpenAIResponsesNoneReasoningEffortForAccount(account, body)
		require.NoError(t, err)
		require.True(t, changed)
		require.False(t, gjson.GetBytes(got, "reasoning.effort").Exists())
		require.Equal(t, "qwen3.8-27b", gjson.GetBytes(got, "model").String())
	})

	t.Run("non-none effort values remain intact", func(t *testing.T) {
		highBody := []byte(`{"model":"qwen3.8-27b","input":"hi","reasoning":{"effort":"high"}}`)
		account := &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"base_url": "https://compat.example/v1"},
		}
		got, changed, err := filterOpenAIResponsesNoneReasoningEffortForAccount(account, highBody)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, "high", gjson.GetBytes(got, "reasoning.effort").String())
	})
}
