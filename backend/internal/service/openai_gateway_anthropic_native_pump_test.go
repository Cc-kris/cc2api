package service

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicNativeLinePumpStartsIntervalOnDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, writer := io.Pipe()
		defer body.Close()
		pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, time.Second)
		defer pump.stop()
		ready := make(chan struct{})
		go func() {
			defer writer.Close()
			_, _ = io.WriteString(writer, "first\n")
			<-ready
			time.Sleep(500 * time.Millisecond)
			_, _ = io.WriteString(writer, "second\n")
		}()
		require.True(t, pump.Scan())
		require.Equal(t, "first", pump.Text())
		time.Sleep(5 * time.Second) // event handling is not part of the next read interval
		close(ready)
		require.True(t, pump.Scan())
		require.Equal(t, "second", pump.Text())
		require.False(t, pump.Scan())
		require.NoError(t, pump.Err())
		require.False(t, pump.Scan())
	})
}

func TestAnthropicNativeLinePumpResumesPendingReadAfterClientDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, writer := io.Pipe()
		defer body.Close()
		pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, 0)
		defer pump.stop()
		clientGone := make(chan struct{})
		go func() {
			defer writer.Close()
			time.Sleep(time.Second)
			close(clientGone)
			time.Sleep(500 * time.Millisecond)
			_, _ = io.WriteString(writer, "usage\n")
		}()
		_, err := pump.nextOrClientGone(clientGone)
		require.ErrorIs(t, err, errAnthropicNativeClientGone)
		pump.enableInterval(time.Second)
		line, err := pump.nextOrClientGone(nil)
		require.NoError(t, err)
		require.Equal(t, "usage", line)
		_, err = pump.nextOrClientGone(nil)
		require.ErrorIs(t, err, io.EOF)
	})
}

func TestAnthropicNativeLinePumpDisabled(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Second} {
		synctest.Test(t, func(t *testing.T) {
			body, writer := io.Pipe()
			defer body.Close()
			pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, interval)
			defer pump.stop()
			go func() {
				defer writer.Close()
				time.Sleep(10 * time.Second)
				_, _ = io.WriteString(writer, "delayed\n")
			}()
			require.True(t, pump.Scan())
			require.Equal(t, "delayed", pump.Text())
			require.False(t, pump.Scan())
			require.NoError(t, pump.Err())
		})
	}
}

const nativeAnthropicMessageStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_test\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"test\",\"content\":[],\"usage\":{\"input_tokens\":7,\"cache_read_input_tokens\":2}}}\n\n"
const nativeAnthropicMessageDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n"
const nativeAnthropicMessageStop = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

type nativeAnthropicBlockingBody struct {
	prefix   *strings.Reader
	closed   chan struct{}
	readDone chan struct{}
	once     sync.Once
}

func (b *nativeAnthropicBlockingBody) Read(p []byte) (int, error) {
	if b.prefix.Len() > 0 {
		return b.prefix.Read(p)
	}
	<-b.closed
	close(b.readDone)
	return 0, io.ErrClosedPipe
}

func (b *nativeAnthropicBlockingBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

type nativeAnthropicDisconnectedWriter struct{ gin.ResponseWriter }

func (nativeAnthropicDisconnectedWriter) Write([]byte) (int, error)       { return 0, io.ErrClosedPipe }
func (nativeAnthropicDisconnectedWriter) WriteString(string) (int, error) { return 0, io.ErrClosedPipe }

type nativeAnthropicBridgeCase struct {
	name   string
	stream bool
	run    func(*GatewayService, *http.Response, *gin.Context) (*ForwardResult, error)
}

var nativeAnthropicBridgeCases = []nativeAnthropicBridgeCase{
	{"CC buffered", false, func(s *GatewayService, resp *http.Response, c *gin.Context) (*ForwardResult, error) {
		return s.handleCCBufferedFromAnthropic(resp, c, "client-model", "upstream-model", nil, time.Now())
	}},
	{"Responses buffered", false, func(s *GatewayService, resp *http.Response, c *gin.Context) (*ForwardResult, error) {
		return s.handleResponsesBufferedStreamingResponse(resp, c, "client-model", "upstream-model", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
	}},
	{"CC streaming", true, func(s *GatewayService, resp *http.Response, c *gin.Context) (*ForwardResult, error) {
		return s.handleCCStreamingFromAnthropic(resp, c, "client-model", "upstream-model", nil, time.Now(), true)
	}},
	{"Responses streaming", true, func(s *GatewayService, resp *http.Response, c *gin.Context) (*ForwardResult, error) {
		return s.handleResponsesStreamingResponse(resp, c, "client-model", "upstream-model", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
	}},
}

func TestAnthropicNativeBridgeTimeoutClosesBody(t *testing.T) {
	for _, tc := range nativeAnthropicBridgeCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, disconnect := range []bool{false, true} {
				if disconnect && !tc.stream {
					continue
				}
				synctest.Test(t, func(t *testing.T) {
					cfg := &config.Config{}
					cfg.Gateway.StreamDataIntervalTimeout = 1
					s := &GatewayService{cfg: cfg}
					// Stop between the event and data lines. Both pending reads must
					// be covered; a buffered partial response must not become a 200.
					body := &nativeAnthropicBlockingBody{
						prefix: strings.NewReader(nativeAnthropicMessageStart + nativeAnthropicMessageDelta + "event: message_stop\n"),
						closed: make(chan struct{}), readDone: make(chan struct{}),
					}
					defer body.Close()
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
					if disconnect {
						c.Writer = nativeAnthropicDisconnectedWriter{c.Writer}
					}
					result, err := tc.run(s, &http.Response{Body: body}, c)
					require.ErrorIs(t, err, ErrAnthropicNativeStreamIdle)
					synctest.Wait()
					select {
					case <-body.readDone:
					default:
						t.Fatal("timed-out upstream read was not released")
					}
					if !tc.stream {
						// Buffered idle with observed usage returns that usage as a non-stream result,
						// so the handler can bill it once (AC149). The JSON 502 is still the only write.
						require.NotNil(t, result)
						require.False(t, result.Stream)
						require.Equal(t, 7, result.Usage.InputTokens)
						require.Equal(t, 3, result.Usage.OutputTokens)
						require.Equal(t, http.StatusBadGateway, recorder.Code)
						require.Contains(t, recorder.Body.String(), "interval timeout")
						return
					}
					require.NotNil(t, result)
					require.Equal(t, 7, result.Usage.InputTokens)
					require.Equal(t, 3, result.Usage.OutputTokens)
					require.Equal(t, disconnect, result.ClientDisconnect)
					require.NotContains(t, recorder.Body.String(), "[DONE]")
					require.NotContains(t, recorder.Body.String(), "response.completed")
				})
			}
		})
	}
}

func TestAnthropicNativeBridgeNormalEOF(t *testing.T) {
	for _, tc := range nativeAnthropicBridgeCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.StreamDataIntervalTimeout = 1
			s := &GatewayService{cfg: cfg}
			body := io.NopCloser(strings.NewReader(nativeAnthropicMessageStart + nativeAnthropicMessageDelta + nativeAnthropicMessageStop))
			defer body.Close()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			result, err := tc.run(s, &http.Response{Body: body}, c)
			require.NoError(t, err)
			require.Equal(t, 7, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
			require.Equal(t, http.StatusOK, recorder.Code)
			if tc.stream {
				if strings.HasPrefix(tc.name, "CC") {
					require.Contains(t, recorder.Body.String(), "[DONE]")
				} else {
					require.Contains(t, recorder.Body.String(), "response.completed")
				}
			}
		})
	}
}

func TestAnthropicNativeLinePumpKeepsReadError(t *testing.T) {
	body, writer := io.Pipe()
	defer body.Close()
	readErr := errors.New("synthetic read error")
	require.NoError(t, writer.CloseWithError(readErr))
	pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, time.Second)
	defer pump.stop()
	require.False(t, pump.Scan())
	require.ErrorIs(t, pump.Err(), readErr)
}

func TestAnthropicNativeLinePumpStopDrainsBufferedBudgetAndIsIdempotent(t *testing.T) {
	t.Run("drains_queued_result_and_releases_budget", func(t *testing.T) {
		cfg := &config.Config{Gateway: config.GatewayConfig{SSEQueueMaxBytes: 64}}
		body := io.NopCloser(strings.NewReader(strings.Repeat("x", 1024) + "\nsecond\n"))
		pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, time.Second, cfg)
		pump.start()
		// Trigger one read and wait until the producer has acquired queue budget
		// and placed the item into p.results, then stop without consuming it.
		pump.read <- struct{}{}
		require.Eventually(t, func() bool {
			return len(pump.results) == 1 && pump.queueBudget.used.Load() == 64
		}, time.Second, time.Millisecond)

		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				require.NotPanics(t, func() { pump.stop() })
			}()
		}
		wg.Wait()

		select {
		case <-pump.exited:
		default:
			t.Fatal("producer goroutine did not exit before stop returned")
		}
		require.Zero(t, pump.queueBudget.used.Load(), "stop must release queue budget held by buffered results")
		require.Empty(t, pump.results)
		require.NotPanics(t, func() { pump.stop() })
	})

	t.Run("unblocks_pending_body_read_and_idempotent_stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			body, writer := io.Pipe()
			defer writer.Close()
			cfg := &config.Config{Gateway: config.GatewayConfig{SSEQueueMaxBytes: 64}}
			pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, time.Second, cfg)
			pump.start()
			pump.read <- struct{}{}
			synctest.Wait()

			require.NotPanics(t, func() { pump.stop() })
			require.NotPanics(t, func() { pump.stop() })
			require.Zero(t, pump.queueBudget.used.Load())
		})
	})

	t.Run("unstarted_pump_repeated_stop_does_not_panic", func(t *testing.T) {
		body := io.NopCloser(strings.NewReader("line\n"))
		pump := newAnthropicNativeLinePump(bufio.NewScanner(body), body, 0)
		require.NotPanics(t, func() { pump.stop() })
		require.NotPanics(t, func() { pump.stop() })
		require.Zero(t, pump.queueBudget.used.Load())
	})
}
