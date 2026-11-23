package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type ac135AccessStateAccountRepo struct {
	*openAIWSSilentRetryAccountRepoStub
	mu       sync.Mutex
	errorIDs []int64
	messages []string
}

func (r *ac135AccessStateAccountRepo) SetError(_ context.Context, id int64, msg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errorIDs = append(r.errorIDs, id)
	r.messages = append(r.messages, msg)
	return nil
}

// TestOpenAIResponses_AC135StructuredAccessStateHandlerFailover verifies V06-T51 / AC135
// end-to-end through OpenAIGatewayHandler.Responses: structured access-state codes in
// HTTP 400 or buffered 200 SSE response.failed disable the primary account and switch to
// the backup without leaking upstream free text, while free-text or echoed-input mentions
// neither disable the account nor trigger failover.
func TestOpenAIResponses_AC135StructuredAccessStateHandlerFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID   = int64(13511)
		secondaryID = int64(13512)
		secret      = "fixture-private-access-detail"
		okResp      = `{"id":"resp_ac135_ok","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16}}`
	)

	for _, tc := range []struct {
		name         string
		status       int
		primaryBody  string
		wantSwitch   bool
		wantDisabled bool
	}{
		{
			name:         "http_structured_access_failover",
			status:       http.StatusBadRequest,
			primaryBody:  `{"error":{"code":"workspace_suspended","message":"` + secret + `"}}`,
			wantSwitch:   true,
			wantDisabled: true,
		},
		{
			name:         "buffered_sse_structured_access_failover",
			status:       http.StatusOK,
			primaryBody:  "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_bad\",\"status\":\"failed\",\"error\":{\"code\":\"organization_disabled\",\"message\":\"" + secret + "\"}}}\n\n",
			wantSwitch:   true,
			wantDisabled: true,
		},
		{
			name:         "free_text_and_echoed_input_do_not_disable_or_switch",
			status:       http.StatusBadRequest,
			primaryBody:  `{"error":{"type":"invalid_request_error","code":"unknown_parameter","message":"Unknown parameter: workspace suspended"},"echo":{"code":"workspace_suspended"}}`,
			wantSwitch:   false,
			wantDisabled: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := service.Account{
				ID: primaryID, Name: "primary-ac135", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-primary", "base_url": "https://ac135-access.invalid"},
			}
			backup := primary
			backup.ID, backup.Name, backup.Priority = secondaryID, "backup-ac135", 1
			backup.Credentials = map[string]any{"api_key": "fixture-backup", "base_url": "https://ac135-access.invalid"}

			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				primaryID:   {{status: tc.status, body: tc.primaryBody}},
				secondaryID: {{status: http.StatusOK, body: okResp}},
			})
			accountRepo := &ac135AccessStateAccountRepo{
				openAIWSSilentRetryAccountRepoStub: &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{primary, backup}},
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Gateway.MaxAccountSwitches = 1
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			rateLimit := service.NewRateLimitService(accountRepo, nil, cfg, nil, nil)
			gateway := service.NewOpenAIGatewayService(
				accountRepo, usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), rateLimit, billingCache, upstream, &service.DeferredService{},
				nil, nil, nil, nil, nil, nil, nil,
			)
			rateLimit.SetAccountRuntimeBlocker(gateway)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)

			group := &service.Group{ID: 13513, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
			user := &service.User{ID: 13514, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 13515, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":false,"input":"hello"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.Responses(c)

			if tc.wantDisabled {
				require.Equal(t, []int64{primaryID}, accountRepo.errorIDs, "structured access state must disable primary account")
				require.Equal(t, []string{"OpenAI upstream account or workspace is unavailable"}, accountRepo.messages)
			} else {
				require.Empty(t, accountRepo.errorIDs, "free-text/echoed mention must not disable primary account")
			}
			if tc.wantSwitch {
				require.Len(t, upstream.requests, 2)
				require.Equal(t, primaryID, upstream.requests[0].accountID)
				require.Equal(t, secondaryID, upstream.requests[1].accountID)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, "resp_ac135_ok", gjson.Get(rec.Body.String(), "id").String())
				require.NotContains(t, rec.Body.String(), secret)
				logs := usage.snapshot()
				require.Len(t, logs, 1)
				require.Equal(t, secondaryID, logs[0].AccountID)
				require.Equal(t, 12, logs[0].InputTokens)
				require.Equal(t, 4, logs[0].OutputTokens)
			} else {
				require.Len(t, upstream.requests, 1)
				require.Equal(t, primaryID, upstream.requests[0].accountID)
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Empty(t, usage.snapshot())
			}
		})
	}
}
