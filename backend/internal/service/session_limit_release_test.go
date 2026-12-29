package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// sessionLimitReleaseCacheStub 记录 UnregisterSession 调用，用于验证释放逻辑
type sessionLimitReleaseCacheStub struct {
	SessionLimitCache

	unregistered map[int64][]string
	lastCtx      context.Context
	err          error
}

func newSessionLimitReleaseCacheStub() *sessionLimitReleaseCacheStub {
	return &sessionLimitReleaseCacheStub{
		unregistered: make(map[int64][]string),
	}
}

func (s *sessionLimitReleaseCacheStub) UnregisterSession(ctx context.Context, accountID int64, sessionUUID string) error {
	s.lastCtx = ctx
	if s.err != nil {
		return s.err
	}
	s.unregistered[accountID] = append(s.unregistered[accountID], sessionUUID)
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
