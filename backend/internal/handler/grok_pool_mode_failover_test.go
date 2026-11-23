package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokPoolHandlerAccountRepo struct {
	openAIWSSilentRetryAccountRepoStub
	mu               sync.Mutex
	tempUnschedCalls map[int64][]time.Time
	rateLimitCalls   map[int64]int
	extraUpdates     map[int64][]map[string]any
}

func (r *grokPoolHandlerAccountRepo) SetTempUnschedulable(_ context.Context, id int64, until time.Time, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tempUnschedCalls == nil {
		r.tempUnschedCalls = make(map[int64][]time.Time)
	}
	r.tempUnschedCalls[id] = append(r.tempUnschedCalls[id], until)
	return nil
}

func (r *grokPoolHandlerAccountRepo) SetRateLimited(_ context.Context, id int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rateLimitCalls == nil {
		r.rateLimitCalls = make(map[int64]int)
	}
	r.rateLimitCalls[id]++
	return nil
}

func (r *grokPoolHandlerAccountRepo) SetRateLimitedIfLater(_ context.Context, id int64, _ time.Time) error {
	return r.SetRateLimited(context.Background(), id, time.Time{})
}

func (r *grokPoolHandlerAccountRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.extraUpdates == nil {
		r.extraUpdates = make(map[int64][]map[string]any)
	}
	r.extraUpdates[id] = append(r.extraUpdates[id], updates)
	return nil
}

func TestGrokResponsesPoolModeFailoverAndRulePrecedence(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID int64 = 91801
		backupID  int64 = 91802
		groupID   int64 = 91800
		origin          = "https://grok-pool-fixture.invalid"
		path            = "/v1/responses"
	)

	cases := []struct {
		name               string
		primaryRules       []any
		firstStatus        int
		firstHeaders       http.Header
		firstBody          string
		wantHTTPStatus     int
		wantFirstCallSeq   []int64
		wantPrimaryTemp    int
		wantTempMin        time.Duration
		wantTempMax        time.Duration
		wantPrimaryRateLim int
		wantPrimaryExtra   bool
		wantUsageCount     int
	}{
		{
			name:             "pool entitlement 403 fails over without default cooldown",
			firstStatus:      http.StatusForbidden,
			firstBody:        `{"error":{"message":"subscription required"}}`,
			wantHTTPStatus:   http.StatusOK,
			wantFirstCallSeq: []int64{primaryID, backupID},
			wantUsageCount:   1,
		},
		{
			name: "pool 403 honors explicit temp_unschedulable_rules over pool default",
			primaryRules: []any{
				map[string]any{
					"error_code":       float64(http.StatusForbidden),
					"keywords":         []any{"subscription"},
					"duration_minutes": float64(5),
				},
			},
			firstStatus:      http.StatusForbidden,
			firstBody:        `{"error":{"message":"subscription required"}}`,
			wantHTTPStatus:   http.StatusOK,
			wantFirstCallSeq: []int64{primaryID, backupID},
			wantPrimaryTemp:  1,
			wantTempMin:      4 * time.Minute,
			wantTempMax:      6 * time.Minute,
			wantUsageCount:   1,
		},
		{
			name:             "pool 429 records observation snapshot only and fails over without rate limit",
			firstStatus:      http.StatusTooManyRequests,
			firstHeaders:     http.Header{"Retry-After": {"30"}, "X-Ratelimit-Limit-Requests": {"100"}, "X-Ratelimit-Remaining-Requests": {"0"}},
			firstBody:        `{"error":{"message":"rate limited"}}`,
			wantHTTPStatus:   http.StatusOK,
			wantFirstCallSeq: []int64{primaryID, backupID},
			wantPrimaryExtra: true,
			wantUsageCount:   1,
		},
		{
			name:             "pool content policy 403 stays terminal with zero failover or cooldown",
			firstStatus:      http.StatusForbidden,
			firstBody:        `{"error":{"code":"content_policy_violation","message":"prompt violates content policy"}}`,
			wantHTTPStatus:   http.StatusForbidden,
			wantFirstCallSeq: []int64{primaryID},
			wantUsageCount:   0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			primaryCreds := map[string]any{
				"api_key":   "fixture-pool-primary",
				"base_url":  origin,
				"pool_mode": true,
				// Configure 0 same-account retries so failover to backup is deterministic in one hop.
				"pool_mode_retry_count": float64(0),
			}
			if len(tc.primaryRules) > 0 {
				primaryCreds["temp_unschedulable_enabled"] = true
				primaryCreds["temp_unschedulable_rules"] = tc.primaryRules
			}
			group := &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive}
			repo := &grokPoolHandlerAccountRepo{
				openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{
					accounts: []service.Account{
						{
							ID: primaryID, GroupIDs: []int64{groupID}, Priority: 1,
							Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
							Status: service.StatusActive, Schedulable: true, Concurrency: 1,
							Credentials: primaryCreds,
						},
						{
							ID: backupID, GroupIDs: []int64{groupID}, Priority: 2,
							Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
							Status: service.StatusActive, Schedulable: true, Concurrency: 1,
							Credentials: map[string]any{"api_key": "fixture-pool-backup", "base_url": origin},
						},
					},
				},
			}

			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			usage := &streamBillingUsageLogRepo{}
			rateLimitSvc := service.NewRateLimitService(repo, nil, cfg, nil, nil)

			var calls []int64
			upstream := ac57VideoUpstream(func(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
				calls = append(calls, id)
				if _, err := io.ReadAll(req.Body); err != nil {
					return nil, err
				}
				_ = req.Body.Close()
				if len(calls) == 1 {
					headers := http.Header{"Content-Type": {"application/json"}}
					for k, vals := range tc.firstHeaders {
						headers[k] = append([]string(nil), vals...)
					}
					return &http.Response{
						StatusCode: tc.firstStatus,
						Header:     headers,
						Body:       io.NopCloser(strings.NewReader(tc.firstBody)),
					}, nil
				}
				payload := fmt.Sprintf(`{"id":"resp_pool_%d","object":"response","status":"completed","model":"grok-4.5","output":[],"usage":{"input_tokens":5,"output_tokens":3}}`, id)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(payload)),
				}, nil
			})

			gateway := service.NewOpenAIGatewayService(
				repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), rateLimitSvc, billing, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)

			callResponses := func(prompt string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(`{"model":"grok-4.5","input":"`+prompt+`"}`))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: 91803, GroupID: &group.ID, Group: group,
					User: &service.User{ID: 91804, Status: service.StatusActive},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 91804})
				h.Responses(c)
				return rec
			}

			before := time.Now()
			rec := callResponses("first")
			require.Equal(t, tc.wantHTTPStatus, rec.Code, rec.Body.String())
			require.Equal(t, tc.wantFirstCallSeq, calls)
			require.Len(t, repo.tempUnschedCalls[primaryID], tc.wantPrimaryTemp)
			require.Equal(t, tc.wantPrimaryRateLim, repo.rateLimitCalls[primaryID])
			require.Empty(t, repo.tempUnschedCalls[backupID])
			if tc.wantPrimaryTemp == 1 {
				until := repo.tempUnschedCalls[primaryID][0]
				require.Greater(t, until, before.Add(tc.wantTempMin))
				require.Less(t, until, before.Add(tc.wantTempMax))
			}
			if tc.wantPrimaryExtra {
				require.NotEmpty(t, repo.extraUpdates[primaryID])
				snap, ok := repo.extraUpdates[primaryID][0]["grok_usage_snapshot"].(*xai.QuotaSnapshot)
				require.True(t, ok)
				require.Equal(t, http.StatusTooManyRequests, snap.StatusCode)
			}
			logs := usage.snapshot()
			require.Len(t, logs, tc.wantUsageCount)
			if tc.wantUsageCount == 1 {
				require.Equal(t, backupID, logs[0].AccountID)
				require.Equal(t, "resp_pool_"+strconv.FormatInt(backupID, 10), gjson.Get(rec.Body.String(), "id").String())
			}

			// Without a rule cooldown, a fresh independent request still schedules primary first.
			if tc.wantPrimaryTemp == 0 && tc.wantHTTPStatus == http.StatusOK {
				second := callResponses("second")
				require.Equal(t, http.StatusOK, second.Code, second.Body.String())
				require.Equal(t, primaryID, calls[len(calls)-1], "unblocked pool-mode primary must remain schedulable")
			}
		})
	}
}
