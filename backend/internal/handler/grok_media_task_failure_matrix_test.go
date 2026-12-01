package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type trackingGrokMediaConcurrencyCache struct {
	*concurrencyCacheMock
	mu              sync.Mutex
	accountAcquires map[int64]int
	accountReleases map[int64]int
}

func newTrackingGrokMediaConcurrencyCache() *trackingGrokMediaConcurrencyCache {
	c := &trackingGrokMediaConcurrencyCache{
		accountAcquires: make(map[int64]int),
		accountReleases: make(map[int64]int),
	}
	c.concurrencyCacheMock = &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(_ context.Context, accountID int64, _ int, _ string) (bool, error) {
			c.mu.Lock()
			c.accountAcquires[accountID]++
			c.mu.Unlock()
			return true, nil
		},
	}
	return c
}

func (c *trackingGrokMediaConcurrencyCache) ReleaseAccountSlot(_ context.Context, accountID int64, _ string) error {
	c.mu.Lock()
	c.accountReleases[accountID]++
	c.mu.Unlock()
	return nil
}

func (c *trackingGrokMediaConcurrencyCache) counts(accountID int64) (acquired, released int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accountAcquires[accountID], c.accountReleases[accountID]
}

type grokMediaProbeFunc func(context.Context, int64) (bool, string, error)

func (f grokMediaProbeFunc) ProbeMediaEligibility(ctx context.Context, accountID int64) (bool, string, error) {
	return f(ctx, accountID)
}

func TestGrokMediaEligibilityRejectionAndPanicReleaseAccountSlotOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		unobservedID int64 = 95001
		backupID     int64 = 95002
		groupID      int64 = 95000
		origin             = "https://media-slot-fixture.invalid"
	)

	newOAuthAccount := func(id int64, priority int) service.Account {
		return service.Account{
			ID: id, GroupIDs: []int64{groupID}, Priority: priority,
			Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{
				"access_token":  "fixture-token",
				"refresh_token": "fixture-rt",
				"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
				"base_url":      origin,
			},
		}
	}
	newAPIKeyAccount := func(id int64, priority int) service.Account {
		return service.Account{
			ID: id, GroupIDs: []int64{groupID}, Priority: priority,
			Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "fixture-key", "base_url": origin},
		}
	}

	build := func(accounts []service.Account, prober grokMediaEligibilityProber, upstream ac57VideoUpstream) (*OpenAIGatewayHandler, *trackingGrokMediaConcurrencyCache) {
		cfg := &config.Config{RunMode: config.RunModeSimple}
		cfg.Gateway.MaxAccountSwitches = 2
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		cache := newTrackingGrokMediaConcurrencyCache()
		concurrency := service.NewConcurrencyService(cache)
		repo := &openAIWSSilentRetryAccountRepoStub{accounts: accounts}
		usage := &streamBillingUsageLogRepo{}
		gateway := service.NewOpenAIGatewayService(
			repo, usage, nil, nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
		h.SetGrokMediaEligibilityProber(prober)
		return h, cache
	}

	invoke := func(h *OpenAIGatewayHandler) *httptest.ResponseRecorder {
		gid := groupID
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"grok-imagine-image","prompt":"sunrise"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 95003, GroupID: &gid,
			Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
			User:  &service.User{ID: 95004, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 95004, Concurrency: 1})
		h.GrokImages(c)
		return rec
	}

	t.Run("rejected unobserved account releases slot before switching to backup", func(t *testing.T) {
		var probeCalls int
		prober := grokMediaProbeFunc(func(_ context.Context, id int64) (bool, string, error) {
			probeCalls++
			require.Equal(t, unobservedID, id)
			return false, "billing_free_tier", nil
		})
		var dispatched []int64
		upstream := ac57VideoUpstream(func(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
			dispatched = append(dispatched, id)
			_, _ = io.ReadAll(req.Body)
			_ = req.Body.Close()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"url":"https://images.invalid/ok.png"}]}`)),
			}, nil
		})

		h, cache := build([]service.Account{newOAuthAccount(unobservedID, 1), newAPIKeyAccount(backupID, 2)}, prober, upstream)
		rec := invoke(h)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, probeCalls)
		require.Equal(t, []int64{backupID}, dispatched)
		acq1, rel1 := cache.counts(unobservedID)
		require.Equal(t, 1, acq1)
		require.Equal(t, 1, rel1, "rejected unobserved account must release its acquired concurrency slot exactly once")
		acq2, rel2 := cache.counts(backupID)
		require.Equal(t, 1, acq2)
		require.Equal(t, 1, rel2)
	})

	t.Run("all candidates rejected releases every slot and returns 503", func(t *testing.T) {
		prober := grokMediaProbeFunc(func(_ context.Context, _ int64) (bool, string, error) {
			return false, "billing_unobserved", errors.New("probe transport failure")
		})
		upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
			t.Fatal("ineligible accounts must never dispatch upstream")
			return nil, nil
		})

		h, cache := build([]service.Account{newOAuthAccount(unobservedID, 1), newOAuthAccount(backupID, 2)}, prober, upstream)
		rec := invoke(h)

		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
		require.Equal(t, "grok_media_no_eligible_account", gjson.Get(rec.Body.String(), "error.type").String())
		for _, id := range []int64{unobservedID, backupID} {
			acq, rel := cache.counts(id)
			require.Equal(t, 1, acq)
			require.Equal(t, 1, rel, "account %d must release slot on eligibility exhaustion", id)
		}
	})

	t.Run("panic during eligibility probe still releases acquired slot once", func(t *testing.T) {
		prober := grokMediaProbeFunc(func(context.Context, int64) (bool, string, error) {
			panic("synthetic prober panic")
		})
		upstream := ac57VideoUpstream(func(*http.Request, string, int64, int) (*http.Response, error) {
			t.Fatal("panicking prober must not dispatch upstream")
			return nil, nil
		})

		h, cache := build([]service.Account{newOAuthAccount(unobservedID, 1)}, prober, upstream)
		rec := invoke(h)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		acq, rel := cache.counts(unobservedID)
		require.Equal(t, 1, acq)
		require.Equal(t, 1, rel, "panicking eligibility probe must still release acquired slot once")
	})
}

func TestGrokMediaImageEmptyResponseFailoverAndPressure429NoCooldown(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID int64 = 95101
		backupID  int64 = 95102
		groupID   int64 = 95100
		origin          = "https://media-failover-fixture.invalid"
	)

	t.Run("empty 200 image response fails over and bills only successful backup", func(t *testing.T) {
		gid := groupID
		repo := &grokPoolHandlerAccountRepo{
			openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{
				accounts: []service.Account{
					{
						ID: primaryID, GroupIDs: []int64{gid}, Priority: 1,
						Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
						Status: service.StatusActive, Schedulable: true, Concurrency: 1,
						Credentials: map[string]any{"api_key": "fixture-1", "base_url": origin},
					},
					{
						ID: backupID, GroupIDs: []int64{gid}, Priority: 2,
						Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
						Status: service.StatusActive, Schedulable: true, Concurrency: 1,
						Credentials: map[string]any{"api_key": "fixture-2", "base_url": origin},
					},
				},
			},
		}
		var calls []int64
		upstream := ac57VideoUpstream(func(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
			calls = append(calls, id)
			_, _ = io.ReadAll(req.Body)
			_ = req.Body.Close()
			if len(calls) == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"size":"1024x1024"}]}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"url":"https://images.invalid/real.png","size":"1024x1024"}]}`)),
			}, nil
		})
		cfg := &config.Config{RunMode: config.RunModeSimple}
		cfg.Gateway.MaxAccountSwitches = 2
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		cache := newTrackingGrokMediaConcurrencyCache()
		concurrency := service.NewConcurrencyService(cache)
		usage := &streamBillingUsageLogRepo{}
		gateway := service.NewOpenAIGatewayService(
			repo, usage, nil, nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"grok-imagine-image","prompt":"mountains"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 95103, GroupID: &gid,
			Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
			User:  &service.User{ID: 95104, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 95104, Concurrency: 1})
		h.GrokImages(c)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, []int64{primaryID, backupID}, calls)
		logs := usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, backupID, logs[0].AccountID)
		require.Equal(t, 1, logs[0].ImageCount)
		for _, id := range []int64{primaryID, backupID} {
			acq, rel := cache.counts(id)
			require.Equal(t, 1, acq)
			require.Equal(t, 1, rel)
		}
	})

	t.Run("retryable media pressure 429 is request-scoped with no account cooldown", func(t *testing.T) {
		gid := groupID
		repo := &grokPoolHandlerAccountRepo{
			openAIWSSilentRetryAccountRepoStub: openAIWSSilentRetryAccountRepoStub{
				accounts: []service.Account{
					{
						ID: primaryID, GroupIDs: []int64{gid}, Priority: 1,
						Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
						Status: service.StatusActive, Schedulable: true, Concurrency: 1,
						Credentials: map[string]any{"api_key": "fixture-1", "base_url": origin},
					},
				},
			},
		}
		var calls int
		upstream := ac57VideoUpstream(func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
			calls++
			_, _ = io.ReadAll(req.Body)
			_ = req.Body.Close()
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Content-Type": {"application/json"}, "Retry-After": {"7"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"model_capacity","message":"model capacity exceeded"}}`)),
			}, nil
		})
		cfg := &config.Config{RunMode: config.RunModeSimple}
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		cache := newTrackingGrokMediaConcurrencyCache()
		concurrency := service.NewConcurrencyService(cache)
		usage := &streamBillingUsageLogRepo{}
		gateway := service.NewOpenAIGatewayService(
			repo, usage, nil, nil, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"grok-imagine-image","prompt":"ocean"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 95103, GroupID: &gid,
			Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
			User:  &service.User{ID: 95104, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 95104, Concurrency: 1})
		h.GrokImages(c)

		require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
		require.Equal(t, "7", rec.Header().Get("Retry-After"))
		require.Equal(t, 3, calls, "retryable media pressure performs bounded same-account retries")
		require.Empty(t, repo.tempUnschedCalls[primaryID])
		require.Zero(t, repo.rateLimitCalls[primaryID])
		require.Empty(t, usage.snapshot())
		acq, rel := cache.counts(primaryID)
		require.Equal(t, 3, acq)
		require.Equal(t, 3, rel)
	})
}

type taskMatrixVideoBindingRepo struct {
	*streamBillingUsageLogRepo
	mu                 sync.Mutex
	binding            *service.GrokVideoTaskBinding
	observeErr         error
	observeCalls       int
	firstObservedAt    time.Time
	settlementAttempts int
}

func (r *taskMatrixVideoBindingRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) error {
	return nil
}

func (r *taskMatrixVideoBindingRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*service.GrokVideoTaskBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.binding == nil {
		return nil, service.ErrUsageLogNotFound
	}
	cp := *r.binding
	if r.binding.Billing != nil {
		b := *r.binding.Billing
		cp.Billing = &b
	}
	return &cp, nil
}

func (r *taskMatrixVideoBindingRepo) ObserveGrokVideoTaskCompletion(_ context.Context, _, _ int64, _ *int64, _ string, _ int64, observed time.Time) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observeCalls++
	if r.observeErr != nil {
		return time.Time{}, r.observeErr
	}
	if r.firstObservedAt.IsZero() {
		r.firstObservedAt = observed
	}
	r.binding.FirstCompletedAt = r.firstObservedAt
	return r.firstObservedAt, nil
}

type taskMatrixUserRepo struct {
	service.UserRepository
	user *service.User
}

func (r *taskMatrixUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	if r.user != nil && r.user.ID == id {
		cp := *r.user
		return &cp, nil
	}
	return nil, service.ErrUserNotFound
}

type taskMatrixUsageBillingRepo struct {
	mu          sync.Mutex
	calls       int
	requestIDs  []string
	seenApplied map[string]bool
}

func (r *taskMatrixUsageBillingRepo) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.requestIDs = append(r.requestIDs, cmd.RequestID)
	if r.seenApplied == nil {
		r.seenApplied = make(map[string]bool)
	}
	if r.seenApplied[cmd.RequestID] {
		return &service.UsageBillingApplyResult{Applied: false}, nil
	}
	r.seenApplied[cmd.RequestID] = true
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

func TestGrokVideoStatusTaskFailureMatrixAndConcurrentSettlement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		ownerID int64 = 95201
		groupID int64 = 95200
		keyID   int64 = 95202
		userID  int64 = 95203
		taskID        = "task-matrix-952"
		origin        = "https://video-matrix-fixture.invalid"
	)

	cases := []struct {
		name             string
		upstreamStatus   int
		upstreamLocation string
		upstreamBody     string
		observeErr       error
		wantHTTPStatus   int
		wantObserveCalls int
		wantBillingCalls int
	}{
		{
			name:           "pending status never settles",
			upstreamStatus: http.StatusOK,
			upstreamBody:   `{"id":"` + taskID + `","status":"pending"}`,
			wantHTTPStatus: http.StatusOK,
		},
		{
			name:           "failed status never settles",
			upstreamStatus: http.StatusOK,
			upstreamBody:   `{"id":"` + taskID + `","status":"failed","error":"render failed"}`,
			wantHTTPStatus: http.StatusOK,
		},
		{
			name:           "done without delivery URL never settles",
			upstreamStatus: http.StatusOK,
			upstreamBody:   `{"id":"` + taskID + `","status":"done"}`,
			wantHTTPStatus: http.StatusOK,
		},
		{
			name:           "URL-only without done status never settles",
			upstreamStatus: http.StatusOK,
			upstreamBody:   `{"id":"` + taskID + `","status":"in_progress","video":{"url":"https://vidgen.x.ai/videos/clip.mp4"}}`,
			wantHTTPStatus: http.StatusOK,
		},
		{
			name:             "upstream 302 redirect rejected fail-closed",
			upstreamStatus:   http.StatusFound,
			upstreamLocation: "https://evil.invalid/redirect.mp4",
			upstreamBody:     `{}`,
			wantHTTPStatus:   http.StatusBadGateway,
		},
		{
			name:           "untrusted video host rejected fail-closed",
			upstreamStatus: http.StatusOK,
			upstreamBody:   `{"id":"` + taskID + `","status":"done","video":{"url":"https://evil.invalid/videos/clip.mp4"}}`,
			wantHTTPStatus: http.StatusBadGateway,
		},
		{
			name:           "userinfo in vidgen URL rejected fail-closed",
			upstreamStatus: http.StatusOK,
			upstreamBody:   `{"id":"` + taskID + `","status":"done","video":{"url":"https://user:secret@vidgen.x.ai/videos/clip.mp4"}}`,
			wantHTTPStatus: http.StatusBadGateway,
		},
		{
			name:             "completion persistence error prevents settlement",
			upstreamStatus:   http.StatusOK,
			upstreamBody:     `{"id":"` + taskID + `","status":"done","video":{"url":"https://vidgen.x.ai/videos/clip.mp4"}}`,
			observeErr:       errors.New("transient completion db error"),
			wantHTTPStatus:   http.StatusOK,
			wantObserveCalls: 1,
			wantBillingCalls: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gid := groupID
			createdAt := time.Now().Add(-15 * time.Second).UTC()
			bindingRepo := &taskMatrixVideoBindingRepo{
				streamBillingUsageLogRepo: &streamBillingUsageLogRepo{},
				observeErr:                tc.observeErr,
				binding: &service.GrokVideoTaskBinding{
					AccountID: ownerID,
					CreatedAt: createdAt,
					Billing: &service.GrokVideoBillingSnapshot{
						Model: "grok-imagine-video", BillingModel: "grok-imagine-video",
						UpstreamModel: "grok-imagine-video", Resolution: "720p", Duration: 5,
					},
				},
			}
			billingRepo := &taskMatrixUsageBillingRepo{}
			accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
				ID: ownerID, GroupIDs: []int64{gid}, Platform: service.PlatformGrok,
				Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2,
				Credentials: map[string]any{"api_key": "fixture-video-key", "base_url": origin},
			}}}
			upstream := ac57VideoUpstream(func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				headers := http.Header{"Content-Type": {"application/json"}}
				if tc.upstreamLocation != "" {
					headers.Set("Location", tc.upstreamLocation)
				}
				return &http.Response{
					StatusCode: tc.upstreamStatus,
					Header:     headers,
					Body:       io.NopCloser(strings.NewReader(tc.upstreamBody)),
				}, nil
			})
			cfg := &config.Config{RunMode: config.RunModeStandard}
			userRepo := &taskMatrixUserRepo{user: &service.User{ID: userID, Status: service.StatusActive, Balance: 100}}
			billing := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			cache := newTrackingGrokMediaConcurrencyCache()
			concurrency := service.NewConcurrencyService(cache)
			gateway := service.NewOpenAIGatewayService(
				accounts, bindingRepo, billingRepo, userRepo, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billing, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Params = gin.Params{{Key: "request_id", Value: taskID}}
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/videos/"+taskID, nil)
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: keyID, GroupID: &gid,
				Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true, RateMultiplier: 1},
				User:  &service.User{ID: userID, Status: service.StatusActive, Balance: 100},
			})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 2})
			h.GrokVideoStatus(c)

			require.Equal(t, tc.wantHTTPStatus, rec.Code, rec.Body.String())
			require.Equal(t, tc.wantObserveCalls, bindingRepo.observeCalls)
			require.Equal(t, tc.wantBillingCalls, billingRepo.calls)
			acq, rel := cache.counts(ownerID)
			require.Equal(t, 1, acq)
			require.Equal(t, 1, rel)
		})
	}

	t.Run("concurrent done status polls settle with identical deterministic key and release all slots", func(t *testing.T) {
		gid := groupID
		createdAt := time.Now().Add(-12 * time.Second).UTC()
		bindingRepo := &taskMatrixVideoBindingRepo{
			streamBillingUsageLogRepo: &streamBillingUsageLogRepo{},
			binding: &service.GrokVideoTaskBinding{
				AccountID: ownerID,
				CreatedAt: createdAt,
				Billing: &service.GrokVideoBillingSnapshot{
					Model: "grok-imagine-video", BillingModel: "grok-imagine-video",
					UpstreamModel: "grok-imagine-video", Resolution: "720p", Duration: 5,
				},
			},
		}
		billingRepo := &taskMatrixUsageBillingRepo{}
		accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
			ID: ownerID, GroupIDs: []int64{gid}, Platform: service.PlatformGrok,
			Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 4,
			Credentials: map[string]any{"api_key": "fixture-video-key", "base_url": origin},
		}}}
		var upstreamCalls atomic.Int32
		upstream := ac57VideoUpstream(func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
			upstreamCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"` + taskID + `","status":"done","video":{"url":"https://vidgen.x.ai/videos/clip.mp4"}}`)),
			}, nil
		})
		cfg := &config.Config{RunMode: config.RunModeStandard}
		userRepo := &taskMatrixUserRepo{user: &service.User{ID: userID, Status: service.StatusActive, Balance: 100}}
		billing := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(billing.Stop)
		cache := newTrackingGrokMediaConcurrencyCache()
		concurrency := service.NewConcurrencyService(cache)
		gateway := service.NewOpenAIGatewayService(
			accounts, bindingRepo, billingRepo, userRepo, nil, nil, nil, cfg, nil, concurrency,
			service.NewBillingService(cfg, nil), nil, billing, upstream,
			&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		)
		h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

		const workers = 4
		start := make(chan struct{})
		var wg sync.WaitGroup
		codes := make([]int, workers)
		urls := make([]string, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Params = gin.Params{{Key: "request_id", Value: taskID}}
				c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/videos/"+taskID, nil)
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: keyID, GroupID: &gid,
					Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true, RateMultiplier: 1},
					User:  &service.User{ID: userID, Status: service.StatusActive, Balance: 100},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 4})
				h.GrokVideoStatus(c)
				codes[idx] = rec.Code
				urls[idx] = gjson.Get(rec.Body.String(), "video.url").String()
			}(i)
		}
		close(start)
		wg.Wait()

		for i := 0; i < workers; i++ {
			require.Equal(t, http.StatusOK, codes[i])
			require.Equal(t, "/v1/videos/"+taskID+"/content", urls[i])
		}
		require.Equal(t, int32(workers), upstreamCalls.Load())
		require.Eventually(t, func() bool {
			billingRepo.mu.Lock()
			defer billingRepo.mu.Unlock()
			return billingRepo.calls == workers
		}, 2*time.Second, 10*time.Millisecond)
		billingRepo.mu.Lock()
		require.Len(t, billingRepo.seenApplied, 1, "all concurrent polls must collapse onto one deterministic grok-video settlement key")
		for _, id := range billingRepo.requestIDs {
			require.True(t, strings.HasPrefix(id, "grok-video:"))
			require.Equal(t, billingRepo.requestIDs[0], id)
		}
		billingRepo.mu.Unlock()
		acq, rel := cache.counts(ownerID)
		require.Equal(t, workers, acq)
		require.Equal(t, workers, rel)
	})
}
