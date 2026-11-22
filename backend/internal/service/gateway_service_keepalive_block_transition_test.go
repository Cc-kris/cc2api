package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 前置非文本块（thinking）结束后，文本块开启期间的保活帧必须使用文本块的 index 和 delta 类型。
// 使用 synctest 虚拟时钟：keepalive 间隔与上游停顿都在气泡内推进，无真实 sleep。
func TestGatewayService_StreamingKeepaliveNoopDeltaFollowsTextBlockAfterThinking(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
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
			_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"))
			_, _ = pw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n"))
			time.Sleep(1500 * time.Millisecond)
			_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
			_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
			time.Sleep(1500 * time.Millisecond)
			_, _ = pw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"))
			_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"))
			_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
		}()

		result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
		_ = pr.Close()
		require.NoError(t, err)
		require.NotNil(t, result)
		body := rec.Body.String()
		require.Contains(t, body, `"index":0,"delta":{"type":"thinking_delta","thinking":""}`)
		require.Contains(t, body, `"index":1,"delta":{"type":"text_delta","text":""}`)
		require.NotContains(t, body, "event: ping")
	})
}

// 旧版本 Claude Code 在同一前置非文本块场景下仍使用 ping，不得输出空增量。
func TestGatewayService_StreamingKeepaliveLegacyPingAfterThinkingBlock(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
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
			_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"))
			_, _ = pw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n"))
			time.Sleep(1500 * time.Millisecond)
			_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
			_, _ = pw.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
			time.Sleep(1500 * time.Millisecond)
			_, _ = pw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"))
			_, _ = pw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
		}()

		result, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "model", "model", false)
		_ = pr.Close()
		require.NoError(t, err)
		require.NotNil(t, result)
		body := rec.Body.String()
		require.Contains(t, body, "event: ping")
		require.NotContains(t, body, `"delta":{"type":"thinking_delta","thinking":""}`)
		require.NotContains(t, body, `"delta":{"type":"text_delta","text":""}`)
	})
}
