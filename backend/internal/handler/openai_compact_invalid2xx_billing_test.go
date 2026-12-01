package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// compactInvalid2xxFakeUsageUpstream returns a buffered, non-JSON 2xx on the bad
// account. That body carries usage-shaped text which must never be billed. Every
// other account is delegated to the shared openAINonStreamInvalid2xxUpstream fixture.
type compactInvalid2xxFakeUsageUpstream struct {
	openAINonStreamInvalid2xxUpstream
}

const compactInvalid2xxFakeUsageBody = nonStreamInvalid2xxRawMarker + ` {"usage":{"input_tokens":99,"output_tokens":99}}`

func (u *compactInvalid2xxFakeUsageUpstream) Do(req *http.Request, proxy string, accountID int64, conc int) (*http.Response, error) {
	if accountID != u.badAccount {
		return u.openAINonStreamInvalid2xxUpstream.Do(req, proxy, accountID, conc)
	}
	u.mu.Lock()
	u.accountIDs = append(u.accountIDs, accountID)
	u.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/plain"}, "X-Request-Id": []string{"req-invalid-2xx"}},
		Body:       io.NopCloser(strings.NewReader(compactInvalid2xxFakeUsageBody)),
	}, nil
}

// runOpenAICompactInvalid2xxCase mirrors runOpenAINonStreamInvalid2xxCase on the
// Responses compact route and captures usage rows in streamBillingUsageLogRepo.
func runOpenAICompactInvalid2xxCase(t *testing.T, accounts []service.Account, upstream service.HTTPUpstream) (*httptest.ResponseRecorder, *streamBillingUsageLogRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	group := &service.Group{ID: 4406, Platform: service.PlatformOpenAI, Status: service.StatusActive}
	usage := &streamBillingUsageLogRepo{}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts},
		usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(
		gatewaySvc,
		service.NewConcurrencyService(nil),
		billingCacheSvc,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, cfg,
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses/compact", strings.NewReader(`{"model":"gpt-5.6-sol","input":"hello"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 1806, GroupID: &group.ID,
		User:  &service.User{ID: 1706, Status: service.StatusActive},
		Group: group,
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1706, Concurrency: 0})

	h.Responses(c)
	return rec, usage
}

// Buffered invalid 2xx on the first compact account fails over. The second
// account's completion is the only successful usage row, and the failed
// attempt's usage-shaped text is never billed.
func TestOpenAICompactInvalid2xxFailoverPersistsOneSuccessfulUsage(t *testing.T) {
	accounts := []service.Account{nonStreamInvalid2xxAccount(9001, 1), nonStreamInvalid2xxAccount(9002, 2)}
	upstream := &compactInvalid2xxFakeUsageUpstream{openAINonStreamInvalid2xxUpstream{badAccount: 9001}}

	rec, usage := runOpenAICompactInvalid2xxCase(t, accounts, upstream)

	require.Equal(t, []int64{9001, 9002}, upstream.calls(), "exactly one failover attempt after the invalid 2xx")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "resp_ok", gjson.GetBytes(rec.Body.Bytes(), "id").String())
	require.NotContains(t, rec.Body.String(), nonStreamInvalid2xxRawMarker)
	require.NotContains(t, rec.Body.String(), "input_tokens\":99")

	logs := usage.snapshot()
	require.Len(t, logs, 1, "exactly one successful usage row")
	require.Equal(t, int64(9002), logs[0].AccountID)
	require.Equal(t, 1, logs[0].InputTokens)
	require.Equal(t, 1, logs[0].OutputTokens)
}

// With no alternate account, the invalid 2xx ends as a normalized 502 and no
// usage row is written for the failed attempt.
func TestOpenAICompactInvalid2xxSingleAccountWritesNoUsage(t *testing.T) {
	accounts := []service.Account{nonStreamInvalid2xxAccount(9001, 1)}
	upstream := &compactInvalid2xxFakeUsageUpstream{openAINonStreamInvalid2xxUpstream{badAccount: 9001}}

	rec, usage := runOpenAICompactInvalid2xxCase(t, accounts, upstream)

	require.Equal(t, []int64{9001}, upstream.calls())
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "upstream_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	require.NotContains(t, rec.Body.String(), nonStreamInvalid2xxRawMarker)
	require.Empty(t, usage.snapshot())
}
