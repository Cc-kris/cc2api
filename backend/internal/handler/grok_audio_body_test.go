//go:build unit

package handler

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type grokVoiceAudioFakeUpstream struct {
	mu       sync.Mutex
	requests int
	lastURL  string
	lastBody []byte
}

func (u *grokVoiceAudioFakeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	u.mu.Lock()
	u.requests++
	u.lastURL = req.URL.String()
	u.lastBody = body
	u.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"audio/mpeg"}, "X-Request-Id": []string{"voice-ok-1"}},
		Body:       io.NopCloser(strings.NewReader("MP3-AUDIO-BYTES")),
	}, nil
}

func (u *grokVoiceAudioFakeUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

// V11-AC26 (V11-R11 / V11-T22): Grok Voice body read failures classify cleanly:
// client disconnect -> 499, stalled timeout -> 408, body too large -> 413,
// truncated -> 400, missing body -> 400, never 500, and logs never contain
// request body, audio payload, or raw socket addresses.
func TestGrokVoiceRequestBodyReadFailures(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := &OpenAIGatewayHandler{
		gatewayService:      &service.OpenAIGatewayService{},
		billingCacheService: billing,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   &ConcurrencyHelper{concurrencyService: service.NewConcurrencyService(nil)},
		cfg:                 cfg,
	}

	const audioSecretMarker = "AUDIO_BINARY_SECRET_PAYLOAD_DO_NOT_LOG"
	timeoutErr := &net.OpError{
		Op:     "read",
		Net:    "tcp",
		Source: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 8080},
		Err:    os.ErrDeadlineExceeded,
	}

	for _, endpoint := range []string{"tts", "stt", "custom-voices"} {
		for _, tc := range []struct {
			name         string
			limitBytes   int64
			body         io.Reader
			cancelBefore bool
			wantStatus   int
			wantText     string
		}{
			{
				name:       "disconnect_context_canceled",
				body:       io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(context.Canceled)),
				wantStatus: 499,
				wantText:   "Request body upload was interrupted before completion",
			},
			{
				name:       "disconnect_econnreset",
				body:       io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(syscall.ECONNRESET)),
				wantStatus: 499,
				wantText:   "Request body upload was interrupted before completion",
			},
			{
				name:       "disconnect_net_err_closed",
				body:       io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(net.ErrClosed)),
				wantStatus: 499,
				wantText:   "Request body upload was interrupted before completion",
			},
			{
				name:         "disconnect_request_ctx_canceled",
				body:         io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(io.ErrUnexpectedEOF)),
				cancelBefore: true,
				wantStatus:   499,
				wantText:     "Request body upload was interrupted before completion",
			},
			{
				name:       "timeout_net_deadline",
				body:       io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(timeoutErr)),
				wantStatus: http.StatusRequestTimeout,
				wantText:   "Request body upload timed out",
			},
			{
				name:       "timeout_ctx_deadline",
				body:       io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(context.DeadlineExceeded)),
				wantStatus: http.StatusRequestTimeout,
				wantText:   "Request body upload timed out",
			},
			{
				name:       "too_large_streaming_max_bytes",
				limitBytes: 16,
				body:       strings.NewReader(audioSecretMarker),
				wantStatus: http.StatusRequestEntityTooLarge,
				wantText:   "上传的图片太大",
			},
			{
				name:       "truncated",
				body:       io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(io.ErrUnexpectedEOF)),
				wantStatus: http.StatusBadRequest,
				wantText:   "Request body is incomplete",
			},
			{
				name:       "missing",
				body:       nil,
				wantStatus: http.StatusBadRequest,
				wantText:   "request body is required",
			},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				core, logs := observer.New(zap.DebugLevel)
				obsLogger := zap.New(core)

				router := gin.New()
				if tc.limitBytes > 0 {
					router.Use(middleware.RequestBodyLimit(tc.limitBytes))
				}
				router.Use(func(c *gin.Context) {
					c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
						Group: &service.Group{Platform: service.PlatformGrok},
						User:  &service.User{ID: 1},
					})
					c.Next()
				})
				router.POST("/v1/"+endpoint, func(c *gin.Context) { h.GrokVoice(c, endpoint) })

				reqCtx := logger.IntoContext(context.Background(), obsLogger)
				if tc.cancelBefore {
					var cancel context.CancelFunc
					reqCtx, cancel = context.WithCancel(reqCtx)
					cancel()
				}
				req := httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, nil).WithContext(reqCtx)
				if tc.body != nil {
					req.Body = io.NopCloser(tc.body)
					// Keep ContentLength unknown (-1) so streaming MaxBytesReader exercises handler classification.
					req.ContentLength = -1
				} else {
					req.Body = nil
				}
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
				require.NotEqual(t, http.StatusInternalServerError, rec.Code)
				require.Contains(t, rec.Body.String(), tc.wantText)
				require.NotContains(t, rec.Body.String(), "10.0.0.1")
				require.NotContains(t, rec.Body.String(), audioSecretMarker)

				for _, entry := range logs.All() {
					require.NotContains(t, entry.Message, audioSecretMarker)
					require.NotContains(t, entry.Message, "10.0.0.1")
					for _, field := range entry.Context {
						require.NotContains(t, field.String, audioSecretMarker, "request body or audio must never be logged")
						require.NotContains(t, field.String, "10.0.0.1", "raw socket IP must never be logged")
					}
				}
			})
		}
	}
}

func TestGrokVoiceNormalAudioAndNonGrok404Unchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}

	upstream := &grokVoiceAudioFakeUpstream{}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 9601, Name: "grok-voice-ok", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "synthetic"},
	}}}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		accounts, records, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	// Non-Grok platforms keep returning 404 even with a valid body.
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformSeedace} {
		router := gin.New()
		router.Use(middleware.RequestBodyLimit(1024))
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				Group: &service.Group{Platform: platform},
				User:  &service.User{ID: 1},
			})
			c.Next()
		})
		router.POST("/v1/tts", func(c *gin.Context) { h.GrokVoice(c, "tts") })
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader(`{"input":"hello"}`)))
		require.Equal(t, http.StatusNotFound, rec.Code)
	}
	require.Zero(t, upstream.requests)

	// Normal Grok TTS audio succeeds and records usage with default $15/M pricing.
	groupID := int64(9600)
	router := gin.New()
	router.Use(middleware.RequestBodyLimit(1024))
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 9602, GroupID: &groupID,
			Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1.0},
			User:  &service.User{ID: 9603, Status: service.StatusActive},
		})
		c.Next()
	})
	router.POST("/v1/tts", func(c *gin.Context) { h.GrokVoice(c, "tts") })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader(`{"input":"hello world"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "MP3-AUDIO-BYTES", rec.Body.String())
	require.Equal(t, 1, upstream.requests)
	require.Equal(t, xai.DefaultBaseURL+"/tts", upstream.lastURL)

	select {
	case usageLog := <-records.created:
		require.Equal(t, "grok_audio:voice-ok-1", usageLog.RequestID)
		require.Equal(t, "tts", usageLog.Model)
		require.InDelta(t, 11.0/1_000_000.0*15.0, usageLog.TotalCost, 1e-12)
		require.InDelta(t, 11.0/1_000_000.0*15.0, usageLog.ActualCost, 1e-12)
	case <-time.After(2 * time.Second):
		t.Fatal("expected usage log to be recorded for normal TTS upload")
	}
}

func TestGrokVoiceRequestBodyRealIdleTimeout(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const audioSecretMarker = "STALLED_AUDIO_BINARY_SECRET_PAYLOAD"

	newHandler := func(t *testing.T, idleTimeout time.Duration) (*OpenAIGatewayHandler, *grokVoiceAudioFakeUpstream) {
		t.Helper()
		cfg := &config.Config{RunMode: config.RunModeSimple}
		upstream := &grokVoiceAudioFakeUpstream{}
		accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
			ID: 9610, Name: "grok-voice-idle", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": "synthetic"},
		}}}
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		gateway := service.NewOpenAIGatewayService(
			accounts, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
		h.grokVoiceBodyReadIdleTimeout = idleTimeout
		return h, upstream
	}

	t.Run("stalled pipe upload triggers real 408 without logging payload", func(t *testing.T) {
		h, upstream := newHandler(t, 60*time.Millisecond)
		core, logs := observer.New(zap.DebugLevel)
		obsLogger := zap.New(core)

		pr, pw := io.Pipe()
		serveReturned := make(chan struct{})
		writerDone := make(chan error, 1)
		go func() {
			_, _ = pw.Write([]byte(audioSecretMarker))
			// Hold the pipe open without writing anything further until ServeHTTP returns 408.
			<-serveReturned
			// Confirm the idle-timeout abort closed the read end so writes fail promptly.
			deadline := time.Now().Add(2 * time.Second)
			var err error
			for time.Now().Before(deadline) {
				_, err = pw.Write([]byte("more-after-stall"))
				if err != nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			writerDone <- err
		}()
		defer func() { _ = pw.Close() }()

		groupID := int64(9611)
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: 9612, GroupID: &groupID,
				Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1.0},
				User:  &service.User{ID: 9613, Status: service.StatusActive},
			})
			c.Next()
		})
		router.POST("/v1/stt", func(c *gin.Context) { h.GrokVoice(c, "stt") })

		req := httptest.NewRequest(http.MethodPost, "/v1/stt", pr).WithContext(logger.IntoContext(context.Background(), obsLogger))
		req.ContentLength = -1
		req.Header.Set("Content-Type", "audio/wav")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		close(serveReturned)

		require.Equal(t, http.StatusRequestTimeout, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "Request body upload timed out")
		require.NotContains(t, rec.Body.String(), audioSecretMarker)
		require.Zero(t, upstream.requests)

		select {
		case wErr := <-writerDone:
			require.Error(t, wErr, "stalled pipe writer must be unblocked when idle timeout aborts read")
		case <-time.After(2 * time.Second):
			t.Fatal("stalled pipe writer goroutine leaked")
		}

		for _, entry := range logs.All() {
			require.NotContains(t, entry.Message, audioSecretMarker)
			for _, field := range entry.Context {
				require.NotContains(t, field.String, audioSecretMarker)
			}
		}
	})

	t.Run("trickling chunks refresh idle timer and succeed past total idle duration", func(t *testing.T) {
		h, upstream := newHandler(t, 80*time.Millisecond)
		pr, pw := io.Pipe()
		chunks := []string{`{"in`, `put":`, `"hel`, `lo `, `world"}`}
		go func() {
			defer func() { _ = pw.Close() }()
			for _, ch := range chunks {
				_, err := pw.Write([]byte(ch))
				if err != nil {
					return
				}
				time.Sleep(30 * time.Millisecond) // 5 * 30ms = 150ms > 80ms idle timeout
			}
		}()

		groupID := int64(9614)
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: 9615, GroupID: &groupID,
				Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1.0},
				User:  &service.User{ID: 9616, Status: service.StatusActive},
			})
			c.Next()
		})
		router.POST("/v1/tts", func(c *gin.Context) { h.GrokVoice(c, "tts") })

		req := httptest.NewRequest(http.MethodPost, "/v1/tts", pr)
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, upstream.requests)
		require.Equal(t, `{"input":"hello world"}`, string(upstream.lastBody))
	})

	t.Run("real TCP HTTP server with OpsErrorLoggerMiddleware and RequestBodyLimit handles 408, trickle, and keep-alive reuse", func(t *testing.T) {
		h, upstream := newHandler(t, 75*time.Millisecond)
		groupID := int64(9617)
		router := gin.New()
		// Mount production-like middleware stack wrapping c.Writer and req.Body.
		router.Use(OpsErrorLoggerMiddleware(nil))
		router.Use(middleware.RequestBodyLimit(1 << 20))
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: 9618, GroupID: &groupID,
				Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1.0},
				User:  &service.User{ID: 9619, Status: service.StatusActive},
			})
			c.Next()
		})
		router.POST("/v1/stt", func(c *gin.Context) { h.GrokVoice(c, "stt") })
		router.POST("/v1/tts", func(c *gin.Context) { h.GrokVoice(c, "tts") })

		srv := httptest.NewServer(router)
		defer srv.Close()

		// 1. Stalled TCP upload must trigger real 408 (not 499, not deadlock) even behind opsCaptureWriter.
		t.Run("stalled_upload_408", func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))

			rawReq := "POST /v1/stt HTTP/1.1\r\n" +
				"Host: " + srv.Listener.Addr().String() + "\r\n" +
				"Content-Type: audio/wav\r\n" +
				"Content-Length: 10000\r\n" +
				"\r\n" +
				"partial-audio-chunk"
			_, err = conn.Write([]byte(rawReq))
			require.NoError(t, err)

			resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			bodyBytes, _ := io.ReadAll(resp.Body)
			require.Equal(t, http.StatusRequestTimeout, resp.StatusCode, string(bodyBytes))
			require.Contains(t, string(bodyBytes), "Request body upload timed out")
			upstream.mu.Lock()
			require.Zero(t, upstream.requests)
			upstream.mu.Unlock()
		})

		// 2. Trickling TCP chunks spaced below idleTimeout across >2x idleTimeout refresh deadline and succeed.
		t.Run("trickling_upload_200", func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))

			chunks := []string{`{"in`, `put":`, `"hel`, `lo `, `tcp!"}`}
			totalLen := 0
			for _, ch := range chunks {
				totalLen += len(ch)
			}
			headers := fmt.Sprintf("POST /v1/tts HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", srv.Listener.Addr().String(), totalLen)
			_, err = conn.Write([]byte(headers))
			require.NoError(t, err)
			for _, ch := range chunks {
				time.Sleep(30 * time.Millisecond) // 5 * 30ms = 150ms > 2 * 75ms idle timeout
				_, err = conn.Write([]byte(ch))
				require.NoError(t, err)
			}

			resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			bodyBytes, _ := io.ReadAll(resp.Body)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(bodyBytes))
			upstream.mu.Lock()
			require.Equal(t, `{"input":"hello tcp!"}`, string(upstream.lastBody))
			upstream.mu.Unlock()
		})

		// 3. Keep-alive connection reuse: after normal EOF, sleeping > idleTimeout before the next
		// request on the SAME TCP connection must still succeed (proving deadline was cleared).
		t.Run("keep_alive_reuse_after_eof", func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
			br := bufio.NewReader(conn)

			sendOne := func(payload string) *http.Response {
				raw := fmt.Sprintf(
					"POST /v1/tts HTTP/1.1\r\nHost: %s\r\nConnection: keep-alive\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
					srv.Listener.Addr().String(), len(payload), payload,
				)
				_, wErr := conn.Write([]byte(raw))
				require.NoError(t, wErr)
				resp, rErr := http.ReadResponse(br, &http.Request{Method: http.MethodPost})
				require.NoError(t, rErr)
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				return resp
			}

			resp1 := sendOne(`{"input":"first"}`)
			require.Equal(t, http.StatusOK, resp1.StatusCode)

			// Wait longer than idleTimeout (75ms) before sending request #2 on the same socket.
			time.Sleep(120 * time.Millisecond)

			resp2 := sendOne(`{"input":"second"}`)
			require.Equal(t, http.StatusOK, resp2.StatusCode)
			upstream.mu.Lock()
			require.Equal(t, `{"input":"second"}`, string(upstream.lastBody))
			upstream.mu.Unlock()
		})
	})
}

func TestGrokVoiceBodyReadUnifiedClassificationAndTimeoutConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("net_err_closed_matches_shared_classifier_status_and_log", func(t *testing.T) {
		core, logs := observer.New(zap.WarnLevel)
		cfg := &config.Config{RunMode: config.RunModeSimple}
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		h := &OpenAIGatewayHandler{
			gatewayService:      &service.OpenAIGatewayService{},
			billingCacheService: billing,
			apiKeyService:       &service.APIKeyService{},
			concurrencyHelper:   &ConcurrencyHelper{concurrencyService: service.NewConcurrencyService(nil)},
			cfg:                 cfg,
		}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				Group: &service.Group{Platform: service.PlatformGrok},
				User:  &service.User{ID: 1},
			})
			c.Next()
		})
		router.POST("/v1/tts", func(c *gin.Context) { h.GrokVoice(c, "tts") })

		req := httptest.NewRequest(http.MethodPost, "/v1/tts", iotest.ErrReader(net.ErrClosed)).
			WithContext(logger.IntoContext(context.Background(), zap.New(core)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, statusClientClosedRequest, rec.Code)
		entries := logs.All()
		require.Len(t, entries, 1)
		fields := entries[0].ContextMap()
		require.Equal(t, pkghttputil.RequestBodyReadErrorClientDisconnect, fields["error_kind"])
		require.EqualValues(t, statusClientClosedRequest, fields["status"])
	})

	t.Run("effective_timeout_follows_gateway_config_and_skips_when_server_wrapped", func(t *testing.T) {
		hDisabled := &OpenAIGatewayHandler{cfg: &config.Config{Gateway: config.GatewayConfig{RequestBodyReadTimeoutSeconds: 0}}}
		cDisabled, _ := gin.CreateTestContext(httptest.NewRecorder())
		cDisabled.Request = httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader("{}"))
		require.Equal(t, time.Duration(0), hDisabled.effectiveGrokVoiceBodyReadIdleTimeout(cDisabled), "0 must disable timeout without falling back to 30s")

		hConfigured := &OpenAIGatewayHandler{cfg: &config.Config{Gateway: config.GatewayConfig{RequestBodyReadTimeoutSeconds: 120}}}
		cUnwrapped, _ := gin.CreateTestContext(httptest.NewRecorder())
		cUnwrapped.Request = httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader("{}"))
		require.Equal(t, 120*time.Second, hConfigured.effectiveGrokVoiceBodyReadIdleTimeout(cUnwrapped))

		var wrappedTimeout time.Duration = -1
		pkghttputil.WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cWrapped, _ := gin.CreateTestContext(httptest.NewRecorder())
			cWrapped.Request = r
			wrappedTimeout = hConfigured.effectiveGrokVoiceBodyReadIdleTimeout(cWrapped)
			w.WriteHeader(http.StatusOK)
		}), 120*time.Second).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader("{}")))
		require.Equal(t, time.Duration(0), wrappedTimeout, "server-wrapped request must not apply a competing inner deadline")
	})
}

func TestGrokVoiceRequestBodyMemoryOverload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, readTimeoutSec := range []int{0, 120} {
		cfg := &config.Config{
			RunMode: config.RunModeSimple,
			Gateway: config.GatewayConfig{RequestBodyReadTimeoutSeconds: readTimeoutSec},
		}
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		h := &OpenAIGatewayHandler{
			gatewayService:      &service.OpenAIGatewayService{},
			billingCacheService: billing,
			apiKeyService:       &service.APIKeyService{},
			concurrencyHelper:   &ConcurrencyHelper{concurrencyService: service.NewConcurrencyService(nil)},
			cfg:                 cfg,
		}
		for _, endpoint := range []string{"tts", "stt", "custom-voices"} {
			t.Run(fmt.Sprintf("timeout=%d/%s", readTimeoutSec, endpoint), func(t *testing.T) {
				router := gin.New()
				router.Use(middleware.RequestBodyLimit(1024, pkghttputil.NewBodyMemoryBudget(1)))
				router.Use(func(c *gin.Context) {
					c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
						Group: &service.Group{Platform: service.PlatformGrok},
						User:  &service.User{ID: 1},
					})
					c.Next()
				})
				router.POST("/v1/"+endpoint, func(c *gin.Context) { h.GrokVoice(c, endpoint) })
				req := httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, strings.NewReader(`{"input":"hello"}`))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
				require.Equal(t, "1", rec.Header().Get("Retry-After"))
				require.Contains(t, rec.Body.String(), "Request body buffering capacity is exhausted")
			})
		}
	}
}
