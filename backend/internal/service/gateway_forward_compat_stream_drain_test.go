package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ac149DrainHead 含早期 usage（message_start 的 input_tokens）与首段正文。
const ac149DrainHead = `event: message_start
data: {"type":"message_start","message":{"id":"msg_drain","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-6","usage":{"input_tokens":3,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}

`

// ac149DrainLate 是客户端断开后才到达的 usage，无 stop_reason 且无终态事件。
const ac149DrainLate = `event: message_delta
data: {"type":"message_delta","delta":{},"usage":{"output_tokens":9}}

`

// ac149DrainResponse 包装上游 body，避免依赖其他测试文件中的辅助函数。
func ac149DrainResponse(body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}
}

// ac149DrainWriter 在首次写入正文时触发 onContent，由测试在此断开客户端。
type ac149DrainWriter struct {
	*httptest.ResponseRecorder
	once      sync.Once
	onContent func()
}

func (w *ac149DrainWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if strings.Contains(string(p), "partial") {
		w.once.Do(w.onContent)
	}
	return n, err
}

// TestAnthropicCompatStream_ClientDisconnectAfterOutputDrainIsBounded 在首段正文写出后
// 才断开客户端，断开后上游继续送迟到 usage 且不再结束。验证：drain 有界、早期与迟到 usage
// 都被计入、断开后不写任何终态成功帧。
func TestAnthropicCompatStream_ClientDisconnectAfterOutputDrainIsBounded(t *testing.T) {
	for _, handler := range []string{"chat_completions", "responses"} {
		t.Run(handler, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			released := make(chan struct{})
			rec := httptest.NewRecorder()
			w := &ac149DrainWriter{ResponseRecorder: rec, onContent: func() {
				cancel()
				close(released)
			}}
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)

			cfg := &config.Config{}
			cfg.Gateway.StreamDataIntervalTimeout = 1
			svc := &GatewayService{cfg: cfg}

			r, pw := io.Pipe()
			// 独立看门狗：若 drain 上限被移除，在断言超时前关闭上游读端，使测试失败而非挂起。
			watchdog := time.AfterFunc(8*time.Second, func() {
				_ = r.CloseWithError(io.ErrClosedPipe)
			})
			writerDone := make(chan struct{})
			go func() {
				defer close(writerDone)
				if _, err := io.WriteString(pw, ac149DrainHead); err != nil {
					return
				}
				select {
				case <-released:
				case <-time.After(5 * time.Second):
					_ = pw.CloseWithError(io.ErrUnexpectedEOF)
					return
				}
				_, _ = io.WriteString(pw, ac149DrainLate)
				// 保持上游不结束，由 drain 的读间隔上限收尾。
			}()
			t.Cleanup(func() {
				watchdog.Stop()
				_ = r.Close()
				_ = pw.Close()
				<-writerDone
			})

			resp := ac149DrainResponse(r)
			start := time.Now()
			var result *ForwardResult
			var err error
			if handler == "chat_completions" {
				result, err = svc.handleCCStreamingFromAnthropic(resp, c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), true)
			} else {
				result, err = svc.handleResponsesStreamingResponse(resp, c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
			}
			elapsed := time.Since(start)

			require.Less(t, elapsed, 10*time.Second, "drain after output must be bounded")
			require.ErrorIs(t, err, ErrAnthropicNativeStreamIdle)
			require.NotNil(t, result)
			require.True(t, result.ClientDisconnect)
			require.Equal(t, 3, result.Usage.InputTokens, "early input_tokens from message_start")
			require.Equal(t, 9, result.Usage.OutputTokens, "late output_tokens from message_delta")

			body := rec.Body.String()
			require.Equal(t, 1, strings.Count(body, `"partial"`), "content written once before disconnect")
			require.NotContains(t, body, "[DONE]")
			require.NotContains(t, body, `"finish_reason":"stop"`)
			require.NotContains(t, body, "response.completed")
			require.NotContains(t, body, "stream_timeout", "no timeout terminal after client disconnect")
		})
	}
}
