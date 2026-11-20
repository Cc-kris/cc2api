package handler

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	ac109Prelude = `data: {"type":"response.created","response":{"id":"resp_ac109","created_at":1}}` + "\n\n"
	ac109Delta   = `data: {"type":"response.output_text.delta","delta":"first piece"}` + "\n\n"
	ac109Pending = "event: response.output_text.delta\nid: ac109-tail\n" + `data: {"type":"response.output_text.delta","delta":"residual piece"}`
	ac109Done    = `data: {"type":"response.completed","response":{"id":"resp_ac109","created_at":1,"output":[],"usage":{"input_tokens":13,"output_tokens":7}}}` + "\n\n"
)

// Both HTTP hops use real loopback connections. Only the upstream response and
// storage are synthetic; the test does not replace the gateway's SSE writer.
func ac109ResponsesGateway(t *testing.T, cfg *config.Config, passthrough bool, bases ...string) (*httptest.Server, *streamBillingUsageLogRepo, <-chan struct{}) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxAccountSwitches = 2
	group := &service.Group{ID: 10901, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
	accounts := make([]service.Account, 0, len(bases))
	for i, base := range bases {
		accounts = append(accounts, service.Account{
			ID: int64(10902 + i), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Priority: i, Concurrency: 1,
			Credentials: map[string]any{"api_key": "synthetic-key", "base_url": base},
			Extra:       map[string]any{"openai_passthrough": passthrough},
		})
	}
	usage := &streamBillingUsageLogRepo{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, repository.NewHTTPUpstream(cfg), &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	user := &service.User{ID: 10910, Status: service.StatusActive}
	key := &service.APIKey{ID: 10911, UserID: user.ID, GroupID: &group.ID, User: user, Group: group}
	handled := make(chan struct{}, 1)
	router := gin.New()
	router.POST("/v1/responses", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID})
		h.Responses(c)
		select {
		case handled <- struct{}{}:
		default:
		}
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server, usage, handled
}

func ac109Request(t *testing.T, ctx context.Context, server *httptest.Server) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"input":"hello"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return resp
}

func ac109Flush(w http.ResponseWriter, s string) {
	_, _ = io.WriteString(w, s)
	w.(http.Flusher).Flush()
}

func ac109Wait(ctx context.Context, ch <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-ch:
		return true
	}
}

func ac109ReadFrames(r io.Reader, lines chan<- string) <-chan string {
	frames := make(chan string, 16)
	go func() {
		defer close(frames)
		r := bufio.NewReader(r)
		var frame strings.Builder
		for {
			line, err := r.ReadString('\n')
			if lines != nil && len(line) > 0 {
				lines <- line
			}
			frame.WriteString(line)
			if line == "\n" || err != nil {
				if frame.Len() != 0 {
					frames <- frame.String()
					frame.Reset()
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return frames
}

func ac109ReadFirstDelta(t *testing.T, frames <-chan string) string {
	t.Helper()
	var prefix strings.Builder
	for frame := range frames {
		prefix.WriteString(frame)
		if strings.Contains(frame, "first piece") {
			require.Contains(t, prefix.String(), "response.created")
			return prefix.String()
		}
	}
	t.Fatalf("stream closed before first delta: %s", prefix.String())
	return ""
}

func TestOpenAIResponsesAC109_WireHeartbeatDoesNotSplitPendingEvent(t *testing.T) {
	pendingFlushed := make(chan struct{})
	finishPending := make(chan struct{})
	finishStream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "text/event-stream")
		ac109Flush(w, ac109Prelude+ac109Delta+ac109Pending+"\n")
		close(pendingFlushed)
		if !ac109Wait(ctx, finishPending) {
			return
		}
		ac109Flush(w, "\n")
		if ac109Wait(ctx, finishStream) {
			ac109Flush(w, ac109Done)
		}
	}))
	t.Cleanup(upstream.Close)
	server, _, _ := ac109ResponsesGateway(t, &config.Config{Gateway: config.GatewayConfig{StreamKeepaliveInterval: 1}}, false, upstream.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	lines := make(chan string, 32)
	frames := ac109ReadFrames(ac109Request(t, ctx, server).Body, lines)
	prefix := ac109ReadFirstDelta(t, frames)
	for range strings.Count(prefix, "\n") {
		<-lines
	}
	require.True(t, ac109Wait(ctx, pendingFlushed))
	select {
	case line := <-lines:
		t.Fatalf("forwarded bytes while the next event lacked its delimiter: %q", line)
	case <-time.After(1250 * time.Millisecond):
	}
	close(finishPending)
	pending := <-frames
	require.Contains(t, pending, "residual piece")
	require.Contains(t, pending, "id: ac109-tail")
	require.True(t, strings.HasSuffix(pending, "\n\n"))
	require.Equal(t, ":\n\n", <-frames, "idle keepalive resumes at a complete boundary")
	close(finishStream)
	var completed int
	for frame := range frames {
		completed += strings.Count(frame, `"type":"response.completed"`)
		require.NotContains(t, frame, "response.failed")
	}
	require.Equal(t, 1, completed)
}

func TestOpenAIResponsesAC109_WireEOFCommitBoundary(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, committed := range []bool{false, true} {
			name := "native"
			if passthrough {
				name = "passthrough"
			}
			if committed {
				name += "/committed residual"
			} else {
				name += "/pre-output EOF"
			}
			t.Run(name, func(t *testing.T) {
				var first, second atomic.Int32
				a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					first.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					ac109Flush(w, ac109Prelude)
					if committed {
						ac109Flush(w, ac109Delta+ac109Pending)
					}
				}))
				t.Cleanup(a.Close)
				b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					second.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					ac109Flush(w, ac109Done)
				}))
				t.Cleanup(b.Close)
				server, _, _ := ac109ResponsesGateway(t, &config.Config{}, passthrough, a.URL, b.URL)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				body, err := io.ReadAll(ac109Request(t, ctx, server).Body)
				require.NoError(t, err)
				out := string(body)
				require.EqualValues(t, 1, first.Load())
				if !committed {
					require.EqualValues(t, 1, second.Load())
					require.NotContains(t, out, "response.created")
					require.Equal(t, 1, strings.Count(out, `"type":"response.completed"`))
					require.NotContains(t, out, "response.failed")
					return
				}
				require.Zero(t, second.Load())
				require.Contains(t, out, "first piece")
				require.Equal(t, 1, strings.Count(out, "residual piece"))
				require.Equal(t, 1, strings.Count(out, `"type":"response.failed"`))
				require.NotContains(t, out, "response.completed")
				require.Contains(t, out, "residual piece\"}\n\n", "the retained residual must be separated from the terminal frame")
			})
		}
	}
}

func TestOpenAIResponsesAC109_WireIdleRetainsCommittedResidual(t *testing.T) {
	upstreamClosed := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamClosed)
		w.Header().Set("Content-Type", "text/event-stream")
		ac109Flush(w, ac109Prelude+ac109Delta+ac109Pending+"\n")
		select {
		case <-r.Context().Done():
		case <-time.After(7 * time.Second):
		}
	}))
	t.Cleanup(upstream.Close)
	cfg := &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}}
	server, _, _ := ac109ResponsesGateway(t, cfg, false, upstream.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body, err := io.ReadAll(ac109Request(t, ctx, server).Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "residual piece\"}\n\n")
	require.Equal(t, 1, strings.Count(string(body), `"type":"response.failed"`))
	require.NotContains(t, string(body), "response.completed")
	require.True(t, ac109Wait(ctx, upstreamClosed), "idle exit must close the HTTP upstream")
}

func TestOpenAIResponsesAC109_WireLargeEventWaitsForDelimiter(t *testing.T) {
	for _, mode := range []struct {
		name        string
		passthrough bool
		keepalive   int
	}{
		{name: "native"},
		{name: "native asynchronous", keepalive: 1},
		{name: "passthrough", passthrough: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			// Ordinary text spanning several HTTP chunks and the SSE scanner's
			// initial buffer, within the configured line and request limits.
			text := strings.Repeat("sample text ", 16<<10)
			line := `data: {"type":"response.output_text.delta","delta":"` + text + `"}` + "\n"
			startLarge := make(chan struct{})
			lineFlushed := make(chan struct{})
			delimit := make(chan struct{})
			defer func() {
				select {
				case <-delimit:
				default:
					close(delimit)
				}
			}()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
				defer cancel()
				w.Header().Set("Content-Type", "text/event-stream")
				ac109Flush(w, ac109Prelude+ac109Delta)
				if !ac109Wait(ctx, startLarge) {
					return
				}
				const chunkSize = 16 << 10
				for offset := 0; offset < len(line); offset += chunkSize {
					ac109Flush(w, line[offset:min(offset+chunkSize, len(line))])
				}
				close(lineFlushed)
				if ac109Wait(ctx, delimit) {
					ac109Flush(w, "\n"+ac109Done)
				}
			}))
			t.Cleanup(upstream.Close)
			cfg := &config.Config{Gateway: config.GatewayConfig{StreamKeepaliveInterval: mode.keepalive}}
			server, usage, handled := ac109ResponsesGateway(t, cfg, mode.passthrough, upstream.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			body := bufio.NewReader(ac109Request(t, ctx, server).Body)
			for {
				line, err := body.ReadString('\n')
				require.NoError(t, err)
				if strings.Contains(line, `"delta":"first piece"`) {
					blank, err := body.ReadString('\n')
					require.NoError(t, err)
					require.Equal(t, "\n", blank)
					break
				}
			}
			close(startLarge)
			type readResult struct {
				out []byte
				err error
			}
			first := make(chan readResult, 1)
			go func() {
				out, err := body.Peek(1)
				first <- readResult{out: append([]byte(nil), out...), err: err}
			}()
			require.True(t, ac109Wait(ctx, lineFlushed))
			select {
			case got := <-first:
				t.Fatalf("downstream became readable before the SSE delimiter: %q (%v)", got.out, got.err)
			case <-time.After(250 * time.Millisecond):
			}
			close(delimit)
			got := <-first
			require.NoError(t, got.err)
			// Compatibility processing may add metadata, so compare the actual
			// delta value and frame delimiter, not the complete serialized line.
			out, err := io.ReadAll(body)
			require.NoError(t, err)
			frames := strings.Split(string(out), "\n\n")
			require.GreaterOrEqual(t, len(frames), 3)
			require.True(t, strings.Contains(frames[0], `"delta":"`+text+`"`), "entire large delta must arrive in one frame")
			require.Equal(t, 1, strings.Count(string(out), `"type":"response.completed"`))
			require.NotContains(t, string(out), `"type":"response.failed"`)
			require.True(t, ac109Wait(ctx, handled))
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, 13, logs[0].InputTokens)
			require.Equal(t, 7, logs[0].OutputTokens)
		})
	}
}

func TestOpenAIResponsesAC109_WireCancelDrainsTerminalUsage(t *testing.T) {
	t.Run("native", func(t *testing.T) { testAC109WireCancelDrainsTerminalUsage(t, false) })
	t.Run("passthrough", func(t *testing.T) { testAC109WireCancelDrainsTerminalUsage(t, true) })
}

func testAC109WireCancelDrainsTerminalUsage(t *testing.T, passthrough bool) {
	t.Helper()
	finish := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		ac109Flush(w, ac109Prelude+ac109Delta)
		ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
		defer cancel()
		if ac109Wait(ctx, finish) {
			ac109Flush(w, ac109Done)
		}
	}))
	t.Cleanup(upstream.Close)
	server, usage, handled := ac109ResponsesGateway(t, &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 3}}, passthrough, upstream.URL)
	ctx, stop := context.WithTimeout(context.Background(), 6*time.Second)
	defer stop()
	clientCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := ac109ReadFrames(ac109Request(t, clientCtx, server).Body, nil)
	ac109ReadFirstDelta(t, frames)
	cancel()
	// Wait for the actual downstream socket to close before releasing the
	// terminal usage on the independently managed upstream connection.
	select {
	case _, ok := <-frames:
		require.False(t, ok)
	case <-ctx.Done():
		t.Fatal("downstream cancellation did not close the response reader")
	}
	close(finish)
	require.True(t, ac109Wait(ctx, handled))
	logs := usage.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, 13, logs[0].InputTokens)
	require.Equal(t, 7, logs[0].OutputTokens)
}
