//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

// v09ExpiryProxyRepo is an in-memory ProxyRepository for the admin expiry paths.
// Methods not listed here panic through the nil embedded interface.
type v09ExpiryProxyRepo struct {
	ProxyRepository
	proxies    map[int64]Proxy
	saved      *Proxy
	cfgWrites  []ProxyExpiryConfig
	cfgWriteID []int64
}

func (r *v09ExpiryProxyRepo) GetByID(_ context.Context, id int64) (*Proxy, error) {
	p, ok := r.proxies[id]
	if !ok {
		return nil, ErrProxyNotFound
	}
	cp := p
	return &cp, nil
}

func (r *v09ExpiryProxyRepo) Update(_ context.Context, p *Proxy) error {
	cp := *p
	r.saved = &cp
	return nil
}

func (r *v09ExpiryProxyRepo) UpdateExpiryConfig(_ context.Context, id int64, cfg ProxyExpiryConfig) error {
	r.cfgWriteID = append(r.cfgWriteID, id)
	r.cfgWrites = append(r.cfgWrites, cfg)
	return nil
}

func v09Int64(v int64) *int64 { return &v }

func v09Str(v string) *string { return &v }

func TestResolveProxyExpiryConfigRejectsSelfBackup(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{}}
	_, err := resolveProxyExpiryConfig(context.Background(), repo, 5, ProxyExpiryConfig{
		FallbackMode: ProxyFallbackModeProxy, BackupProxyID: v09Int64(5), ExpiryWarnDays: 7,
	}, true)
	require.ErrorIs(t, err, ErrProxyBackupIsSelf)
	require.True(t, infraerrors.IsBadRequest(err))
}

func TestResolveProxyExpiryConfigRejectsMissingBackup(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{}}
	_, err := resolveProxyExpiryConfig(context.Background(), repo, 5, ProxyExpiryConfig{
		FallbackMode: ProxyFallbackModeProxy, BackupProxyID: v09Int64(99), ExpiryWarnDays: 7,
	}, true)
	require.ErrorIs(t, err, ErrProxyBackupNotFound)
}

func TestResolveProxyExpiryConfigAcceptsExistingBackup(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{9: {ID: 9, Status: StatusActive}}}
	cfg, err := resolveProxyExpiryConfig(context.Background(), repo, 5, ProxyExpiryConfig{
		FallbackMode: ProxyFallbackModeProxy, BackupProxyID: v09Int64(9), ExpiryWarnDays: 7,
	}, true)
	require.NoError(t, err)
	require.NotNil(t, cfg.BackupProxyID)
	require.Equal(t, int64(9), *cfg.BackupProxyID)
}

func TestResolveProxyExpiryConfigRejectsBackupWhenModeIsNotProxy(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{9: {ID: 9, Status: StatusActive}}}
	for _, mode := range []string{ProxyFallbackModeNone, ProxyFallbackModeDirect} {
		_, err := resolveProxyExpiryConfig(context.Background(), repo, 5, ProxyExpiryConfig{
			FallbackMode: mode, BackupProxyID: v09Int64(9), ExpiryWarnDays: 7,
		}, true)
		require.ErrorIs(t, err, ErrProxyBackupRequiresProxyMode, mode)
	}
}

func TestResolveProxyExpiryConfigDropsStoredBackupWhenModeLeavesProxy(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{}}
	cfg, err := resolveProxyExpiryConfig(context.Background(), repo, 5, ProxyExpiryConfig{
		FallbackMode: ProxyFallbackModeDirect, BackupProxyID: v09Int64(9), ExpiryWarnDays: 7,
	}, false)
	require.NoError(t, err)
	require.Nil(t, cfg.BackupProxyID)
}

func TestResolveProxyExpiryConfigRejectsUnknownMode(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{}}
	_, err := resolveProxyExpiryConfig(context.Background(), repo, 5, ProxyExpiryConfig{
		FallbackMode: "failure", ExpiryWarnDays: 7,
	}, false)
	require.ErrorIs(t, err, ErrProxyFallbackModeInvalid)
}

func TestAdminUpdateProxyClearsExpiryExplicitly(t *testing.T) {
	expires := time.Now().Add(72 * time.Hour)
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{
		5: {ID: 5, Name: "p", Status: StatusActive, ExpiresAt: &expires, FallbackMode: ProxyFallbackModeProxy, BackupProxyID: v09Int64(9), ExpiryWarnDays: 3},
		9: {ID: 9, Status: StatusActive},
	}}
	svc := &adminServiceImpl{proxyRepo: repo}

	// Explicit null clears expires_at and the backup, and switching the mode to
	// none keeps the backup cleared.
	got, err := svc.UpdateProxy(context.Background(), 5, &UpdateProxyInput{
		ExpiresAtSet:     true,
		ExpiresAt:        nil,
		FallbackMode:     v09Str(ProxyFallbackModeNone),
		BackupProxyIDSet: true,
		BackupProxyID:    nil,
	})
	require.NoError(t, err)
	require.Len(t, repo.cfgWrites, 1)
	require.Nil(t, repo.cfgWrites[0].ExpiresAt)
	require.Nil(t, repo.cfgWrites[0].BackupProxyID)
	require.Equal(t, ProxyFallbackModeNone, repo.cfgWrites[0].FallbackMode)
	require.Equal(t, 3, repo.cfgWrites[0].ExpiryWarnDays, "unsent expiry_warn_days keeps its stored value")
	require.Nil(t, got.ExpiresAt)
}

func TestAdminUpdateProxyNameOnlyDoesNotWriteExpiryConfig(t *testing.T) {
	expires := time.Now().Add(72 * time.Hour)
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{
		5: {ID: 5, Name: "p", Status: StatusActive, ExpiresAt: &expires, FallbackMode: ProxyFallbackModeDirect},
	}}
	svc := &adminServiceImpl{proxyRepo: repo}

	_, err := svc.UpdateProxy(context.Background(), 5, &UpdateProxyInput{Name: "renamed"})
	require.NoError(t, err)
	require.Empty(t, repo.cfgWrites, "a plain edit must not touch expiry columns")
	require.NotNil(t, repo.saved)
	require.True(t, repo.saved.ExpiresAt.Equal(expires))
}

func TestAdminUpdateProxyRenewalReactivatesExpiredProxy(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(240 * time.Hour)
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{
		5: {ID: 5, Name: "p", Status: StatusExpired, ExpiresAt: &past, FallbackMode: ProxyFallbackModeDirect},
	}}
	svc := &adminServiceImpl{proxyRepo: repo}

	_, err := svc.UpdateProxy(context.Background(), 5, &UpdateProxyInput{ExpiresAtSet: true, ExpiresAt: &future})
	require.NoError(t, err)
	require.NotNil(t, repo.saved)
	require.Equal(t, StatusActive, repo.saved.Status)
	require.Len(t, repo.cfgWrites, 1)
}

func TestAdminUpdateProxyRejectsBackupCyclesBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		b, c int64
	}{
		{"A-B-A", 1, 1},
		{"A-B-C-A", 3, 1},
		{"A-B-C-B", 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{
				1: {ID: 1, FallbackMode: ProxyFallbackModeNone},
				2: {ID: 2, Status: StatusActive, FallbackMode: ProxyFallbackModeProxy, BackupProxyID: &tc.b},
				3: {ID: 3, Status: StatusExpired, FallbackMode: ProxyFallbackModeProxy, BackupProxyID: &tc.c},
			}}
			svc := &adminServiceImpl{proxyRepo: repo}
			_, err := svc.UpdateProxy(context.Background(), 1, &UpdateProxyInput{
				Name: "must not persist", FallbackMode: v09Str(ProxyFallbackModeProxy),
				BackupProxyIDSet: true, BackupProxyID: v09Int64(2),
			})
			require.ErrorIs(t, err, ErrProxyBackupCycle)
			require.True(t, infraerrors.IsBadRequest(err))
			require.Nil(t, repo.saved)
			require.Empty(t, repo.cfgWrites)
		})
	}
}

func TestAdminUpdateProxyAllowsSharedBackupChain(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{
		1: {ID: 1, FallbackMode: ProxyFallbackModeNone},
		2: {ID: 2, FallbackMode: ProxyFallbackModeProxy, BackupProxyID: v09Int64(3)},
		3: {ID: 3, FallbackMode: ProxyFallbackModeProxy, BackupProxyID: v09Int64(4)},
		4: {ID: 4, FallbackMode: ProxyFallbackModeNone},
	}}
	svc := &adminServiceImpl{proxyRepo: repo}
	got, err := svc.UpdateProxy(context.Background(), 1, &UpdateProxyInput{
		FallbackMode: v09Str(ProxyFallbackModeProxy), BackupProxyIDSet: true, BackupProxyID: v09Int64(3),
	})
	require.NoError(t, err)
	require.Equal(t, repo.proxies[2].BackupProxyID, got.BackupProxyID)
	require.Equal(t, []int64{1}, repo.cfgWriteID)
	require.Equal(t, v09Int64(3), repo.cfgWrites[0].BackupProxyID)
}

func TestAdminUpdateProxyRejectsSelfBackupBeforeWriting(t *testing.T) {
	repo := &v09ExpiryProxyRepo{proxies: map[int64]Proxy{
		5: {ID: 5, Name: "p", Status: StatusActive, FallbackMode: ProxyFallbackModeNone},
	}}
	svc := &adminServiceImpl{proxyRepo: repo}

	_, err := svc.UpdateProxy(context.Background(), 5, &UpdateProxyInput{
		FallbackMode: v09Str(ProxyFallbackModeProxy), BackupProxyIDSet: true, BackupProxyID: v09Int64(5),
	})
	require.ErrorIs(t, err, ErrProxyBackupIsSelf)
	require.Nil(t, repo.saved, "validation failure must not write the proxy row")
	require.Empty(t, repo.cfgWrites)
}

// v09RestoreAccountRepo serves one account and runs the restore compare-and-set.
type v09RestoreAccountRepo struct {
	AccountRepository
	account       Account
	restoreCalls  int
	restoreExpect *int64
	restoreOrigin int64
}

func (r *v09RestoreAccountRepo) GetByID(_ context.Context, _ int64) (*Account, error) {
	cp := r.account
	return &cp, nil
}

func (r *v09RestoreAccountRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, expected *int64, origin int64, _ time.Time) (bool, error) {
	r.restoreCalls++
	r.restoreExpect = expected
	r.restoreOrigin = origin
	if r.account.ProxyFallbackOriginID == nil || *r.account.ProxyFallbackOriginID != origin {
		return false, nil
	}
	r.account.ProxyID = v09Int64(origin)
	r.account.ProxyFallbackOriginID = nil
	return true, nil
}

// v09RestoreProxyRepo serves origin proxies for restore.
type v09RestoreProxyRepo struct {
	ProxyRepository
	proxies map[int64]Proxy
}

func (r *v09RestoreProxyRepo) GetByID(_ context.Context, id int64) (*Proxy, error) {
	p, ok := r.proxies[id]
	if !ok {
		return nil, ErrProxyNotFound
	}
	cp := p
	return &cp, nil
}

func TestRestoreAccountProxyRejectsExpiredOrigin(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	accounts := &v09RestoreAccountRepo{account: Account{ID: 1, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)}}
	proxies := &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &past}}}
	svc := &adminServiceImpl{accountRepo: accounts, proxyRepo: proxies}

	_, err := svc.RestoreAccountProxy(context.Background(), 1)
	require.ErrorIs(t, err, ErrProxyFallbackOriginUnusable)
	require.True(t, infraerrors.IsConflict(err))
	require.Equal(t, 0, accounts.restoreCalls, "binding must not be written")
	require.Equal(t, int64(9), *accounts.account.ProxyID)
}

func TestRestoreAccountProxyRejectsStatusExpiredOrigin(t *testing.T) {
	accounts := &v09RestoreAccountRepo{account: Account{ID: 1, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)}}
	proxies := &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusExpired}}}
	svc := &adminServiceImpl{accountRepo: accounts, proxyRepo: proxies}

	_, err := svc.RestoreAccountProxy(context.Background(), 1)
	require.ErrorIs(t, err, ErrProxyFallbackOriginUnusable)
	require.Equal(t, 0, accounts.restoreCalls)
}

func TestRestoreAccountProxyRejectsDeletedOrigin(t *testing.T) {
	accounts := &v09RestoreAccountRepo{account: Account{ID: 1, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)}}
	proxies := &v09RestoreProxyRepo{proxies: map[int64]Proxy{}}
	svc := &adminServiceImpl{accountRepo: accounts, proxyRepo: proxies}

	_, err := svc.RestoreAccountProxy(context.Background(), 1)
	require.ErrorIs(t, err, ErrProxyFallbackOriginUnusable)
	require.True(t, infraerrors.IsConflict(err))
	require.Equal(t, 0, accounts.restoreCalls)
}

func TestRestoreAccountProxyRejectsAccountWithoutOrigin(t *testing.T) {
	accounts := &v09RestoreAccountRepo{account: Account{ID: 1, ProxyID: v09Int64(9)}}
	svc := &adminServiceImpl{accountRepo: accounts, proxyRepo: &v09RestoreProxyRepo{}}

	_, err := svc.RestoreAccountProxy(context.Background(), 1)
	require.ErrorIs(t, err, ErrAccountNoProxyFallbackOrigin)
	require.Equal(t, 0, accounts.restoreCalls)
}

func TestRestoreAccountProxyClearsOriginColumn(t *testing.T) {
	future := time.Now().Add(240 * time.Hour)
	accounts := &v09RestoreAccountRepo{account: Account{ID: 1, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)}}
	proxies := &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &future}}}
	svc := &adminServiceImpl{accountRepo: accounts, proxyRepo: proxies}

	got, err := svc.RestoreAccountProxy(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, 1, accounts.restoreCalls)
	require.Equal(t, int64(3), accounts.restoreOrigin)
	require.NotNil(t, accounts.restoreExpect)
	require.Equal(t, int64(9), *accounts.restoreExpect, "CAS checks the binding the restore saw")
	require.Nil(t, got.ProxyFallbackOriginID, "origin column is cleared")
	require.NotNil(t, got.ProxyID)
	require.Equal(t, int64(3), *got.ProxyID)
}

// V09-AC223: the probe-snapshot clear now lives inside the repository CAS, so
// the service must perform exactly one restore call and no extra write. The
// SQL-level guarantee (type gate + binding actually moving) is pinned by
// repository/account_repo_proxy_restore_test.go; here we prove the service
// neither duplicates the clear nor needs an optional repository capability.
func TestRestoreAccountProxyDoesNotIssueSeparateProbeWrite(t *testing.T) {
	for _, accountType := range []string{AccountTypeAPIKey, AccountTypeOAuth} {
		t.Run(accountType, func(t *testing.T) {
			future := time.Now().Add(240 * time.Hour)
			accounts := &v09RestoreAccountRepo{
				account: Account{ID: 1, Type: accountType, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)},
			}
			svc := &adminServiceImpl{
				accountRepo: accounts,
				proxyRepo:   &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &future}}},
			}

			got, err := svc.RestoreAccountProxy(context.Background(), 1)
			require.NoError(t, err)
			require.Equal(t, 1, accounts.restoreCalls, "exactly one atomic CAS, no follow-up write")
			require.Nil(t, got.ProxyFallbackOriginID)
			require.Equal(t, int64(3), *got.ProxyID)
		})
	}
}

func TestRestoreAccountsByOriginProxyExpandsOriginByDefault(t *testing.T) {
	future := time.Now().Add(240 * time.Hour)
	svc := &adminServiceImpl{proxyRepo: &v09RestoreProxyRepo{proxies: map[int64]Proxy{
		3: {ID: 3, Status: StatusActive, ExpiresAt: &future},
	}}}
	// 逐账号读取返回各自的实际状态：1、2 仍挂在原代理 3 上，4 已被人工改绑。
	accounts := &originRestoreFake{byID: map[int64]*Account{
		1: {ID: 1, Type: AccountTypeAPIKey, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)},
		2: {ID: 2, Type: AccountTypeOAuth, ProxyID: v09Int64(7), ProxyFallbackOriginID: v09Int64(3)},
		4: {ID: 4, Type: AccountTypeAPIKey, ProxyID: v09Int64(5), ProxyFallbackOriginID: v09Int64(9)},
	}, originIDs: map[int64][]int64{3: {1, 2}}}
	svc.accountRepo = accounts

	restored, skipped, err := svc.RestoreAccountsByOriginProxy(context.Background(), 3, nil)
	require.NoError(t, err)
	require.Equal(t, []int64{1, 2}, restored)
	require.Empty(t, skipped)
	require.Equal(t, int64(3), *accounts.byID[1].ProxyID)
	require.Equal(t, int64(3), *accounts.byID[2].ProxyID)
	// 探测快照清理在仓库的 CAS 语句里（见 repository 测试）；服务层只做两次恢复调用。
	require.Equal(t, 2, accounts.restoreCalls)
}

func TestRestoreAccountsByOriginProxyRejectsBatchWhenAnyAccountIsForeign(t *testing.T) {
	future := time.Now().Add(240 * time.Hour)
	accounts := &originRestoreFake{byID: map[int64]*Account{
		1: {ID: 1, Type: AccountTypeAPIKey, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)},
		4: {ID: 4, Type: AccountTypeAPIKey, ProxyID: v09Int64(5), ProxyFallbackOriginID: v09Int64(9)},
	}}
	svc := &adminServiceImpl{
		accountRepo: accounts,
		proxyRepo:   &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &future}}},
	}

	_, _, err := svc.RestoreAccountsByOriginProxy(context.Background(), 3, []int64{1, 4})
	require.True(t, infraerrors.IsBadRequest(err))
	require.Equal(t, 0, accounts.restoreCalls, "a foreign id aborts the whole batch with zero writes")
}

// V09-AC223: an account that passed the batch validation but changed binding
// before its own CAS is reported as skipped, and the rest of the batch still
// runs to completion. A skip is not an error.
func TestRestoreAccountsByOriginProxySkipsConcurrentlyMovedAccount(t *testing.T) {
	future := time.Now().Add(240 * time.Hour)
	accounts := &originRestoreFake{byID: map[int64]*Account{
		1: {ID: 1, Type: AccountTypeAPIKey, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)},
		2: {ID: 2, Type: AccountTypeOAuth, ProxyID: v09Int64(7), ProxyFallbackOriginID: v09Int64(3)},
		3: {ID: 3, Type: AccountTypeAPIKey, ProxyID: v09Int64(8), ProxyFallbackOriginID: v09Int64(3)},
	}, conflictOn: 2}
	svc := &adminServiceImpl{
		accountRepo: accounts,
		proxyRepo:   &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &future}}},
	}

	restored, skipped, err := svc.RestoreAccountsByOriginProxy(context.Background(), 3, []int64{1, 2, 3})
	require.NoError(t, err, "a concurrent change is a skip, not a failure")
	require.Equal(t, []int64{1, 3}, restored, "the batch keeps running after a skip")
	require.Equal(t, []int64{2}, skipped)
	require.Equal(t, int64(3), *accounts.byID[1].ProxyID)
	require.Equal(t, int64(7), *accounts.byID[2].ProxyID, "the conflicting account keeps its binding")
	require.Equal(t, int64(3), *accounts.byID[3].ProxyID)
}

// A non-conflict error mid-batch used to discard the accounts already moved.
// The response now carries them, so the operator retries only the remainder.
func TestRestoreAccountsByOriginProxyReportsPartialProgress(t *testing.T) {
	future := time.Now().Add(240 * time.Hour)
	accounts := &originRestoreFake{byID: map[int64]*Account{
		1: {ID: 1, Type: AccountTypeAPIKey, ProxyID: v09Int64(9), ProxyFallbackOriginID: v09Int64(3)},
		2: {ID: 2, Type: AccountTypeOAuth, ProxyID: v09Int64(7), ProxyFallbackOriginID: v09Int64(3)},
		3: {ID: 3, Type: AccountTypeAPIKey, ProxyID: v09Int64(8), ProxyFallbackOriginID: v09Int64(3)},
	}, failRestoreOn: 3}
	svc := &adminServiceImpl{
		accountRepo: accounts,
		proxyRepo:   &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &future}}},
	}

	restored, skipped, err := svc.RestoreAccountsByOriginProxy(context.Background(), 3, []int64{1, 2, 3})
	require.Error(t, err)
	require.True(t, infraerrors.IsInternalServer(err), "a stopped batch is a server-side failure")
	require.Equal(t, []int64{1, 2}, restored, "accounts moved before the failure are reported")
	require.Empty(t, skipped)
	require.Equal(t, "1,2", infraerrors.FromError(err).Metadata["restored_ids"])
	require.Equal(t, "3", infraerrors.FromError(err).Metadata["remaining_ids"])
}

func TestRestoreAccountsByOriginProxyRejectsExpiredOrigin(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	accounts := &originRestoreFake{}
	svc := &adminServiceImpl{
		accountRepo: accounts,
		proxyRepo:   &v09RestoreProxyRepo{proxies: map[int64]Proxy{3: {ID: 3, Status: StatusActive, ExpiresAt: &past}}},
	}

	_, _, err := svc.RestoreAccountsByOriginProxy(context.Background(), 3, []int64{1})
	require.ErrorIs(t, err, ErrProxyFallbackOriginUnusable)
	require.Equal(t, 0, accounts.getCalls)
}

// originRestoreFake is a per-id account repository with the origin listing capability.
type originRestoreFake struct {
	AccountRepository
	byID         map[int64]*Account
	originIDs    map[int64][]int64
	restoreCalls int
	getCalls     int
	// failRestoreOn makes one account's CAS return a non-conflict error, which
	// exercises the partially-applied batch path.
	failRestoreOn int64
	// conflictOn makes one account's CAS miss (as if another request rebound it
	// between the batch validation and the write), exercising the skipped path.
	conflictOn int64
}

func (r *originRestoreFake) GetByID(_ context.Context, id int64) (*Account, error) {
	r.getCalls++
	a, ok := r.byID[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	cp := *a
	return &cp, nil
}

func (r *originRestoreFake) RestoreProxyFromFallbackOrigin(_ context.Context, accountID int64, expected *int64, origin int64, _ time.Time) (bool, error) {
	r.restoreCalls++
	if accountID == r.failRestoreOn {
		return false, errors.New("synthetic write failure")
	}
	if accountID == r.conflictOn {
		return false, nil
	}
	a, ok := r.byID[accountID]
	if !ok || a.ProxyFallbackOriginID == nil || *a.ProxyFallbackOriginID != origin {
		return false, nil
	}
	if (expected == nil) != (a.ProxyID == nil) || (expected != nil && *expected != *a.ProxyID) {
		return false, nil
	}
	a.ProxyID = &origin
	a.ProxyFallbackOriginID = nil
	return true, nil
}

func (r *originRestoreFake) ListAccountIDsWithFallbackOrigin(_ context.Context, originProxyID int64) ([]int64, error) {
	return r.originIDs[originProxyID], nil
}
