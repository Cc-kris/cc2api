package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const grokT27BillingBase = "https://grok-t27-billing.invalid"

type grokT27BillingUpstream struct {
	t          *testing.T
	accountID  int64
	model      string
	responseID string
	calls      int
}

func (u *grokT27BillingUpstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls++
	require.Equal(u.t, u.accountID, id)
	require.Empty(u.t, proxy)
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, grokT27BillingBase+"/v1/responses", req.URL.String())
	require.Equal(u.t, "Bearer fixture-t27-api-key", req.Header.Get("Authorization"))
	payload, err := io.ReadAll(req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	require.Equal(u.t, u.model, gjson.GetBytes(payload, "model").String())

	response := fmt.Sprintf(`{"id":%q,"object":"response","status":"completed","model":%q,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture answer"}]}],"usage":{"input_tokens":1500,"output_tokens":250,"total_tokens":1750,"input_tokens_details":{"cached_tokens":500}}}`, u.responseID, u.model)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {u.responseID}},
		Body:       io.NopCloser(strings.NewReader(response)),
	}, nil
}

func (u *grokT27BillingUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestGrokT27ResponsesAliasRecordsCanonicalPricing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const unknownTextModel = "grok-9-fixture"
	for _, tc := range []struct {
		requested, upstream  string
		input, cache, output float64
		explicitIdentity     bool
	}{
		{"grok-latest", "grok-4.6", .002, .00025, .0015, false},
		{"grok-4.5", "grok-4.5", .002, .00015, .0015, false},
		{"grok-3-mini", "grok-3-mini", .0003, .0000375, .000125, false},
		{"grok-4.3", "grok-4.3", .00125, .0001, .000625, false},
		{"grok-4.20-reasoning", "grok-4.20-0309-reasoning", .00125, .0001, .000625, false},
		{"grok-build-latest", "grok-build-0.1", .001, .0001, .0005, false},
		{"grok-composer", "grok-composer-2.5-fast", .001, .0001, .0005, false},
		{"grok-composer-2.5-fast", "grok-composer-2.5-fast", .001, .0001, .0005, false},
		{"composer-2.5", "grok-composer-2.5-fast", .001, .0001, .0005, false},
		// An explicitly admitted unknown ID keeps its name but uses the 4.6 text rates.
		{unknownTextModel, unknownTextModel, .002, .00025, .0015, true},
	} {
		t.Run(tc.requested, func(t *testing.T) {
			group := &service.Group{ID: 62700, Hydrated: true, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1}
			account := service.Account{
				ID: 62701, GroupIDs: []int64{group.ID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true,
				Credentials: map[string]any{"api_key": "fixture-t27-api-key", "base_url": grokT27BillingBase},
			}
			if tc.explicitIdentity {
				account.Credentials["model_mapping"] = map[string]any{tc.requested: tc.requested}
			}
			upstream := &grokT27BillingUpstream{t: t, accountID: account.ID, model: tc.upstream, responseID: "resp_t27_fixture_" + tc.requested}
			usage, ledger := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Default.RateMultiplier = 1
			// The eligibility cache is a fixture; the gateway still calculates and
			// submits the real billing command in standard mode.
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(billingCache.Stop)
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}}, usage, ledger, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{"model":%q,"input":"hello"}`, tc.requested)))
			c.Request.Header.Set("Content-Type", "application/json")
			user := &service.User{ID: 62702, Balance: 10, Status: service.StatusActive}
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 62703, UserID: user.ID, User: user, GroupID: &group.ID, Group: group, Status: service.StatusActive})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID})
			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, upstream.responseID, gjson.GetBytes(rec.Body.Bytes(), "id").String())
			require.Equal(t, tc.requested, gjson.GetBytes(rec.Body.Bytes(), "model").String())
			require.Equal(t, int64(1500), gjson.GetBytes(rec.Body.Bytes(), "usage.input_tokens").Int())
			require.Equal(t, int64(500), gjson.GetBytes(rec.Body.Bytes(), "usage.input_tokens_details.cached_tokens").Int())
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			row := logs[0]
			require.Equal(t, tc.requested, row.RequestedModel)
			require.NotNil(t, row.UpstreamResponseModel)
			require.Equal(t, tc.upstream, *row.UpstreamResponseModel)
			require.NotNil(t, row.SalesPricingEffectiveModel)
			require.Equal(t, tc.upstream, *row.SalesPricingEffectiveModel)
			if tc.requested == tc.upstream {
				require.Nil(t, row.UpstreamModel)
			} else {
				require.NotNil(t, row.UpstreamModel)
				require.Equal(t, tc.upstream, *row.UpstreamModel)
			}
			require.Equal(t, 1000, row.InputTokens)
			require.Equal(t, 500, row.CacheReadTokens)
			require.Equal(t, 250, row.OutputTokens)
			require.InDelta(t, tc.input, row.InputCost, 1e-12)
			require.InDelta(t, tc.cache, row.CacheReadCost, 1e-12)
			require.InDelta(t, tc.output, row.OutputCost, 1e-12)
			require.InDelta(t, tc.input+tc.cache+tc.output, row.ActualCost, 1e-12)
			charges, calls := ledger.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, charges, 1)
			require.Equal(t, row.RequestID, charges[0].RequestID)
			require.Equal(t, account.ID, charges[0].AccountID)
			require.Equal(t, row.InputTokens, charges[0].InputTokens)
			require.Equal(t, row.CacheReadTokens, charges[0].CacheReadTokens)
			require.Equal(t, row.OutputTokens, charges[0].OutputTokens)
			require.InDelta(t, row.ActualCost, charges[0].BalanceCost, 1e-12)
		})
	}
}
