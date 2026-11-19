package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const ac102PartialTextSSE = `data: {"id":"chatcmpl-billing","choices":[{"delta":{"content":"visible text"}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-billing","choices":[{"delta":{"content":"more text"}}]}` + "\n\n"
const ac102PartialUsageSSE = `data: {"id":"chatcmpl-billing","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":300,"prompt_tokens_details":{"cached_tokens":100}}}` + "\n\n"

// Both a canceled request and a write failure with a still-live context must
// suppress the handler's fallback frame after an incomplete drain.
type ac102ClientWriter struct {
	*httptest.ResponseRecorder
	disconnect       func()
	writeFailure     bool
	gone             bool
	writesAfterGone  int
	flushesAfterGone int
}

func (w *ac102ClientWriter) Write(p []byte) (int, error) { return w.WriteString(string(p)) }

func (w *ac102ClientWriter) WriteString(s string) (int, error) {
	if w.gone {
		w.writesAfterGone++
		return 0, io.ErrClosedPipe
	}
	if w.writeFailure && strings.Contains(s, "more text") {
		w.gone = true
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.WriteString(s)
}

func (w *ac102ClientWriter) Flush() {
	if w.gone {
		w.flushesAfterGone++
		return
	}
	w.ResponseRecorder.Flush()
	if w.disconnect != nil && strings.Contains(w.Body.String(), "visible text") {
		w.gone = true
		w.disconnect()
	}
}

func TestOpenAIMessagesAC102_BillsOnlyObservedChatStreamUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		body      string
		readErr   error
		client    string
		wantError bool
		wantBill  bool
	}{
		{"online read error", ac102PartialTextSSE + ac102PartialUsageSSE, io.ErrUnexpectedEOF, "online", true, true},
		{"canceled client then read error", ac102PartialTextSSE + ac102PartialUsageSSE, io.ErrUnexpectedEOF, "cancel", true, true},
		{"failed client write then read error", ac102PartialTextSSE + ac102PartialUsageSSE, io.ErrUnexpectedEOF, "write", true, true},
		{"online parse error", ac102PartialTextSSE + ac102PartialUsageSSE + "data: not-json\n\n", nil, "online", true, true},
		{"read error without usage", ac102PartialTextSSE, io.ErrUnexpectedEOF, "online", true, false},
		{"clean EOF without DONE", ac102PartialTextSSE + ac102PartialUsageSSE, nil, "online", false, true},
		{"failed client write but complete upstream", ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n", nil, "write", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const primaryID, secondaryID int64 = 10201, 10202
			group := &service.Group{
				ID: 10203, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive,
				RateMultiplier: 1, AllowMessagesDispatch: true, FailoverOnAnyError: true,
			}
			account := func(id int64, priority int) service.Account {
				return service.Account{
					ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials: map[string]any{"api_key": "synthetic-key", "base_url": "https://upstream.example"},
					Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)},
				}
			}
			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				primaryID: {{body: tc.body, readErr: tc.readErr}},
			})
			billing, usage := newStreamBillingRepo(), &streamBillingUsageLogRepo{}
			cfg := &config.Config{}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.FailoverOnAnyError = true
			cfg.Gateway.FailoverSameAccountRetries = 1
			cfg.Gateway.MaxAccountSwitches = 2
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(billingCache.Stop)
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account(primaryID, 0), account(secondaryID, 1)}},
				usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
				nil, nil, nil, nil, nil, nil, nil,
			)
			handler := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			writer := &ac102ClientWriter{ResponseRecorder: httptest.NewRecorder(), writeFailure: tc.client == "write"}
			if tc.client == "cancel" {
				writer.disconnect = cancel
			}
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5.4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)).WithContext(ctx)
			user := &service.User{ID: 10204, Balance: 10, Concurrency: 1, Status: service.StatusActive}
			key := &service.APIKey{ID: 10205, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			handler.Messages(c)

			require.Equal(t, http.StatusOK, writer.Code)
			require.Contains(t, writer.Body.String(), "visible text")
			require.Equal(t, 1, upstream.callCount(primaryID), "no same-account replay")
			require.Zero(t, upstream.callCount(secondaryID), "no failover after output")
			ops, marked := service.GetOpsStreamError(c)
			require.Equal(t, tc.wantError, marked)
			if tc.wantError {
				require.Equal(t, "stream_usage_incomplete", ops.Code)
				require.Equal(t, http.StatusBadGateway, ops.IntendedStatus)
				require.True(t, ops.CountTowardsSLA)
			}
			if tc.client == "online" && tc.wantError {
				require.Equal(t, 1, strings.Count(writer.Body.String(), "event: error"))
			} else {
				require.NotContains(t, writer.Body.String(), "event: error")
			}
			if tc.client != "online" {
				require.True(t, writer.gone)
				require.Zero(t, writer.writesAfterGone)
				require.Zero(t, writer.flushesAfterGone)
			}
			if tc.client == "online" && !tc.wantError {
				require.Equal(t, 1, strings.Count(writer.Body.String(), "event: message_stop"))
			} else {
				require.NotContains(t, writer.Body.String(), "event: message_stop")
			}

			// The fixture uses the handler's synchronous fallback (no worker
			// pool), so a second submission cannot be hidden by a timing race.
			charges, calls := billing.snapshot()
			logs := usage.snapshot()
			if !tc.wantBill {
				require.Empty(t, charges)
				require.Zero(t, calls)
				require.Empty(t, logs)
				return
			}
			require.Equal(t, 1, calls)
			require.Len(t, charges, 1)
			require.Len(t, logs, 1)
			require.Equal(t, primaryID, logs[0].AccountID)
			require.Equal(t, 900, logs[0].InputTokens)
			require.Equal(t, 300, logs[0].OutputTokens)
			require.Equal(t, 100, logs[0].CacheReadTokens)
			require.Len(t, logs[0].UpstreamAttempts, 1)
			attempt := logs[0].UpstreamAttempts[0]
			require.Equal(t, primaryID, attempt.AccountID)
			require.True(t, attempt.Billable)
			require.EqualValues(t, 900, attempt.InputTokens)
			require.EqualValues(t, 300, attempt.OutputTokens)
			require.EqualValues(t, 100, attempt.CacheReadTokens)
			const wantCost = 900*2.5e-6 + 300*15e-6 + 100*0.25e-6
			require.InDelta(t, wantCost, logs[0].ActualCost, 1e-12)
			require.InDelta(t, wantCost, charges[0].BalanceCost, 1e-12)
		})
	}
}
