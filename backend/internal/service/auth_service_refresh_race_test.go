//go:build unit

package service_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// barrierRefreshTokenCacheStub 让所有并发请求都先读到旧 token，再统一放行，
// 从而确定性地复现 "Get 之后、消费之前" 的 double-spend 窗口。
type barrierRefreshTokenCacheStub struct {
	*emailBindRefreshTokenCacheStub

	target  int
	barrier chan struct{}
	mu      sync.Mutex
	reads   int
}

func newBarrierRefreshTokenCacheStub(target int) *barrierRefreshTokenCacheStub {
	return &barrierRefreshTokenCacheStub{
		emailBindRefreshTokenCacheStub: newEmailBindRefreshTokenCacheStub(),
		target:                         target,
		barrier:                        make(chan struct{}),
	}
}

func (s *barrierRefreshTokenCacheStub) GetRefreshToken(ctx context.Context, tokenHash string) (*service.RefreshTokenData, error) {
	data, err := s.emailBindRefreshTokenCacheStub.GetRefreshToken(ctx, tokenHash)

	s.mu.Lock()
	s.reads++
	if s.reads == s.target {
		close(s.barrier)
	}
	s.mu.Unlock()
	<-s.barrier
	return data, err
}

// 同一个 refresh token 并发刷新时，只能有一个请求成功兑换，其余必须失败。
func TestAuthServiceRefreshTokenPairConsumesTokenOnce(t *testing.T) {
	ctx := context.Background()
	const workers = 8
	cache := newBarrierRefreshTokenCacheStub(workers)

	user := &service.User{
		ID:           41,
		Email:        "refresh-race@example.com",
		Username:     "refresh-race",
		Role:         service.RoleUser,
		Status:       service.StatusActive,
		TokenVersion: 1,
	}
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-refresh-race-secret",
			ExpireHour:               1,
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
	}
	svc := service.NewAuthService(nil, newEmailBindUserRepoStub(user), nil, cache, cfg, nil, nil, nil, nil, nil, nil, nil, nil)

	pair, err := svc.GenerateTokenPair(ctx, user, "")
	require.NoError(t, err)

	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, refreshErr := svc.RefreshTokenPair(ctx, pair.RefreshToken)
			errs <- refreshErr
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	successes, invalid := 0, 0
	for refreshErr := range errs {
		switch {
		case refreshErr == nil:
			successes++
		case errors.Is(refreshErr, service.ErrRefreshTokenInvalid):
			invalid++
		default:
			t.Fatalf("unexpected refresh error: %v", refreshErr)
		}
	}
	require.Equal(t, 1, successes)
	require.Equal(t, workers-1, invalid)

	// 并发轮换成功后再次重放同一旧令牌必须返回 ErrRefreshTokenInvalid。
	_, replayErr := svc.RefreshTokenPair(ctx, pair.RefreshToken)
	require.ErrorIs(t, replayErr, service.ErrRefreshTokenInvalid)
}

// Redis 消费失败时必须失败关闭，严禁跳过旧令牌失效继续签发新令牌。
func TestAuthServiceRefreshTokenPairFailsClosedOnConsumeError(t *testing.T) {
	ctx := context.Background()
	cache := newEmailBindRefreshTokenCacheStub()

	user := &service.User{
		ID:           42,
		Email:        "refresh-fail-closed@example.com",
		Username:     "refresh-fail-closed",
		Role:         service.RoleUser,
		Status:       service.StatusActive,
		TokenVersion: 1,
	}
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-refresh-fail-closed-secret",
			ExpireHour:               1,
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
	}
	svc := service.NewAuthService(nil, newEmailBindUserRepoStub(user), nil, cache, cfg, nil, nil, nil, nil, nil, nil, nil, nil)

	pair, err := svc.GenerateTokenPair(ctx, user, "")
	require.NoError(t, err)

	beforeHashes, err := cache.GetUserTokenHashes(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, beforeHashes, 1)

	cache.mu.Lock()
	cache.consumeErr = errors.New("redis connection reset")
	cache.mu.Unlock()

	rotated, err := svc.RefreshTokenPair(ctx, pair.RefreshToken)
	require.Nil(t, rotated)
	require.ErrorIs(t, err, service.ErrServiceUnavailable)

	afterHashes, err := cache.GetUserTokenHashes(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, beforeHashes, afterHashes)
}

// 正常单次续期保持不变，且过期令牌返回 ErrRefreshTokenExpired。
func TestAuthServiceRefreshTokenPairNormalRotationAndExpired(t *testing.T) {
	ctx := context.Background()
	cache := newEmailBindRefreshTokenCacheStub()

	user := &service.User{
		ID:           43,
		Email:        "refresh-normal@example.com",
		Username:     "refresh-normal",
		Role:         service.RoleUser,
		Status:       service.StatusActive,
		TokenVersion: 1,
	}
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-refresh-normal-secret",
			ExpireHour:               1,
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
	}
	svc := service.NewAuthService(nil, newEmailBindUserRepoStub(user), nil, cache, cfg, nil, nil, nil, nil, nil, nil, nil, nil)

	pair, err := svc.GenerateTokenPair(ctx, user, "")
	require.NoError(t, err)

	rotated, err := svc.RefreshTokenPair(ctx, pair.RefreshToken)
	require.NoError(t, err)
	require.NotNil(t, rotated)
	require.NotEmpty(t, rotated.AccessToken)
	require.NotEmpty(t, rotated.RefreshToken)
	require.NotEqual(t, pair.RefreshToken, rotated.RefreshToken)

	// 旧令牌已失效，新令牌可以正常继续轮换。
	_, err = svc.RefreshTokenPair(ctx, pair.RefreshToken)
	require.ErrorIs(t, err, service.ErrRefreshTokenInvalid)

	// 将新令牌置为过期后刷新，返回 ErrRefreshTokenExpired。
	cache.mu.Lock()
	for _, data := range cache.tokens {
		data.ExpiresAt = time.Now().Add(-time.Minute)
	}
	cache.mu.Unlock()

	expiredRes, err := svc.RefreshTokenPair(ctx, rotated.RefreshToken)
	require.Nil(t, expiredRes)
	require.ErrorIs(t, err, service.ErrRefreshTokenExpired)
}
