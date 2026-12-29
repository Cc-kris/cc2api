//go:build unit

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// -----------------------------------------------------------------------------
// Finding #1 (P1): Non-JSON SSE data & extracted error message secret redaction
// -----------------------------------------------------------------------------

func TestV12W3_OpsErrorLogger_RedactsNonJSONSSEAndExtractedMessagesBeforeQueue(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("non_json_sse_data_and_extracted_message_redacted_before_queue", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/responses", func(c *gin.Context) {
			setOpsRequestContext(c, "gpt-5.3", true)
			c.Header("Content-Type", "text/event-stream")
			c.Status(http.StatusOK)
			_, _ = c.Writer.WriteString(
				"event: error\n" +
					"data: upstream auth failed Authorization: Bearer secret-sse-token sk-live-secret123456789 " +
					"https://alice:hunter2@proxy.internal/v1?api_key=qsSecret999 Cookie: sid=cookieSecret123\n\n",
			)
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, int64(1), OpsErrorLogQueueLength())

		job := <-opsErrorLogQueue
		for _, secret := range []string{
			"secret-sse-token",
			"sk-live-secret123456789",
			"alice:hunter2",
			"hunter2",
			"qsSecret999",
			"cookieSecret123",
		} {
			require.NotContains(t, job.entry.ErrorMessage, secret, "ErrorMessage leaked %q: %s", secret, job.entry.ErrorMessage)
			require.NotContains(t, job.entry.ErrorBody, secret, "ErrorBody leaked %q: %s", secret, job.entry.ErrorBody)
		}
		require.Contains(t, job.entry.ErrorMessage, "upstream auth failed")
		require.Contains(t, job.entry.ErrorBody, "event: error\n")
	})

	t.Run("ordinary_json_and_plain_text_error_bodies_redacted_before_queue", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages", func(c *gin.Context) {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": gin.H{
					"type":    "authentication_error",
					"message": "rejected Bearer secret-json-bearer with sk-ant-secret987654321",
				},
				"api_key": "sk-top-level-secret98765",
			})
		})
		router.POST("/v1/plain", func(c *gin.Context) {
			c.String(http.StatusBadGateway, "502 Bad Gateway X-Api-Key: hdr-secret-555 Cookie: sess=plainSecret")
		})

		rec1 := httptest.NewRecorder()
		router.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		require.Equal(t, http.StatusUnauthorized, rec1.Code)
		job1 := <-opsErrorLogQueue
		for _, secret := range []string{"secret-json-bearer", "sk-ant-secret987654321", "sk-top-level-secret98765"} {
			require.NotContains(t, job1.entry.ErrorMessage, secret)
			require.NotContains(t, job1.entry.ErrorBody, secret)
		}
		require.True(t, json.Valid([]byte(job1.entry.ErrorBody)))

		rec2 := httptest.NewRecorder()
		router.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/v1/plain", nil))
		require.Equal(t, http.StatusBadGateway, rec2.Code)
		job2 := <-opsErrorLogQueue
		for _, secret := range []string{"hdr-secret-555", "plainSecret"} {
			require.NotContains(t, job2.entry.ErrorMessage, secret)
			require.NotContains(t, job2.entry.ErrorBody, secret)
		}
		require.Contains(t, job2.entry.ErrorBody, "502 Bad Gateway")
	})
}

// -----------------------------------------------------------------------------
// Finding #2 (P1): Shared proxy log sanitizer across OpenAI and Messages
// -----------------------------------------------------------------------------

func TestV12W3_ProxyLogSanitizer_SanitizesPathsQueriesFragmentsNamesAndHandlers(t *testing.T) {
	encodeFields := func(fields []zap.Field) map[string]any {
		enc := zapcore.NewMapObjectEncoder()
		for _, f := range fields {
			f.AddTo(enc)
		}
		return enc.Fields
	}

	t.Run("strips_paths_queries_fragments_userinfo_and_rejects_malformed_hosts", func(t *testing.T) {
		cases := []struct {
			name         string
			proxyName    string
			proxyHost    string
			wantName     string
			wantHasHost  bool
			wantHost     string
			forbiddenSub []string
		}{
			{
				name:         "full_url_with_path_query_fragment_and_userinfo",
				proxyName:    "jp-egress-01",
				proxyHost:    "socks5://alice:hunter2@proxy.example.net:1080/secret/path?api_key=qsSecret#frag",
				wantName:     "jp-egress-01",
				wantHasHost:  true,
				wantHost:     "proxy.example.net",
				forbiddenSub: []string{"alice", "hunter2", "/secret/path", "qsSecret", "frag"},
			},
			{
				name:         "host_with_path_query_and_fragment_no_scheme",
				proxyName:    "us-east-1",
				proxyHost:    "proxy.example.net/admin?token=tok123#hash",
				wantName:     "us-east-1",
				wantHasHost:  true,
				wantHost:     "proxy.example.net",
				forbiddenSub: []string{"admin", "tok123", "hash"},
			},
			{
				name:         "ipv4_and_ipv6_extracted_cleanly",
				proxyName:    "eu-ip-1",
				proxyHost:    "http://u:p@[2001:db8::1]:8080/p?k=v",
				wantName:     "eu-ip-1",
				wantHasHost:  true,
				wantHost:     "2001:db8::1",
				forbiddenSub: []string{"u:p", "/p", "k=v"},
			},
			{
				name:         "malformed_host_omitted_and_unsafe_proxy_name_redacted",
				proxyName:    "socks5://bob:secretpass@bad-proxy.internal?token=abc",
				proxyHost:    "not a valid host!!/secret?token=xyz",
				wantName:     redactedProxyNameValue,
				wantHasHost:  false,
				forbiddenSub: []string{"bob", "secretpass", "bad-proxy", "token", "xyz"},
			},
			{
				name:         "credential_bearing_proxy_name_variants_redacted",
				proxyName:    "egress Bearer sk-live-secret999888777",
				proxyHost:    "user:pass@",
				wantName:     redactedProxyNameValue,
				wantHasHost:  false,
				forbiddenSub: []string{"sk-live-secret999888777", "user:pass"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pid := int64(42)
				acc := &service.Account{
					ID:      7,
					ProxyID: &pid,
					Proxy: &service.Proxy{
						ID:       42,
						Name:     tc.proxyName,
						Host:     tc.proxyHost,
						Port:     1080,
						Username: "secret-user",
						Password: "secret-password",
					},
				}
				got := encodeFields(appendSanitizedProxyLogFields(nil, acc))
				require.Equal(t, int64(42), got["proxy_id"])
				require.Equal(t, tc.wantName, got["proxy_name"])
				require.Equal(t, int64(1080), got["proxy_port"])
				if tc.wantHasHost {
					require.Equal(t, tc.wantHost, got["proxy_host"])
				} else {
					_, exists := got["proxy_host"]
					require.False(t, exists, "malformed proxy_host must be omitted, got %v", got["proxy_host"])
				}
				rawJSON, _ := json.Marshal(got)
				for _, sub := range append(tc.forbiddenSub, "secret-user", "secret-password") {
					require.NotContains(t, string(rawJSON), sub)
				}
			})
		}
	})

	t.Run("messages_handler_forward_failure_uses_sanitized_proxy_fields", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		pid := int64(77)
		acc := newStreamBillingAccount(7701, 0, 1)
		acc.ProxyID = &pid
		acc.Proxy = &service.Proxy{
			ID:       pid,
			Name:     "socks5://admin:supersecret@raw.proxy/cred",
			Host:     "socks5://admin:supersecret@proxy.safe.net:1080/leakpath?api_key=leakkey#leakfrag",
			Port:     1080,
			Username: "admin",
			Password: "supersecret",
		}
		h := newStreamBillingHarness(t, false, []*service.Account{acc}, map[int64][]streamBillingUpstreamStep{
			acc.ID: {{status: http.StatusUnprocessableEntity, body: `{"error":{"type":"invalid_request_error","message":"bad"}}`}},
		})
		t.Cleanup(h.cleanup)

		core, logs := observer.New(zap.DebugLevel)
		obsLogger := zap.New(core)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-6","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
		ctx = logger.IntoContext(ctx, obsLogger)
		c.Request = req.WithContext(ctx)
		c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

		h.handler.Messages(c)

		foundForwardFailed := false
		for _, entry := range logs.All() {
			if entry.Message != "gateway.forward_failed" {
				continue
			}
			foundForwardFailed = true
			ctxMap := entry.ContextMap()
			require.Equal(t, int64(77), ctxMap["proxy_id"])
			require.Equal(t, redactedProxyNameValue, ctxMap["proxy_name"])
			require.Equal(t, "proxy.safe.net", ctxMap["proxy_host"])
			require.Equal(t, int64(1080), ctxMap["proxy_port"])
			serialized, _ := json.Marshal(ctxMap)
			for _, leak := range []string{"supersecret", "admin", "leakpath", "leakkey", "leakfrag"} {
				require.NotContains(t, string(serialized), leak)
			}
		}
		require.True(t, foundForwardFailed, "expected gateway.forward_failed log entry")
	})

	t.Run("openai_handler_failover_switching_uses_sanitized_proxy_fields", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		pid := int64(88)
		accounts := []service.Account{
			{
				ID: 8801, Name: "oai-proxy-1", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
				Credentials: map[string]any{"api_key": "k1", "base_url": "https://api.openai.com"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
				ProxyID:     &pid,
				Proxy: &service.Proxy{
					ID:       pid,
					Name:     "http://user:topsecret@proxy.bad/name?token=tok999",
					Host:     "http://user:topsecret@egress.safe.net:3128/secretpath?api_key=leak123#frag99",
					Port:     3128,
					Username: "user",
					Password: "topsecret",
				},
			},
			{
				ID: 8802, Name: "oai-proxy-2", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
				Credentials: map[string]any{"api_key": "k2", "base_url": "https://api.openai.com"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
			},
		}
		steps := map[int64][]streamBillingUpstreamStep{
			8801: {{status: http.StatusServiceUnavailable, body: `{"error":{"type":"server_error","message":"overloaded"}}`}},
			8802: {{status: http.StatusOK, body: `{"id":"chatcmpl-ok","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`}},
		}
		cfg := &config.Config{RunMode: config.RunModeSimple}
		cfg.Security.URLAllowlist.Enabled = false
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		gateway := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
			service.NewBillingService(cfg, nil), nil, billing, newStreamBillingUpstream(steps),
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		cache := &concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}
		h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
		h.maxAccountSwitches = 2

		core, logs := observer.New(zap.DebugLevel)
		obsLogger := zap.New(core)
		groupID := int64(8803)
		key := &service.APIKey{
			ID: 8804, GroupID: &groupID,
			Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
			User:  &service.User{ID: 8805, Status: service.StatusActive},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5.4","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		c.Request = req.WithContext(logger.IntoContext(req.Context(), obsLogger))
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})

		h.Messages(c)
		require.Equal(t, http.StatusOK, rec.Code)

		foundSwitch := false
		for _, entry := range logs.All() {
			if entry.Message != "openai_messages.upstream_failover_switching" {
				continue
			}
			foundSwitch = true
			ctxMap := entry.ContextMap()
			require.Equal(t, int64(88), ctxMap["proxy_id"])
			require.Equal(t, redactedProxyNameValue, ctxMap["proxy_name"])
			require.Equal(t, "egress.safe.net", ctxMap["proxy_host"])
			require.Equal(t, int64(3128), ctxMap["proxy_port"])
			serialized, _ := json.Marshal(ctxMap)
			for _, leak := range []string{"topsecret", "tok999", "secretpath", "leak123", "frag99"} {
				require.NotContains(t, string(serialized), leak)
			}
		}
		require.True(t, foundSwitch, "expected openai_messages.upstream_failover_switching log entry")
	})
}

// -----------------------------------------------------------------------------
// Finding #3 (P1): Cancellation in gateway_handler_responses settles once
// -----------------------------------------------------------------------------

type cancelingSecondAttemptUpstream struct {
	mu       sync.Mutex
	firstID  int64
	secondID int64
	calls    map[int64]int
	cancelFn context.CancelFunc
	mode     string // "cancel_on_second_do" | "cancel_after_first_eof"
}

func (u *cancelingSecondAttemptUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls[accountID]++
	mode := u.mode
	cancelFn := u.cancelFn
	u.mu.Unlock()

	if accountID == u.firstID {
		body := responsesContinuationAttemptSSE("msg_r16_cancel", "PARTIAL ", false) +
			sseEvent("message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":200}}`)
		if mode == "cancel_after_first_eof" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"up-1"}},
				Body: &cancelOnEOFBody{
					reader:   strings.NewReader(body),
					err:      io.ErrUnexpectedEOF,
					cancelFn: cancelFn,
				},
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"up-1"}},
			Body:       &streamBillingBody{reader: strings.NewReader(body), err: io.ErrUnexpectedEOF},
		}, nil
	}
	if cancelFn != nil {
		cancelFn()
	}
	return nil, context.Canceled
}

func (u *cancelingSecondAttemptUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

type cancelOnEOFBody struct {
	reader   *strings.Reader
	err      error
	cancelFn context.CancelFunc
	once     sync.Once
}

func (b *cancelOnEOFBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err == io.EOF {
		b.once.Do(func() {
			if b.cancelFn != nil {
				b.cancelFn()
			}
		})
		if b.err != nil {
			return n, b.err
		}
	}
	return n, err
}

func (b *cancelOnEOFBody) Close() error { return nil }

func TestV12W3_GatewayResponses_CancellationSettlesObservedContinuationOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
	}{
		{name: "cancel_before_second_select_via_failover_canceled", mode: "cancel_after_first_eof"},
		{name: "cancel_during_second_forward_attempt", mode: "cancel_on_second_do"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			groupID := int64(7901)
			accA := &service.Account{
				ID: 7911, Name: "oauth-a", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 1,
				Credentials:   map[string]any{"access_token": "tok-a", "base_url": "https://api.anthropic.com"},
				Extra:         map[string]any{"max_sessions": 5, "session_idle_timeout_minutes": 10},
				AccountGroups: []service.AccountGroup{{AccountID: 7911, GroupID: groupID}},
			}
			accB := &service.Account{
				ID: 7912, Name: "oauth-b", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 2,
				Credentials:   map[string]any{"access_token": "tok-b", "base_url": "https://api.anthropic.com"},
				Extra:         map[string]any{"max_sessions": 5, "session_idle_timeout_minutes": 10},
				AccountGroups: []service.AccountGroup{{AccountID: 7912, GroupID: groupID}},
			}
			group := &service.Group{
				ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive,
				RateMultiplier: 1, FailoverOnAnyError: true,
			}
			cfg := &config.Config{}
			cfg.Default.RateMultiplier = 1
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.MaxLineSize = 1 << 20
			cfg.Gateway.FailoverOnAnyError = true

			reqCtx, cancel := context.WithCancel(context.Background())
			defer cancel()

			upstream := &cancelingSecondAttemptUpstream{
				firstID: accA.ID, secondID: accB.ID, calls: map[int64]int{},
				cancelFn: cancel, mode: tc.mode,
			}
			sessionCache := newRecordingSessionLimitCache()
			usageRepo := &streamBillingUsageLogRepo{}
			billingRepo := newStreamBillingRepo()
			eligCfg := &config.Config{RunMode: config.RunModeSimple}
			billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligCfg, nil)
			t.Cleanup(billingCacheSvc.Stop)

			schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: []*service.Account{accA, accB}}, nil, nil, nil, nil)
			gwSvc := service.NewGatewayService(
				nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
				nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
				service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
				nil, upstream, &service.DeferredService{}, nil, sessionCache, nil, nil, nil, nil, nil, nil, nil, nil,
			)
			h := &GatewayHandler{
				gatewayService:      gwSvc,
				billingCacheService: billingCacheSvc,
				concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
					acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				}), SSEPingFormatClaude, 0),
				cfg:                cfg,
				maxAccountSwitches: 3,
			}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(reqCtx, ctxkey.Group, group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "resp-cancel-req-"+tc.name)
			c.Request = req.WithContext(ctx)
			apiKey := &service.APIKey{
				ID: 7920, UserID: 7921, GroupID: &groupID, Group: group, Status: service.StatusActive,
				User: &service.User{ID: 7921, Status: service.StatusActive, Concurrency: 10, Balance: 100},
			}
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

			h.Responses(c)

			// Billable continuation usage from accA must be settled exactly once.
			logs := usageRepo.snapshot()
			require.Len(t, logs, 1, "canceled continuation must settle observed usage once")
			require.Equal(t, accA.ID, logs[0].AccountID)
			require.Equal(t, 1000, logs[0].InputTokens)
			require.Equal(t, 200, logs[0].OutputTokens)

			_, applyCalls := billingRepo.snapshot()
			require.Equal(t, 1, applyCalls, "must charge balance exactly once")

			// Session lease for accA must be confirmed, NOT released by deferred releaseUnserved.
			sessionCache.mu.Lock()
			confirmA := len(sessionCache.confirmCalls[accA.ID])
			unregA := len(sessionCache.unregCalls[accA.ID])
			sessionCache.mu.Unlock()
			require.Equal(t, 1, confirmA, "served continuation account session lease must be confirmed")
			require.Zero(t, unregA, "served continuation account session lease must not be released by releaseUnserved")
		})
	}
}

// -----------------------------------------------------------------------------
// Finding #4 (P1): Post-heartbeat Chat exhaustion & Responses errors emit SSE
// -----------------------------------------------------------------------------

func TestV12W3_PostHeartbeat_ChatExhaustionAndResponsesErrorsEmitSingleSSEFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("chat_exhaustion_after_heartbeat_emits_single_sse_error_not_silent", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Header("Content-Type", "text/event-stream")
		n, err := c.Writer.WriteString(string(SSEPingFormatClaude))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, n)
		c.Writer.Flush()

		h := &GatewayHandler{}
		h.handleCCFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable}, true)
		// Calling a second time must not double-write.
		h.handleCCFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, true)

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: error\n"), "must emit exactly one SSE error frame, wire: %q", wire)
		tail := strings.TrimPrefix(wire, string(SSEPingFormatClaude))
		eventLine, rest, ok := strings.Cut(tail, "\n")
		require.True(t, ok)
		require.Equal(t, "event: error", eventLine)
		dataPayload := strings.TrimSpace(strings.TrimPrefix(rest, "data: "))
		require.True(t, json.Valid([]byte(dataPayload)), "SSE data must be valid JSON: %q", dataPayload)
		require.Equal(t, "upstream_error", gjson.Get(dataPayload, "error.type").String())
		require.True(t, service.IsResponseCommitted(c))
	})

	t.Run("responses_selection_failure_after_heartbeat_emits_single_response_failed_not_bare_json", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Header("Content-Type", "text/event-stream")
		n, err := c.Writer.WriteString(string(SSEPingFormatClaude))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, n)
		c.Writer.Flush()

		h := &GatewayHandler{}
		h.responsesErrorResponse(c, http.StatusServiceUnavailable, "api_error", "No available accounts")
		// ensureForwardErrorResponse after commit must not double-write.
		require.False(t, h.ensureForwardErrorResponse(c, true))

		wire := rec.Body.String()
		require.Equal(t, 1, strings.Count(wire, "event: response.failed\n"), "wire: %q", wire)
		tail := strings.TrimPrefix(wire, string(SSEPingFormatClaude))
		require.True(t, strings.HasPrefix(tail, "event: response.failed\ndata: "), "must not emit bare JSON, tail: %q", tail)
		_, rest, _ := strings.Cut(tail, "\n")
		dataPayload := strings.TrimSpace(strings.TrimPrefix(rest, "data: "))
		require.True(t, json.Valid([]byte(dataPayload)))
		require.Equal(t, "response.failed", gjson.Get(dataPayload, "type").String())
		require.Equal(t, "server_error", gjson.Get(dataPayload, "response.error.code").String())
		require.Equal(t, "No available accounts", gjson.Get(dataPayload, "response.error.message").String())
	})

	t.Run("responses_non_failover_upstream_error_after_heartbeat_emits_single_response_failed", func(t *testing.T) {
		acc := newStreamBillingAccount(7931, 0, 1)
		h := newStreamBillingHarness(t, false, []*service.Account{acc}, map[int64][]streamBillingUpstreamStep{
			acc.ID: {{status: http.StatusUnprocessableEntity, body: `{"error":{"type":"invalid_request_error","message":"bad tool schema"}}`}},
		})
		t.Cleanup(h.cleanup)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
		c.Request = req.WithContext(ctx)
		c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

		// Simulate admission slot-wait heartbeat already flushed before forward.
		c.Header("Content-Type", "text/event-stream")
		n, err := c.Writer.WriteString(string(SSEPingFormatClaude))
		require.NoError(t, err)
		recordGatewayStreamHeartbeat(c, n)
		c.Writer.Flush()

		h.handler.Responses(c)

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, strings.Count(wire, "event: response.failed\n"), "must emit exactly one response.failed, wire: %q", wire)
		tail := strings.TrimPrefix(wire, string(SSEPingFormatClaude))
		require.True(t, strings.HasPrefix(tail, "event: response.failed\ndata: "), "must not append bare JSON after heartbeat, tail: %q", tail)
		require.Contains(t, tail, "bad tool schema")
		require.True(t, service.IsResponseCommitted(c))
	})
}

// -----------------------------------------------------------------------------
// Finding #5 (P1): Wait-counter cache failure must NOT invoke DecrementWaitCount
// -----------------------------------------------------------------------------

type accountWaitErrorConcurrencyCacheStub struct {
	helperConcurrencyCacheStub
	accountWaitErr            error
	accountWaitIncrementCalls int
	accountWaitDecrementCalls int
}

func (s *accountWaitErrorConcurrencyCacheStub) IncrementAccountWaitCount(_ context.Context, _ int64, _ int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accountWaitIncrementCalls++
	if s.accountWaitErr != nil {
		return false, s.accountWaitErr
	}
	return true, nil
}

func (s *accountWaitErrorConcurrencyCacheStub) DecrementAccountWaitCount(_ context.Context, _ int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accountWaitDecrementCalls++
	return nil
}

func TestV12W3_WaitCounterCacheFailure_DoesNotDecrementWaitCount(t *testing.T) {
	t.Run("user_wait_counter_redis_error_returns_503_and_never_decrements", func(t *testing.T) {
		cache := &helperConcurrencyCacheStub{
			userSeq: []bool{false},
			waitErr: errors.New("redis connection lost"),
		}
		helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, 5*time.Millisecond)
		c, _ := newHelperTestContext(http.MethodPost, "/v1/messages")
		streamStarted := false

		release, err := helper.acquireUserSlotWithWaitTimeout(c, 202, 2, time.Second, false, &streamStarted)
		require.Nil(t, release)
		require.ErrorContains(t, err, "redis connection lost")
		require.Equal(t, 1, cache.waitIncrementCalls)
		require.Zero(t, cache.waitDecrementCalls, "failed IncrementWaitCount MUST NOT call DecrementWaitCount")

		status, errType, code, _ := concurrencyErrorResponse(err, "user")
		require.Equal(t, http.StatusServiceUnavailable, status)
		require.Equal(t, "api_error", errType)
		require.Empty(t, code)
	})

	t.Run("account_wait_counter_redis_error_reports_not_counted_and_never_decrements", func(t *testing.T) {
		cache := &accountWaitErrorConcurrencyCacheStub{
			accountWaitErr: errors.New("redis account wait err"),
		}
		helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, 5*time.Millisecond)

		canWait, counted, err := helper.TryIncrementAccountWaitCount(context.Background(), 501, 5)
		require.ErrorContains(t, err, "redis account wait err")
		require.False(t, canWait)
		require.False(t, counted)
		require.Equal(t, 1, cache.accountWaitIncrementCalls)
		require.Zero(t, cache.accountWaitDecrementCalls)
	})
}

// -----------------------------------------------------------------------------
// Finding #6 (P1): Native Gemini countTokens must NOT acquire generation slots
// -----------------------------------------------------------------------------

func TestV12W3_GeminiNativeCountTokens_DoesNotAcquireGenerationSlots(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(9501)
	accountID := int64(9502)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive}
	account := &service.Account{
		ID:            accountID,
		Name:          "gemini-count-1",
		Platform:      service.PlatformGemini,
		Type:          service.AccountTypeAPIKey,
		Credentials:   map[string]any{"api_key": "gk-test", "base_url": "https://generativelanguage.googleapis.com"},
		Concurrency:   2,
		Priority:      1,
		Status:        service.StatusActive,
		Schedulable:   true,
		AccountGroups: []service.AccountGroup{{AccountID: accountID, GroupID: groupID}},
	}

	concCache := &helperConcurrencyCacheStub{
		userSeq:    []bool{true, true, true},
		accountSeq: []bool{true, true, true},
	}
	concSvc := service.NewConcurrencyService(concCache)
	schedulerSnapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
	geminiCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, geminiCfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gwSvc := service.NewGatewayService(
		nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, nil, geminiCfg,
		schedulerSnapshot, concSvc, service.NewBillingService(geminiCfg, nil), nil, billingCacheSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)

	upstream := &singleProbeRecordingUpstream{body: `{"totalTokens":42}`}
	h := &GatewayHandler{
		gatewayService:      gwSvc,
		billingCacheService: billingCacheSvc,
		concurrencyHelper:   NewConcurrencyHelper(concSvc, SSEPingFormatClaude, 0),
		geminiCompatService: service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, upstream, nil, &config.Config{
			Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false, AllowInsecureHTTP: true}},
		}),
		maxAccountSwitchesGemini: 1,
	}

	router := gin.New()
	router.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
		apiKey := &service.APIKey{
			ID: 9503, UserID: 9504, GroupID: &groupID, Group: group, Status: service.StatusActive,
			User: &service.User{ID: 9504, Concurrency: 1, Balance: 100},
		}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 1})
		h.GeminiV1BetaModels(c)
	})

	// 1) countTokens must succeed without acquiring user OR account generation slots.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:countTokens", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(42), gjson.GetBytes(rec.Body.Bytes(), "totalTokens").Int())
	concCache.mu.Lock()
	require.Zero(t, concCache.userAcquireCalls, "countTokens must NOT acquire user generation slot")
	require.Zero(t, concCache.accountAcquireCalls, "countTokens must NOT acquire account generation slot")
	concCache.mu.Unlock()

	// 2) Control check: generateContent on the exact same handler DOES acquire slots.
	upstream.body = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}]}`
	recGen := httptest.NewRecorder()
	reqGen := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	reqGen.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recGen, reqGen)

	require.Equal(t, http.StatusOK, recGen.Code, recGen.Body.String())
	concCache.mu.Lock()
	require.Equal(t, 1, concCache.userAcquireCalls)
	require.Equal(t, 1, concCache.accountAcquireCalls)
	concCache.mu.Unlock()
}

// -----------------------------------------------------------------------------
// Finding #7 (P2): Evidence-bearing 499 NOT suppressed by "context canceled"
// -----------------------------------------------------------------------------

func TestV12W3_OpsErrorLogger_EvidenceBearing499PreservedAcrossContextCanceledFilter(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("evidence_bearing_499_with_context_canceled_body_is_preserved", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := newOpsServiceWithAdvancedJSON(`{"ignore_context_canceled":true}`)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages", func(c *gin.Context) {
			service.AppendOpsUpstreamError(c, service.OpsUpstreamErrorEvent{
				Platform:           service.PlatformAnthropic,
				AccountID:          61,
				UpstreamStatusCode: http.StatusServiceUnavailable,
				Message:            "upstream overloaded",
			})
			c.JSON(statusClientClosedRequest, gin.H{"error": gin.H{"type": "api_error", "message": "context canceled"}})
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Equal(t, int64(1), OpsErrorLogQueueLength(), "evidence-bearing 499 with 'context canceled' text must not be suppressed")
		job := <-opsErrorLogQueue
		require.Equal(t, statusClientClosedRequest, job.entry.StatusCode)
		require.NotNil(t, job.entry.UpstreamStatusCode)
		require.Equal(t, http.StatusServiceUnavailable, *job.entry.UpstreamStatusCode)
	})

	t.Run("pure_499_with_context_canceled_body_still_suppressed", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := newOpsServiceWithAdvancedJSON(`{"ignore_context_canceled":true}`)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages", func(c *gin.Context) {
			c.JSON(statusClientClosedRequest, gin.H{"error": gin.H{"type": "api_error", "message": "context canceled"}})
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Zero(t, OpsErrorLogQueueLength())
	})

	t.Run("independent_count_tokens_filter_still_applies_to_evidence_bearing_499", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := newOpsServiceWithAdvancedJSON(`{"ignore_context_canceled":true,"ignore_count_tokens_errors":true}`)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages/count_tokens", func(c *gin.Context) {
			service.AppendOpsUpstreamError(c, service.OpsUpstreamErrorEvent{
				UpstreamStatusCode: http.StatusServiceUnavailable,
				Message:            "upstream overloaded",
			})
			c.JSON(statusClientClosedRequest, gin.H{"error": gin.H{"type": "api_error", "message": "context canceled"}})
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil))
		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Zero(t, OpsErrorLogQueueLength())
	})
}

// -----------------------------------------------------------------------------
// Finding #8 (P2): Skipped upstream attempt + local admission NOT suppressed
// -----------------------------------------------------------------------------

func TestV12W3_OpsErrorLogger_SkippedUpstreamThenLocalAdmissionNotSuppressed(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("http_local_queue_full_after_skipped_failover_is_logged", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages", func(c *gin.Context) {
			setOpsSelectedAccount(c, 11, service.PlatformAnthropic)
			service.AppendOpsUpstreamError(c, service.OpsUpstreamErrorEvent{
				AccountID:          11,
				UpstreamStatusCode: http.StatusTooManyRequests,
				Kind:               "failover",
				Message:            "skipped rule on attempt 1",
				SkipMonitoring:     true,
			})
			setOpsSelectedAccount(c, 12, service.PlatformAnthropic)
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error": gin.H{
					"type":    "rate_limit_error",
					"code":    gatewayQueueFullCode,
					"message": "Too many pending requests, please retry later",
				},
			})
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Equal(t, int64(1), OpsErrorLogQueueLength(), "local queue full after skipped upstream attempt must NOT be suppressed")
	})

	t.Run("sse_local_admission_after_skipped_failover_is_logged", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		h := &GatewayHandler{}
		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages", func(c *gin.Context) {
			c.Header("Content-Type", "text/event-stream")
			c.Status(http.StatusOK)
			_, _ = c.Writer.WriteString(":\n\n")
			service.AppendOpsUpstreamError(c, service.OpsUpstreamErrorEvent{
				AccountID:          11,
				UpstreamStatusCode: http.StatusTooManyRequests,
				Kind:               "failover",
				Message:            "skipped rule on attempt 1",
				SkipMonitoring:     true,
			})
			h.handleStreamingAwareErrorWithCode(c, http.StatusTooManyRequests, "rate_limit_error", gatewayConcurrencyLimitCode, "Concurrency limit exceeded for account, please retry later", true)
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, int64(1), OpsErrorLogQueueLength(), "local SSE admission error after skipped failover must NOT be suppressed")
	})

	t.Run("explicit_final_passthrough_skip_still_suppresses", func(t *testing.T) {
		setupGeminiOpsErrorLogTestQueue(t)
		ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		router := gin.New()
		router.Use(OpsErrorLoggerMiddleware(ops))
		router.POST("/v1/messages", func(c *gin.Context) {
			c.Set(service.OpsSkipPassthroughKey, true)
			c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"type": "upstream_error", "message": "passthrough skipped"}})
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		require.Zero(t, OpsErrorLogQueueLength())
	})
}

// -----------------------------------------------------------------------------
// Finding #9 (P2): Compact SSE preserves explicit admission error codes
// -----------------------------------------------------------------------------

type notifyFirstWriteRecorder struct {
	*httptest.ResponseRecorder
	once   sync.Once
	wroteC chan struct{}
}

func newNotifyFirstWriteRecorder() *notifyFirstWriteRecorder {
	return &notifyFirstWriteRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		wroteC:           make(chan struct{}),
	}
}

func (r *notifyFirstWriteRecorder) Write(p []byte) (int, error) {
	n, err := r.ResponseRecorder.Write(p)
	if n > 0 {
		r.once.Do(func() { close(r.wroteC) })
	}
	return n, err
}

func TestV12W3_OpenAICompactSSE_PreservesExplicitAdmissionErrorCode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name     string
		err      error
		wantCode string
	}{
		{name: "queue_full", err: &WaitQueueFullError{SlotType: "user"}, wantCode: gatewayQueueFullCode},
		{name: "concurrency_limit", err: &ConcurrencyError{SlotType: "account", IsTimeout: true}, wantCode: gatewayConcurrencyLimitCode},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newNotifyFirstWriteRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
			service.MarkOpenAICompactClientStream(c)
			stop := service.StartOpenAICompactSSEKeepalive(c, 5*time.Millisecond)
			defer stop()

			select {
			case <-rec.wroteC:
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for compact keepalive to commit SSE headers")
			}

			h := &OpenAIGatewayHandler{}
			h.handleConcurrencyError(c, tc.err, "user", true)
			stop()

			wire := rec.Body.String()
			require.Contains(t, wire, "event: response.failed\n")
			_, payload, ok := strings.Cut(wire, "event: response.failed\ndata: ")
			require.True(t, ok, "wire: %q", wire)
			data := strings.TrimSpace(strings.SplitN(payload, "\n", 2)[0])
			require.Equal(t, tc.wantCode, gjson.Get(data, "response.error.code").String())
		})
	}
}

// -----------------------------------------------------------------------------
// Finding #10 (P2): Image concurrency limiter typed errors & handler mapping
// -----------------------------------------------------------------------------

func TestV12W3_ImageConcurrencyLimiter_DistinguishesCancelQueueFullAndLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("limiter_returns_typed_errors_and_prioritizes_parent_cancel", func(t *testing.T) {
		limiter := &imageConcurrencyLimiter{}
		hold, err := limiter.AcquireWithErr(context.Background(), true, 1, false, 0, 0)
		require.NoError(t, err)
		require.NotNil(t, hold)
		defer hold()

		// Immediate reject => ConcurrencyError
		rel, err := limiter.AcquireWithErr(context.Background(), true, 1, false, 0, 0)
		require.Nil(t, rel)
		var cErr *ConcurrencyError
		require.ErrorAs(t, err, &cErr)
		require.Equal(t, "image", cErr.SlotType)

		// Queue full => WaitQueueFullError
		waiterStarted := make(chan struct{})
		waiterDone := make(chan struct{})
		waitCtx, cancelWaiter := context.WithCancel(context.Background())
		go func() {
			defer close(waiterDone)
			close(waiterStarted)
			r, _ := limiter.AcquireWithErr(waitCtx, true, 1, true, time.Second, 1)
			if r != nil {
				r()
			}
		}()
		<-waiterStarted
		time.Sleep(15 * time.Millisecond)

		rel, err = limiter.AcquireWithErr(context.Background(), true, 1, true, time.Second, 1)
		require.Nil(t, rel)
		var qErr *WaitQueueFullError
		require.ErrorAs(t, err, &qErr)
		require.Equal(t, "image", qErr.SlotType)

		// Cancel waiter => context.Canceled
		cancelWaiter()
		<-waiterDone

		// Parent canceled takes priority even with short wait timeout
		canceledCtx, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		rel, err = limiter.AcquireWithErr(canceledCtx, true, 1, true, time.Nanosecond, 1)
		require.Nil(t, rel)
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("handler_maps_cancel_499_queue_full_and_concurrency_limit", func(t *testing.T) {
		newHandler := func(mode string) (*OpenAIGatewayHandler, func()) {
			h := &OpenAIGatewayHandler{
				cfg: &config.Config{
					Gateway: config.GatewayConfig{
						ImageConcurrency: config.ImageConcurrencyConfig{
							Enabled:               true,
							MaxConcurrentRequests: 1,
							OverflowMode:          mode,
							WaitTimeoutSeconds:    1,
							MaxWaitingRequests:    1,
						},
					},
				},
				imageLimiter: &imageConcurrencyLimiter{},
			}
			hold, err := h.imageLimiter.AcquireWithErr(context.Background(), true, 1, false, 0, 0)
			require.NoError(t, err)
			return h, hold
		}

		// 1) Parent canceled => 499
		h1, hold1 := newHandler(config.ImageConcurrencyOverflowModeWait)
		defer hold1()
		recCancel := httptest.NewRecorder()
		cCancel, _ := gin.CreateTestContext(recCancel)
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		cCancel.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil).WithContext(canceledCtx)
		rel, ok := h1.acquireImageGenerationSlot(cCancel, false)
		require.False(t, ok)
		require.Nil(t, rel)
		require.Equal(t, statusClientClosedRequest, recCancel.Code)

		// 2) Queue saturated => 429 gateway_queue_full
		h2, hold2 := newHandler(config.ImageConcurrencyOverflowModeWait)
		defer hold2()
		wCtx, wCancel := context.WithCancel(context.Background())
		wDone := make(chan struct{})
		go func() {
			defer close(wDone)
			r, _ := h2.imageLimiter.AcquireWithErr(wCtx, true, 1, true, time.Second, 1)
			if r != nil {
				r()
			}
		}()
		time.Sleep(15 * time.Millisecond)

		recFull := httptest.NewRecorder()
		cFull, _ := gin.CreateTestContext(recFull)
		cFull.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		rel, ok = h2.acquireImageGenerationSlot(cFull, false)
		require.False(t, ok)
		require.Nil(t, rel)
		require.Equal(t, http.StatusTooManyRequests, recFull.Code)
		require.Equal(t, gatewayQueueFullCode, gjson.GetBytes(recFull.Body.Bytes(), "error.code").String())
		wCancel()
		<-wDone

		// 3) Concurrency limit exhausted => 429 gateway_concurrency_limit
		h3, hold3 := newHandler(config.ImageConcurrencyOverflowModeReject)
		defer hold3()
		recLimit := httptest.NewRecorder()
		cLimit, _ := gin.CreateTestContext(recLimit)
		cLimit.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
		rel, ok = h3.acquireImageGenerationSlot(cLimit, false)
		require.False(t, ok)
		require.Nil(t, rel)
		require.Equal(t, http.StatusTooManyRequests, recLimit.Code)
		require.Equal(t, gatewayConcurrencyLimitCode, gjson.GetBytes(recLimit.Body.Bytes(), "error.code").String())
		require.Contains(t, recLimit.Body.String(), "Image generation concurrency limit exceeded")
	})
}

// -----------------------------------------------------------------------------
// Finding #11 (P2): Cancellation during OpenAI Messages / Images failover => 499
// -----------------------------------------------------------------------------

type cancelOnFirstDoUpstream struct {
	calls    atomic.Int32
	cancelFn context.CancelFunc
	resp     func() *http.Response
}

func (u *cancelOnFirstDoUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls.Add(1)
	if u.cancelFn != nil {
		u.cancelFn()
	}
	return u.resp(), nil
}

func (u *cancelOnFirstDoUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestV12W3_OpenAIMessagesAndImages_CancelDuringFailoverReturns499WithoutExhaustion(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("openai_messages_cancel_during_failover_returns_499_without_exhaustion", func(t *testing.T) {
		reqCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		upstream := &cancelOnFirstDoUpstream{
			cancelFn: cancel,
			resp: func() *http.Response {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"overloaded"}}`)),
				}
			},
		}
		accounts := []service.Account{
			{
				ID: 9701, Name: "oai-msg-1", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
				Credentials: map[string]any{"api_key": "k1", "base_url": "https://api.openai.com"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
			},
			{
				ID: 9702, Name: "oai-msg-2", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
				Credentials: map[string]any{"api_key": "k2", "base_url": "https://api.openai.com"},
				Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
			},
		}
		cfg := &config.Config{RunMode: config.RunModeSimple}
		cfg.Security.URLAllowlist.Enabled = false
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		gateway := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		cache := &concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}
		h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
		h.maxAccountSwitches = 0 // Would immediately exhaust if cancellation check were missing.

		groupID := int64(9703)
		key := &service.APIKey{
			ID: 9704, GroupID: &groupID,
			Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
			User:  &service.User{ID: 9705, Status: service.StatusActive},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5.4","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)).WithContext(reqCtx)
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})

		h.Messages(c)

		require.Equal(t, int32(1), upstream.calls.Load(), "must not retry or switch accounts after client cancellation")
		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Empty(t, rec.Body.String(), "must not emit upstream exhaustion error after client cancellation")
	})

	t.Run("openai_images_cancel_during_failover_returns_499_without_exhaustion", func(t *testing.T) {
		reqCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		const sseError = "data: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"server_error\",\"message\":\"image backend unavailable\"}}\n\n"
		var calls atomic.Int32
		transport := ac150ImageTransport(func(_ *http.Request) (*http.Response, error) {
			calls.Add(1)
			cancel()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"req_img_cancel"}},
				Body:       io.NopCloser(strings.NewReader(sseError)),
			}, nil
		})
		accounts := []service.Account{
			{
				ID: 9711, Name: "img-oauth-1", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
				Credentials: map[string]any{"access_token": "tok-1"},
			},
			{
				ID: 9712, Name: "img-oauth-2", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
				Credentials: map[string]any{"access_token": "tok-2"},
			},
		}
		cfg := &config.Config{RunMode: config.RunModeSimple}
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		gateway := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
			service.NewBillingService(cfg, nil), nil, billing, &openAIWSInMemoryHTTPUpstream{client: &http.Client{Transport: transport}},
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		cache := &concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		}
		h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
		h.maxAccountSwitches = 0 // Would immediately exhaust if cancellation check were missing.

		groupID := int64(9713)
		key := &service.APIKey{
			ID: 9714, GroupID: &groupID,
			Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true},
			User:  &service.User{ID: 9715, Status: service.StatusActive},
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-1","prompt":"draw a cat","response_format":"b64_json"}`)).WithContext(reqCtx)
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})

		h.Images(c)

		require.Equal(t, int32(1), calls.Load(), "must not retry or switch accounts after client cancellation")
		require.Equal(t, statusClientClosedRequest, rec.Code)
		require.Empty(t, rec.Body.String(), "must not emit upstream exhaustion error after client cancellation")
	})
}

// -----------------------------------------------------------------------------
// Finding #12 (P2): R108 fallback group switch installs fresh group-bound probe
// -----------------------------------------------------------------------------

type multiGroupFakeGroupRepo struct {
	fakeGroupRepo
	groups map[int64]*service.Group
}

func (r *multiGroupFakeGroupRepo) GetByID(_ context.Context, id int64) (*service.Group, error) {
	if g, ok := r.groups[id]; ok {
		return g, nil
	}
	return nil, service.ErrGroupNotFound
}

func (r *multiGroupFakeGroupRepo) GetByIDLite(ctx context.Context, id int64) (*service.Group, error) {
	return r.GetByID(ctx, id)
}

type multiGroupBucketSchedulerCache struct {
	*fakeSchedulerCache
	mu       sync.Mutex
	byBucket map[service.SchedulerBucket][]*service.Account
	queried  []service.SchedulerBucket
}

func (c *multiGroupBucketSchedulerCache) GetSnapshot(_ context.Context, bucket service.SchedulerBucket) ([]*service.Account, bool, error) {
	c.mu.Lock()
	c.queried = append(c.queried, bucket)
	accs := c.byBucket[bucket]
	c.mu.Unlock()
	return accs, true, nil
}

type fallbackProbeCapturingUpstream struct {
	mu                     sync.Mutex
	primaryAccountID       int64
	fallbackAccountID      int64
	fallbackCtx            context.Context
	fallbackCalls          int
	primaryPromptTooLonged bool
}

func (u *fallbackProbeCapturingUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if accountID == u.primaryAccountID {
		u.primaryPromptTooLonged = true
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"ag-ptl"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Prompt is too long"}}`)),
		}, nil
	}
	if accountID == u.fallbackAccountID {
		u.fallbackCalls++
		u.fallbackCtx = req.Context()
		// Returning 503 on an Antigravity fallback account causes Antigravity retry logic
		// to evaluate the single-account probe in req.Context(); on second call return 200.
		if u.fallbackCalls == 1 {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"fb-503"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"temporarily unavailable"}}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"fb-ok"}},
			Body:       io.NopCloser(strings.NewReader("data: " + `{"response":{"responseId":"r-fb","candidates":[{"content":{"parts":[{"text":"fallback ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}}` + "\n\n")),
		}, nil
	}
	return nil, errors.New("unexpected account")
}

func (u *fallbackProbeCapturingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestV12W3_GatewayMessages_FallbackGroupInstallsFreshSingleAccountProbe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	primaryGroupID := int64(9801)
	fallbackGroupID := int64(9802)

	primaryGroup := &service.Group{
		ID:                              primaryGroupID,
		Hydrated:                        true,
		Platform:                        service.PlatformAntigravity,
		Status:                          service.StatusActive,
		RateMultiplier:                  1,
		FallbackGroupIDOnInvalidRequest: &fallbackGroupID,
	}
	fallbackGroup := &service.Group{
		ID:               fallbackGroupID,
		Hydrated:         true,
		Platform:         service.PlatformAnthropic,
		SubscriptionType: service.SubscriptionTypeStandard,
		Status:           service.StatusActive,
		RateMultiplier:   1,
	}

	// Primary group has TWO Antigravity accounts (NOT single-account).
	primaryAcc1 := &service.Account{
		ID: 9811, Name: "ag-primary-1", Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 1,
		Credentials:   map[string]any{"access_token": "ag-tok-1", "project_id": "proj-1"},
		AccountGroups: []service.AccountGroup{{AccountID: 9811, GroupID: primaryGroupID}},
	}
	primaryAcc2 := &service.Account{
		ID: 9812, Name: "ag-primary-2", Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 2,
		Credentials:   map[string]any{"access_token": "ag-tok-2", "project_id": "proj-2"},
		AccountGroups: []service.AccountGroup{{AccountID: 9812, GroupID: primaryGroupID}},
	}
	// Fallback group has ONE mixed-scheduling Antigravity account (IS single-account!).
	fallbackAcc := &service.Account{
		ID: 9821, Name: "ag-fallback-1", Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 1,
		Credentials:   map[string]any{"access_token": "ag-tok-fb", "project_id": "proj-fb"},
		Extra:         map[string]any{"mixed_scheduling": true},
		AccountGroups: []service.AccountGroup{{AccountID: 9821, GroupID: fallbackGroupID}},
	}

	schedCache := &multiGroupBucketSchedulerCache{
		fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{primaryAcc1, primaryAcc2, fallbackAcc}},
		byBucket: map[service.SchedulerBucket][]*service.Account{
			{GroupID: primaryGroupID, Platform: service.PlatformAntigravity, Mode: service.SchedulerModeSingle}: {primaryAcc1, primaryAcc2},
			{GroupID: fallbackGroupID, Platform: service.PlatformAnthropic, Mode: service.SchedulerModeMixed}:   {fallbackAcc},
			{GroupID: fallbackGroupID, Platform: service.PlatformAntigravity, Mode: service.SchedulerModeSingle}: {fallbackAcc},
		},
	}
	groupRepo := &multiGroupFakeGroupRepo{
		groups: map[int64]*service.Group{
			primaryGroupID:  primaryGroup,
			fallbackGroupID: fallbackGroup,
		},
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	upstream := &fallbackProbeCapturingUpstream{
		primaryAccountID:  primaryAcc1.ID,
		fallbackAccountID: fallbackAcc.ID,
	}
	schedulerSnapshot := service.NewSchedulerSnapshotService(schedCache, nil, nil, nil, nil)
	gwSvc := service.NewGatewayService(
		nil, groupRepo, nil, nil, nil, nil, nil, nil, cfg,
		schedulerSnapshot, nil, service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	provider := service.NewAntigravityTokenProvider(nil, nil, nil)
	agSvc := service.NewAntigravityGatewayService(nil, nil, nil, provider, nil, upstream, service.NewSettingService(&opsAdvancedSettingsRepoStub{}, cfg), nil)
	h := &GatewayHandler{
		gatewayService:            gwSvc,
		antigravityGatewayService: agSvc,
		billingCacheService:       billingCacheSvc,
		concurrencyHelper:         NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		cfg:                       cfg,
		maxAccountSwitches:        2,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, primaryGroup)
	c.Request = req.WithContext(ctx)
	apiKey := &service.APIKey{
		ID: 9830, UserID: 9831, GroupID: &primaryGroupID, Group: primaryGroup, Status: service.StatusActive,
		User: &service.User{ID: 9831, Status: service.StatusActive, Concurrency: 10, Balance: 100},
	}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	h.Messages(c)

	require.True(t, upstream.primaryPromptTooLonged, "primary Antigravity attempt must trigger PromptTooLongError fallback")
	require.GreaterOrEqual(t, upstream.fallbackCalls, 1, "fallback group attempt must execute")

	// Verify the fresh probe queried the FALLBACK group's Antigravity bucket (9802), not just primary (9801).
	schedCache.mu.Lock()
	queried := append([]service.SchedulerBucket(nil), schedCache.queried...)
	schedCache.mu.Unlock()
	queriedFallbackAG := false
	for _, b := range queried {
		if b.GroupID == fallbackGroupID && b.Platform == service.PlatformAntigravity {
			queriedFallbackAG = true
			break
		}
	}
	require.True(t, queriedFallbackAG, "fallback group switch must bind lazy single-account probe to fallback group %d, queried buckets: %+v", fallbackGroupID, queried)

	// Verify explicit SingleAccountRetry flag still takes precedence over a fresh group probe.
	explicitCtx := service.WithSingleAccountRetry(context.Background(), false, true)
	explicitCtx = gwSvc.WithSingleAntigravityAccountGroupProbe(explicitCtx, &fallbackGroupID)
	val, ok := service.SingleAccountRetryFromContext(explicitCtx)
	require.True(t, ok)
	require.False(t, val, "explicit SingleAccountRetry=false must retain precedence over fresh probe")
}
