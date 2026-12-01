//go:build unit

package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V06-AC63 (idle): a Grok stream must always have an upstream-read deadline,
// even when gateway.stream_data_interval_timeout is unset (0 disables the
// generic watchdog entirely). Grok falls back to its own bounded default.
func TestAC63GrokStreamIdleTimeoutAlwaysHasDeadline(t *testing.T) {
	require.Equal(t, 180*time.Second, resolveGrokStreamIdleTimeout(0))
	require.Equal(t, 180*time.Second, resolveGrokStreamIdleTimeout(-1))
	require.Equal(t, 7*time.Second, resolveGrokStreamIdleTimeout(7))
}

// V06-AC63 (idle): a Grok stream that never produced client-visible output is a
// bounded pre-output failure. It must fail over immediately instead of hanging
// until the client gives up or consuming the same-account replay budget.
func TestAC63GrokPreOutputIdleFailsOver(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		StreamDataIntervalTimeout: 1,
		StreamKeepaliveInterval:   0,
		MaxLineSize:               defaultMaxLineSize,
	}}}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
	account := &Account{ID: 6311, Platform: PlatformGrok, Type: AccountTypeOAuth}

	_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "grok-4.5", "grok-4.5")
	_ = pw.Close()
	_ = pr.Close()

	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover, "a pre-output Grok idle must be a typed failover, not a terminal error")
	require.Equal(t, http.StatusBadGateway, failover.StatusCode)
	require.True(t, failover.RetryableOnSameAccount)
	require.True(t, failover.SameAccountRetryBudgetExhausted, "a hung stream must not burn same-account replays")
	require.Equal(t, GatewayFailureReasonPreOutput, failover.Reason)
	require.Contains(t, string(failover.ResponseBody), "empty_upstream")
	require.Contains(t, string(failover.ResponseBody), "idle")

	// No error terminal may be committed to the client: the handler still owns
	// the response and is about to switch accounts.
	body := recorder.Body.String()
	require.NotContains(t, body, "stream_timeout")
	require.NotContains(t, body, `"type":"error"`)
}

func TestAC63GrokCompatIdle(t *testing.T) {
	type bridge func(*OpenAIGatewayService, *http.Response, *gin.Context, *Account, time.Time) (*OpenAIForwardResult, error)
	const model = "grok-4.5"
	const visibleText = "fixture-visible-text"
	const outputFrame = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fixture\",\"model\":\"grok-4.5\"}}\n\n" +
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + visibleText + `"}` + "\n\n"
	cases := []struct {
		path      string
		name      string
		streaming bool
		run       bridge
	}{
		{"/v1/chat/completions", "chat streaming", true, func(s *OpenAIGatewayService, resp *http.Response, c *gin.Context, a *Account, start time.Time) (*OpenAIForwardResult, error) {
			return s.handleChatStreamingResponse(resp, c, a, model, model, model, false, start)
		}},
		{"/v1/chat/completions", "chat buffered", false, func(s *OpenAIGatewayService, resp *http.Response, c *gin.Context, a *Account, start time.Time) (*OpenAIForwardResult, error) {
			return s.handleChatBufferedStreamingResponse(resp, c, a, model, model, model, start)
		}},
		{"/v1/messages", "messages streaming", true, func(s *OpenAIGatewayService, resp *http.Response, c *gin.Context, a *Account, start time.Time) (*OpenAIForwardResult, error) {
			return s.handleAnthropicStreamingResponse(resp, c, model, model, model, start, a)
		}},
		{"/v1/messages", "messages buffered", false, func(s *OpenAIGatewayService, resp *http.Response, c *gin.Context, a *Account, start time.Time) (*OpenAIForwardResult, error) {
			return s.handleAnthropicBufferedStreamingResponse(resp, c, model, model, model, start, a)
		}},
	}
	for _, tc := range cases {
		for _, scenario := range []struct {
			name       string
			configured int
			wantIdle   time.Duration
			upstream   string
			wantWrite  bool
		}{
			{name: "default", wantIdle: 180 * time.Second},
			{name: "configured", configured: 7, wantIdle: 7 * time.Second},
			{name: "after upstream delta", configured: 7, wantIdle: 7 * time.Second, upstream: outputFrame, wantWrite: tc.streaming},
		} {
			t.Run(tc.name+"/"+scenario.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: scenario.configured}}}
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
					a := &Account{ID: 6315, Platform: PlatformGrok, Type: AccountTypeOAuth}
					body := &nativeAnthropicBlockingBody{prefix: strings.NewReader(scenario.upstream), closed: make(chan struct{}), readDone: make(chan struct{})}
					defer body.Close()
					watchdog := time.AfterFunc(scenario.wantIdle+time.Second, func() { _ = body.Close() })
					defer watchdog.Stop()
					resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}
					start := time.Now()

					result, err := tc.run(s, resp, c, a, start)
					require.Equal(t, scenario.wantIdle, time.Since(start))
					require.Equal(t, scenario.wantWrite, c.Writer.Written())
					var failure *UpstreamFailoverError
					if scenario.wantWrite {
						require.ErrorContains(t, err, "stream data interval timeout")
						require.NotErrorAs(t, err, &failure)
						require.NotNil(t, result)
						require.Contains(t, recorder.Body.String(), visibleText)
						require.NotContains(t, recorder.Body.String(), "data: [DONE]")
						require.NotContains(t, recorder.Body.String(), "event: message_stop")
					} else {
						require.ErrorAs(t, err, &failure)
						require.Equal(t, http.StatusBadGateway, failure.StatusCode)
						require.Equal(t, GatewayFailureReasonPreOutput, failure.Reason)
						require.True(t, failure.SameAccountRetryBudgetExhausted)
						require.Nil(t, result)
						require.Empty(t, recorder.Body.String())
					}
					synctest.Wait()
					select {
					case <-body.readDone:
					default:
						t.Fatal("timed-out upstream read was not released")
					}
				})
			})
		}
	}
}

// V06-AC63 (idle): once the client has seen output, the same idle can no longer
// be failed over — replaying it on another account would duplicate content.
func TestAC63GrokIdleAfterClientOutputStaysTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		StreamDataIntervalTimeout: 1,
		MaxLineSize:               defaultMaxLineSize,
	}}}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	account := &Account{ID: 6312, Platform: PlatformGrok, Type: AccountTypeOAuth}

	require.Nil(t, svc.grokPreOutputIdleFailover(c, account, "req-1", time.Second, true))
	require.Nil(t, svc.grokPreOutputIdleFailover(c, nil, "req-1", time.Second, false))
	require.Nil(t, svc.grokPreOutputIdleFailover(c, &Account{ID: 6313, Platform: PlatformOpenAI}, "req-1", time.Second, false))

	failure := svc.grokPreOutputIdleFailover(c, account, "req-1", time.Second, false)
	require.NotNil(t, failure)
	require.False(t, failure.SafeToFailoverAfterWrite, "pre-output recovery must not claim post-write safety")
}

// V06-AC63 (idle): accounts from other platforms keep the existing terminal
// idle behavior. Only Grok grows a bounded pre-output failover.
func TestAC63NonGrokIdleStaysTerminal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		StreamDataIntervalTimeout: 1,
		StreamKeepaliveInterval:   0,
		MaxLineSize:               defaultMaxLineSize,
	}}}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	pr, pw := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
	account := &Account{ID: 6314, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.5", "gpt-5.5")
	_ = pw.Close()
	_ = pr.Close()

	require.Error(t, err)
	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover), "non-Grok idle keeps its terminal contract")
	require.Contains(t, err.Error(), "stream data interval timeout")
	require.Contains(t, recorder.Body.String(), "stream_timeout")
	require.True(t, strings.Contains(recorder.Body.String(), `"type":"error"`))
}
