package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIChatCompletions_V14_RawSSEFramingFaultInjection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		accountID  = int64(14131)
		deltaChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`
		stopChunk  = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
		usageChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}`
	)

	runRawChatHandler := func(t *testing.T, cfg *config.Config, step streamBillingUpstreamStep) (*gin.Context, *httptest.ResponseRecorder, *streamBillingUpstream) {
		t.Helper()
		if cfg == nil {
			cfg = &config.Config{RunMode: config.RunModeSimple}
		} else {
			cfg.RunMode = config.RunModeSimple
		}
		cfg.Gateway.MaxAccountSwitches = 0

		account := service.Account{
			ID:          accountID,
			Name:        "raw-chat-handler-v14",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "sk-handler-v14",
				"base_url": "https://raw-chat-v14.invalid/v1",
			},
			Extra: map[string]any{
				openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions),
			},
		}
		upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
			accountID: {step},
		})
		billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billingCache.Stop)
		usageRepo, billingRepo := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
		concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		})
		gateway := service.NewOpenAIGatewayService(
			&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
			usageRepo, billingRepo,
			nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), nil, billingCache,
			upstream, &service.DeferredService{},
			nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)

		group := &service.Group{ID: 14132, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
		user := &service.User{ID: 14133, Status: service.StatusActive, Concurrency: 1, Balance: 10}
		key := &service.APIKey{ID: 14134, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

		h.ChatCompletions(c)
		return c, rec, upstream
	}

	assertSSEErrorFrame := func(t *testing.T, wire string, wantCode string) {
		t.Helper()
		require.Equal(t, 1, strings.Count(wire, "event: error\n"), "expected exactly one SSE error frame: %q", wire)
		idx := strings.LastIndex(wire, "event: error\n")
		require.GreaterOrEqual(t, idx, 0)
		tail := strings.TrimSuffix(wire[idx:], "\n\n")
		lines := strings.Split(tail, "\n")
		require.Len(t, lines, 2)
		require.Equal(t, "event: error", lines[0])
		payload, ok := strings.CutPrefix(lines[1], "data: ")
		require.True(t, ok)
		require.True(t, gjson.Valid(payload), "invalid error JSON payload: %q", payload)
		require.Equal(t, "upstream_error", gjson.Get(payload, "error.type").String())
		require.Equal(t, wantCode, gjson.Get(payload, "error.code").String())
		require.NotEmpty(t, gjson.Get(payload, "error.message").String())
	}

	t.Run("stop_noblank_unexpected_eof_and_clean_eof", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			body     string
			readErr  error
			wantCode string
		}{
			{
				name:     "unexpected_eof",
				body:     deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]",
				readErr:  io.ErrUnexpectedEOF,
				wantCode: service.OpenAIUpstreamStreamReadErrorCode,
			},
			{
				name:     "clean_eof_missing_blank_line",
				body:     deltaChunk + "\n\n" + stopChunk + "\n\ndata: [DONE]",
				readErr:  nil,
				wantCode: service.OpenAIUpstreamStreamTruncatedCode,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, rec, upstream := runRawChatHandler(t, nil, streamBillingUpstreamStep{
					body:    tc.body,
					readErr: tc.readErr,
				})
				require.Len(t, upstream.requests, 1)
				require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
				require.Equal(t, http.StatusOK, rec.Code)
				require.True(t, rec.Flushed)

				wire := rec.Body.String()
				require.Contains(t, wire, `"content":"hello"`)
				require.Contains(t, wire, `"finish_reason":"stop"`)
				require.NotContains(t, wire, "[DONE]", "unclosed [DONE] must never be flushed to client")
				assertSSEErrorFrame(t, wire, tc.wantCode)

				opsErr, hasOps := service.GetOpsStreamError(c)
				require.True(t, hasOps)
				require.True(t, opsErr.CountTowardsSLA)
				require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
				require.Equal(t, tc.wantCode, opsErr.Code)
			})
		}
	})

	t.Run("over_lines_emits_only_valid_first_event_and_error_frame", func(t *testing.T) {
		var oversized strings.Builder
		oversized.WriteString(deltaChunk)
		oversized.WriteString("\n\n")
		for i := 0; i < 200; i++ {
			if i == 0 {
				fmt.Fprintf(&oversized, "data: z%d\n", i)
			} else {
				fmt.Fprintf(&oversized, "z%d\n", i)
			}
		}
		oversized.WriteString("\n")

		cfg := &config.Config{
			Gateway: config.GatewayConfig{
				SSEEventMaxLines: 50,
			},
		}
		c, rec, upstream := runRawChatHandler(t, cfg, streamBillingUpstreamStep{
			body: oversized.String(),
		})
		require.Len(t, upstream.requests, 1)
		require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
		require.Equal(t, http.StatusOK, rec.Code)
		require.True(t, rec.Flushed)

		wire := rec.Body.String()
		require.True(t, strings.HasPrefix(wire, deltaChunk+"\n\nevent: error\n"), "wire must contain only valid delta + error frame, got: %q", wire)
		for i := 0; i < 60; i++ {
			require.NotContains(t, wire, fmt.Sprintf("z%d", i))
		}
		require.NotContains(t, wire, "[DONE]")
		assertSSEErrorFrame(t, wire, service.OpenAIUpstreamStreamReadErrorCode)

		opsErr, hasOps := service.GetOpsStreamError(c)
		require.True(t, hasOps)
		require.True(t, opsErr.CountTowardsSLA)
		require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
		require.Equal(t, service.OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
	})

	t.Run("trunc_sse_after_finish_reason_stop_surfaces_read_error", func(t *testing.T) {
		c, rec, upstream := runRawChatHandler(t, nil, streamBillingUpstreamStep{
			body:    deltaChunk + "\n\n" + stopChunk + "\n\n",
			readErr: io.ErrUnexpectedEOF,
		})
		require.Len(t, upstream.requests, 1)
		require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
		require.Equal(t, http.StatusOK, rec.Code)

		wire := rec.Body.String()
		require.Contains(t, wire, `"content":"hello"`)
		require.Contains(t, wire, `"finish_reason":"stop"`)
		require.NotContains(t, wire, "[DONE]")
		assertSSEErrorFrame(t, wire, service.OpenAIUpstreamStreamReadErrorCode)

		opsErr, hasOps := service.GetOpsStreamError(c)
		require.True(t, hasOps)
		require.True(t, opsErr.CountTowardsSLA)
		require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
		require.Equal(t, service.OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
	})

	t.Run("healthy_blank_line_closed_sse_succeeds", func(t *testing.T) {
		c, rec, upstream := runRawChatHandler(t, nil, streamBillingUpstreamStep{
			body: deltaChunk + "\n\n" + stopChunk + "\n\n" + usageChunk + "\n\ndata: [DONE]\n\n",
		})
		require.Len(t, upstream.requests, 1)
		require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
		require.Equal(t, http.StatusOK, rec.Code)

		wire := rec.Body.String()
		require.Contains(t, wire, `"content":"hello"`)
		require.Contains(t, wire, `"finish_reason":"stop"`)
		require.Contains(t, wire, "data: [DONE]\n\n")
		require.NotContains(t, wire, "event: error")

		_, hasOps := service.GetOpsStreamError(c)
		require.False(t, hasOps)
	})

	t.Run("mid_stream_read_error_bills_observed_usage_once_and_skips_zero_usage", func(t *testing.T) {
		const observedUsageChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`
		const emptyUsageChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{}}`

		for _, tc := range []struct {
			name             string
			body             string
			readErr          error
			cancelClientCtx  bool
			cancelOnBodyClose bool
			wantErrorFrame   bool
			wantOps502       bool
			wantBill         bool
		}{
			{
				name:           "with_observed_usage_bills_once",
				body:           deltaChunk + "\n\n" + observedUsageChunk + "\n\n",
				readErr:        io.ErrUnexpectedEOF,
				wantErrorFrame: true,
				wantOps502:     true,
				wantBill:       true,
			},
			{
				name:           "trailing_empty_usage_preserves_observed_usage_for_non_grok",
				body:           deltaChunk + "\n\n" + observedUsageChunk + "\n\n" + emptyUsageChunk + "\n\n",
				readErr:        io.ErrUnexpectedEOF,
				wantErrorFrame: true,
				wantOps502:     true,
				wantBill:       true,
			},
			{
				name:           "live_client_upstream_context_canceled_writes_error_and_bills_once",
				body:           deltaChunk + "\n\n" + observedUsageChunk + "\n\n",
				readErr:        context.Canceled,
				wantErrorFrame: true,
				wantOps502:     true,
				wantBill:       true,
			},
			{
				name:            "canceled_client_context_suppresses_error_and_ops_502",
				body:            deltaChunk + "\n\n" + observedUsageChunk + "\n\n",
				readErr:         context.Canceled,
				cancelClientCtx: true,
				wantErrorFrame:  false,
				wantOps502:      false,
				wantBill:        true,
			},
			{
				name:              "post_service_close_client_cancel_with_usage_bills_once",
				body:              deltaChunk + "\n\n" + observedUsageChunk + "\n\n",
				readErr:           io.ErrUnexpectedEOF,
				cancelOnBodyClose: true,
				wantErrorFrame:    false,
				wantOps502:        true,
				wantBill:          true,
			},
			{
				name:              "post_service_close_client_cancel_without_usage_skips_billing",
				body:              deltaChunk + "\n\n",
				readErr:           io.ErrUnexpectedEOF,
				cancelOnBodyClose: true,
				wantErrorFrame:    false,
				wantOps502:        true,
				wantBill:          false,
			},
			{
				name:           "without_usage_skips_billing",
				body:           deltaChunk + "\n\n",
				readErr:        io.ErrUnexpectedEOF,
				wantErrorFrame: true,
				wantOps502:     true,
				wantBill:       false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Default.RateMultiplier = 1
				cfg.Gateway.MaxAccountSwitches = 0

				account := service.Account{
					ID:          accountID,
					Name:        "raw-chat-handler-v14-bill",
					Platform:    service.PlatformOpenAI,
					Type:        service.AccountTypeAPIKey,
					Status:      service.StatusActive,
					Schedulable: true,
					Concurrency: 1,
					Credentials: map[string]any{
						"api_key":  "sk-handler-v14",
						"base_url": "https://raw-chat-v14.invalid/v1",
					},
					Extra: map[string]any{
						openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions),
					},
				}
				reqCtx, cancelReq := context.WithCancel(t.Context())
				defer cancelReq()
				var upstream service.HTTPUpstream
				var upstreamCalls int
				if tc.cancelClientCtx || tc.cancelOnBodyClose {
					hookUpstream := &v14CancelAfterBodyUpstream{
						body:     tc.body,
						readErr:  tc.readErr,
						callHook: func() { upstreamCalls++ },
					}
					if tc.cancelClientCtx {
						hookUpstream.onEnd = cancelReq
					}
					if tc.cancelOnBodyClose {
						hookUpstream.onClose = cancelReq
					}
					upstream = hookUpstream
				} else {
					billingUpstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
						accountID: {{body: tc.body, readErr: tc.readErr}},
					})
					upstream = billingUpstream
					defer func() {
						require.Len(t, billingUpstream.requests, 1)
					}()
				}
				billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
				t.Cleanup(billingCache.Stop)
				usageRepo, billingRepo := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
				concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
					acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				})
				gateway := service.NewOpenAIGatewayService(
					&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
					usageRepo, billingRepo,
					nil, nil, nil, nil, cfg, nil, concurrency,
					service.NewBillingService(cfg, nil), nil, billingCache,
					upstream, &service.DeferredService{},
					nil, nil, nil, nil, nil, nil, nil,
				)
				h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)

				group := &service.Group{ID: 14135, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
				user := &service.User{ID: 14136, Status: service.StatusActive, Concurrency: 1, Balance: 10}
				key := &service.APIKey{ID: 14137, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequestWithContext(
					reqCtx,
					http.MethodPost,
					"/v1/chat/completions",
					strings.NewReader(`{"model":"gpt-5.4","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
				)
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

				h.ChatCompletions(c)

				if tc.cancelClientCtx || tc.cancelOnBodyClose {
					require.Equal(t, 1, upstreamCalls)
				}
				require.Equal(t, http.StatusOK, rec.Code)
				wire := rec.Body.String()
				require.Contains(t, wire, `"content":"hello"`)
				require.NotContains(t, wire, "[DONE]")
				if tc.wantErrorFrame {
					assertSSEErrorFrame(t, wire, service.OpenAIUpstreamStreamReadErrorCode)
				} else {
					require.NotContains(t, wire, "event: error")
				}

				opsErr, hasOps := service.GetOpsStreamError(c)
				require.Equal(t, tc.wantOps502, hasOps)
				if tc.wantOps502 {
					require.True(t, opsErr.CountTowardsSLA)
					require.Equal(t, http.StatusBadGateway, opsErr.IntendedStatus)
					require.Equal(t, service.OpenAIUpstreamStreamReadErrorCode, opsErr.Code)
				}

				charges, billCalls := billingRepo.snapshot()
				logs := usageRepo.snapshot()
				if !tc.wantBill {
					require.Empty(t, charges)
					require.Zero(t, billCalls)
					require.Empty(t, logs)
					return
				}
				require.Equal(t, 1, billCalls, "observed usage must be billed exactly once")
				require.Len(t, charges, 1)
				require.Equal(t, 12, charges[0].InputTokens)
				require.Equal(t, 7, charges[0].OutputTokens)
				require.Len(t, logs, 1)
				require.Equal(t, 12, logs[0].InputTokens)
				require.Equal(t, 7, logs[0].OutputTokens)
			})
		}
	})

	t.Run("grok_oauth_raw_fallback_post_service_close_client_cancel", func(t *testing.T) {
		const (
			grokModel      = "grok-4.7"
			grokDeltaChunk = `data: {"id":"chatcmpl-grok-1","object":"chat.completion.chunk","model":"grok-4.7","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`
			grokUsageChunk = `data: {"id":"chatcmpl-grok-1","object":"chat.completion.chunk","model":"grok-4.7","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`
		)
		for _, tc := range []struct {
			name     string
			body     string
			wantBill bool
		}{
			{
				name:     "with_observed_usage",
				body:     grokDeltaChunk + "\n\n" + grokUsageChunk + "\n\n",
				wantBill: true,
			},
			{
				name:     "without_observed_usage",
				body:     grokDeltaChunk + "\n\n",
				wantBill: false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Default.RateMultiplier = 1
				cfg.Gateway.MaxAccountSwitches = 1

				group := &service.Group{
					ID:             14140,
					Hydrated:       true,
					Platform:       service.PlatformGrok,
					Status:         service.StatusActive,
					RateMultiplier: 1,
				}
				accounts := []service.Account{
					{
						ID:          14141,
						Name:        "grok-oauth-raw-primary-v14",
						GroupIDs:    []int64{group.ID},
						Platform:    service.PlatformGrok,
						Type:        service.AccountTypeOAuth,
						Status:      service.StatusActive,
						Schedulable: true,
						Priority:    0,
						Concurrency: 1,
						Credentials: map[string]any{
							"access_token":  "fixture-grok-primary",
							"refresh_token": "fixture-grok-refresh",
							"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
							"base_url":      "https://grok-raw-v14.invalid/v1",
						},
					},
					{
						ID:          14142,
						Name:        "grok-oauth-raw-backup-v14",
						GroupIDs:    []int64{group.ID},
						Platform:    service.PlatformGrok,
						Type:        service.AccountTypeOAuth,
						Status:      service.StatusActive,
						Schedulable: true,
						Priority:    1,
						Concurrency: 1,
						Credentials: map[string]any{
							"access_token":  "fixture-grok-backup",
							"refresh_token": "fixture-grok-refresh-2",
							"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
							"base_url":      "https://grok-raw-v14.invalid/v1",
						},
					},
				}

				reqCtx, cancelReq := context.WithCancel(t.Context())
				defer cancelReq()

				var upstreamCalls int
				var lastReqPath string
				upstream := &v14CancelAfterBodyUpstream{
					body:    tc.body,
					readErr: io.ErrUnexpectedEOF,
					onClose: cancelReq,
					reqHook: func(req *http.Request) {
						upstreamCalls++
						lastReqPath = req.URL.Path
					},
				}

				accountRepo := &openAIWSSilentRetryAccountRepoStub{accounts: accounts}
				billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
				t.Cleanup(billingCache.Stop)
				usageRepo, billingRepo := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
				concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
					acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				})
				gateway := service.NewOpenAIGatewayService(
					accountRepo,
					usageRepo, billingRepo,
					nil, nil, nil, nil, cfg, nil, concurrency,
					service.NewBillingService(cfg, nil), nil, billingCache,
					upstream, &service.DeferredService{},
					nil, nil, nil, nil, nil, nil, nil,
				)
				gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(accountRepo, nil))
				h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)

				user := &service.User{ID: 14146, Status: service.StatusActive, Concurrency: 1, Balance: 10}
				key := &service.APIKey{ID: 14147, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequestWithContext(
					reqCtx,
					http.MethodPost,
					"/v1/chat/completions",
					strings.NewReader(`{"model":"`+grokModel+`","stream":true,"stop":"done","messages":[{"role":"user","content":"hi"}]}`),
				)
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

				h.ChatCompletions(c)

				require.Equal(t, 1, upstreamCalls, "Grok OAuth client cancel must not retry or failover")
				require.True(t, strings.HasSuffix(lastReqPath, "/chat/completions"), "expected Grok OAuth raw fallback path, got %q", lastReqPath)
				require.Equal(t, http.StatusOK, rec.Code)
				wire := rec.Body.String()
				require.Contains(t, wire, `"content":"hello"`)
				require.NotContains(t, wire, "[DONE]")
				require.NotContains(t, wire, "event: error")

				schedMetrics := gateway.SnapshotOpenAIAccountSchedulerMetrics()
				require.Zero(t, schedMetrics.RuntimeStatsAccountCount, "client cancel must not report scheduler failure or success")
				require.Zero(t, schedMetrics.AccountSwitchTotal, "client cancel must not record an account switch")

				charges, billCalls := billingRepo.snapshot()
				logs := usageRepo.snapshot()
				if !tc.wantBill {
					require.Empty(t, charges)
					require.Zero(t, billCalls)
					require.Empty(t, logs)
					return
				}
				require.Equal(t, 1, billCalls, "observed Grok OAuth usage must be billed exactly once")
				require.Len(t, charges, 1)
				require.Equal(t, 12, charges[0].InputTokens)
				require.Equal(t, 7, charges[0].OutputTokens)
				require.Len(t, logs, 1)
				require.Equal(t, int64(14141), logs[0].AccountID)
				require.Equal(t, 12, logs[0].InputTokens)
				require.Equal(t, 7, logs[0].OutputTokens)
			})
		}
	})
}

type v14CancelAfterBodyUpstream struct {
	body     string
	readErr  error
	onEnd    func()
	onClose  func()
	callHook func()
	reqHook  func(*http.Request)
}

func (u *v14CancelAfterBodyUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if u.reqHook != nil {
		u.reqHook(req)
	}
	if u.callHook != nil {
		u.callHook()
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"upstream-req"}},
		Body:       &v14CancelAfterBodyReader{reader: strings.NewReader(u.body), err: u.readErr, onEnd: u.onEnd, onClose: u.onClose},
	}, nil
}

func (u *v14CancelAfterBodyUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

type v14CancelAfterBodyReader struct {
	reader  *strings.Reader
	err     error
	onEnd   func()
	onClose func()
}

func (r *v14CancelAfterBodyReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if err == io.EOF {
		if r.onEnd != nil {
			r.onEnd()
		}
		if r.err != nil {
			return n, r.err
		}
	}
	return n, err
}

func (r *v14CancelAfterBodyReader) Close() error {
	if r.onClose != nil {
		r.onClose()
	}
	return nil
}
