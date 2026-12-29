//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type quotaAutoPauseSettingRepoStub struct {
	mu       sync.Mutex
	values   map[string]string
	getErr   error
	setErr   error
	getCalls int
	setCalls int
}

func (r *quotaAutoPauseSettingRepoStub) Get(ctx context.Context, key string) (*Setting, error) {
	v, err := r.GetValue(ctx, key)
	if err != nil {
		return nil, err
	}
	return &Setting{Key: key, Value: v}, nil
}

func (r *quotaAutoPauseSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getCalls++
	if r.getErr != nil {
		return "", r.getErr
	}
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *quotaAutoPauseSettingRepoStub) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setCalls++
	if r.setErr != nil {
		return r.setErr
	}
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	return nil
}

func (r *quotaAutoPauseSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *quotaAutoPauseSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setErr != nil {
		return r.setErr
	}
	if r.values == nil {
		r.values = map[string]string{}
	}
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *quotaAutoPauseSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *quotaAutoPauseSettingRepoStub) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

func TestOpenAIAccountScheduler_QuotaAutoPause5h7dDisableAndCanonicalReset(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Format(time.RFC3339)
	future := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Minute).Format(time.RFC3339)

	cases := []struct {
		name     string
		global   OpsOpenAIAccountQuotaAutoPauseSettings
		extra    map[string]any
		wantID   int64
	}{
		{
			name:   "auto pause by 5h threshold",
			extra:  map[string]any{"codex_5h_used_percent": 95.0, "auto_pause_5h_threshold": 0.95, "codex_usage_updated_at": fresh, "codex_5h_reset_at": future},
			wantID: 35002,
		},
		{
			name:   "allows below 5h threshold",
			extra:  map[string]any{"codex_5h_used_percent": 80.0, "auto_pause_5h_threshold": 0.95, "codex_usage_updated_at": fresh, "codex_5h_reset_at": future},
			wantID: 35001,
		},
		{
			name:   "auto pause by 7d threshold",
			extra:  map[string]any{"codex_7d_used_percent": 95.0, "auto_pause_7d_threshold": 0.95, "codex_usage_updated_at": fresh, "codex_7d_reset_at": future},
			wantID: 35002,
		},
		{
			name:   "unconfigured threshold keeps legacy behavior",
			extra:  map[string]any{"codex_5h_used_percent": 99.0, "codex_7d_used_percent": 99.0, "codex_usage_updated_at": fresh},
			wantID: 35001,
		},
		{
			name:   "uses global default threshold",
			global: OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.95},
			extra:  map[string]any{"codex_5h_used_percent": 95.0, "codex_usage_updated_at": fresh, "codex_5h_reset_at": future},
			wantID: 35002,
		},
		{
			name:   "per account disable overrides global default",
			global: OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.95},
			extra:  map[string]any{"codex_5h_used_percent": 99.0, "auto_pause_5h_disabled": true, "codex_usage_updated_at": fresh, "codex_5h_reset_at": future},
			wantID: 35001,
		},
		{
			name:   "per window disable is scoped",
			extra:  map[string]any{"codex_5h_used_percent": 99.0, "codex_7d_used_percent": 99.0, "auto_pause_5h_disabled": true, "auto_pause_7d_threshold": 0.95, "codex_usage_updated_at": fresh},
			wantID: 35002,
		},
		{
			name:   "stale window reset skips pause",
			extra:  map[string]any{"codex_5h_used_percent": 99.0, "auto_pause_5h_threshold": 0.95, "codex_5h_reset_at": past, "codex_usage_updated_at": fresh},
			wantID: 35001,
		},
		{
			name:   "canonical raw primary=5h window pauses 5h independently",
			extra:  map[string]any{"codex_primary_used_percent": 96.0, "codex_primary_window_minutes": 300, "codex_primary_reset_at": future, "auto_pause_5h_threshold": 0.95, "codex_usage_updated_at": fresh},
			wantID: 35002,
		},
		{
			name:   "limit mode removed: usage_5h/auto_pause_5h_limit ignored without used_percent",
			extra:  map[string]any{"usage_5h": 100.0, "auto_pause_5h_limit": 100.0, "auto_pause_5h_threshold": 0.95},
			wantID: 35001,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.global.DefaultThreshold5h > 0 || tc.global.DefaultThreshold7d > 0 {
				ctx = withOpenAIQuotaAutoPauseSettings(ctx, tc.global)
			}
			primary := Account{
				ID: 35001, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
				Extra: tc.extra,
			}
			secondary := Account{
				ID: 35002, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5,
			}
			svc := &OpenAIGatewayService{
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{primary, secondary}},
				cfg:         &config.Config{},
			}
			account, err := svc.SelectAccountForModelWithExclusions(ctx, nil, "", "gpt-5.1", nil)
			require.NoError(t, err)
			require.NotNil(t, account)
			require.Equal(t, tc.wantID, account.ID)
		})
	}
}

func TestOpenAIAccountScheduler_QuotaAutoPauseTopKExcludesPaused(t *testing.T) {
	ctx := context.Background()
	groupID := int64(110)
	now := time.Now().UTC()
	accounts := []Account{
		{
			ID: 37001, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
			GroupIDs: []int64{groupID},
			Extra: map[string]any{
				"codex_5h_used_percent":   96.0,
				"auto_pause_5h_threshold": 0.95,
				"codex_usage_updated_at":  now.Format(time.RFC3339),
				"codex_5h_reset_at":       now.Add(time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID: 37002, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5,
			GroupIDs: []int64{groupID},
		},
	}

	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 0.4
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Load = 1.0
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Queue = 1.0

	concurrencyCache := schedulerTestConcurrencyCache{
		loadMap: map[int64]*AccountLoadInfo{
			37001: {AccountID: 37001, LoadRate: 5, WaitingCount: 0},
			37002: {AccountID: 37002, LoadRate: 5, WaitingCount: 0},
		},
		acquireResults: map[int64]bool{37002: true},
	}

	svc := &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
		cache:              &schedulerTestGatewayCache{},
		cfg:                cfg,
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
		concurrencyService: NewConcurrencyService(concurrencyCache),
	}

	selection, decision, err := svc.SelectAccountWithScheduler(
		ctx, &groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false,
	)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(37002), selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
	require.Equal(t, 1, decision.CandidateCount)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestOpenAIAccountScheduler_PreviousResponseTwoStageQuotaAutoPause(t *testing.T) {
	ctx := context.Background()
	groupID := int64(23)
	now := time.Now().UTC()
	fresh := now.Format(time.RFC3339)
	future := now.Add(time.Hour).Format(time.RFC3339)

	t.Run("stage 1 snapshot quota pause preserves binding", func(t *testing.T) {
		account := Account{
			ID: 77, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 2,
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"codex_5h_used_percent":                         96.0,
				"auto_pause_5h_threshold":                       0.95,
				"codex_usage_updated_at":                        fresh,
				"codex_5h_reset_at":                             future,
			},
		}
		cache := &stubGatewayCache{}
		store := NewOpenAIWSStateStore(cache)
		svc := &OpenAIGatewayService{
			accountRepo:        stubOpenAIAccountRepo{accounts: []Account{account}},
			cache:              cache,
			cfg:                newOpenAIWSV2TestConfig(),
			concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			openaiWSStateStore: store,
		}

		require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_prev_quota_s1", account.ID, time.Hour))
		selection, err := svc.SelectAccountByPreviousResponseID(ctx, &groupID, "resp_prev_quota_s1", "gpt-5.1", nil, false)
		require.NoError(t, err)
		require.Nil(t, selection)

		boundID, getErr := store.GetResponseAccount(ctx, groupID, "resp_prev_quota_s1")
		require.NoError(t, getErr)
		require.Equal(t, account.ID, boundID)
	})

	t.Run("stage 2 DB recheck quota pause preserves binding", func(t *testing.T) {
		staleSnapshot := &Account{
			ID: 78, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 2,
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"codex_5h_used_percent":                         50.0,
				"auto_pause_5h_threshold":                       0.95,
				"codex_usage_updated_at":                        fresh,
				"codex_5h_reset_at":                             future,
			},
		}
		dbAccount := Account{
			ID: 78, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 2,
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"codex_5h_used_percent":                         97.0,
				"auto_pause_5h_threshold":                       0.95,
				"codex_usage_updated_at":                        fresh,
				"codex_5h_reset_at":                             future,
			},
		}
		cache := &stubGatewayCache{}
		store := NewOpenAIWSStateStore(cache)
		snapshotCache := &openAISnapshotCacheStub{
			accountsByID: map[int64]*Account{dbAccount.ID: staleSnapshot},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        stubOpenAIAccountRepo{accounts: []Account{dbAccount}},
			cache:              cache,
			cfg:                newOpenAIWSV2TestConfig(),
			concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			openaiWSStateStore: store,
			schedulerSnapshot:  &SchedulerSnapshotService{cache: snapshotCache},
		}

		require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_prev_quota_s2", dbAccount.ID, time.Hour))
		selection, err := svc.SelectAccountByPreviousResponseID(ctx, &groupID, "resp_prev_quota_s2", "gpt-5.1", nil, false)
		require.NoError(t, err)
		require.Nil(t, selection)

		boundID, getErr := store.GetResponseAccount(ctx, groupID, "resp_prev_quota_s2")
		require.NoError(t, getErr)
		require.Equal(t, dbAccount.ID, boundID)
	})
}

func TestSettingService_OpenAIQuotaAutoPauseSWRWarmWriteThroughAndErrorSafety(t *testing.T) {
	t.Run("warm and cached read", func(t *testing.T) {
		repo := &quotaAutoPauseSettingRepoStub{
			values: map[string]string{
				SettingKeyOpsAdvancedSettings: `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.95,"default_threshold_7d":0.9}}`,
			},
		}
		svc := NewSettingService(repo, &config.Config{})
		warmed := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, 0.95, warmed.DefaultThreshold5h)
		require.Equal(t, 0.9, warmed.DefaultThreshold7d)
		require.Equal(t, 1, repo.getCalls)

		cached := svc.GetOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, warmed, cached)
		require.Equal(t, 1, repo.getCalls, "warm cache hit must not touch DB")
	})

	t.Run("cold cache Get is non-blocking", func(t *testing.T) {
		repo := &quotaAutoPauseSettingRepoStub{
			values: map[string]string{
				SettingKeyOpsAdvancedSettings: `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.7}}`,
			},
		}
		svc := NewSettingService(repo, &config.Config{})
		start := time.Now()
		got := svc.GetOpenAIQuotaAutoPauseSettings(context.Background())
		require.Less(t, time.Since(start), 50*time.Millisecond)
		require.Equal(t, OpsOpenAIAccountQuotaAutoPauseSettings{}, got)
	})

	t.Run("write-through Set is visible immediately", func(t *testing.T) {
		svc := NewSettingService(&quotaAutoPauseSettingRepoStub{}, &config.Config{})
		svc.SetOpenAIQuotaAutoPauseSettings(OpsOpenAIAccountQuotaAutoPauseSettings{
			DefaultThreshold5h: 0.88,
			DefaultThreshold7d: 0.77,
		})
		got := svc.GetOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, 0.88, got.DefaultThreshold5h)
		require.Equal(t, 0.77, got.DefaultThreshold7d)
	})

	t.Run("storage and JSON errors never forge off defaults over confirmed cache", func(t *testing.T) {
		repo := &quotaAutoPauseSettingRepoStub{
			values: map[string]string{
				SettingKeyOpsAdvancedSettings: `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.85,"default_threshold_7d":0.8}}`,
			},
		}
		svc := NewSettingService(repo, &config.Config{})
		warmed := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, 0.85, warmed.DefaultThreshold5h)

		// Storage read error must keep confirmed value.
		repo.mu.Lock()
		repo.getErr = errors.New("db unavailable")
		repo.mu.Unlock()
		afterDBErr := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, 0.85, afterDBErr.DefaultThreshold5h)
		require.Equal(t, 0.8, afterDBErr.DefaultThreshold7d)

		// Corrupt JSON must also keep confirmed value rather than forging zeroes.
		repo.mu.Lock()
		repo.getErr = nil
		repo.values[SettingKeyOpsAdvancedSettings] = `{corrupt json`
		repo.mu.Unlock()
		afterCorrupt := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, 0.85, afterCorrupt.DefaultThreshold5h)
		require.Equal(t, 0.8, afterCorrupt.DefaultThreshold7d)

		// refreshCachedSettings expires TTL without wiping confirmed settings.
		svc.refreshCachedSettings(&SystemSettings{})
		stale := svc.GetOpenAIQuotaAutoPauseSettings(context.Background())
		require.Equal(t, 0.85, stale.DefaultThreshold5h)
		require.Equal(t, 0.8, stale.DefaultThreshold7d)
	})
}

func TestOpsSettings_OpenAIQuotaAutoPauseValidationAndSinkWriteThrough(t *testing.T) {
	repo := &quotaAutoPauseSettingRepoStub{values: map[string]string{}}
	settingSvc := NewSettingService(repo, &config.Config{})
	opsSvc := &OpsService{settingRepo: repo}
	opsSvc.SetOpenAIQuotaAutoPauseSettingsSink(settingSvc.SetOpenAIQuotaAutoPauseSettings)

	// Defaults to 0/0.
	got, err := opsSvc.GetOpsAdvancedSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0.0, got.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.0, got.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	// Valid update persists and writes through to SettingService cache.
	cfg := defaultOpsAdvancedSettings()
	cfg.OpenAIAccountQuotaAutoPause = OpsOpenAIAccountQuotaAutoPauseSettings{
		DefaultThreshold5h: 0.92,
		DefaultThreshold7d: 0.85,
	}
	updated, err := opsSvc.UpdateOpsAdvancedSettings(context.Background(), cfg)
	require.NoError(t, err)
	require.Equal(t, 0.92, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.85, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)
	require.Equal(t, updated.OpenAIAccountQuotaAutoPause, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()))

	// Out-of-range values rejected without touching storage or cache.
	for _, invalid := range []OpsOpenAIAccountQuotaAutoPauseSettings{
		{DefaultThreshold5h: -0.01},
		{DefaultThreshold5h: 1.01},
		{DefaultThreshold7d: -1},
		{DefaultThreshold7d: 100},
		{DefaultThreshold5h: math.NaN()},
		{DefaultThreshold7d: math.Inf(1)},
	} {
		bad := defaultOpsAdvancedSettings()
		bad.OpenAIAccountQuotaAutoPause = invalid
		_, err := opsSvc.UpdateOpsAdvancedSettings(context.Background(), bad)
		require.Error(t, err)
	}
	require.Equal(t, 0.92, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()).DefaultThreshold5h)

	// Storage write failure must NOT push into cache sink.
	repo.mu.Lock()
	repo.setErr = errors.New("write failed")
	repo.mu.Unlock()
	next := defaultOpsAdvancedSettings()
	next.OpenAIAccountQuotaAutoPause = OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.5}
	_, err = opsSvc.UpdateOpsAdvancedSettings(context.Background(), next)
	require.Error(t, err)
	require.Equal(t, 0.92, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()).DefaultThreshold5h)

	// Legacy JSON without openai_account_quota_auto_pause backfills 0/0.
	repo.mu.Lock()
	repo.setErr = nil
	raw, _ := json.Marshal(map[string]any{"ignore_context_canceled": true, "auto_refresh_interval_seconds": 30})
	repo.values[SettingKeyOpsAdvancedSettings] = string(raw)
	repo.mu.Unlock()
	reloaded, err := opsSvc.GetOpsAdvancedSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0.0, reloaded.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.0, reloaded.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)
}
