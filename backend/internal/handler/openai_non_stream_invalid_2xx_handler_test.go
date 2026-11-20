package handler

import (
	"io"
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

const nonStreamInvalid2xxRawMarker = "raw-upstream-plain-text-marker"

// openAINonStreamInvalid2xxUpstream answers the first account with a non-JSON,
// non-SSE 2xx text/plain body and every other account with a completed JSON.
type openAINonStreamInvalid2xxUpstream struct {
	service.HTTPUpstream
	mu         sync.Mutex
	accountIDs []int64
	badAccount int64
}

func (u *openAINonStreamInvalid2xxUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.accountIDs = append(u.accountIDs, accountID)
	u.mu.Unlock()
	if accountID == u.badAccount {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/plain"}, "X-Request-Id": []string{"req-invalid-2xx"}},
			Body:       io.NopCloser(strings.NewReader(nonStreamInvalid2xxRawMarker)),
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			`{"id":"resp_ok","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
	}, nil
}

func (u *openAINonStreamInvalid2xxUpstream) calls() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accountIDs...)
}

func runOpenAINonStreamInvalid2xxCase(t *testing.T, accounts []service.Account, upstream *openAINonStreamInvalid2xxUpstream) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	group := &service.Group{ID: 4405, Platform: service.PlatformOpenAI, Status: service.StatusActive}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts},
		nil, nil, nil, nil, nil, nil, cfg, nil, nil,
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
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", strings.NewReader(`{"model":"gpt-5.6-sol","input":"hello"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 1805, GroupID: &group.ID,
		User:  &service.User{ID: 1705, Status: service.StatusActive},
		Group: group,
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1705, Concurrency: 0})

	h.Responses(c)
	return rec
}

func nonStreamInvalid2xxAccount(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "acct", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.example.test"},
	}
}

// Ordinary non-stream: an invalid 2xx on the first account fails over to the
// next account, which returns a valid completion. The raw body must not leak.
func TestOpenAINonStreamInvalid2xxFailsOverToNextAccount(t *testing.T) {
	accounts := []service.Account{nonStreamInvalid2xxAccount(9001, 1), nonStreamInvalid2xxAccount(9002, 2)}
	upstream := &openAINonStreamInvalid2xxUpstream{badAccount: 9001}

	rec := runOpenAINonStreamInvalid2xxCase(t, accounts, upstream)

	require.Equal(t, []int64{9001, 9002}, upstream.calls())
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "resp_ok", gjson.GetBytes(rec.Body.Bytes(), "id").String())
	require.NotContains(t, rec.Body.String(), nonStreamInvalid2xxRawMarker)
}

// Ordinary non-stream: with no alternate account, the invalid 2xx ends as a
// normalized 502 upstream_error. The raw body must not reach the client.
func TestOpenAINonStreamInvalid2xxSingleAccountNormalizedBadGateway(t *testing.T) {
	accounts := []service.Account{nonStreamInvalid2xxAccount(9001, 1)}
	upstream := &openAINonStreamInvalid2xxUpstream{badAccount: 9001}

	rec := runOpenAINonStreamInvalid2xxCase(t, accounts, upstream)

	require.Equal(t, []int64{9001}, upstream.calls())
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "upstream_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	require.NotContains(t, rec.Body.String(), nonStreamInvalid2xxRawMarker)
}
