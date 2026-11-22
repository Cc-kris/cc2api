package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIAlphaSearchDispatchAndBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const origin = "https://alpha-search-fixture.invalid"
	const request = `{"model":"gpt-5.1","store":false,"prompt_cache_key":"unused","commands":{"search_query":[{"q":"fixture query"}]},"opaque":9007199254740993}`
	for _, tc := range []struct {
		name, groupPlatform                 string
		firstStatus, lastStatus, wantStatus int
		wantCalls                           []int64
	}{
		{name: "unsupported endpoint switches and bills only success", groupPlatform: service.PlatformOpenAI, firstStatus: 405, lastStatus: 200, wantStatus: 200, wantCalls: []int64{3, 4}},
		{name: "terminal error is never billed", groupPlatform: service.PlatformOpenAI, firstStatus: 400, wantStatus: 400, wantCalls: []int64{3}},
		{name: "non OpenAI group never dispatches", groupPlatform: service.PlatformGrok, wantStatus: 404},
		{name: "invalid success JSON fails without billing", groupPlatform: service.PlatformOpenAI, firstStatus: 200, lastStatus: 200, wantStatus: 502, wantCalls: []int64{3, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &service.Group{ID: 901, Platform: tc.groupPlatform, Status: service.StatusActive, RateMultiplier: 2}
			user := &service.User{ID: 903, Status: service.StatusActive, Balance: 10}
			accounts := &openAIWSSilentRetryAccountRepoStub{}
			for _, id := range []int64{1, 2, 3, 4} {
				account := service.Account{
					ID: id, Priority: int(id), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{group.ID},
					Credentials: map[string]any{"base_url": origin, "api_key": "fixture-" + strconv.FormatInt(id, 10)},
				}
				if id == 1 {
					account.Credentials["openai_capabilities"] = []string{"embeddings"}
				}
				if id == 2 {
					account.GroupIDs = []int64{902}
				}
				accounts.accounts = append(accounts.accounts, account)
			}
			var dispatched []int64
			upstream := ac57VideoUpstream(func(req *http.Request, proxy string, accountID int64, _ int) (*http.Response, error) {
				dispatched = append(dispatched, accountID)
				require.Empty(t, proxy)
				require.Equal(t, origin+EndpointAlphaSearch, req.URL.String())
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "Bearer fixture-"+strconv.FormatInt(accountID, 10), req.Header.Get("Authorization"))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.NoError(t, req.Body.Close())
				require.False(t, gjson.GetBytes(body, "store").Exists())
				require.False(t, gjson.GetBytes(body, "prompt_cache_key").Exists())
				require.Equal(t, "9007199254740993", gjson.GetBytes(body, "opaque").Raw)
				require.Equal(t, "fixture query", gjson.GetBytes(body, "commands.search_query.0.q").String())
				status := tc.firstStatus
				if accountID == 4 {
					status = tc.lastStatus
				}
				payload := `{"error":{"message":"fixture request failed"}}`
				if status == 200 {
					payload = `{"results":[]}`
					if tc.wantStatus != 200 {
						payload = `unexpected non-JSON success`
					}
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"alpha-search-fixture"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
			})
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(billing.Stop)
			usage, ledger := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			gateway := service.NewOpenAIGatewayService(accounts, usage, ledger, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
			router := gin.New()
			router.Use(InboundEndpointMiddleware(), func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 904, UserID: user.ID, GroupID: &group.ID, Group: group, User: user, Status: service.StatusActive})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID})
			})
			router.POST("/alpha/search", h.AlphaSearch)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alpha/search", strings.NewReader(request)))
			require.Equal(t, tc.wantCalls, dispatched, rec.Body.String())
			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
			rows := usage.snapshot()
			charges, applies := ledger.snapshot()
			if tc.wantStatus != 200 {
				require.Empty(t, rows)
				require.Zero(t, applies)
				return
			}
			require.JSONEq(t, `{"results":[]}`, rec.Body.String())
			require.Len(t, rows, 1)
			require.Equal(t, int64(4), rows[0].AccountID)
			require.Zero(t, rows[0].InputTokens)
			require.Zero(t, rows[0].OutputTokens)
			require.Equal(t, "per_request", *rows[0].BillingMode)
			require.InDelta(t, 0.02, rows[0].ActualCost, 1e-10)
			require.Equal(t, 1, applies)
			require.Len(t, charges, 1)
			require.Equal(t, rows[0].AccountID, charges[0].AccountID)
			require.InDelta(t, 0.02, charges[0].BalanceCost, 1e-10)
		})
	}
}
