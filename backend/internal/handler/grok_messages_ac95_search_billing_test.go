package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// The two completed calls recur in the terminal output. Client-executed and
// failed calls are included in the same terminal so both output modes must
// make the billing decision from the upstream metadata.
const grokMessagesAC95SearchSSE = `data: {"type":"response.created","response":{"id":"resp_ac95_search","model":"grok-4.5","status":"in_progress"}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"x_search_call","id":"item-a","call_id":"search-a","status":"completed"}}

event: response.output_item.done
data: {"output_index":1,"item":{"type":"web_search_call","status":"completed"}}

data: {"type":"response.completed","response":{"id":"resp_ac95_search","model":"grok-4.5","status":"completed","output":[{"type":"x_search_call","id":"item-a-renamed","call_id":"search-a","status":"completed"},{"type":"web_search_call","id":"item-b","status":"completed"},{"type":"x_search_call","id":"client-search","execution":"client","status":"completed"},{"type":"web_search_call","id":"failed-search","status":"failed"},{"type":"message","id":"msg-ac95","role":"assistant","content":[{"type":"output_text","text":"search complete"}]}],"usage":{"input_tokens":1000,"output_tokens":100}}}

`

type grokAC95SearchAccountRepo struct {
	openAIWSSilentRetryAccountRepoStub
	cooled []int64
}

func (r *grokAC95SearchAccountRepo) SetTempUnschedulable(_ context.Context, accountID int64, _ time.Time, _ string) error {
	r.cooled = append(r.cooled, accountID)
	return nil
}

func TestGrokMessagesAC95NativeSearchBillsOnceAfterFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			const firstID, secondID = 7851, 7852
			price := decimal.NewFromInt(10)
			group := &service.Group{ID: 7850, Platform: service.PlatformGrok, Status: service.StatusActive,
				AllowMessagesDispatch: true, RateMultiplier: 2.5, SearchPricePer1K: &price}
			user := &service.User{ID: 7853, Balance: 10, Status: service.StatusActive}
			key := &service.APIKey{ID: 7854, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			accounts := make([]service.Account, 0, 2)
			for priority, id := range []int64{firstID, secondID} {
				accounts = append(accounts, service.Account{
					ID: id, GroupIDs: []int64{group.ID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials: map[string]any{"api_key": "fixture-token", "base_url": "https://ac95-search.invalid"},
				})
			}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				firstID:  {{status: http.StatusServiceUnavailable, body: `{"error":{"message":"fixture unavailable"}}`}},
				secondID: {{body: grokMessagesAC95SearchSSE}},
			})
			billing := service.NewBillingCacheService(nil, snapshotBalanceUserRepo{}, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			usageRepo := &streamBillingUsageLogRepo{}
			billingRepo := newStreamBillingRepo()
			accountRepo := &grokAC95SearchAccountRepo{openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{accounts: accounts}}
			svc := service.NewOpenAIGatewayService(
				accountRepo, usageRepo, billingRepo, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			acquire := func(context.Context, int64, int, string) (bool, error) { return true, nil }
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{acquireUserSlotFn: acquire, acquireAccountSlotFn: acquire})
			h := NewOpenAIGatewayHandler(svc, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
			r := gin.New()
			r.POST("/v1/messages", func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
				h.Messages(c)
			})
			rec := httptest.NewRecorder()
			body := fmt.Sprintf(`{"model":"grok-4.5","max_tokens":128,"stream":%t,"messages":[{"role":"user","content":"Look up a fixture"}]}`, stream)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			core, errors := observer.New(zap.ErrorLevel)
			r.ServeHTTP(rec, req.WithContext(logger.IntoContext(req.Context(), zap.New(core))))
			for _, entry := range errors.All() {
				t.Log(entry.Message, entry.ContextMap())
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			if stream {
				require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
			} else {
				require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
				require.Contains(t, rec.Body.String(), "search complete")
			}
			require.Len(t, upstream.requests, 2)
			require.Equal(t, int64(firstID), upstream.requests[0].accountID)
			require.Equal(t, int64(secondID), upstream.requests[1].accountID)
			require.Equal(t, "/v1/responses", upstream.requests[1].path)
			require.Equal(t, []int64{firstID}, accountRepo.cooled)

			logs := usageRepo.snapshot()
			require.Len(t, logs, 1)
			log := logs[0]
			require.EqualValues(t, secondID, log.AccountID)
			require.Equal(t, 1000, log.InputTokens)
			require.Equal(t, 100, log.OutputTokens)
			require.Equal(t, 2.5, log.RateMultiplier)
			require.Equal(t, map[string]any{
				"count": 2, "price_per_1k": "10", "configured": true,
				"list_usd": "0.02", "charge_usd": "0.05000000", "standalone": false,
			}, log.SalesPricingSnapshot["grok_search"])
			require.InDelta(t, 0.0226, log.TotalCost, 1e-10)
			require.InDelta(t, 0.0565, log.ActualCost, 1e-10)
			applied, calls := billingRepo.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, applied, 1)
			require.Equal(t, log.RequestID, applied[0].RequestID)
			require.Equal(t, log.AccountID, applied[0].AccountID)
			require.Equal(t, log.ActualCost, applied[0].BalanceCost)
		})
	}
}
