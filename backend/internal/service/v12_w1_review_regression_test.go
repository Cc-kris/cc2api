package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type w1FixModelRateLimitCall struct {
	accountID int64
	scope     string
	resetAt   time.Time
	reason    string
}

type w1FixSessionWindowCall struct {
	accountID int64
	start     *time.Time
	end       *time.Time
	status    string
}

type w1FixRepo struct {
	AccountRepository
	mu sync.Mutex

	rateLimitCalls         int
	rateLimitIfLaterCalls  int
	dbRateLimitResetAt     *time.Time
	tempUnschedCalls       int
	lastTempReason         string
	setErrorCalls          int
	lastErrorMsg           string
	modelRateLimitCalls    []w1FixModelRateLimitCall
	modelRateLimitErr      error
	sessionWindowCalls     []w1FixSessionWindowCall
	extraUpdates           []map[string]any
	bulkCredentialUpdates  []map[string]any
	syncCache              SchedulerCache
	dbModelRateLimits      map[string]any
	baseAccountTemplate    *Account
	setModelRateLimitDelay time.Duration
}

func (r *w1FixRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimitCalls++
	t := resetAt
	r.dbRateLimitResetAt = &t
	return nil
}

func (r *w1FixRepo) SetRateLimitedIfLater(_ context.Context, _ int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimitIfLaterCalls++
	if r.dbRateLimitResetAt == nil || r.dbRateLimitResetAt.Before(resetAt) {
		t := resetAt
		r.dbRateLimitResetAt = &t
	}
	return nil
}

func (r *w1FixRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tempUnschedCalls++
	r.lastTempReason = reason
	return nil
}

func (r *w1FixRepo) SetError(_ context.Context, _ int64, errorMsg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setErrorCalls++
	r.lastErrorMsg = errorMsg
	return nil
}

func (r *w1FixRepo) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time) error {
	return r.SetModelRateLimitWithReason(ctx, id, scope, resetAt, "")
}

func (r *w1FixRepo) SetModelRateLimitWithReason(ctx context.Context, id int64, scope string, resetAt time.Time, reason string) error {
	if r.setModelRateLimitDelay > 0 {
		time.Sleep(r.setModelRateLimitDelay)
	}
	r.mu.Lock()
	r.modelRateLimitCalls = append(r.modelRateLimitCalls, w1FixModelRateLimitCall{
		accountID: id,
		scope:     scope,
		resetAt:   resetAt,
		reason:    reason,
	})
	if r.modelRateLimitErr != nil {
		err := r.modelRateLimitErr
		r.mu.Unlock()
		return err
	}
	var snapshotToSync *Account
	if r.syncCache != nil && r.baseAccountTemplate != nil {
		if r.dbModelRateLimits == nil {
			r.dbModelRateLimits = make(map[string]any)
		}
		entry := map[string]any{
			"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
			"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
		}
		if strings.TrimSpace(reason) != "" {
			entry["reason"] = strings.TrimSpace(reason)
		}
		r.dbModelRateLimits[scope] = entry

		limitsCopy := make(map[string]any, len(r.dbModelRateLimits))
		for k, v := range r.dbModelRateLimits {
			if vm, ok := v.(map[string]any); ok {
				limitsCopy[k] = maps.Clone(vm)
			} else {
				limitsCopy[k] = v
			}
		}
		cloned := *r.baseAccountTemplate
		cloned.Extra = map[string]any{modelRateLimitsKey: limitsCopy}
		snapshotToSync = &cloned
	}
	if snapshotToSync != nil {
		// Serialize snapshot publication while holding r.mu to mirror production
		// accountRepository.syncSchedulerAccountSnapshot (per-account lock + DB re-read).
		_ = r.syncCache.SetAccount(ctx, snapshotToSync)
	}
	r.mu.Unlock()
	return nil
}

func (r *w1FixRepo) UpdateSessionWindow(_ context.Context, id int64, start, end *time.Time, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessionWindowCalls = append(r.sessionWindowCalls, w1FixSessionWindowCall{
		accountID: id,
		start:     start,
		end:       end,
		status:    status,
	})
	return nil
}

func (r *w1FixRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.extraUpdates = append(r.extraUpdates, maps.Clone(updates))
	return nil
}

func (r *w1FixRepo) BulkUpdate(_ context.Context, ids []int64, updates AccountBulkUpdate) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if updates.Credentials != nil {
		r.bulkCredentialUpdates = append(r.bulkCredentialUpdates, maps.Clone(updates.Credentials))
	}
	return int64(len(ids)), nil
}

type w1FixStickyCache struct {
	GatewayCache
	mu          sync.Mutex
	deleteCalls []struct {
		groupID     int64
		sessionHash string
	}
	deleteErr error
}

func (c *w1FixStickyCache) DeleteSessionAccountID(_ context.Context, groupID int64, sessionHash string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteCalls = append(c.deleteCalls, struct {
		groupID     int64
		sessionHash string
	}{groupID: groupID, sessionHash: sessionHash})
	return c.deleteErr
}

type w1FixSchedulerCache struct {
	SchedulerCache
	mu            sync.Mutex
	latestAccount *Account
	writes        int
}

func (c *w1FixSchedulerCache) SetAccount(_ context.Context, account *Account) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	if account != nil {
		cloned := *account
		if account.Extra != nil {
			extraCopy := maps.Clone(account.Extra)
			if rawLimits, ok := account.Extra[modelRateLimitsKey].(map[string]any); ok {
				limitsCopy := make(map[string]any, len(rawLimits))
				for k, v := range rawLimits {
					if vm, ok := v.(map[string]any); ok {
						limitsCopy[k] = maps.Clone(vm)
					} else {
						limitsCopy[k] = v
					}
				}
				extraCopy[modelRateLimitsKey] = limitsCopy
			}
			cloned.Extra = extraCopy
		}
		c.latestAccount = &cloned
	}
	return nil
}

type w1FixSettingRepo struct {
	SettingRepository
	values map[string]string
}

func (r *w1FixSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", ErrSettingNotFound
}

type w1FixTokenInvalidator struct {
	mu       sync.Mutex
	accounts []*Account
}

func (i *w1FixTokenInvalidator) InvalidateToken(_ context.Context, account *Account) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.accounts = append(i.accounts, account)
	return nil
}

// ============================================================================
// Regression Group 1 (P1-01 + P2-01):
// Antigravity 429/503 + account-level 429 temp-unschedulable rule:
// model/family cooldown takes effect, whole-account temp-unsched = 0,
// sticky session binding deleted, short-wait & MODEL_CAPACITY_EXHAUSTED preserved.
// ============================================================================
func TestAntigravityModelRateLimitBeforePolicy_RealForwardPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	antigravity.BaseURLs = []string{"https://ag-w1-fix.test"}
	t.Cleanup(func() { antigravity.BaseURLs = oldBaseURLs })

	quota429Body := []byte(`{
		"error": {
			"code": 429,
			"message": "You have exhausted your capacity on this model.",
			"status": "RESOURCE_EXHAUSTED",
			"details": [
				{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "gemini-3-flash"}, "reason": "RATE_LIMIT_EXCEEDED"},
				{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "20s"}
			]
		}
	}`)

	t.Run("ForwardGemini 429 with account 429 temp-unsched rule cools model+family, 0 whole-account temp, clears sticky", func(t *testing.T) {
		repo := &w1FixRepo{}
		stickyCache := &w1FixStickyCache{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{},
				Body:       io.NopCloser(bytes.NewReader(quota429Body)),
			}},
		}
		svc := &AntigravityGatewayService{
			tokenProvider:    &AntigravityTokenProvider{},
			httpUpstream:     upstream,
			accountRepo:      repo,
			rateLimitService: rlSvc,
			cache:            stickyCache,
		}
		account := &Account{
			ID:          701,
			Name:        "ag-oauth-temp-rule",
			Platform:    PlatformAntigravity,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"access_token":               "token",
				"expires_at":                 time.Now().Add(time.Hour).Format(time.RFC3339),
				"project_id":                 "proj-701",
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules": []any{
					map[string]any{
						"error_code":       float64(http.StatusTooManyRequests),
						"keywords":         []any{"resource_exhausted", "capacity"},
						"duration_minutes": float64(30),
					},
				},
			},
		}

		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1beta/models/gemini-3-flash-preview:generateContent", body)

		res, err := svc.ForwardGemini(
			c.Request.Context(),
			c,
			account,
			"gemini-3-flash-preview",
			"generateContent",
			false,
			body,
			true,
			WithForwardGeminiSession(88, "gemini:sticky-701"),
		)

		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
		require.True(t, failoverErr.ForceCacheBilling)
		require.Zero(t, repo.tempUnschedCalls, "must never temp-unschedule whole account on deterministic Gemini model quota 429")
		require.Len(t, repo.modelRateLimitCalls, 2)
		require.Equal(t, "gemini-3-flash", repo.modelRateLimitCalls[0].scope)
		require.Equal(t, antigravityGeminiModelRateLimitKey, repo.modelRateLimitCalls[1].scope)
		require.Len(t, stickyCache.deleteCalls, 1)
		require.Equal(t, int64(88), stickyCache.deleteCalls[0].groupID)
		require.Equal(t, "gemini:sticky-701", stickyCache.deleteCalls[0].sessionHash)
	})

	t.Run("Claude Forward 429 passes sticky session option and clears sticky binding with 0 temp-unsched", func(t *testing.T) {
		claudeQuotaBody := []byte(`{
			"error": {
				"code": 429,
				"status": "RESOURCE_EXHAUSTED",
				"details": [
					{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "claude-sonnet-4-5"}, "reason": "RATE_LIMIT_EXCEEDED"},
					{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "20s"}
				]
			}
		}`)
		repo := &w1FixRepo{}
		stickyCache := &w1FixStickyCache{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{},
				Body:       io.NopCloser(bytes.NewReader(claudeQuotaBody)),
			}},
		}
		svc := &AntigravityGatewayService{
			tokenProvider:    &AntigravityTokenProvider{},
			httpUpstream:     upstream,
			accountRepo:      repo,
			rateLimitService: rlSvc,
			cache:            stickyCache,
		}
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 702
		account.Credentials["temp_unschedulable_enabled"] = true
		account.Credentials["temp_unschedulable_rules"] = []any{
			map[string]any{
				"error_code":       float64(http.StatusTooManyRequests),
				"keywords":         []any{"resource_exhausted"},
				"duration_minutes": float64(30),
			},
		}

		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
		c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1/messages", body)

		res, err := svc.Forward(
			c.Request.Context(),
			c,
			account,
			body,
			true,
			WithForwardGeminiSession(99, "claude-sticky-702"),
		)

		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
		require.Zero(t, repo.tempUnschedCalls)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "claude-sonnet-4-5", repo.modelRateLimitCalls[0].scope)
		require.Len(t, stickyCache.deleteCalls, 1)
		require.Equal(t, int64(99), stickyCache.deleteCalls[0].groupID)
		require.Equal(t, "claude-sticky-702", stickyCache.deleteCalls[0].sessionHash)
	})

	t.Run("short-delay 429 preserves smart retry even when 429 temp-unsched rule matches", func(t *testing.T) {
		shortWaitBody := []byte(`{
			"error": {
				"code": 429,
				"status": "RESOURCE_EXHAUSTED",
				"details": [
					{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "gemini-3-flash"}, "reason": "RATE_LIMIT_EXCEEDED"},
					{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "1s"}
				]
			}
		}`)
		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{
				{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{},
					Body:       io.NopCloser(bytes.NewReader(shortWaitBody)),
				},
				antigravityCompatSuccessResponse(),
			},
		}
		svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
		svc.accountRepo = repo
		svc.rateLimitService = rlSvc
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 703
		account.Credentials["temp_unschedulable_enabled"] = true
		account.Credentials["temp_unschedulable_rules"] = []any{
			map[string]any{
				"error_code":       float64(http.StatusTooManyRequests),
				"keywords":         []any{"resource_exhausted"},
				"duration_minutes": float64(30),
			},
		}

		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		c, rec := newAntigravityGatewayCompatContext(http.MethodPost, "/v1beta/models/gemini-3-flash:streamGenerateContent", body)

		res, err := svc.ForwardGemini(c.Request.Context(), c, account, "gemini-3-flash", "streamGenerateContent", true, body, false)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 2, upstream.callCount, "must retry in-place via handleSmartRetry")
		require.Zero(t, repo.tempUnschedCalls)
		require.Empty(t, repo.modelRateLimitCalls)
	})

	t.Run("503 MODEL_CAPACITY_EXHAUSTED bypasses 503 temp-unsched rule and preserves dedup/smart-retry semantics", func(t *testing.T) {
		capacityBody := []byte(`{
			"error": {
				"code": 503,
				"status": "UNAVAILABLE",
				"details": [
					{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "metadata": {"model": "gemini-3-capacity-test"}, "reason": "MODEL_CAPACITY_EXHAUSTED"},
					{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "1s"}
				]
			}
		}`)
		// Seed global dedup window so test finishes instantaneously without sleeping 60s.
		modelCapacityExhaustedMu.Lock()
		modelCapacityExhaustedUntil["gemini-3-capacity-test"] = time.Now().Add(30 * time.Second)
		modelCapacityExhaustedMu.Unlock()
		t.Cleanup(func() {
			modelCapacityExhaustedMu.Lock()
			delete(modelCapacityExhaustedUntil, "gemini-3-capacity-test")
			modelCapacityExhaustedMu.Unlock()
		})

		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{},
				Body:       io.NopCloser(bytes.NewReader(capacityBody)),
			}},
		}
		svc := &AntigravityGatewayService{
			httpUpstream:     upstream,
			accountRepo:      repo,
			rateLimitService: rlSvc,
		}
		account := &Account{
			ID:       704,
			Name:     "ag-cap-test",
			Platform: PlatformAntigravity,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules": []any{
					map[string]any{
						"error_code":       float64(http.StatusServiceUnavailable),
						"keywords":         []any{"model_capacity_exhausted", "unavailable"},
						"duration_minutes": float64(15),
					},
				},
			},
		}

		res, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{
			ctx:            context.Background(),
			prefix:         "[test]",
			account:        account,
			accessToken:    "token",
			action:         "streamGenerateContent",
			body:           []byte(`{"model":"gemini-3-capacity-test","request":{}}`),
			httpUpstream:   upstream,
			accountRepo:    repo,
			handleError:    svc.handleUpstreamError,
			requestedModel: "gemini-3-capacity-test",
		})
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusServiceUnavailable, res.resp.StatusCode)
		require.Zero(t, repo.tempUnschedCalls, "503 MODEL_CAPACITY_EXHAUSTED must not trigger whole-account temp-unsched rule")
		require.Empty(t, repo.modelRateLimitCalls, "503 MODEL_CAPACITY_EXHAUSTED must not set per-account model cooldown")
	})

	t.Run("429 fallback in handleUpstreamError clears sticky session via clearStickySession", func(t *testing.T) {
		repo := &w1FixRepo{}
		stickyCache := &w1FixStickyCache{deleteErr: errors.New("redis temporary blip")}
		svc := &AntigravityGatewayService{
			accountRepo: repo,
			cache:       stickyCache,
		}
		account := &Account{
			ID:       705,
			Name:     "ag-429-fallback",
			Platform: PlatformAntigravity,
			Type:     AccountTypeOAuth,
		}

		// Model-level fallback path
		svc.handleUpstreamError(context.Background(), "[test]", account, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"message":"too many requests"}}`), "claude-sonnet-4-5", 12, "sess-model", true)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Len(t, stickyCache.deleteCalls, 1)
		require.Equal(t, int64(12), stickyCache.deleteCalls[0].groupID)
		require.Equal(t, "sess-model", stickyCache.deleteCalls[0].sessionHash)

		// Account-level fallback path (unmapped / empty model)
		svc.handleUpstreamError(context.Background(), "[test]", account, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"message":"too many requests"}}`), "", 13, "sess-account", true)
		require.Equal(t, 1, repo.rateLimitCalls)
		require.Len(t, stickyCache.deleteCalls, 2)
		require.Equal(t, int64(13), stickyCache.deleteCalls[1].groupID)
		require.Equal(t, "sess-account", stickyCache.deleteCalls[1].sessionHash)
	})
}

// ============================================================================
// Regression Group 2 (P1-02):
// Antigravity OAuth 401 + local 401 temp-unschedulable rule via antigravityRetryLoop:
// both with refresh_token and without refresh_token execute accurately.
// ============================================================================
func TestAntigravityOAuth401_Local401RuleViaRetryLoop(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	antigravity.BaseURLs = []string{"https://ag-401-fix.test"}
	t.Cleanup(func() { antigravity.BaseURLs = oldBaseURLs })

	local401Rules := []any{
		map[string]any{
			"error_code":       float64(http.StatusUnauthorized),
			"keywords":         []any{"unauthorized", "invalid credentials"},
			"duration_minutes": float64(45),
			"description":      "local 401 rule",
		},
	}

	t.Run("with refresh_token: retryLoop does not truncate, invalidates cache + marks force refresh + temp unschedulable", func(t *testing.T) {
		repo := &w1FixRepo{}
		invalidator := &w1FixTokenInvalidator{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		rlSvc.SetTokenCacheInvalidator(invalidator)

		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Unauthorized: invalid credentials"}}`)),
			}},
		}
		svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
		svc.accountRepo = repo
		svc.rateLimitService = rlSvc

		originalExtra := map[string]any{"existing": "keep"}
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 711
		account.Status = StatusActive
		account.Extra = originalExtra
		account.Credentials["refresh_token"] = "rt-valid-711"
		account.Credentials["temp_unschedulable_enabled"] = true
		account.Credentials["temp_unschedulable_rules"] = local401Rules

		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1beta/models/gemini-3.1-pro-high:generateContent", body)

		res, err := svc.ForwardGemini(c.Request.Context(), c, account, "gemini-3.1-pro-high", "generateContent", false, body, false)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusUnauthorized, failoverErr.StatusCode, "must not be truncated into 503 switch error by local 401 rule")
		require.Len(t, invalidator.accounts, 1)
		require.Equal(t, int64(711), invalidator.accounts[0].ID)
		require.Len(t, repo.extraUpdates, 1)
		require.Equal(t, true, repo.extraUpdates[0][antigravityForceTokenRefreshExtraKey])
		require.Equal(t, "401_invalid", repo.extraUpdates[0][antigravityForceTokenRefreshReasonExtraKey])
		require.Len(t, originalExtra, 1, "COW must keep shared Extra map intact")
		require.Equal(t, true, account.Extra[antigravityForceTokenRefreshExtraKey])
		require.Equal(t, 1, repo.tempUnschedCalls)
		require.Contains(t, repo.lastTempReason, "OAuth 401:")
		require.Zero(t, repo.setErrorCalls)
		require.Equal(t, StatusActive, account.Status)
	})

	t.Run("without refresh_token: retryLoop does not truncate, invalidates cache + calls SetError with 0 temp unschedulable", func(t *testing.T) {
		repo := &w1FixRepo{}
		invalidator := &w1FixTokenInvalidator{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		rlSvc.SetTokenCacheInvalidator(invalidator)

		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Unauthorized: invalid credentials"}}`)),
			}},
		}
		svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
		svc.accountRepo = repo
		svc.rateLimitService = rlSvc

		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 712
		account.Status = StatusActive
		delete(account.Credentials, "refresh_token")
		account.Credentials["temp_unschedulable_enabled"] = true
		account.Credentials["temp_unschedulable_rules"] = local401Rules

		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1beta/models/gemini-3.1-pro-high:generateContent", body)

		res, err := svc.ForwardGemini(c.Request.Context(), c, account, "gemini-3.1-pro-high", "generateContent", false, body, false)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusUnauthorized, failoverErr.StatusCode)
		require.Len(t, invalidator.accounts, 1)
		require.Equal(t, int64(712), invalidator.accounts[0].ID)
		require.Equal(t, 1, repo.setErrorCalls, "Antigravity OAuth 401 without refresh_token must permanently SetError")
		require.Contains(t, repo.lastErrorMsg, "no refresh_token")
		require.Zero(t, repo.tempUnschedCalls, "local 401 rule must not intercept missing-refresh-token OAuth 401")
		require.Empty(t, repo.extraUpdates)
	})
}

// ============================================================================
// Regression Group 3 (P1-03 + P2-04):
// Anthropic concurrent reset: stale 2h snapshot and no-reset fallback never
// shorten 72h DB cooldown, and UpdateSessionWindow(..., "rejected") is preserved.
// ============================================================================
func TestAnthropicWindowLimit_AtomicIfLaterAndSessionWindowPreserved(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reset72h := now.Add(72 * time.Hour)
	reset2h := now.Add(2 * time.Hour)

	repo := &w1FixRepo{}
	fallbackSettings, _ := json.Marshal(RateLimit429CooldownSettings{Enabled: true, CooldownSeconds: 15})
	settingSvc := NewSettingService(&w1FixSettingRepo{values: map[string]string{
		SettingKeyRateLimit429CooldownSettings: string(fallbackSettings),
	}}, &config.Config{})
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc.SetSettingService(settingSvc)

	headers7d := http.Header{}
	headers7d.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(reset2h.Unix(), 10))
	headers7d.Set("anthropic-ratelimit-unified-7d-status", "rejected")
	headers7d.Set("anthropic-ratelimit-unified-7d-utilization", "1.0")
	headers7d.Set("anthropic-ratelimit-unified-7d-reset", strconv.FormatInt(reset72h.Unix(), 10))

	headers5h := http.Header{}
	headers5h.Set("anthropic-ratelimit-unified-5h-status", "rejected")
	headers5h.Set("anthropic-ratelimit-unified-5h-utilization", "1.0")
	headers5h.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(reset2h.Unix(), 10))

	// Step 1: 7d exhausted sets 72h and preserves UpdateSessionWindow(..., "rejected") using 5h reset.
	staleSnapA := &Account{ID: 721, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	svc.HandleUpstreamError(context.Background(), staleSnapA, http.StatusTooManyRequests, headers7d, nil)
	require.NotNil(t, repo.dbRateLimitResetAt)
	require.True(t, reset72h.Equal(*repo.dbRateLimitResetAt))
	require.Equal(t, 1, repo.rateLimitIfLaterCalls)
	require.Zero(t, repo.rateLimitCalls, "must use atomic SetRateLimitedIfLater instead of unconditional SetRateLimited")
	require.Len(t, repo.sessionWindowCalls, 1)
	require.Equal(t, "rejected", repo.sessionWindowCalls[0].status)
	require.NotNil(t, repo.sessionWindowCalls[0].end)
	require.True(t, reset2h.Equal(*repo.sessionWindowCalls[0].end))

	// Step 2: Concurrent stale snapshot (RateLimitResetAt == nil) with 2h 5h-window + no-reset fallback
	// must NEVER shorten DB 72h reset under concurrent execution.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			stale := &Account{ID: 721, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
			switch idx % 3 {
			case 0:
				svc.HandleUpstreamError(context.Background(), stale, http.StatusTooManyRequests, headers5h, nil)
			case 1:
				svc.HandleUpstreamError(context.Background(), stale, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"type":"rate_limit_error","message":"Extra usage required"}}`))
			default:
				svc.HandleUpstreamError(context.Background(), stale, http.StatusTooManyRequests, headers7d, nil)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	require.NotNil(t, repo.dbRateLimitResetAt)
	require.True(t, reset72h.Equal(*repo.dbRateLimitResetAt), "concurrent stale 2h or fallback writes must never shorten 72h DB cooldown")
	require.Zero(t, repo.rateLimitCalls)
	require.Greater(t, repo.rateLimitIfLaterCalls, 1)
}

// ============================================================================
// Regression Group 4 (P1-04 + P2-05):
// Antigravity real Forward / ForwardGemini 404: mapped model key 30m cooldown,
// pre-fallback cooldown on strict 404, non-model 404 not misclassified, and
// model cooldown write failure warning log.
// ============================================================================
func TestAntigravityForwardAndForwardGemini_ModelNotFound404CooldownAndFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	antigravity.BaseURLs = []string{"https://ag-404-fix.test"}
	t.Cleanup(func() { antigravity.BaseURLs = oldBaseURLs })

	t.Run("Claude Forward strict 404 cools mapped model key for 30m", func(t *testing.T) {
		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"model_not_found","message":"The model 'claude-mapped-404' does not exist"}}`)),
			}},
		}
		svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
		svc.accountRepo = repo
		svc.rateLimitService = rlSvc

		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 731
		account.Credentials["model_mapping"] = map[string]any{
			"claude-alias-404": "claude-mapped-404",
		}

		body := []byte(`{"model":"claude-alias-404","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
		c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1/messages", body)

		before := time.Now()
		_, err := svc.Forward(c.Request.Context(), c, account, body, false)
		require.Error(t, err)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "claude-mapped-404", repo.modelRateLimitCalls[0].scope)
		require.Equal(t, upstreamModelNotFoundReason, repo.modelRateLimitCalls[0].reason)
		require.WithinDuration(t, before.Add(upstreamModelNotFoundCooldown), repo.modelRateLimitCalls[0].resetAt, 5*time.Second)
	})

	t.Run("ForwardGemini strict 404 with fallback enabled records 30m cooldown for original mapped model before fallback succeeds", func(t *testing.T) {
		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{
				{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"models/gemini-3-missing is not found for API version v1beta","status":"NOT_FOUND"}}`)),
				},
				antigravityCompatSuccessResponse(),
			},
		}
		cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
		svc := newAntigravityCompatService(cfg.Gateway, upstream)
		svc.accountRepo = repo
		svc.rateLimitService = rlSvc
		svc.settingService = NewSettingService(&w1FixSettingRepo{values: map[string]string{
			SettingKeyEnableModelFallback:        "true",
			SettingKeyFallbackModelAntigravity:   "gemini-2.5-flash",
		}}, cfg)

		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 732
		account.Credentials["model_mapping"] = map[string]any{
			"gemini-alias-missing": "gemini-3-missing",
		}

		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		c, rec := newAntigravityGatewayCompatContext(http.MethodPost, "/v1beta/models/gemini-alias-missing:streamGenerateContent", body)

		before := time.Now()
		res, err := svc.ForwardGemini(c.Request.Context(), c, account, "gemini-alias-missing", "streamGenerateContent", true, body, false)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 2, upstream.callCount, "original request + fallback request")
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gemini-3-missing", repo.modelRateLimitCalls[0].scope)
		require.Equal(t, upstreamModelNotFoundReason, repo.modelRateLimitCalls[0].reason)
		require.WithinDuration(t, before.Add(upstreamModelNotFoundCooldown), repo.modelRateLimitCalls[0].resetAt, 5*time.Second)
	})

	t.Run("ForwardGemini bare endpoint 404 with sibling model field still falls back without false model cooldown", func(t *testing.T) {
		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{
				{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"endpoint not found"},"model":"gemini-3-missing"}`)),
				},
				antigravityCompatSuccessResponse(),
			},
		}
		cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
		svc := newAntigravityCompatService(cfg.Gateway, upstream)
		svc.accountRepo = repo
		svc.rateLimitService = rlSvc
		svc.settingService = NewSettingService(&w1FixSettingRepo{values: map[string]string{
			SettingKeyEnableModelFallback:      "true",
			SettingKeyFallbackModelAntigravity: "gemini-2.5-flash",
		}}, cfg)

		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.ID = 733
		account.Credentials["model_mapping"] = map[string]any{
			"gemini-alias-missing": "gemini-3-missing",
		}

		body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		c, rec := newAntigravityGatewayCompatContext(http.MethodPost, "/v1beta/models/gemini-alias-missing:streamGenerateContent", body)

		res, err := svc.ForwardGemini(c.Request.Context(), c, account, "gemini-alias-missing", "streamGenerateContent", true, body, false)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, repo.modelRateLimitCalls, "endpoint-not-found must not be misclassified as model-not-found")
	})

	t.Run("handleModelScopedUpstreamError logs warn when SetModelRateLimit fails", func(t *testing.T) {
		var logBuf bytes.Buffer
		prevLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(prevLogger) })

		repo := &w1FixRepo{modelRateLimitErr: errors.New("db write failed")}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		account := &Account{ID: 734, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		handled := rlSvc.handleModelScopedUpstreamError(
			withUpstreamErrorRequestedModel(context.Background(), "gpt-5.4"),
			account,
			http.StatusBadRequest,
			[]byte(`{"error":{"code":"unknown_model","message":"unknown model gpt-5.4"}}`),
		)
		require.False(t, handled)
		require.Contains(t, logBuf.String(), "model_scoped_upstream_error_set_model_rate_limit_failed")
	})
}

// ============================================================================
// Regression Group 5 (P1-05):
// OpenAI API Key 401: unknown_model / model_not_found / auth failure &
// count_tokens paths (ForwardResponsesInputTokens & ForwardCountTokensAsAnthropic).
// ============================================================================
func TestOpenAIAPIKey401_ModelNotFoundAuthAndCountTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("unknown_model code 401 cools model instead of banning API key", func(t *testing.T) {
		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		account := &Account{ID: 741, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive}

		shouldDisable := rlSvc.HandleUpstreamError(
			context.Background(),
			account,
			http.StatusUnauthorized,
			http.Header{},
			[]byte(`{"error":{"code":"unknown_model","message":"unknown model gpt-x"}}`),
			"gpt-x",
		)
		require.True(t, shouldDisable)
		require.Zero(t, repo.setErrorCalls, "unknown_model 401 must not ban API key")
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gpt-x", repo.modelRateLimitCalls[0].scope)
		require.Equal(t, upstreamModelNotFound401Reason, repo.modelRateLimitCalls[0].reason)
	})

	t.Run("model_not_found code 401 cools model instead of banning API key", func(t *testing.T) {
		repo := &w1FixRepo{}
		rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		account := &Account{ID: 742, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive}

		shouldDisable := rlSvc.HandleUpstreamError(
			context.Background(),
			account,
			http.StatusUnauthorized,
			http.Header{},
			[]byte(`{"error":{"code":"model_not_found","message":"No such model"}}`),
			"gpt-y",
		)
		require.True(t, shouldDisable)
		require.Zero(t, repo.setErrorCalls)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gpt-y", repo.modelRateLimitCalls[0].scope)
	})

	t.Run("real auth error codes retain priority over model message", func(t *testing.T) {
		for _, body := range []string{
			`{"error":{"code":"invalid_api_key","message":"unknown model gpt-x"}}`,
			`{"error":{"type":"authentication_error","message":"model not found"}}`,
			`{"error":{"code":"unauthorized","message":"invalid api key"}}`,
		} {
			repo := &w1FixRepo{}
			rlSvc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
			account := &Account{ID: 743, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive}

			shouldDisable := rlSvc.HandleUpstreamError(
				context.Background(),
				account,
				http.StatusUnauthorized,
				http.Header{},
				[]byte(body),
				"gpt-x",
			)
			require.True(t, shouldDisable, body)
			require.Equal(t, 1, repo.setErrorCalls, "auth 401 must still SetError: %s", body)
			require.Empty(t, repo.modelRateLimitCalls, body)
		}
	})

	t.Run("ForwardResponsesInputTokens injects model context on 401 unknown_model and still bans on real auth 401", func(t *testing.T) {
		// Case A: 401 unknown_model -> model cooldown, 0 SetError
		repoModel := &w1FixRepo{}
		svcModel := &OpenAIGatewayService{
			cfg:              &config.Config{},
			rateLimitService: NewRateLimitService(repoModel, nil, &config.Config{}, nil, nil),
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"unknown_model","message":"unknown model gpt-missing-count"}}`)),
			}},
		}
		account := &Account{
			ID:          744,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com"},
		}
		reqBody := []byte(`{"model":"gpt-missing-count","input":"hello"}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", bytes.NewReader(reqBody))

		err := svcModel.ForwardResponsesInputTokens(context.Background(), c, account, reqBody)
		require.Error(t, err)
		require.Zero(t, repoModel.setErrorCalls, "count_tokens 401 unknown_model must not ban API key")
		require.Len(t, repoModel.modelRateLimitCalls, 1)
		require.Equal(t, "gpt-missing-count", repoModel.modelRateLimitCalls[0].scope)
		require.Equal(t, upstreamModelNotFound401Reason, repoModel.modelRateLimitCalls[0].reason)

		// Case B: 401 invalid_api_key -> SetError, 0 model cooldown
		repoAuth := &w1FixRepo{}
		svcAuth := &OpenAIGatewayService{
			cfg:              &config.Config{},
			rateLimitService: NewRateLimitService(repoAuth, nil, &config.Config{}, nil, nil),
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_api_key","message":"Incorrect API key provided"}}`)),
			}},
		}
		recAuth := httptest.NewRecorder()
		cAuth, _ := gin.CreateTestContext(recAuth)
		cAuth.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", bytes.NewReader(reqBody))

		err = svcAuth.ForwardResponsesInputTokens(context.Background(), cAuth, account, reqBody)
		require.Error(t, err)
		require.Equal(t, 1, repoAuth.setErrorCalls)
		require.Empty(t, repoAuth.modelRateLimitCalls)
	})

	t.Run("ForwardCountTokensAsAnthropic injects model context on 401 unknown_model", func(t *testing.T) {
		repo := &w1FixRepo{}
		svc := &OpenAIGatewayService{
			cfg:              &config.Config{},
			rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil),
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"unknown_model","message":"unknown model gpt-5.9-unreleased"}}`)),
			}},
		}
		account := &Account{
			ID:          745,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":       "sk-test",
				"base_url":      "https://upstream.example",
				"model_mapping": map[string]any{"claude-sonnet-4-5": "gpt-5.9-unreleased"},
			},
		}
		reqBody := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(reqBody))

		err := svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, reqBody, "")
		require.Error(t, err)
		require.Zero(t, repo.setErrorCalls)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gpt-5.9-unreleased", repo.modelRateLimitCalls[0].scope)
		require.Equal(t, upstreamModelNotFound401Reason, repo.modelRateLimitCalls[0].reason)
	})
}

// ============================================================================
// Regression Group 6 (P1-06):
// Concurrent model cooldown cache consistency: writing different model keys X
// and Y concurrently from stale request snapshots preserves BOTH X and Y.
// ============================================================================
func TestAntigravityModelRateLimit_ConcurrentCacheConsistencyXY(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 30; round++ {
		cache := &w1FixSchedulerCache{}
		template := &Account{
			ID:          751,
			Name:        "ag-concurrent-xy",
			Platform:    PlatformAntigravity,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
		}
		repo := &w1FixRepo{
			syncCache:              cache,
			baseAccountTemplate:    template,
			setModelRateLimitDelay: time.Millisecond,
		}
		svc := &AntigravityGatewayService{
			accountRepo:       repo,
			schedulerSnapshot: NewSchedulerSnapshotService(cache, nil, nil, nil, nil),
		}

		// Both requests start from identical stale snapshots containing empty model_rate_limits.
		staleReqX := *template
		staleReqY := *template
		resetAt := time.Now().Add(10 * time.Minute)

		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			svc.setAntigravityModelRateLimits(ctx, repo, &staleReqX, "claude-sonnet-4-5", "[req-X]", http.StatusTooManyRequests, resetAt, false)
		}()
		go func() {
			defer wg.Done()
			<-start
			svc.setAntigravityModelRateLimits(ctx, repo, &staleReqY, "gemini-3.1-flash-image", "[req-Y]", http.StatusTooManyRequests, resetAt, false)
		}()
		close(start)
		wg.Wait()

		require.NotNil(t, cache.latestAccount)
		require.Equal(t, 2, cache.writes, "only repository DB re-read syncs should write scheduler cache, never stale request snapshots")
		limits, ok := cache.latestAccount.Extra[modelRateLimitsKey].(map[string]any)
		require.True(t, ok)
		require.Contains(t, limits, "claude-sonnet-4-5", "round %d: model X must survive concurrent model Y write", round)
		require.Contains(t, limits, "gemini-3.1-flash-image", "round %d: model Y must survive concurrent model X write", round)

		// Local copies updated via COW for each request independently.
		require.True(t, staleReqX.isModelRateLimitedWithContext(ctx, "claude-sonnet-4-5"))
		require.True(t, staleReqY.isModelRateLimitedWithContext(ctx, "gemini-3.1-flash-image"))
	}
}

// ============================================================================
// Regression Group 7 (P2-02):
// Image INTERNAL 500 + overages available credits: fault cooldown still blocks
// the image model (both scheduler & retryLoop pre-check), text models remain
// available, quota cooldown still allows overages, and write failure skips info log.
// ============================================================================
func TestAntigravityInternal500Image_OveragesDoesNotBypassFaultCooldown(t *testing.T) {
	ctx := context.Background()
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	antigravity.BaseURLs = []string{"https://ag-internal500-overages.test"}
	t.Cleanup(func() { antigravity.BaseURLs = oldBaseURLs })

	t.Run("image INTERNAL500 fault cooldown is not bypassed by overages while text models stay schedulable", func(t *testing.T) {
		repo := &w1FixRepo{}
		upstream := &queuedHTTPUpstreamStub{}
		svc := &AntigravityGatewayService{
			accountRepo:  repo,
			httpUpstream: upstream,
		}
		account := &Account{
			ID:          761,
			Name:        "ag-overages-img500",
			Platform:    PlatformAntigravity,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"allow_overages": true,
			},
		}

		svc.handleInternal500ForModel(ctx, "[test]", account, "gemini-3.1-flash-image")

		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gemini-3.1-flash-image", repo.modelRateLimitCalls[0].scope)
		require.Equal(t, antigravityInternal500ImageReason, repo.modelRateLimitCalls[0].reason)

		require.False(t, account.isCreditsExhausted(), "overages credits are available")
		require.False(t, account.IsSchedulableForModelWithContext(ctx, "gemini-3.1-flash-image"),
			"overages must NOT bypass image INTERNAL500 fault cooldown")
		require.True(t, account.IsSchedulableForModelWithContext(ctx, "gemini-4-argon-high"),
			"text models must stay available")
		require.True(t, account.IsSchedulableForModelWithContext(ctx, "gemini-3.8-flash"),
			"text models must stay available")

		// Retry loop pre-check must also switch account instead of injecting credits.
		_, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{
			ctx:            ctx,
			prefix:         "[test]",
			account:        account,
			accessToken:    "token",
			action:         "streamGenerateContent",
			body:           []byte(`{"model":"gemini-3.1-flash-image","request":{}}`),
			httpUpstream:   upstream,
			requestedModel: "gemini-3.1-flash-image",
		})
		var switchErr *AntigravityAccountSwitchError
		require.ErrorAs(t, err, &switchErr)
		require.Zero(t, upstream.callCount, "fault-cooled image model must not inject credits or hit upstream")
	})

	t.Run("quota cooldown on image model still allows overages bypass", func(t *testing.T) {
		account := &Account{
			ID:          762,
			Name:        "ag-overages-quota",
			Platform:    PlatformAntigravity,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"allow_overages": true,
				modelRateLimitsKey: map[string]any{
					"gemini-3.1-flash-image": map[string]any{
						"rate_limited_at":     time.Now().UTC().Format(time.RFC3339),
						"rate_limit_reset_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
					},
				},
			},
		}
		require.True(t, account.IsSchedulableForModelWithContext(ctx, "gemini-3.1-flash-image"),
			"normal quota cooldown must still allow overages credits")
	})

	t.Run("write failure suppresses internal500_image_model_cooldown info log", func(t *testing.T) {
		var logBuf bytes.Buffer
		prevLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})))
		t.Cleanup(func() { slog.SetDefault(prevLogger) })

		repo := &w1FixRepo{modelRateLimitErr: errors.New("db unavailable")}
		svc := &AntigravityGatewayService{accountRepo: repo}
		account := &Account{ID: 763, Name: "ag-fail", Platform: PlatformAntigravity}

		svc.handleInternal500ForModel(ctx, "[test]", account, "gemini-3.1-flash-image")

		require.NotContains(t, logBuf.String(), "internal500_image_model_cooldown",
			"info log must only be emitted when persistence succeeds")
		require.False(t, account.isModelRateLimitedWithContext(ctx, "gemini-3.1-flash-image"))
	})
}

// ============================================================================
// Regression Group 8 (P2-03 + P2-06):
// Huge env var overflow fallback (e.g. 9223372037) + persistOpenAI429PlanType
// shared Credentials map COW -race test.
// ============================================================================
func TestInternal500OverflowEnvFallbackAndPersistOpenAI429PlanTypeCOWRace(t *testing.T) {
	t.Run("overflow env values safely fall back to default positive durations", func(t *testing.T) {
		maxSafeSeconds := strconv.FormatInt(math.MaxInt64/int64(time.Second), 10)
		overflowSeconds := strconv.FormatInt(math.MaxInt64/int64(time.Second)+1, 10) // 9223372037

		for _, bad := range []string{overflowSeconds, "9223372037", "99999999999999999999"} {
			t.Setenv(internal500ImageCooldownEnv, bad)
			t.Setenv(internal500Tier1Env, bad)
			t.Setenv(internal500Tier2Env, bad)
			t.Setenv(antigravityFallbackSecondsEnv, bad)

			require.Equal(t, defaultInternal500ImageCooldown, internal500ImageCooldown(), "env=%s", bad)
			tier1, tier2, _ := internal500PenaltyTiers()
			require.Equal(t, internal500PenaltyTier1Duration, tier1, "env=%s", bad)
			require.Equal(t, internal500PenaltyTier2Duration, tier2, "env=%s", bad)
			_, ok := antigravityFallbackCooldownSeconds()
			require.False(t, ok, "env=%s", bad)
		}

		t.Setenv(internal500ImageCooldownEnv, maxSafeSeconds)
		got := internal500ImageCooldown()
		require.Positive(t, got)
		require.Equal(t, time.Duration(math.MaxInt64/int64(time.Second))*time.Second, got)
	})

	t.Run("persistOpenAI429PlanType COW prevents data race on shared Credentials map", func(t *testing.T) {
		repo := &w1FixRepo{}
		sharedCreds := map[string]any{
			"access_token": "tok-shared",
			"plan_type":    "free",
		}
		master := Account{
			ID:          771,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Credentials: sharedCreds,
		}
		body := []byte(`{"error":{"type":"usage_limit_reached","plan_type":"plus"}}`)

		const workers = 32
		const iterations = 40
		start := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				for i := 0; i < iterations; i++ {
					candidate := master
					if id%2 == 0 {
						if candidate.GetCredential("plan_type") != "free" {
							t.Error("shared reader observed mutated master Credentials")
							return
						}
						continue
					}
					persistOpenAI429PlanType(context.Background(), repo, &candidate, body)
					if candidate.GetCredential("plan_type") != "plus" {
						t.Error("writer copy did not receive updated plan_type")
						return
					}
				}
			}(w)
		}
		close(start)
		wg.Wait()

		require.Equal(t, "free", sharedCreds["plan_type"], "shared master Credentials map must never be mutated in place")
		require.Equal(t, "free", master.GetCredential("plan_type"))
	})
}
