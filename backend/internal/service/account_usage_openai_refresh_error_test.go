//go:build unit

package service

import (
	"context"
	"maps"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

// openAIRefreshErrorRepo holds one OpenAI OAuth account in persisted refresh-error
// state and records every ClearError write. Query paths must never reach ClearError.
type openAIRefreshErrorRepo struct {
	AccountRepository
	mu      sync.Mutex
	account *Account
	clears  int
}

func (r *openAIRefreshErrorRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account == nil || r.account.ID != id {
		return nil, ErrAccountNotFound
	}
	copied := *r.account
	copied.Extra = maps.Clone(r.account.Extra)
	return &copied, nil
}

func (r *openAIRefreshErrorRepo) GetByIDs(ctx context.Context, ids []int64) ([]*Account, error) {
	var out []*Account
	for _, id := range ids {
		if a, err := r.GetByID(ctx, id); err == nil {
			out = append(out, a)
		}
	}
	return out, nil
}

func (r *openAIRefreshErrorRepo) ClearError(_ context.Context, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clears++
	if r.account != nil {
		r.account.Status = StatusActive
		r.account.ErrorMessage = ""
	}
	return nil
}

func (r *openAIRefreshErrorRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	return nil
}

func (r *openAIRefreshErrorRepo) SetRateLimited(context.Context, int64, time.Time) error {
	return nil
}

func (r *openAIRefreshErrorRepo) snapshot() (*Account, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.account, r.clears
}

type openAIRefreshErrorCase struct {
	name        string
	force       bool
	probeStatus int
	extra       map[string]any
	primeProbe  bool
	wantProbe   bool
}

// TestAccountUsageService_OpenAIOAuthQueryKeepsRefreshError covers query success on the
// OpenAI OAuth usage path (single and batch entries). A successful query, whether served
// from cache, a valid token, a failed probe, or a throttled probe, must not clear the
// persisted refresh error. The probe target is an offline stub server.
func TestAccountUsageService_OpenAIOAuthQueryKeepsRefreshError(t *testing.T) {
	now := time.Now()
	fresh := map[string]any{
		"codex_5h_used_percent": 1.0,
		"codex_5h_reset_at":     now.Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339),
		"codex_7d_used_percent": 2.0,
		"codex_7d_reset_at":     now.Add(6 * 24 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339),
	}
	cases := []openAIRefreshErrorCase{
		{name: "cached snapshot", force: false, probeStatus: http.StatusOK, extra: fresh, wantProbe: false},
		{name: "valid token forced probe", force: true, probeStatus: http.StatusOK, wantProbe: true},
		{name: "valid token stale probe", force: false, probeStatus: http.StatusOK, wantProbe: true},
		{name: "failed probe", force: true, probeStatus: http.StatusInternalServerError, wantProbe: true},
		{name: "throttled probe", force: false, probeStatus: http.StatusOK, primeProbe: true, wantProbe: false},
	}
	entries := []struct {
		name string
		run  func(t *testing.T, svc *AccountUsageService, id int64, force bool)
	}{
		{name: "single", run: func(t *testing.T, svc *AccountUsageService, id int64, force bool) {
			usage, err := svc.GetUsage(context.Background(), id, force)
			require.NoError(t, err)
			require.NotNil(t, usage)
		}},
		{name: "batch", run: func(t *testing.T, svc *AccountUsageService, id int64, force bool) {
			usage, failures, err := svc.GetUsageBatch(context.Background(), []int64{id}, force)
			require.NoError(t, err)
			require.Empty(t, failures)
			require.NotNil(t, usage[id])
		}},
	}

	for _, entry := range entries {
		for _, tc := range cases {
			t.Run(entry.name+"/"+tc.name, func(t *testing.T) {
				const accountID = int64(9363)
				capture, transport := withCodexUsageProbeStub(t, tc.probeStatus, codexUsageProbeSnapshotHeaders())
				repo := &openAIRefreshErrorRepo{account: &Account{
					ID:           accountID,
					Platform:     PlatformOpenAI,
					Type:         AccountTypeOAuth,
					Status:       StatusError,
					ErrorMessage: "token refresh failed: invalid_grant",
					Credentials: map[string]any{
						"access_token":       "oauth-access-token",
						"chatgpt_account_id": "acct-v09-t63",
					},
					Extra: maps.Clone(tc.extra),
				}}
				svc := &AccountUsageService{accountRepo: repo, cache: &UsageCache{}, codexProbeRoundTripper: transport}
				if tc.primeProbe {
					svc.cache.openAIProbeCache.Store(accountID, now)
				}

				entry.run(t, svc, accountID, tc.force)

				account, clears := repo.snapshot()
				require.Zero(t, clears, "query success must not call ClearError")
				require.Equal(t, StatusError, account.Status)
				require.Equal(t, "token refresh failed: invalid_grant", account.ErrorMessage)
				_, _, _, called := capture.snapshot()
				require.Equal(t, tc.wantProbe, called, "probe reachability")
			})
		}
	}
}

// openAITodayStatsRepo serves the pure SQL today-stats path and records every
// ClearError write. GetTodayStats never consults the account row's health, so it
// must stay write-free no matter what the account status is.
type openAITodayStatsRepo struct {
	AccountRepository
	mu      sync.Mutex
	account *Account
	clears  int
	today   int
}

// todayStatsUsageLogRepo counts the aggregate calls the today paths make. It
// deliberately does not implement accountWindowStatsBatchReader, so the batch
// entry takes the documented per-account fallback.
type todayStatsUsageLogRepo struct {
	UsageLogRepository
	mu    *sync.Mutex
	calls *int
}

func (r *todayStatsUsageLogRepo) GetAccountTodayStats(context.Context, int64) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	*r.calls = *r.calls + 1
	r.mu.Unlock()
	return &usagestats.AccountStats{}, nil
}

func (r *todayStatsUsageLogRepo) GetAccountWindowStats(context.Context, int64, time.Time) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	*r.calls = *r.calls + 1
	r.mu.Unlock()
	return &usagestats.AccountStats{}, nil
}

func (r *openAITodayStatsRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account == nil || r.account.ID != id {
		return nil, ErrAccountNotFound
	}
	copied := *r.account
	return &copied, nil
}

func (r *openAITodayStatsRepo) ClearError(_ context.Context, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clears++
	return nil
}

func (r *openAITodayStatsRepo) snapshot() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clears
}

func (r *openAITodayStatsRepo) todayCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.today
}

// TestAccountUsageService_TodayStatsKeepsRefreshError closes the "today" gap that
// the single/batch usage tests do not reach: GetTodayStats and GetTodayStatsBatch
// are pure aggregates and must not clear a persisted refresh error either.
func TestAccountUsageService_TodayStatsKeepsRefreshError(t *testing.T) {
	const accountID = int64(9364)
	repo := &openAITodayStatsRepo{account: &Account{
		ID:           accountID,
		Platform:     PlatformOpenAI,
		Type:         AccountTypeOAuth,
		Status:       StatusError,
		ErrorMessage: "token refresh failed: invalid_grant",
		Credentials:  map[string]any{"access_token": "oauth-access-token"},
		Extra:        map[string]any{},
	}}
	usageRepo := &todayStatsUsageLogRepo{calls: &repo.today, mu: &repo.mu}
	svc := &AccountUsageService{accountRepo: repo, usageLogRepo: usageRepo}

	if _, err := svc.GetTodayStats(context.Background(), accountID); err != nil {
		t.Fatalf("GetTodayStats: %v", err)
	}
	if _, err := svc.GetTodayStatsBatch(context.Background(), []int64{accountID}); err != nil {
		t.Fatalf("GetTodayStatsBatch: %v", err)
	}

	require.Zero(t, repo.snapshot(), "today stats must not call ClearError")
	require.Equal(t, 2, repo.todayCalls(), "both today-stats entries must have run")
}
