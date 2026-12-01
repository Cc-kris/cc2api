package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// T28/AC69 inference coverage for Grok. Entitlement 403 must switch away from the
// first account. Request-level content-policy 403 must not. The fake upstream is
// in-process, and the raw attempt order is asserted without collapsing repeats.

const (
	t28AC69Model    = "grok-4.5"
	t28AC69Host     = "grok-t28-fixture.invalid"
	t28AC69FirstID  = int64(56601)
	t28AC69SecondID = int64(56602)
)

type t28AC69Upstream struct {
	t          *testing.T
	client     *gin.Context
	firstBody  string
	firstState int
	firstID    int64
	calls      []int64
}

func (u *t28AC69Upstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls = append(u.calls, id)
	require.False(u.t, u.client.Writer.Written(), "the failed attempt must not commit the client response")
	require.Empty(u.t, proxy)
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, "https://"+t28AC69Host+"/v1/chat/completions", req.URL.String())
	require.Equal(u.t, "Bearer fixture-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
	_, err := io.Copy(io.Discard, req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	firstID := u.firstID
	if firstID == 0 {
		firstID = t28AC69FirstID
	}
	if id == firstID {
		return &http.Response{StatusCode: u.firstState, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(u.firstBody))}, nil
	}
	response := fmt.Sprintf("data: {\"id\":\"chatcmpl-t28\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":\"t28-success\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n", t28AC69Model)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
}

func (u *t28AC69Upstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

type t28AC69CooldownRepo struct {
	ac91GrokAccountRepo
	until time.Time
}

func (r *t28AC69CooldownRepo) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	r.until = until
	return r.ac91GrokAccountRepo.SetTempUnschedulable(ctx, id, until, reason)
}

func TestV06T28AC69GrokEntitlementSwitchesOnceContentPolicyDoesNot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		wantStatus   int
		wantSwitch   bool
		explicitRule bool
		cooldown     time.Duration
	}{
		{
			name:       "generic credentials 401 switches away with 10 minute cooldown",
			status:     http.StatusUnauthorized,
			body:       `{"error":{"message":"invalid credentials fixture"}}`,
			wantStatus: http.StatusOK,
			wantSwitch: true,
			cooldown:   10 * time.Minute,
		},
		{
			name:       "entitlement 403 switches away from first account",
			body:       `{"error":{"message":"subscription required fixture"}}`,
			wantStatus: http.StatusOK,
			wantSwitch: true,
			cooldown:   30 * time.Minute,
		},
		{
			name:       "account suspended 403 switches away from first account",
			body:       `{"error":{"code":"account_suspended","message":"account suspended fixture"}}`,
			wantStatus: http.StatusOK,
			wantSwitch: true,
			cooldown:   30 * time.Minute,
		},
		{
			name:         "explicit 403 rule takes precedence over entitlement fallback",
			body:         `{"error":{"message":"subscription required fixture"}}`,
			wantStatus:   http.StatusOK,
			wantSwitch:   true,
			explicitRule: true,
			cooldown:     5 * time.Minute,
		},
		{
			name:       "content policy 403 does not switch",
			body:       `{"error":{"code":"content_policy_violation","message":"fixture content policy"}}`,
			wantStatus: http.StatusForbidden,
			wantSwitch: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			group := &service.Group{ID: 56600, Platform: service.PlatformGrok, Status: service.StatusActive}
			repo := &t28AC69CooldownRepo{}
			for priority, id := range []int64{t28AC69FirstID, t28AC69SecondID} {
				credentials := map[string]any{"api_key": "fixture-" + strconv.FormatInt(id, 10), "base_url": "https://" + t28AC69Host}
				if tc.explicitRule && id == t28AC69FirstID {
					credentials["temp_unschedulable_enabled"] = true
					credentials["temp_unschedulable_rules"] = []any{map[string]any{
						"error_code":       403,
						"keywords":         []any{"subscription required"},
						"duration_minutes": 5,
					}}
				}
				repo.accounts = append(repo.accounts, service.Account{
					ID: id, GroupIDs: []int64{group.ID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Credentials: credentials,
				})
			}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			firstState := tc.status
			if firstState == 0 {
				firstState = http.StatusForbidden
			}
			upstream := &t28AC69Upstream{t: t, client: c, firstBody: tc.body, firstState: firstState}
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+t28AC69Model+`","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: 56603, GroupID: &group.ID, Group: group, User: &service.User{ID: 56604, Status: service.StatusActive},
			})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 56604})
			usage := &streamBillingUsageLogRepo{}
			rateLimit := service.NewRateLimitService(repo, usage, cfg, nil, nil)
			svc := service.NewOpenAIGatewayService(
				repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), rateLimit, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			started := time.Now()
			h.ChatCompletions(c)
			finished := time.Now()

			t.Logf("raw attempt order: %v", upstream.calls)
			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
			if !tc.wantSwitch {
				require.Equal(t, []int64{t28AC69FirstID}, upstream.calls)
				require.Empty(t, repo.cooldowns)
				require.True(t, repo.until.IsZero())
				require.Empty(t, usage.snapshot())
				require.NotContains(t, rec.Body.String(), "t28-success")
				return
			}
			require.Equal(t, []int64{t28AC69FirstID, t28AC69SecondID}, upstream.calls)
			require.Equal(t, []int64{t28AC69FirstID}, repo.cooldowns)
			require.False(t, repo.until.Before(started.Add(tc.cooldown)), "cooldown ended too early: %s", repo.until)
			require.False(t, repo.until.After(finished.Add(tc.cooldown)), "cooldown ended too late: %s", repo.until)
			require.Equal(t, 1, strings.Count(rec.Body.String(), "t28-success"))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, t28AC69SecondID, logs[0].AccountID)
			require.Equal(t, 3, logs[0].InputTokens)
			require.Equal(t, 1, logs[0].OutputTokens)
		})
	}
}
