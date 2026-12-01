package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type upstreamContextTestKey string

func TestGatewayService_StreamingReusesScannerBufferAndStillParsesUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			StreamDataIntervalTimeout: 0,
			MaxLineSize:               defaultMaxLineSize,
		},
	}

	svc := &GatewayService{
		cfg:              cfg,
		rateLimitService: &RateLimitService{},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}

	go func() {
		defer func() { _ = pw.Close() }()
		// Minimal SSE event to trigger parseSSEUsage
		_, _ = pw.Write([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n"))
		_, _ = pw.Write([]byte("data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":7}}\n\n"))
		_, _ = pw.Write([]byte("data: [DONE]\n\n"))
	}()

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.usage)
	require.Equal(t, 3, result.usage.InputTokens)
	require.Equal(t, 7, result.usage.OutputTokens)
}

func TestDetachUpstreamContextCancelsBeforeResponseStarts(t *testing.T) {
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), upstreamContextTestKey("test-key"), "test-value"))
	upstreamCtx, _ := detachUpstreamContext(parent)
	defer ReleaseDetachedUpstreamContext(upstreamCtx)

	cancel()

	select {
	case <-upstreamCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("upstream context was not canceled with the client before response start")
	}
	require.ErrorIs(t, upstreamCtx.Err(), context.Canceled)
	require.Equal(t, "test-value", upstreamCtx.Value(upstreamContextTestKey("test-key")))
}

func TestDetachUpstreamContextAllowsBoundedDrainAfterResponseStarts(t *testing.T) {
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), upstreamContextTestKey("test-key"), "test-value"))
	upstreamCtx, _ := detachUpstreamContext(parent)
	defer ReleaseDetachedUpstreamContext(upstreamCtx)

	trace := httptrace.ContextClientTrace(upstreamCtx)
	require.NotNil(t, trace)
	require.NotNil(t, trace.GotFirstResponseByte)
	trace.GotFirstResponseByte()
	cancel()

	require.NoError(t, upstreamCtx.Err())
	require.Equal(t, "test-value", upstreamCtx.Value(upstreamContextTestKey("test-key")))
}

func TestDetachUpstreamContextHasHardLifetimeLimit(t *testing.T) {
	upstreamCtx, _ := detachUpstreamContextWithTimeout(context.Background(), 20*time.Millisecond)
	defer ReleaseDetachedUpstreamContext(upstreamCtx)

	select {
	case <-upstreamCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("detached upstream context exceeded its hard lifetime limit")
	}
	require.ErrorIs(t, upstreamCtx.Err(), context.DeadlineExceeded)
}

func newStreamingResponseTestGatewayService() *GatewayService {
	return &GatewayService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				StreamDataIntervalTimeout: 0,
				MaxLineSize:               defaultMaxLineSize,
			},
		},
		rateLimitService: &RateLimitService{},
	}
}

func TestGatewayService_StreamingKeepaliveUsesIdleTimer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStreamingResponseTestGatewayService()
	svc.cfg.Gateway.StreamKeepaliveInterval = 1

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}

	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = pw.Write([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n"))
		time.Sleep(1100 * time.Millisecond)
		_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}()

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, rec.Body.String(), "event: ping")
}

func TestGatewayService_StreamingKeepaliveUsesNoopDeltaForAffectedClaudeCodeVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStreamingResponseTestGatewayService()
	svc.cfg.Gateway.StreamKeepaliveInterval = 1

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", "claude-cli/2.1.198 (external, cli)")

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}

	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = pw.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n"))
		_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
		_, _ = pw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"))
		time.Sleep(1100 * time.Millisecond)
		_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
		_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}()

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	require.NoError(t, err)
	require.NotNil(t, result)
	body := rec.Body.String()
	require.Contains(t, body, "event: content_block_delta")
	require.Contains(t, body, `"delta":{"type":"text_delta","text":""}`)
}

func TestGatewayService_StreamingKeepaliveUsesNoopDeltaDuringToolUseForAffectedClaudeCodeVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStreamingResponseTestGatewayService()
	svc.cfg.Gateway.StreamKeepaliveInterval = 1

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", "claude-cli/2.1.198 (external, cli)")

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}

	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = pw.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n"))
		_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"Edit\",\"input\":{}}}\n\n"))
		time.Sleep(1100 * time.Millisecond)
		_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"))
		_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}()

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	require.NoError(t, err)
	require.NotNil(t, result)
	body := rec.Body.String()
	require.Contains(t, body, "event: content_block_delta")
	require.Contains(t, body, `"index":1`)
	require.Contains(t, body, `"delta":{"type":"input_json_delta","partial_json":""}`)
}

func TestGatewayService_StreamingKeepaliveKeepsPingForOlderClaudeCodeVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStreamingResponseTestGatewayService()
	svc.cfg.Gateway.StreamKeepaliveInterval = 1

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", "claude-cli/2.1.187 (external, cli)")

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}

	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = pw.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n"))
		_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
		time.Sleep(1100 * time.Millisecond)
		_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
		_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}()

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	require.NoError(t, err)
	require.NotNil(t, result)
	body := rec.Body.String()
	require.Contains(t, body, "event: ping")
	require.NotContains(t, body, `"delta":{"type":"text_delta","text":""}`)
}

func TestNoopDeltaKeepaliveStateAfterFrame(t *testing.T) {
	inactive := noopDeltaKeepaliveState{index: -1}
	textOn0 := noopDeltaKeepaliveState{index: 0, deltaType: "text_delta"}
	toolOn1 := noopDeltaKeepaliveState{index: 1, deltaType: "input_json_delta"}
	frame := func(event, data string) string { return "event: " + event + "\ndata: " + data + "\n\n" }
	start := func(idx, blockType string) string {
		return frame("content_block_start", `{"type":"content_block_start","index":`+idx+`,"content_block":{"type":"`+blockType+`"}}`)
	}
	delta := func(idx, deltaType string) string {
		return frame("content_block_delta", `{"type":"content_block_delta","index":`+idx+`,"delta":{"type":"`+deltaType+`","text":"x"}}`)
	}
	stop := func(idx string) string {
		return frame("content_block_stop", `{"type":"content_block_stop","index":`+idx+`}`)
	}

	cases := []struct {
		name  string
		start noopDeltaKeepaliveState
		frame string
		want  noopDeltaKeepaliveState
	}{
		{"text start opens", inactive, start("0", "text"), textOn0},
		{"tool_use start opens", inactive, start("1", "tool_use"), toolOn1},
		{"unknown block type clears", textOn0, start("2", "server_tool_use"), inactive},
		{"fractional start index does not open", inactive, start("0.5", "text"), inactive},
		{"fractional start index clears previous", textOn0, start("0.5", "text"), inactive},
		{"negative start index does not open", inactive, start("-1", "text"), inactive},
		{"string start index does not open", inactive, start(`"0"`, "text"), inactive},
		{"matching delta maintains", textOn0, delta("0", "text_delta"), textOn0},
		{"delta without active does not open", inactive, delta("0", "text_delta"), inactive},
		{"delta other index clears, does not retarget", textOn0, delta("1", "text_delta"), inactive},
		{"delta other type clears", textOn0, delta("0", "input_json_delta"), inactive},
		{"fractional delta index clears", textOn0, delta("0.5", "text_delta"), inactive},
		{"stop matching index clears", textOn0, stop("0"), inactive},
		{"stop other index keeps", textOn0, stop("1"), textOn0},
		{"fractional stop index keeps", textOn0, stop("0.5"), textOn0},
		{"message_start clears", textOn0, frame("message_start", `{"type":"message_start","message":{}}`), inactive},
		{"message_stop clears", toolOn1, frame("message_stop", `{"type":"message_stop"}`), inactive},
		{"error clears", textOn0, frame("error", `{"type":"error","error":{"type":"x","message":"y"}}`), inactive},
		{"event name mismatch is ignored", textOn0, frame("content_block_stop", `{"type":"message_stop"}`), textOn0},
		{"invalid json is ignored", textOn0, "event: content_block_stop\ndata: {bad\n\n", textOn0},
		{"done is ignored", textOn0, "data: [DONE]\n\n", textOn0},
		{"ping is ignored", textOn0, frame("ping", `{"type":"ping"}`), textOn0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.start.afterFrame(tc.frame))
		})
	}
}

func TestGatewayService_StreamingKeepaliveFractionalIndexFallsBackToPing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStreamingResponseTestGatewayService()
	svc.cfg.Gateway.StreamKeepaliveInterval = 1

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", "claude-cli/2.1.198 (external, cli)")

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}

	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = pw.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n"))
		_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0.5,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
		_, _ = pw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0.5,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"))
		time.Sleep(1100 * time.Millisecond)
		_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}()

	result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
	_ = pr.Close()
	require.NoError(t, err)
	require.NotNil(t, result)
	body := rec.Body.String()
	require.Contains(t, body, "event: ping")
	require.NotContains(t, body, `"delta":{"type":"text_delta","text":""}`)
}

func TestNoopDeltaKeepaliveTracksRemappedContinuationIndex(t *testing.T) {
	frame := func(event, data string) string { return "event: " + event + "\ndata: " + data + "\n\n" }
	messageStart := frame("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`)
	textStart := frame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	textDelta := func(text string) string {
		return frame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`)
	}
	textStop := frame("content_block_stop", `{"type":"content_block_stop","index":0}`)

	sc := &StreamContinuation{openIndex: -1}
	st := noopDeltaKeepaliveState{index: -1}

	// 第一次尝试：text 块 0 完整写出，之后 nextIndex 为 1。
	for _, f := range []string{messageStart, textStart, textDelta("hello"), textStop} {
		out := sc.RewriteAnthropicBlock(f)
		require.NotEmpty(t, out)
		st = st.afterFrame(out)
	}
	require.False(t, st.active())

	// 续写尝试：message_start 被丢弃，上游 text 块 0 被重映射为客户端 index 1。
	sc.BeginAttempt()
	require.Empty(t, sc.RewriteAnthropicBlock(messageStart))

	startOut := sc.RewriteAnthropicBlock(textStart)
	require.Contains(t, startOut, `"index":1`)
	st = st.afterFrame(startOut)
	require.Equal(t, noopDeltaKeepaliveState{index: 1, deltaType: "text_delta"}, st)

	deltaOut := sc.RewriteAnthropicBlock(textDelta("world"))
	require.Contains(t, deltaOut, `"index":1`)
	st = st.afterFrame(deltaOut)
	require.Equal(t, noopDeltaKeepaliveState{index: 1, deltaType: "text_delta"}, st)

	// 被 RewriteAnthropicBlock 丢弃的帧不会进入状态跟踪：此处只有丢弃的 message_start，状态保持不变。
	dropped := sc.RewriteAnthropicBlock(messageStart)
	require.Empty(t, dropped)
	require.Equal(t, noopDeltaKeepaliveState{index: 1, deltaType: "text_delta"}, st)
}

func TestNoopDeltaKeepaliveTracksBatchOfCloseAndRemappedStart(t *testing.T) {
	frame := func(event, data string) string { return "event: " + event + "\ndata: " + data + "\n\n" }
	messageStart := frame("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`)
	thinkingStart := frame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
	thinkingDelta := frame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`)

	cases := []struct {
		name      string
		blockType string
		want      noopDeltaKeepaliveState
	}{
		{"tool_use", "tool_use", noopDeltaKeepaliveState{index: 1, deltaType: "input_json_delta"}},
		{"text", "text", noopDeltaKeepaliveState{index: 1, deltaType: "text_delta"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := &StreamContinuation{openIndex: -1}
			st := noopDeltaKeepaliveState{index: -1}

			// 第一次尝试：thinking 块 0 开始后未结束。
			for _, f := range []string{messageStart, thinkingStart, thinkingDelta} {
				out := sc.RewriteAnthropicBlock(f)
				require.NotEmpty(t, out)
				st = st.afterFrames(out)
			}
			require.Equal(t, noopDeltaKeepaliveState{index: 0, deltaType: "thinking_delta"}, st)

			// 续写尝试：旧 thinking 块先被关闭，新块以重映射后的 index 1 开始。
			sc.BeginAttempt()
			require.Empty(t, sc.RewriteAnthropicBlock(messageStart))
			start := frame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"`+tc.blockType+`"}}`)
			out := sc.RewriteAnthropicBlock(start)
			require.Contains(t, out, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			require.Contains(t, out, `"index":1`)

			st = st.afterFrames(out)
			require.Equal(t, tc.want, st)
		})
	}
}
