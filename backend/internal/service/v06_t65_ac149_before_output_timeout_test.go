package service

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06T65AC149AnthropicToChatBufferedBeforeOutputIdleTimeoutDoesNotFailOver(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Gateway.StreamDataIntervalTimeout = 1
		upstreamBody := &nativeAnthropicBlockingBody{
			prefix: strings.NewReader(""), closed: make(chan struct{}), readDone: make(chan struct{}),
		}
		defer upstreamBody.Close()
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       upstreamBody,
		}}
		svc := &GatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID: 901, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Concurrency: 1,
			Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://anthropic-timeout.invalid"},
		}
		const model = "claude-sonnet-4-5"
		body := []byte(`{"model":"` + model + `","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"fixture"}]}`)
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		start := time.Now()

		result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, body, &ParsedRequest{Body: body, Model: model})

		require.ErrorIs(t, err, ErrAnthropicNativeStreamIdle)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		require.Nil(t, result)
		require.Equal(t, time.Second, time.Since(start))
		require.Equal(t, http.StatusBadGateway, recorder.Code)
		require.JSONEq(t, `{"error":{"type":"server_error","message":"Upstream stream data interval timeout"}}`, recorder.Body.String())
		require.Len(t, upstream.requests, 1)
		require.Equal(t, "/v1/messages", upstream.requests[0].URL.Path)
		require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool(), "buffered clients still open an upstream SSE stream")
		synctest.Wait()
		select {
		case <-upstreamBody.readDone:
		default:
			t.Fatal("timed-out upstream read was not released")
		}
	})
}
