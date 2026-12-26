package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/stretchr/testify/require"
)

// Any unexpected write (account, scheduler, quota or billing) panics.
type t69MonitorRepo struct {
	AccountRepository
	account *Account
	loads   atomic.Int32
}

func (r *t69MonitorRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.loads.Add(1)
	if id != r.account.ID {
		return nil, ErrAccountNotFound
	}
	return r.account, nil
}

type t69UsageSpy struct {
	*AccountUsageService
	calls atomic.Int32
	seen  atomic.Pointer[Account]
}

func (s *t69UsageSpy) GetUsageForAccount(ctx context.Context, a *Account) (*UsageInfo, error) {
	s.calls.Add(1)
	s.seen.Store(a)
	return s.AccountUsageService.GetUsageForAccount(ctx, a)
}

type t69QuotaSpy struct {
	calls atomic.Int32
	seen  atomic.Pointer[Account]
	block chan struct{}
}

func (s *t69QuotaSpy) FetchQuota(ctx context.Context, a *Account) (*CNProviderQuotaSnapshot, error) {
	s.calls.Add(1)
	s.seen.Store(a)
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	amount, limit := 1.0, 2.0
	return &CNProviderQuotaSnapshot{State: "fresh", Remaining: &amount, Limit: &limit}, nil
}

func TestV09T69ChannelMonitorSingleLoad(t *testing.T) {
	for _, a := range []*Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, GroupIDs: []int64{2}, Extra: map[string]any{"codex_5h_used_percent": 25.0}},
		{ID: 2, Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding}},
		{ID: 3, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey},
	} {
		t.Run(a.Platform, func(t *testing.T) {
			repo := &t69MonitorRepo{account: a}
			coding, balance := &t69QuotaSpy{}, &t69QuotaSpy{}
			usage := &t69UsageSpy{AccountUsageService: &AccountUsageService{
				accountRepo:      repo,
				cnQuotaService:   NewCNProviderQuotaService(repo, coding),
				cnBalanceService: NewCNProviderBalanceService(NewCNProviderQuotaService(repo, balance)),
			}}
			monitor := NewChannelMonitorService(nil, nil, repo, usage)
			m := &ChannelMonitor{Mode: MonitorModeQuota, Provider: a.Platform, AccountID: &a.ID}
			var wg sync.WaitGroup
			for range 32 {
				wg.Go(func() {
					got := monitor.GetQuotaSnapshot(context.Background(), m)
					if got.State != "fresh" || got.Summary == nil {
						t.Errorf("unexpected projection: %#v", got)
					}
					got.Summary = nil // admin response redaction must not mutate the cache
				})
			}
			wg.Wait()
			hot := monitor.GetQuotaSnapshot(context.Background(), m)
			require.NotNil(t, hot.Summary)
			require.Equal(t, int32(1), repo.loads.Load())
			require.Equal(t, int32(1), usage.calls.Load())
			require.Same(t, a, usage.seen.Load())
			switch a.Platform {
			case PlatformKimi:
				require.Same(t, a, coding.seen.Load())
				require.Equal(t, int32(1), coding.calls.Load())
				require.Zero(t, balance.calls.Load())
				require.Len(t, hot.QuotaSummary, 1)
			case PlatformDeepSeek:
				require.Same(t, a, balance.seen.Load())
				require.Equal(t, int32(1), balance.calls.Load())
				require.Zero(t, coding.calls.Load())
				require.Empty(t, hot.QuotaSummary)
			default:
				require.Zero(t, coding.calls.Load()+balance.calls.Load())
				denied := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"accounts.usage.read"}, GroupIDs: []int64{1}}}}})
				require.Equal(t, "failed", monitor.GetQuotaSnapshot(denied, m).State)
				require.Equal(t, "fresh", monitor.GetQuotaSnapshot(context.Background(), m).State)
			}
			before := repo.loads.Load()
			monitor.quotaCache.Flush()
			require.Equal(t, "fresh", monitor.GetQuotaSnapshot(context.Background(), m).State)
			require.Equal(t, before+1, repo.loads.Load())
			require.Equal(t, before+1, usage.calls.Load())
		})
	}
}

func TestV09T69CNMonitorRequiresResolverForAccountMode(t *testing.T) {
	for _, tc := range []struct {
		name      string
		account   *Account
		wrongMode string
	}{
		{
			name: "coding requires quota resolver",
			account: &Account{ID: 31, Platform: PlatformKimi, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"account_mode": AccountModeCoding}},
			wrongMode: "balance",
		},
		{name: "payg requires balance resolver", account: &Account{ID: 32, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey}, wrongMode: "quota"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &t69MonitorRepo{account: tc.account}
			spy := &t69QuotaSpy{}
			usage := &AccountUsageService{accountRepo: repo}
			if tc.wrongMode == "balance" {
				usage.cnBalanceService = NewCNProviderBalanceService(NewCNProviderQuotaService(repo, spy))
			} else {
				usage.cnQuotaService = NewCNProviderQuotaService(repo, spy)
			}
			_, err := usage.GetUsageForAccount(context.Background(), tc.account)
			require.Error(t, err)
			monitor := NewChannelMonitorService(nil, nil, repo, usage)
			got := monitor.GetQuotaSnapshot(context.Background(), &ChannelMonitor{
				Mode: MonitorModeQuota, Provider: tc.account.Platform, AccountID: &tc.account.ID,
			})
			require.Equal(t, "error", got.State)
			require.Zero(t, spy.calls.Load(), "the unrelated resolver must not be called")
		})
	}
}

func TestV09T69ForAccountValidationBeforeFlight(t *testing.T) {
	spy := &t69QuotaSpy{}
	quota := NewCNProviderQuotaService(nil, spy)
	balance := NewCNProviderBalanceService(quota)
	ctx := context.Background()
	for _, a := range []*Account{
		nil,
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		{ID: 2, Platform: PlatformZhipu, Type: AccountTypeAPIKey},
		{ID: 3, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding}},
		{ID: 4, Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeCoding, "base_url": "https://custom.example/coding"}},
		{ID: 5, Platform: PlatformKimi, Type: AccountTypeOAuth},
		{Platform: PlatformDeepSeek, Type: AccountTypeAPIKey},
	} {
		_, err := quota.QueryUsageForAccount(ctx, a)
		require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
		_, err = balance.QueryBalanceForAccount(ctx, a)
		require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
		_, err = (&AccountUsageService{cnQuotaService: quota, cnBalanceService: balance}).GetUsageForAccount(ctx, a)
		require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
	}
	a := &Account{ID: 6, Platform: PlatformKimi, Type: AccountTypeAPIKey}
	repo := &t69MonitorRepo{account: a}
	monitor := NewChannelMonitorService(nil, nil, repo, &AccountUsageService{cnBalanceService: balance})
	require.Equal(t, "error", monitor.GetQuotaSnapshot(ctx, &ChannelMonitor{Mode: MonitorModeQuota, Provider: PlatformDeepSeek, AccountID: &a.ID}).State)
	require.Zero(t, spy.calls.Load())
}

func TestV09T69ForAccountSharesOrdinaryFlight(t *testing.T) {
	for _, coding := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			a := &Account{ID: 12, Platform: PlatformKimi, Type: AccountTypeAPIKey}
			if coding {
				a.Credentials = map[string]any{"account_mode": AccountModeCoding}
			}
			spy := &t69QuotaSpy{block: make(chan struct{})}
			quota := NewCNProviderQuotaService(nil, spy)
			balance := NewCNProviderBalanceService(quota)
			ctx := context.Background()
			var wg sync.WaitGroup
			for range 16 {
				wg.Go(func() {
					var err error
					if coding {
						_, err = quota.QueryUsageForAccount(ctx, a)
					} else {
						_, err = balance.QueryBalanceForAccount(ctx, a)
					}
					if err != nil {
						t.Error(err)
					}
				})
			}
			synctest.Wait()
			wg.Go(func() {
				_, err := quota.GetSnapshot(ctx, a, true)
				if err != nil {
					t.Error(err)
				}
			})
			synctest.Wait()
			close(spy.block)
			wg.Wait()
			_, err := quota.GetSnapshot(ctx, a, false)
			require.NoError(t, err)
			require.Equal(t, int32(1), spy.calls.Load())
			require.Same(t, a, spy.seen.Load())
		})
	}
}

type t69UsageFetcher struct {
	ClaudeUsageFetcher
	calls   atomic.Int32
	release chan struct{}
}

func (f *t69UsageFetcher) FetchUsageWithOptions(context.Context, *ClaudeUsageFetchOptions) (*ClaudeUsageResponse, error) {
	f.calls.Add(1)
	<-f.release
	return &ClaudeUsageResponse{}, nil
}

type t69RegularUsageRepo struct {
	*t69MonitorRepo
	writes atomic.Int32
}

func (r *t69RegularUsageRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	r.writes.Add(1)
	return nil
}

func TestV09T69AccountUsageForAccountSharesIDFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &Account{ID: 17, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "offline-mock"}}
		repo := &t69RegularUsageRepo{t69MonitorRepo: &t69MonitorRepo{account: a}}
		fetcher := &t69UsageFetcher{release: make(chan struct{})}
		usage := &AccountUsageService{accountRepo: repo, cache: NewUsageCache(), usageFetcher: fetcher, usageLogRepo: &windowStatsStartRepo{}}
		ctx := context.Background()
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := usage.GetUsageForAccount(ctx, a)
			if err != nil {
				t.Error(err)
			}
		})
		time.Sleep(apiQueryMaxJitter)
		wg.Go(func() {
			_, err := usage.GetUsage(ctx, a.ID)
			if err != nil {
				t.Error(err)
			}
		})
		time.Sleep(apiQueryMaxJitter)
		close(fetcher.release)
		wg.Wait()
		require.Equal(t, int32(1), fetcher.calls.Load())
		require.Equal(t, int32(1), repo.loads.Load())
		require.Equal(t, int32(1), repo.writes.Load(), "only the ordinary caller syncs passive usage")
	})
}

func TestV09T69CNBalanceMonitorMatchesScheduler(t *testing.T) {
	for _, tc := range []struct{ name, body, state string }{
		{"funded secondary", `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"0"},{"currency":"USD","total_balance":"0.01"}]}`, "fresh"},
		{"funded primary", `{"balance_infos":[{"currency":"USD","total_balance":1},{"currency":"CNY","total_balance":-8}]}`, "fresh"},
		{"all exhausted", `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":-1},{"currency":"USD","total_balance":0}]}`, "degraded"},
		{"provider disabled", `{"is_available":false,"balance_infos":[{"currency":"CNY","total_balance":12}]}`, "degraded"},
		{"reset elapsed", `{"remaining":0,"reset_at":"2001-01-01T00:00:00Z"}`, "stale"},
		{"scalar zero", `{"remaining":0}`, "degraded"},
		{"small positive", `{"remaining":0.0001}`, "fresh"},
		{"kimi", `{"code":0,"data":{"available_balance":"0.01"}}`, "fresh"},
		{"missing amount", `{"remaining":"n/a"}`, "unknown"},
		{"invalid currency", `{"balance_infos":[{"currency":"USD","total_balance":"NaN"}]}`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &t24QuotaTransport{body: tc.body}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = true
			cfg.Security.URLAllowlist.UpstreamHosts = []string{"custom.example.test"}
			a := &Account{ID: 13, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Credentials: map[string]any{"balance_url": "https://custom.example.test/balance"}}
			if tc.name == "kimi" {
				a.Platform = PlatformKimi
			}
			repo := &t69MonitorRepo{account: a}
			quota := NewCNProviderQuotaService(repo, NewHTTPCNProviderQuotaFetcher(transport, cfg, nil))
			usage := &AccountUsageService{accountRepo: repo, cnBalanceService: NewCNProviderBalanceService(quota)}
			monitor := NewChannelMonitorService(nil, nil, repo, usage)
			got := monitor.GetQuotaSnapshot(context.Background(), &ChannelMonitor{Provider: a.Platform, Mode: MonitorModeQuota, AccountID: &a.ID})
			require.Equal(t, tc.state, got.State)
			require.Empty(t, got.QuotaSummary)
			require.Empty(t, quota.cache)
			require.Nil(t, a.Extra)
			if tc.state != "error" {
				snapshot := monitor.quotaUsage(context.Background(), a.Platform, a.ID).usage.cnBalance
				require.Equal(t, tc.state == "degraded", cnProviderSnapshotBlocksScheduling(snapshot, time.Now()))
				cached := &Account{Platform: a.Platform, Extra: map[string]any{CNQuotaSnapshotExtraKey: snapshot}}
				require.Equal(t, tc.state == "degraded", cached.IsCNQuotaExhausted())
			}
			require.Equal(t, 1, transport.calls)
		})
	}
}
