package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// sessionLimitReleaseCacheStub 记录 RegisterSessionLease / ConfirmSession / UnregisterSession 调用
type sessionLimitReleaseCacheStub struct {
	SessionLimitCache

	active       map[int64]map[string]int // >0 表示待确认引用计数；0 表示已确认
	unregistered map[int64][]string
	confirmed    map[int64][]string
	lastCtx      context.Context
	onUnregister func(ctx context.Context)
	registerErr  error
	err          error
}

func newSessionLimitReleaseCacheStub() *sessionLimitReleaseCacheStub {
	return &sessionLimitReleaseCacheStub{
		active:       make(map[int64]map[string]int),
		unregistered: make(map[int64][]string),
		confirmed:    make(map[int64][]string),
	}
}

func (s *sessionLimitReleaseCacheStub) RegisterSessionLease(_ context.Context, accountID int64, sessionUUID string, maxSessions int, _ time.Duration) (bool, bool, error) {
	if s.registerErr != nil {
		return true, false, s.registerErr
	}
	if s.active[accountID] == nil {
		s.active[accountID] = make(map[string]int)
	}
	if pending, exists := s.active[accountID][sessionUUID]; exists {
		if pending > 0 {
			s.active[accountID][sessionUUID] = pending + 1
			return true, true, nil
		}
		return true, false, nil
	}
	if len(s.active[accountID]) >= maxSessions {
		return false, false, nil
	}
	s.active[accountID][sessionUUID] = 1
	return true, true, nil
}

func (s *sessionLimitReleaseCacheStub) ConfirmSession(ctx context.Context, accountID int64, sessionUUID string) error {
	s.lastCtx = ctx
	if s.err != nil {
		return s.err
	}
	s.confirmed[accountID] = append(s.confirmed[accountID], sessionUUID)
	if s.active[accountID] != nil {
		if _, ok := s.active[accountID][sessionUUID]; ok {
			s.active[accountID][sessionUUID] = 0
		}
	}
	return nil
}

func (s *sessionLimitReleaseCacheStub) UnregisterSession(ctx context.Context, accountID int64, sessionUUID string) error {
	s.lastCtx = ctx
	if s.onUnregister != nil {
		s.onUnregister(ctx)
	}
	if s.err != nil {
		return s.err
	}
	s.unregistered[accountID] = append(s.unregistered[accountID], sessionUUID)
	if s.active[accountID] != nil {
		if pending, ok := s.active[accountID][sessionUUID]; ok && pending > 0 {
			if pending-1 <= 0 {
				delete(s.active[accountID], sessionUUID)
			} else {
				s.active[accountID][sessionUUID] = pending - 1
			}
		}
	}
	return nil
}

func newSessionLimitTestAccount(accountType string) *Account {
	return &Account{
		ID:       42,
		Platform: PlatformAnthropic,
		Type:     accountType,
		Extra:    map[string]any{"max_sessions": 1},
	}
}

func TestSessionLimitRelease_ReleasesRegisteredSlotAndBoundsContext(t *testing.T) {
	for _, accType := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
		t.Run(accType, func(t *testing.T) {
			cache := newSessionLimitReleaseCacheStub()
			svc := &GatewayService{sessionLimitCache: cache}
			acc := newSessionLimitTestAccount(accType)

			// 即使调用方传入已取消的上下文，也应通过由 context.Background() 派生的有界上下文完成释放
			canceledCtx, cancel := context.WithCancel(context.Background())
			cancel()

			svc.ReleaseAccountSession(canceledCtx, acc, "session-hash-1")

			require.Equal(t, []string{"session-hash-1"}, cache.unregistered[42],
				"应立即移除注册的会话槽")
			require.NotNil(t, cache.lastCtx)
			_, hasDeadline := cache.lastCtx.Deadline()
			require.True(t, hasDeadline, "释放操作必须使用有界超时上下文")
		})
	}
}

func TestSessionLimitRelease_NoOpForInapplicableAccounts(t *testing.T) {
	apiKeyAcc := &Account{
		ID:       43,
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{"max_sessions": 1},
	}
	openAIOAuthAcc := &Account{
		ID:       45,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"max_sessions": 1},
	}
	noLimitAcc := &Account{
		ID:       44,
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
	}
	enabledAcc := newSessionLimitTestAccount(AccountTypeOAuth)

	cases := []struct {
		name      string
		account   *Account
		sessionID string
	}{
		{"api_key_account", apiKeyAcc, "session-hash"},
		{"openai_oauth_account", openAIOAuthAcc, "session-hash"},
		{"max_sessions_disabled", noLimitAcc, "session-hash"},
		{"empty_session_id", enabledAcc, ""},
		{"nil_account", nil, "session-hash"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := newSessionLimitReleaseCacheStub()
			svc := &GatewayService{sessionLimitCache: cache}
			svc.ReleaseAccountSession(context.Background(), tc.account, tc.sessionID)
			require.Empty(t, cache.unregistered, "不适用账号不应触发释放")
		})
	}
}

func TestSessionLimitRelease_NilCacheAndErrorTolerance(t *testing.T) {
	// nil service / nil cache：no-op
	var nilSvc *GatewayService
	nilSvc.ReleaseAccountSession(context.Background(), newSessionLimitTestAccount(AccountTypeOAuth), "session-hash")

	svc := &GatewayService{}
	svc.ReleaseAccountSession(context.Background(), newSessionLimitTestAccount(AccountTypeOAuth), "session-hash")

	// 底层错误：不 panic
	cache := &sessionLimitReleaseCacheStub{err: errors.New("redis down")}
	svc = &GatewayService{sessionLimitCache: cache}
	svc.ReleaseAccountSession(context.Background(), newSessionLimitTestAccount(AccountTypeOAuth), "session-hash")
}

func TestSessionLimitRelease_Idempotent(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	acc := newSessionLimitTestAccount(AccountTypeOAuth)

	svc.ReleaseAccountSession(context.Background(), acc, "session-hash")
	svc.ReleaseAccountSession(context.Background(), acc, "session-hash")

	require.Len(t, cache.unregistered[42], 2)
}

func TestSessionLimitRelease_IndependentOfLiveContextCancellation(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	acc := newSessionLimitTestAccount(AccountTypeOAuth)

	// 传入尚未取消但带短超时的请求 ctx；在释放执行途中取消请求 ctx，
	// releaseCtx 仍必须独立保持未取消且拥有完整的 5 秒超时窗口。
	reqCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	var errAfterCancel error
	var deadline time.Time
	cache.onUnregister = func(releaseCtx context.Context) {
		cancel()
		errAfterCancel = releaseCtx.Err()
		deadline, _ = releaseCtx.Deadline()
	}

	before := time.Now()
	svc.ReleaseAccountSession(reqCtx, acc, "session-live-cancel")

	require.NoError(t, errAfterCancel, "取消请求 ctx 不得联动取消释放上下文")
	require.True(t, deadline.After(before.Add(sessionLimitReleaseTimeout-time.Second)),
		"释放上下文必须使用独立 5s 超时而非继承短请求 deadline")
}

func TestSessionLimitRelease_CheckAndRegisterFailOpenDoesNotAcquireLease(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	cache.registerErr = errors.New("redis connection reset")
	svc := &GatewayService{sessionLimitCache: cache}
	acc := newSessionLimitTestAccount(AccountTypeOAuth)

	allowed, leased := svc.checkAndRegisterSession(context.Background(), acc, "session-failopen")
	require.True(t, allowed, "缓存错误应 fail-open 允许通过")
	require.False(t, leased, "fail-open 不得标记持有可释放会话租约")
}

type hydrateFailAccountRepoStub struct {
	AccountRepository
	err error
}

func (r hydrateFailAccountRepoStub) GetByID(_ context.Context, _ int64) (*Account, error) {
	return nil, r.err
}

type hydrateTestSnapshotCache struct {
	SchedulerCache
	accounts []*Account
}

func (c *hydrateTestSnapshotCache) GetSnapshot(_ context.Context, _ SchedulerBucket) ([]*Account, bool, error) {
	out := make([]*Account, len(c.accounts))
	for i, a := range c.accounts {
		cp := *a
		out[i] = &cp
	}
	return out, true, nil
}

func (c *hydrateTestSnapshotCache) GetAccount(_ context.Context, _ int64) (*Account, error) {
	// 返回 nil 强制 SchedulerSnapshotService.GetAccount 回源 DB（从而触发 hydrate 失败）
	return nil, nil
}

type hydrateTestConcurrencyCache struct {
	ConcurrencyCache
	acquireOK bool
	released  int
}

func (c *hydrateTestConcurrencyCache) AcquireAccountSlot(_ context.Context, _ int64, _ int, _ string) (bool, error) {
	return c.acquireOK, nil
}

func (c *hydrateTestConcurrencyCache) ReleaseAccountSlot(_ context.Context, _ int64, _ string) error {
	c.released++
	return nil
}

func (c *hydrateTestConcurrencyCache) GetAccountsLoadBatch(_ context.Context, accounts []AccountWithConcurrency) (map[int64]*AccountLoadInfo, error) {
	out := make(map[int64]*AccountLoadInfo, len(accounts))
	for _, a := range accounts {
		load := 0
		if !c.acquireOK {
			load = 100
		}
		out[a.ID] = &AccountLoadInfo{AccountID: a.ID, LoadRate: load}
	}
	return out, nil
}

func TestSessionLimitRelease_HydrateFailureRollsBackNewlyRegisteredSession(t *testing.T) {
	t.Run("acquired_slot_hydrate_failure_rolls_back_slot_and_session", func(t *testing.T) {
		acc := &Account{
			ID:          4201,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Priority:    1,
			Extra:       map[string]any{"max_sessions": 1},
		}
		sessionCache := newSessionLimitReleaseCacheStub()
		concCache := &hydrateTestConcurrencyCache{acquireOK: true}
		snapshot := NewSchedulerSnapshotService(
			&hydrateTestSnapshotCache{accounts: []*Account{acc}},
			nil,
			hydrateFailAccountRepoStub{err: errors.New("db hydrate failed")},
			nil,
			nil,
		)
		svc := &GatewayService{
			cfg:                &config.Config{Gateway: config.GatewayConfig{Scheduling: config.GatewaySchedulingConfig{LoadBatchEnabled: true}}},
			concurrencyService: NewConcurrencyService(concCache),
			schedulerSnapshot:  snapshot,
			sessionLimitCache:  sessionCache,
		}

		sel, err := svc.SelectAccountWithLoadAwareness(context.Background(), nil, "sess-hydrate-fail", "claude-sonnet-4-5", nil, "", 0)
		require.Error(t, err)
		require.Nil(t, sel)
		require.Equal(t, 1, concCache.released, "hydrate 失败必须回滚并发槽位")
		require.Equal(t, []string{"sess-hydrate-fail"}, sessionCache.unregistered[acc.ID], "hydrate 失败必须回滚本次新登记的会话槽")
		require.Empty(t, sessionCache.active[acc.ID], "回滚后会话槽不得泄漏")
	})

	t.Run("wait_plan_hydrate_failure_rolls_back_session", func(t *testing.T) {
		acc := &Account{
			ID:          4202,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Priority:    1,
			Extra:       map[string]any{"max_sessions": 1},
		}
		sessionCache := newSessionLimitReleaseCacheStub()
		concCache := &hydrateTestConcurrencyCache{acquireOK: false}
		snapshot := NewSchedulerSnapshotService(
			&hydrateTestSnapshotCache{accounts: []*Account{acc}},
			nil,
			hydrateFailAccountRepoStub{err: errors.New("db hydrate failed")},
			nil,
			nil,
		)
		svc := &GatewayService{
			cfg:                &config.Config{Gateway: config.GatewayConfig{Scheduling: config.GatewaySchedulingConfig{LoadBatchEnabled: true}}},
			concurrencyService: NewConcurrencyService(concCache),
			schedulerSnapshot:  snapshot,
			sessionLimitCache:  sessionCache,
		}

		sel, err := svc.SelectAccountWithLoadAwareness(context.Background(), nil, "sess-wait-hydrate-fail", "claude-sonnet-4-5", nil, "", 0)
		require.Error(t, err)
		require.Nil(t, sel)
		require.Equal(t, []string{"sess-wait-hydrate-fail"}, sessionCache.unregistered[acc.ID], "等待计划路径 hydrate 失败同样必须回滚本次新登记会话槽")
		require.Empty(t, sessionCache.active[acc.ID])
	})

	t.Run("reused_confirmed_session_not_rolled_back_on_hydrate_failure", func(t *testing.T) {
		acc := &Account{
			ID:          4203,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Priority:    1,
			Extra:       map[string]any{"max_sessions": 1},
		}
		sessionCache := newSessionLimitReleaseCacheStub()
		// 预先存在已确认会话
		sessionCache.active[acc.ID] = map[string]int{"sess-confirmed": 0}
		concCache := &hydrateTestConcurrencyCache{acquireOK: true}
		snapshot := NewSchedulerSnapshotService(
			&hydrateTestSnapshotCache{accounts: []*Account{acc}},
			nil,
			hydrateFailAccountRepoStub{err: errors.New("db hydrate failed")},
			nil,
			nil,
		)
		svc := &GatewayService{
			cfg:                &config.Config{Gateway: config.GatewayConfig{Scheduling: config.GatewaySchedulingConfig{LoadBatchEnabled: true}}},
			concurrencyService: NewConcurrencyService(concCache),
			schedulerSnapshot:  snapshot,
			sessionLimitCache:  sessionCache,
		}

		sel, err := svc.SelectAccountWithLoadAwareness(context.Background(), nil, "sess-confirmed", "claude-sonnet-4-5", nil, "", 0)
		require.Error(t, err)
		require.Nil(t, sel)
		require.Equal(t, 1, concCache.released)
		require.Empty(t, sessionCache.unregistered[acc.ID], "复用已确认会话在 hydrate 失败时不得触发释放")
		require.Contains(t, sessionCache.active[acc.ID], "sess-confirmed")
	})
}
