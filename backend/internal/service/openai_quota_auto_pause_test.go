//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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

type blockingQuotaAutoPauseSettingRepo struct {
	*quotaAutoPauseSettingRepoStub
	entered chan struct{}
	release chan struct{}
	exited  chan struct{}
	once    sync.Once
	retVal  string
	retErr  error
}

func (r *blockingQuotaAutoPauseSettingRepo) GetValue(ctx context.Context, key string) (string, error) {
	blocked := false
	r.once.Do(func() {
		blocked = true
		close(r.entered)
		<-r.release
		if r.exited != nil {
			defer close(r.exited)
		}
	})
	if blocked {
		r.mu.Lock()
		r.getCalls++
		val, err := r.retVal, r.retErr
		r.mu.Unlock()
		return val, err
	}
	return r.quotaAutoPauseSettingRepoStub.GetValue(ctx, key)
}

type previousResponseRecheckAccountRepo struct {
	stubOpenAIAccountRepo
	getByIDErr error
}

func (r previousResponseRecheckAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	return r.stubOpenAIAccountRepo.GetByID(ctx, id)
}

type testJSONLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *testJSONLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *testJSONLogCapture) Records(t *testing.T) []map[string]any {
	t.Helper()
	c.mu.Lock()
	raw := bytes.TrimSpace(c.buf.Bytes())
	c.mu.Unlock()
	if len(raw) == 0 {
		return nil
	}
	lines := bytes.Split(raw, []byte("\n"))
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		require.NoError(t, json.Unmarshal(line, &rec))
		records = append(records, rec)
	}
	return records
}

func TestSettingService_OpenAIQuotaAutoPause_T01_StaleRefreshSuccessCannotOverwriteWriteThrough(t *testing.T) {
	t.Run("stale refresh success loses to SetOpenAIQuotaAutoPauseSettings", func(t *testing.T) {
		repo := &blockingQuotaAutoPauseSettingRepo{
			quotaAutoPauseSettingRepoStub: &quotaAutoPauseSettingRepoStub{},
			entered:                       make(chan struct{}),
			release:                       make(chan struct{}),
			retVal:                        `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.35,"default_threshold_7d":0.45}}`,
		}
		svc := NewSettingService(repo, &config.Config{})

		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.refreshOpenAIQuotaAutoPauseSettings(context.Background())
		}()

		<-repo.entered
		want := OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.91, DefaultThreshold7d: 0.84}
		svc.SetOpenAIQuotaAutoPauseSettings(want)

		close(repo.release)
		<-done

		cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
		require.True(t, ok)
		require.True(t, cached.known)
		require.Equal(t, want, cached.settings)
		require.Equal(t, want, svc.GetOpenAIQuotaAutoPauseSettings(context.Background()))
	})

	t.Run("stale ErrSettingNotFound loses to SetOpenAIQuotaAutoPauseSettings", func(t *testing.T) {
		repo := &blockingQuotaAutoPauseSettingRepo{
			quotaAutoPauseSettingRepoStub: &quotaAutoPauseSettingRepoStub{},
			entered:                       make(chan struct{}),
			release:                       make(chan struct{}),
			retErr:                        ErrSettingNotFound,
		}
		svc := NewSettingService(repo, &config.Config{})

		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.refreshOpenAIQuotaAutoPauseSettings(context.Background())
		}()

		<-repo.entered
		want := OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.88, DefaultThreshold7d: 0.72}
		svc.SetOpenAIQuotaAutoPauseSettings(want)

		close(repo.release)
		<-done

		cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
		require.True(t, ok)
		require.True(t, cached.known)
		require.Equal(t, want, cached.settings)
	})

	t.Run("stale refresh loses to refreshCachedSettings invalidation", func(t *testing.T) {
		repo := &blockingQuotaAutoPauseSettingRepo{
			quotaAutoPauseSettingRepoStub: &quotaAutoPauseSettingRepoStub{
				values: map[string]string{
					SettingKeyOpsAdvancedSettings: `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.95,"default_threshold_7d":0.90}}`,
				},
			},
			entered: make(chan struct{}),
			release: make(chan struct{}),
			retVal:  `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.20,"default_threshold_7d":0.25}}`,
		}
		svc := NewSettingService(repo, &config.Config{})
		svc.SetOpenAIQuotaAutoPauseSettings(OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.60, DefaultThreshold7d: 0.65})

		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.refreshOpenAIQuotaAutoPauseSettings(context.Background())
		}()

		<-repo.entered
		svc.refreshCachedSettings(&SystemSettings{})

		close(repo.release)
		<-done

		cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
		require.True(t, ok)
		require.True(t, cached.known)
		require.Equal(t, int64(0), cached.expiresAt, "stale refresh must not re-extend TTL after active invalidation")
		require.Equal(t, 0.60, cached.settings.DefaultThreshold5h)
		require.Equal(t, 0.65, cached.settings.DefaultThreshold7d)
	})
}

func TestSettingService_OpenAIQuotaAutoPause_T02_StaleRefreshDBErrorCannotOverwriteWriteThrough(t *testing.T) {
	t.Run("direct stale DB error loses to write-through", func(t *testing.T) {
		repo := &blockingQuotaAutoPauseSettingRepo{
			quotaAutoPauseSettingRepoStub: &quotaAutoPauseSettingRepoStub{},
			entered:                       make(chan struct{}),
			release:                       make(chan struct{}),
			retErr:                        errors.New("db connection timeout"),
		}
		svc := NewSettingService(repo, &config.Config{})

		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.refreshOpenAIQuotaAutoPauseSettings(context.Background())
		}()

		<-repo.entered
		want := OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.93, DefaultThreshold7d: 0.87}
		beforeSet := time.Now()
		svc.SetOpenAIQuotaAutoPauseSettings(want)

		close(repo.release)
		<-done

		cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
		require.True(t, ok)
		require.True(t, cached.known, "late DB error must never overwrite write-through with known=false")
		require.Equal(t, want, cached.settings)
		require.Greater(t, cached.expiresAt, beforeSet.Add(30*time.Second).UnixNano(), "late DB error must not shorten write-through cache TTL")
	})

	t.Run("SWR background DoChan stale DB error loses to write-through", func(t *testing.T) {
		capture := &testJSONLogCapture{}
		prevLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(capture, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(prevLogger) })

		repo := &blockingQuotaAutoPauseSettingRepo{
			quotaAutoPauseSettingRepoStub: &quotaAutoPauseSettingRepoStub{},
			entered:                       make(chan struct{}),
			release:                       make(chan struct{}),
			exited:                        make(chan struct{}),
			retErr:                        errors.New("swr db timeout"),
		}
		svc := NewSettingService(repo, &config.Config{})

		// Cold SWR Get spawns background DoChan refresh.
		require.Equal(t, OpsOpenAIAccountQuotaAutoPauseSettings{}, svc.GetOpenAIQuotaAutoPauseSettings(context.Background()))
		<-repo.entered

		want := OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.89, DefaultThreshold7d: 0.81}
		beforeSet := time.Now()
		svc.SetOpenAIQuotaAutoPauseSettings(want)

		close(repo.release)
		<-repo.exited

		// Wait deterministically for the background refresh to emit its structured warn log (which runs after commitError).
		require.Eventually(t, func() bool {
			return len(capture.Records(t)) > 0
		}, time.Second, 5*time.Millisecond)

		cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
		require.True(t, ok)
		require.True(t, cached.known)
		require.Equal(t, want, cached.settings)
		require.Greater(t, cached.expiresAt, beforeSet.Add(30*time.Second).UnixNano())
	})
}

func TestOpsSettings_OpenAIQuotaAutoPause_T03_T04_T05_PartialUpdatePreserveAndExplicitZero(t *testing.T) {
	floatPtr := func(v float64) *float64 { return &v }
	baseReq := func() *OpsAdvancedSettingsUpdateRequest {
		d := defaultOpsAdvancedSettings()
		return &OpsAdvancedSettingsUpdateRequest{
			DataRetention:                   d.DataRetention,
			Aggregation:                     d.Aggregation,
			IgnoreCountTokensErrors:         d.IgnoreCountTokensErrors,
			IgnoreContextCanceled:           d.IgnoreContextCanceled,
			IgnoreNoAvailableAccounts:       d.IgnoreNoAvailableAccounts,
			IgnoreInvalidApiKeyErrors:       d.IgnoreInvalidApiKeyErrors,
			IgnoreInsufficientBalanceErrors: d.IgnoreInsufficientBalanceErrors,
			DisplayOpenAITokenStats:         d.DisplayOpenAITokenStats,
			DisplayAlertEvents:              d.DisplayAlertEvents,
			AutoRefreshEnabled:              d.AutoRefreshEnabled,
			AutoRefreshIntervalSec:          d.AutoRefreshIntervalSec,
		}
	}

	repo := &quotaAutoPauseSettingRepoStub{values: map[string]string{}}
	settingSvc := NewSettingService(repo, &config.Config{})
	opsSvc := &OpsService{settingRepo: repo}
	opsSvc.SetOpenAIQuotaAutoPauseSettingsSink(settingSvc.SetOpenAIQuotaAutoPauseSettings)

	// Seed persisted 5h=0.92, 7d=0.84.
	seed := defaultOpsAdvancedSettings()
	seed.OpenAIAccountQuotaAutoPause = OpsOpenAIAccountQuotaAutoPauseSettings{
		DefaultThreshold5h: 0.92,
		DefaultThreshold7d: 0.84,
	}
	_, err := opsSvc.UpdateOpsAdvancedSettings(context.Background(), seed)
	require.NoError(t, err)

	// T03: Legacy PUT omitting openai_account_quota_auto_pause preserves both 5h and 7d.
	t03 := baseReq()
	t03.DisplayOpenAITokenStats = true
	t03.OpenAIAccountQuotaAutoPause = nil
	updated, err := opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), t03)
	require.NoError(t, err)
	require.True(t, updated.DisplayOpenAITokenStats)
	require.Equal(t, 0.92, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.84, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)
	require.Equal(t, updated.OpenAIAccountQuotaAutoPause, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()))

	// T04: Updating only 5h preserves 7d, and updating only 7d preserves 5h.
	t04a := baseReq()
	t04a.OpenAIAccountQuotaAutoPause = &OpsOpenAIAccountQuotaAutoPauseUpdateRequest{
		DefaultThreshold5h: floatPtr(0.75),
	}
	updated, err = opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), t04a)
	require.NoError(t, err)
	require.Equal(t, 0.75, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.84, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	t04b := baseReq()
	t04b.OpenAIAccountQuotaAutoPause = &OpsOpenAIAccountQuotaAutoPauseUpdateRequest{
		DefaultThreshold7d: floatPtr(0.68),
	}
	updated, err = opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), t04b)
	require.NoError(t, err)
	require.Equal(t, 0.75, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.68, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	// T05: Explicit 0 disables only the targeted window while preserving the other.
	t05a := baseReq()
	t05a.OpenAIAccountQuotaAutoPause = &OpsOpenAIAccountQuotaAutoPauseUpdateRequest{
		DefaultThreshold5h: floatPtr(0),
	}
	updated, err = opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), t05a)
	require.NoError(t, err)
	require.Equal(t, 0.0, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.68, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	t05b := baseReq()
	t05b.OpenAIAccountQuotaAutoPause = &OpsOpenAIAccountQuotaAutoPauseUpdateRequest{
		DefaultThreshold5h: floatPtr(0),
		DefaultThreshold7d: floatPtr(0),
	}
	updated, err = opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), t05b)
	require.NoError(t, err)
	require.Equal(t, 0.0, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold5h)
	require.Equal(t, 0.0, updated.OpenAIAccountQuotaAutoPause.DefaultThreshold7d)

	// Reading persisted config failure must fail closed and never overwrite storage with zeroes.
	seed.OpenAIAccountQuotaAutoPause = OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.91, DefaultThreshold7d: 0.86}
	_, err = opsSvc.UpdateOpsAdvancedSettings(context.Background(), seed)
	require.NoError(t, err)
	beforeSetCalls := repo.setCalls
	repo.mu.Lock()
	repo.getErr = errors.New("db read failed")
	repo.mu.Unlock()

	_, err = opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), baseReq())
	require.Error(t, err)
	require.ErrorIs(t, err, ErrOpsAdvancedSettingsLoadFailed)
	require.Equal(t, beforeSetCalls, repo.setCalls, "read error must never overwrite persisted settings")
	require.Equal(t, 0.91, settingSvc.GetOpenAIQuotaAutoPauseSettings(context.Background()).DefaultThreshold5h)

	// Malformed stored JSON (blank/null/corrupt) must also fail closed on partial update.
	for _, badRaw := range []string{"", "   ", "null", "[]", "{corrupt"} {
		repo.mu.Lock()
		repo.getErr = nil
		repo.values[SettingKeyOpsAdvancedSettings] = badRaw
		repo.mu.Unlock()
		_, err = opsSvc.UpdateOpsAdvancedSettingsWithRequest(context.Background(), baseReq())
		require.ErrorIs(t, err, ErrOpsAdvancedSettingsLoadFailed, "raw=%q", badRaw)
		require.Equal(t, beforeSetCalls, repo.setCalls, "raw=%q must not overwrite storage", badRaw)
	}
}

func TestOpenAIAccountScheduler_PreviousResponse_T07_DBRecheckTimeoutPreservesBindingAndSurfacesError(t *testing.T) {
	ctx := context.Background()
	groupID := int64(25)
	healthySnapshot := &Account{
		ID: 79, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 2,
		GroupIDs: []int64{groupID},
		Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": true},
	}

	for _, tc := range []struct {
		name      string
		recheckEr error
	}{
		{name: "deadline exceeded", recheckEr: context.DeadlineExceeded},
		{name: "context canceled", recheckEr: context.Canceled},
		{name: "generic db error", recheckEr: errors.New("postgres read timeout")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &stubGatewayCache{}
			store := NewOpenAIWSStateStore(cache)
			snapshotCache := &openAISnapshotCacheStub{
				accountsByID: map[int64]*Account{healthySnapshot.ID: healthySnapshot},
			}
			svc := &OpenAIGatewayService{
				accountRepo:        previousResponseRecheckAccountRepo{getByIDErr: tc.recheckEr},
				cache:              cache,
				cfg:                newOpenAIWSV2TestConfig(),
				rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
				concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
				openaiWSStateStore: store,
				schedulerSnapshot:  &SchedulerSnapshotService{cache: snapshotCache},
			}

			respID := "resp_prev_t07_" + tc.name
			require.NoError(t, store.BindResponseAccount(ctx, groupID, respID, healthySnapshot.ID, time.Hour))

			// Direct call surfaces error, records failure in selection budget, and preserves binding.
			budgetCtx := withOpenAISelectionBudget(ctx)
			selection, err := svc.SelectAccountByPreviousResponseID(budgetCtx, &groupID, respID, "gpt-5.1", nil, false)
			require.Nil(t, selection)
			require.ErrorIs(t, err, tc.recheckEr)
			require.ErrorIs(t, openAISelectionFailure(budgetCtx), tc.recheckEr)
			boundID, getErr := store.GetResponseAccount(ctx, groupID, respID)
			require.NoError(t, getErr)
			require.Equal(t, healthySnapshot.ID, boundID, "DB recheck error must preserve previous_response_id binding")

			// Full scheduler path must also surface the DB error rather than swallowing it.
			schedSel, _, schedErr := svc.SelectAccountWithScheduler(ctx, &groupID, respID, "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
			require.Nil(t, schedSel)
			require.ErrorIs(t, schedErr, tc.recheckEr)
			require.NotErrorIs(t, schedErr, ErrNoAvailableAccounts)
			boundID, getErr = store.GetResponseAccount(ctx, groupID, respID)
			require.NoError(t, getErr)
			require.Equal(t, healthySnapshot.ID, boundID)
		})
	}

	t.Run("ErrAccountNotFound deletes binding and returns nil error", func(t *testing.T) {
		cache := &stubGatewayCache{}
		store := NewOpenAIWSStateStore(cache)
		snapshotCache := &openAISnapshotCacheStub{
			accountsByID: map[int64]*Account{healthySnapshot.ID: healthySnapshot},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        previousResponseRecheckAccountRepo{getByIDErr: ErrAccountNotFound},
			cache:              cache,
			cfg:                newOpenAIWSV2TestConfig(),
			concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			openaiWSStateStore: store,
			schedulerSnapshot:  &SchedulerSnapshotService{cache: snapshotCache},
		}

		require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_prev_t07_not_found", healthySnapshot.ID, time.Hour))
		selection, err := svc.SelectAccountByPreviousResponseID(ctx, &groupID, "resp_prev_t07_not_found", "gpt-5.1", nil, false)
		require.NoError(t, err)
		require.Nil(t, selection)
		boundID, getErr := store.GetResponseAccount(ctx, groupID, "resp_prev_t07_not_found")
		require.NoError(t, getErr)
		require.Zero(t, boundID, "confirmed ErrAccountNotFound should delete stale binding")
	})
}

func TestOpenAIAccountScheduler_PreviousResponse_T08_DBQuotaAutoPauseRejectsAndPreservesBinding(t *testing.T) {
	ctx := context.Background()
	groupID := int64(26)
	now := time.Now().UTC()
	fresh := now.Format(time.RFC3339)
	future := now.Add(time.Hour).Format(time.RFC3339)

	staleBound := &Account{
		ID: 81, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 2, Priority: 0,
		GroupIDs: []int64{groupID},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
			"codex_5h_used_percent":                         40.0,
			"codex_usage_updated_at":                        fresh,
			"codex_5h_reset_at":                             future,
		},
	}
	dbPaused := Account{
		ID: 81, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 2, Priority: 0,
		GroupIDs: []int64{groupID},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
			"codex_5h_used_percent":                         96.0,
			"codex_usage_updated_at":                        fresh,
			"codex_5h_reset_at":                             future,
		},
	}
	fallback := Account{
		ID: 82, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 2, Priority: 5,
		GroupIDs: []int64{groupID},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
		},
	}

	settingSvc := NewSettingService(&quotaAutoPauseSettingRepoStub{}, &config.Config{})
	settingSvc.SetOpenAIQuotaAutoPauseSettings(OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.95})

	cache := &schedulerTestGatewayCache{}
	store := NewOpenAIWSStateStore(cache)
	snapshotCache := &openAISnapshotCacheStub{
		snapshotAccounts: []*Account{staleBound, &fallback},
		accountsByID:     map[int64]*Account{dbPaused.ID: staleBound, fallback.ID: &fallback},
	}
	svc := &OpenAIGatewayService{
		accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: []Account{dbPaused, fallback}}},
		cache:              cache,
		cfg:                newOpenAIWSV2TestConfig(),
		settingService:     settingSvc,
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
		concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{81: true, 82: true}}),
		openaiWSStateStore: store,
		schedulerSnapshot:  &SchedulerSnapshotService{cache: snapshotCache},
	}

	require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_prev_t08_global_pause", dbPaused.ID, time.Hour))

	// Direct helper rejects DB-paused account and keeps binding intact.
	directSel, directErr := svc.SelectAccountByPreviousResponseID(ctx, &groupID, "resp_prev_t08_global_pause", "gpt-5.1", nil, false)
	require.NoError(t, directErr)
	require.Nil(t, directSel)
	boundID, getErr := store.GetResponseAccount(ctx, groupID, "resp_prev_t08_global_pause")
	require.NoError(t, getErr)
	require.Equal(t, dbPaused.ID, boundID)

	// Full scheduler falls back to healthy account 82 while preserving binding to 81.
	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "resp_prev_t08_global_pause", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, fallback.ID, selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	boundID, getErr = store.GetResponseAccount(ctx, groupID, "resp_prev_t08_global_pause")
	require.NoError(t, getErr)
	require.Equal(t, dbPaused.ID, boundID)
}

func TestSettingService_OpenAIQuotaAutoPause_T10_BlankNullCorruptDistinguishedFromNotFoundAndLogged(t *testing.T) {
	t.Run("ErrSettingNotFound and legacy JSON object are confirmed valid off state without warnings", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			values map[string]string
		}{
			{name: "not found", values: map[string]string{}},
			{name: "empty object", values: map[string]string{SettingKeyOpsAdvancedSettings: `{}`}},
			{name: "legacy object missing quota field", values: map[string]string{SettingKeyOpsAdvancedSettings: `{"ignore_context_canceled":true}`}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				capture := &testJSONLogCapture{}
				prevLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(capture, &slog.HandlerOptions{Level: slog.LevelWarn})))
				t.Cleanup(func() { slog.SetDefault(prevLogger) })

				repo := &quotaAutoPauseSettingRepoStub{values: tc.values}
				svc := NewSettingService(repo, &config.Config{})
				got := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
				require.Equal(t, OpsOpenAIAccountQuotaAutoPauseSettings{}, got)

				cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
				require.True(t, ok)
				require.True(t, cached.known, "legitimate not-found or legacy JSON object should confirm known=true")
				require.Empty(t, capture.Records(t))
			})
		}
	})

	invalidValues := []struct {
		name string
		raw  string
	}{
		{name: "empty string", raw: ""},
		{name: "whitespace only", raw: "   \n\t  "},
		{name: "top-level null", raw: "null"},
		{name: "top-level null with spaces", raw: "  null \n"},
		{name: "array", raw: "[]"},
		{name: "number", raw: "123"},
		{name: "string literal", raw: `"off"`},
		{name: "corrupt syntax", raw: "{corrupt"},
	}

	t.Run("cold cache invalid values stay unknown and log structured warning", func(t *testing.T) {
		for _, tc := range invalidValues {
			t.Run(tc.name, func(t *testing.T) {
				capture := &testJSONLogCapture{}
				prevLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(capture, &slog.HandlerOptions{Level: slog.LevelWarn})))
				t.Cleanup(func() { slog.SetDefault(prevLogger) })

				repo := &quotaAutoPauseSettingRepoStub{
					values: map[string]string{SettingKeyOpsAdvancedSettings: tc.raw},
				}
				svc := NewSettingService(repo, &config.Config{})
				before := time.Now()
				got := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
				require.Equal(t, OpsOpenAIAccountQuotaAutoPauseSettings{}, got)

				cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
				require.True(t, ok)
				require.False(t, cached.known, "invalid value %q must NOT be confirmed as known=true off state", tc.raw)
				require.LessOrEqual(t, cached.expiresAt, before.Add(openAIQuotaAutoPauseSettingsErrorTTL+2*time.Second).UnixNano())

				records := capture.Records(t)
				require.Len(t, records, 1)
				require.Equal(t, "openai_quota_auto_pause_settings_refresh_failed", records[0]["msg"])
				require.Equal(t, "warm", records[0]["source"])
				require.Equal(t, "invalid_json", records[0]["reason"])
				require.NotEmpty(t, records[0]["error"])
				require.Equal(t, false, records[0]["retained_prior_confirmed"])
			})
		}
	})

	t.Run("warm cache invalid values and DB errors retain confirmed value and log structured warning", func(t *testing.T) {
		for _, tc := range invalidValues {
			t.Run("invalid_"+tc.name, func(t *testing.T) {
				capture := &testJSONLogCapture{}
				prevLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(capture, &slog.HandlerOptions{Level: slog.LevelWarn})))
				t.Cleanup(func() { slog.SetDefault(prevLogger) })

				repo := &quotaAutoPauseSettingRepoStub{
					values: map[string]string{SettingKeyOpsAdvancedSettings: tc.raw},
				}
				svc := NewSettingService(repo, &config.Config{})
				confirmed := OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.87, DefaultThreshold7d: 0.79}
				svc.SetOpenAIQuotaAutoPauseSettings(confirmed)

				svc.refreshOpenAIQuotaAutoPauseSettings(context.Background())
				cached, ok := svc.openAIQuotaAutoPauseSettingsCache.Load().(*cachedOpenAIQuotaAutoPauseSettings)
				require.True(t, ok)
				require.True(t, cached.known)
				require.Equal(t, confirmed, cached.settings)

				records := capture.Records(t)
				require.Len(t, records, 1)
				require.Equal(t, "openai_quota_auto_pause_settings_refresh_failed", records[0]["msg"])
				require.Equal(t, "invalid_json", records[0]["reason"])
				require.NotEmpty(t, records[0]["error"])
				require.Equal(t, true, records[0]["retained_prior_confirmed"])
			})
		}

		t.Run("db read error warm and cold logging", func(t *testing.T) {
			capture := &testJSONLogCapture{}
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(capture, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			repo := &quotaAutoPauseSettingRepoStub{getErr: errors.New("db unreachable")}
			svc := NewSettingService(repo, &config.Config{})
			svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
			svc.SetOpenAIQuotaAutoPauseSettings(OpsOpenAIAccountQuotaAutoPauseSettings{DefaultThreshold5h: 0.9})
			svc.refreshOpenAIQuotaAutoPauseSettings(context.Background())

			records := capture.Records(t)
			require.Len(t, records, 2)
			require.Equal(t, "warm", records[0]["source"])
			require.Equal(t, "db_read_error", records[0]["reason"])
			require.Equal(t, false, records[0]["retained_prior_confirmed"])
			require.Contains(t, records[0]["error"], "db unreachable")

			require.Equal(t, "refresh", records[1]["source"])
			require.Equal(t, "db_read_error", records[1]["reason"])
			require.Equal(t, true, records[1]["retained_prior_confirmed"])
			require.Contains(t, records[1]["error"], "db unreachable")
		})
	})
}
