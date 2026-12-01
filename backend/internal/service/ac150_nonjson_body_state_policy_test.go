package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T66 / V06-AC150 residuals: what the gateway keeps internally, what the
// diagnostics switch exposes, and which account-state writes the unified policy
// performs for a 2xx body that is not JSON. Every assertion below is made from
// synthetic markers only; no raw upstream payload is persisted to disk and no
// network is touched (the response is an in-memory *http.Response).

const (
	ac150PolicyAnthropicRaw = "ac150 policy anthropic text/plain private-marker"
	ac150PolicyOpenAIRaw    = "ac150 policy openai text/plain private-marker"
)

func ac150PolicyResponse(raw string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": {"text/plain; charset=utf-8"},
			"X-Request-Id": {"req-ac150-policy"},
			"Retry-After":  {"25"},
		},
		Body: io.NopCloser(strings.NewReader(raw)),
	}
}

func ac150PolicyAnthropicAccount(id int64, accountType string, withRule, pool bool) *Account {
	credentials := map[string]any{}
	if withRule {
		credentials["temp_unschedulable_enabled"] = true
		credentials["temp_unschedulable_rules"] = []any{
			map[string]any{
				"error_code":       float64(http.StatusBadGateway),
				"keywords":         []any{"private-marker"},
				"duration_minutes": float64(5),
				"description":      "ac150 synthetic proxy page",
			},
		}
	}
	if pool {
		credentials["pool_mode"] = true
	}
	return &Account{
		ID: id, Name: "ac150-policy-anthropic", Platform: PlatformAnthropic,
		Type: accountType, Status: StatusActive, Schedulable: true,
		Credentials: credentials,
	}
}

// TestAC150AnthropicNonJSON2xxInternalBodyAndDiagnostics pins the Anthropic
// contract: the raw body is kept on the typed failover error (the handler may
// forward it to the client after failover is exhausted), the diagnostics switch
// only controls the ops Detail, and the client is never written on this path.
func TestAC150AnthropicNonJSON2xxInternalBodyAndDiagnostics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		passthrough bool
		logBody     bool
		maxBytes    int
		wantDetail  string
	}{
		{name: "standard diagnostics on", logBody: true, wantDetail: ac150PolicyAnthropicRaw},
		{name: "standard diagnostics off", logBody: false, wantDetail: ""},
		{name: "standard diagnostics bounded", logBody: true, maxBytes: 11, wantDetail: ac150PolicyAnthropicRaw[:11]},
		{name: "passthrough diagnostics on", passthrough: true, logBody: true, wantDetail: ac150PolicyAnthropicRaw},
		{name: "passthrough diagnostics off", passthrough: true, logBody: false, wantDetail: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			accountType := AccountTypeOAuth
			if tc.passthrough {
				accountType = AccountTypeAPIKey
			}
			repo := &ac150NonJSONAccountRepoStub{}
			svc := &GatewayService{
				cfg:              &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: tc.logBody, LogUpstreamErrorBodyMaxBytes: tc.maxBytes}},
				rateLimitService: &RateLimitService{accountRepo: repo, cfg: &config.Config{}},
			}
			account := ac150PolicyAnthropicAccount(15201, accountType, false, false)

			var err error
			if tc.passthrough {
				_, _, _, err = svc.handleNonStreamingResponseAnthropicAPIKeyPassthrough(c.Request.Context(), ac150PolicyResponse(ac150PolicyAnthropicRaw), c, account)
			} else {
				_, _, err = svc.handleNonStreamingResponse(c.Request.Context(), ac150PolicyResponse(ac150PolicyAnthropicRaw), c, account, "claude-sonnet-4-5", "claude-sonnet-4-5")
			}

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Equal(t, ac150PolicyAnthropicRaw, string(failover.ResponseBody),
				"Anthropic keeps the original body on the typed failover error")
			require.Equal(t, "text/plain; charset=utf-8", failover.ResponseHeaders.Get("Content-Type"))
			require.Equal(t, "req-ac150-policy", failover.ResponseHeaders.Get("X-Request-Id"))
			require.Equal(t, "25", failover.ResponseHeaders.Get("Retry-After"))
			require.False(t, c.Writer.Written(), "no 200 success write before failover")
			require.Empty(t, rec.Body.String())

			events, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok)
			opsEvents, ok := events.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, opsEvents, 1)
			require.Equal(t, "failover", opsEvents[0].Kind)
			require.Equal(t, http.StatusBadGateway, opsEvents[0].UpstreamStatusCode)
			require.Equal(t, "req-ac150-policy", opsEvents[0].UpstreamRequestID)
			require.Equal(t, tc.passthrough, opsEvents[0].Passthrough)
			require.Equal(t, tc.wantDetail, opsEvents[0].Detail,
				"the diagnostics switch gates the ops Detail only")
			require.Empty(t, repo.tempUnschedIDs, "no matching rule: the unified policy must not write account state")
		})
	}
}

// TestAC150OpenAINonJSON2xxInternalBodyAndDiagnostics pins the opposite
// contract for OpenAI: the raw body is deliberately dropped, the failover body
// and ops Detail are the sanitized synthetic payload, and the diagnostics
// switch cannot make the raw text reappear.
func TestAC150OpenAINonJSON2xxInternalBodyAndDiagnostics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		passthrough bool
		accountType string
		logBody     bool
	}{
		{name: "standard oauth diagnostics on", accountType: AccountTypeOAuth, logBody: true},
		{name: "standard oauth diagnostics off", accountType: AccountTypeOAuth, logBody: false},
		{name: "standard apikey diagnostics on", accountType: AccountTypeAPIKey, logBody: true},
		{name: "passthrough oauth diagnostics on", passthrough: true, accountType: AccountTypeOAuth, logBody: true},
		{name: "passthrough apikey diagnostics off", passthrough: true, accountType: AccountTypeAPIKey, logBody: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

			repo := &ac150AccountWriteSpy{}
			svc := &OpenAIGatewayService{
				cfg:              &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: tc.logBody}},
				rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
			}
			account := &Account{ID: 15210, Name: "ac150-policy-openai", Platform: PlatformOpenAI, Type: tc.accountType}

			var err error
			if tc.passthrough {
				result, passthroughErr := svc.handleNonStreamingResponsePassthrough(c.Request.Context(), ac150PolicyResponse(ac150PolicyOpenAIRaw), c, "gpt-5.4", "gpt-5.4", account)
				require.Nil(t, result)
				err = passthroughErr
			} else {
				result, standardErr := svc.handleNonStreamingResponse(c.Request.Context(), ac150PolicyResponse(ac150PolicyOpenAIRaw), c, account, "gpt-5.4", "gpt-5.4")
				require.Nil(t, result)
				err = standardErr
			}

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
			require.Equal(t, "upstream_error", gjson.GetBytes(failover.ResponseBody, "error.type").String())
			require.Equal(t, "Upstream returned an invalid non-streaming response", gjson.GetBytes(failover.ResponseBody, "error.message").String())
			require.NotContains(t, string(failover.ResponseBody), ac150PolicyOpenAIRaw)
			require.Equal(t, "req-ac150-policy", failover.ResponseHeaders.Get("X-Request-Id"))
			require.Equal(t, "25", failover.ResponseHeaders.Get("Retry-After"))

			detail := c.GetString(OpsUpstreamErrorDetailKey)
			require.NotContains(t, detail, ac150PolicyOpenAIRaw, "raw text must not reach the ops detail")
			events, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok)
			opsEvents, ok := events.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, opsEvents, 1)
			require.Equal(t, detail, opsEvents[0].Detail)
			require.NotContains(t, opsEvents[0].Detail, ac150PolicyOpenAIRaw)
			if tc.logBody {
				require.Equal(t, "Upstream returned an invalid non-streaming response", gjson.Get(opsEvents[0].Detail, "error.message").String(),
					"diagnostics on exposes only the sanitized payload")
			} else {
				require.Empty(t, opsEvents[0].Detail, "diagnostics off leaves the ops detail empty")
			}
			require.Empty(t, repo.writes, "OpenAI non-JSON 2xx must not write account state")
		})
	}
}

// TestAC150NonJSON2xxAccountStatePolicyMatrix pins the unified policy before
// failover: a matching temp-unschedulable rule writes exactly one cooldown, a
// non-matching body writes nothing, and pool mode skips local account state.
func TestAC150NonJSON2xxAccountStatePolicyMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name          string
		accountType   string
		withRule      bool
		pool          bool
		wantWrites    int
		wantRepoPicks []int64
	}{
		{name: "rule hit cools the account down", accountType: AccountTypeOAuth, withRule: true, wantWrites: 1, wantRepoPicks: []int64{15221}},
		{name: "default policy leaves account untouched", accountType: AccountTypeOAuth, withRule: false, wantWrites: 0},
		{name: "apikey rule hit cools the account down", accountType: AccountTypeAPIKey, withRule: true, wantWrites: 1, wantRepoPicks: []int64{15221}},
		{name: "pool mode skips local account state", accountType: AccountTypeAPIKey, withRule: true, pool: true, wantWrites: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			repo := &ac150NonJSONAccountRepoStub{}
			svc := &GatewayService{
				cfg:              &config.Config{},
				rateLimitService: &RateLimitService{accountRepo: repo, cfg: &config.Config{}},
			}
			account := ac150PolicyAnthropicAccount(15221, tc.accountType, tc.withRule, tc.pool)

			_, _, err := svc.handleNonStreamingResponse(c.Request.Context(), ac150PolicyResponse(ac150PolicyAnthropicRaw), c, account, "claude-sonnet-4-5", "claude-sonnet-4-5")

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Len(t, repo.tempUnschedIDs, tc.wantWrites)
			require.Equal(t, tc.wantRepoPicks, repo.tempUnschedIDs)
			if tc.wantWrites > 0 {
				require.Contains(t, repo.tempUnschedReasons[0], `"matched_keyword":"private-marker"`)
				require.Contains(t, repo.tempUnschedReasons[0], `"status_code":502`)
			}
		})
	}
}

// TestAC150NonJSON2xxSameAccountRetryMatrix pins which typed failovers are
// eligible for an in-account retry (pool mode) versus an immediate switch.
func TestAC150NonJSON2xxSameAccountRetryMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)

	openAICases := []struct {
		name        string
		accountType string
		pool        bool
		wantRetry   bool
	}{
		{name: "openai oauth never retries in-account", accountType: AccountTypeOAuth, wantRetry: false},
		{name: "openai apikey without pool never retries in-account", accountType: AccountTypeAPIKey, wantRetry: false},
		{name: "openai pool retries in-account", accountType: AccountTypeAPIKey, pool: true, wantRetry: true},
	}
	for _, tc := range openAICases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			credentials := map[string]any{}
			if tc.pool {
				credentials["pool_mode"] = true
			}
			account := &Account{ID: 15231, Platform: PlatformOpenAI, Type: tc.accountType, Credentials: credentials}
			svc := &OpenAIGatewayService{cfg: &config.Config{}}

			_, err := svc.handleNonStreamingResponse(c.Request.Context(), ac150PolicyResponse(ac150PolicyOpenAIRaw), c, account, "gpt-5.4", "gpt-5.4")

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Equal(t, tc.wantRetry, failover.RetryableOnSameAccount)
		})
	}

	for _, tc := range []struct {
		name string
		pool bool
	}{
		{name: "anthropic apikey without pool never retries in-account"},
		{name: "anthropic pool retries in-account", pool: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			svc := &GatewayService{cfg: &config.Config{}}
			account := ac150PolicyAnthropicAccount(15232, AccountTypeAPIKey, false, tc.pool)

			_, _, err := svc.handleNonStreamingResponse(c.Request.Context(), ac150PolicyResponse(ac150PolicyAnthropicRaw), c, account, "claude-sonnet-4-5", "claude-sonnet-4-5")

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Equal(t, tc.pool, failover.RetryableOnSameAccount)
		})
	}
}
