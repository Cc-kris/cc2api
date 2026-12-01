package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ac150AccountWriteSpy records every account write routed through the
// AccountRepository. Methods not overridden here panic when called, so an
// unexpected read or write path fails the test instead of passing silently.
type ac150AccountWriteSpy struct {
	AccountRepository
	writes     []string
	tempReason string
}

func (r *ac150AccountWriteSpy) record(name string) { r.writes = append(r.writes, name) }

func (r *ac150AccountWriteSpy) Update(_ context.Context, _ *Account) error {
	r.record("Update")
	return nil
}

func (r *ac150AccountWriteSpy) UpdateLastUsed(_ context.Context, _ int64) error {
	r.record("UpdateLastUsed")
	return nil
}

func (r *ac150AccountWriteSpy) SetError(_ context.Context, _ int64, _ string) error {
	r.record("SetError")
	return nil
}

func (r *ac150AccountWriteSpy) ClearError(_ context.Context, _ int64) error {
	r.record("ClearError")
	return nil
}

func (r *ac150AccountWriteSpy) SetSchedulable(_ context.Context, _ int64, _ bool) error {
	r.record("SetSchedulable")
	return nil
}

func (r *ac150AccountWriteSpy) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	r.record("SetRateLimited")
	return nil
}

func (r *ac150AccountWriteSpy) SetModelRateLimit(_ context.Context, _ int64, _ string, _ time.Time) error {
	r.record("SetModelRateLimit")
	return nil
}

func (r *ac150AccountWriteSpy) SetOverloaded(_ context.Context, _ int64, _ time.Time) error {
	r.record("SetOverloaded")
	return nil
}

func (r *ac150AccountWriteSpy) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, reason string) error {
	r.tempReason = reason
	r.record("SetTempUnschedulable")
	return nil
}

func (r *ac150AccountWriteSpy) ClearTempUnschedulable(_ context.Context, _ int64) error {
	r.record("ClearTempUnschedulable")
	return nil
}

func (r *ac150AccountWriteSpy) ClearRateLimit(_ context.Context, _ int64) error {
	r.record("ClearRateLimit")
	return nil
}

func (r *ac150AccountWriteSpy) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	r.record("UpdateExtra")
	return nil
}

func (r *ac150AccountWriteSpy) BulkUpdate(_ context.Context, _ []int64, _ AccountBulkUpdate) (int64, error) {
	r.record("BulkUpdate")
	return 0, nil
}

func (r *ac150AccountWriteSpy) ResetQuotaUsedAndClearRateLimitCooldown(_ context.Context, _ int64) error {
	r.record("ResetQuotaUsedAndClearRateLimitCooldown")
	return nil
}

// ac150AccountStateService wires the real Forward path to an in-process
// upstream, a real RateLimitService, and the write spy. Both the repo and the
// rate-limit policy are non-nil, so a missing account write cannot be an
// artifact of an unwired policy.
func ac150AccountStateService(spy *ac150AccountWriteSpy, upstream *httpUpstreamRecorder) *OpenAIGatewayService {
	cfg := &config.Config{Gateway: config.GatewayConfig{LogUpstreamErrorBody: true}}
	return &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     upstream,
		accountRepo:      spy,
		rateLimitService: NewRateLimitService(spy, nil, cfg, nil, nil),
	}
}

func TestOpenAIOAuthPassthroughNonJSON2xxAccountStateNoWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ name, body string }{
		{"text plain", ac150OAuthForwardRaw},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
			spy := &ac150AccountWriteSpy{}
			svc := ac150AccountStateService(spy, &httpUpstreamRecorder{resp: ac150OAuthForwardResponse(tc.body)})
			account := ac150OAuthForwardAccount()

			result, err := svc.Forward(context.Background(), c, account,
				[]byte(`{"model":"gpt-5.4","stream":false,"input":"AC150 account state synthetic"}`))

			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.False(t, c.Writer.Written())
			require.Empty(t, spy.writes, "non-JSON 2xx must not write account state in the repository")
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "non-JSON 2xx must not set a runtime scheduling block")
		})
	}
}

func TestAC150OpenAIPassthroughNonJSON2xxAppliesConfiguredCooldown(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, accountType string
		pool              bool
	}{
		{name: "OAuth", accountType: AccountTypeOAuth},
		{name: "API key", accountType: AccountTypeAPIKey},
		{name: "pool with explicit 502 policy", accountType: AccountTypeAPIKey, pool: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
			const raw = "ac150-cooldown-fixture sensitive-response-marker"
			upstream := &httpUpstreamRecorder{resp: ac150OAuthForwardResponse(raw)}
			spy := &ac150AccountWriteSpy{}
			svc := ac150AccountStateService(spy, upstream)
			account := ac150OAuthForwardAccount()
			account.Type = tc.accountType
			if tc.accountType == AccountTypeAPIKey {
				account.Credentials["api_key"] = "synthetic-api-key"
			}
			if tc.pool {
				account.Credentials["pool_mode"] = true
				account.Credentials["custom_error_codes_enabled"] = true
				account.Credentials["custom_error_codes"] = []any{float64(http.StatusBadGateway)}
			}
			account.Credentials["temp_unschedulable_enabled"] = true
			account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
				"error_code": float64(http.StatusBadGateway), "keywords": []any{"ac150-cooldown-fixture"}, "duration_minutes": float64(5),
			}}

			result, err := svc.Forward(t.Context(), c, account, []byte(`{"model":"gpt-5.4","stream":false,"input":"synthetic"}`))
			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Equal(t, raw, string(failover.rawNonJSONResponseBody))
			require.Equal(t, "req-ac150-oauth-forward", failover.ResponseHeaders.Get("X-Request-Id"))
			require.False(t, failover.RetryableOnSameAccount, "a cooled account should not be retried immediately")
			require.Equal(t, []string{"SetTempUnschedulable"}, spy.writes)
			require.Contains(t, spy.tempReason, "ac150-cooldown-fixture")
			require.NotContains(t, spy.tempReason, "sensitive-response-marker")
			require.NotContains(t, c.GetString(OpsUpstreamErrorDetailKey), "sensitive-response-marker")
			require.NotContains(t, string(failover.ResponseBody), "sensitive-response-marker")
			require.False(t, c.Writer.Written())
			require.Len(t, upstream.requests, 1)
		})
	}
}

func TestOpenAIOAuthPassthroughAccountStateControlOAuth429Blocks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
	resp429 := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"Content-Type": {"application/json"},
			"X-Request-Id": {"req-ac150-control-429"},
		},
		Body: io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","message":"synthetic"}}`)),
	}
	spy := &ac150AccountWriteSpy{}
	svc := ac150AccountStateService(spy, &httpUpstreamRecorder{resp: resp429})
	account := ac150OAuthForwardAccount()

	result, err := svc.Forward(context.Background(), c, account,
		[]byte(`{"model":"gpt-5.4","stream":false,"input":"AC150 account state control synthetic"}`))

	require.Nil(t, result)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account), "control: the wired policy must observably block on a real 429")
	require.Contains(t, spy.writes, "SetRateLimited", "control: the spy must observe the repo write that the wired policy makes on a real 429")
}
