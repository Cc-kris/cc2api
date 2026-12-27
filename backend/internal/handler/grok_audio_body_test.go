//go:build unit

package handler

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type grokVoiceAudioFakeUpstream struct {
	requests int
	lastBody []byte
}

func (u *grokVoiceAudioFakeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.requests++
	if req.Body != nil {
		u.lastBody, _ = io.ReadAll(req.Body)
	}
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
				name:         "disconnect_request_ctx_canceled",
				body:         io.MultiReader(strings.NewReader(audioSecretMarker), iotest.ErrReader(io.ErrUnexpectedEOF)),
				cancelBefore: true,
				wantStatus:   499,
				wantText:     "Request body is incomplete",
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
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	upstream := &grokVoiceAudioFakeUpstream{}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 9601, Name: "grok-voice-ok", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "synthetic", "base_url": "http://voice.example.test/v1"},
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
