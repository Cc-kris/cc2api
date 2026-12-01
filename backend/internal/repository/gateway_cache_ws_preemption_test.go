package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/testutil/billingredisfixture"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newSessionWindowRedisFixture(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	fixture, rdb := billingredisfixture.New(t, billingredisfixture.Options{Scripts: []*redis.Script{
		claimOpenAIResponsesSessionWindowScript,
		compareAndRefreshOpenAIResponsesSessionWindowScript,
		compareAndDeleteOpenAIResponsesSessionWindowScript,
	}})
	return fixture.Keyspace(), rdb
}

func TestGatewayCacheOpenAIWSSessionWindowAtomicOwner(t *testing.T) {
	mr, rdb := newSessionWindowRedisFixture(t)
	cache := &gatewayCache{rdb: rdb}
	ctx := context.Background()
	old, err := cache.ClaimOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte("owner-a"), time.Minute)
	require.NoError(t, err)
	require.Empty(t, old)
	old, err = cache.ClaimOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte("owner-b"), time.Minute)
	require.NoError(t, err)
	require.Equal(t, "owner-a", string(old))
	ok, err := cache.CompareAndRefreshOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte("owner-a"), time.Hour)
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = cache.CompareAndDeleteOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte("owner-a"))
	require.NoError(t, err)
	require.False(t, ok)
	value, err := mr.Get(buildOpenAIResponsesSessionWindowKey(1, "scope"))
	require.NoError(t, err)
	require.Equal(t, "owner-b", value)
	require.Equal(t, time.Minute, mr.TTL(buildOpenAIResponsesSessionWindowKey(1, "scope")))
	ok, err = cache.CompareAndRefreshOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte("owner-b"), 2*time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	mr.FastForward(90 * time.Second)
	require.True(t, mr.Exists(buildOpenAIResponsesSessionWindowKey(1, "scope")))
	// Distinct groups do not interfere with this owner.
	_, err = cache.ClaimOpenAIResponsesSessionWindow(ctx, 2, "scope", []byte("owner-c"), time.Minute)
	require.NoError(t, err)
	ok, err = cache.CompareAndDeleteOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte("owner-b"))
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, mr.Exists(buildOpenAIResponsesSessionWindowKey(2, "scope")))
	require.False(t, mr.Exists(buildOpenAIResponsesSessionWindowKey(1, "scope")))
}

func TestGatewayCacheOpenAIWSSessionWindowConcurrentClaims(t *testing.T) {
	mr, rdb := newSessionWindowRedisFixture(t)
	cache := &gatewayCache{rdb: rdb}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const claims = 8
	type result struct {
		owner, previous string
		err             error
	}
	start := make(chan struct{})
	results := make(chan result, claims)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	for i := range claims {
		wg.Go(func() {
			owner := fmt.Sprintf("owner-%d\x00\xff", i)
			<-start
			previous, err := cache.ClaimOpenAIResponsesSessionWindow(ctx, 1, "scope", []byte(owner), time.Minute)
			results <- result{owner: owner, previous: string(previous), err: err}
		})
	}
	close(start)
	predecessors := make(map[string]string, claims)
	for range claims {
		select {
		case r := <-results:
			require.NoError(t, r.err)
			predecessors[r.owner] = r.previous
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// The final owner and all returned predecessors must form one chain. Lost
	// updates, duplicate empty predecessors, or corrupted owner bytes break it.
	owner, err := mr.Get(buildOpenAIResponsesSessionWindowKey(1, "scope"))
	require.NoError(t, err)
	for range claims {
		previous, ok := predecessors[owner]
		require.True(t, ok, "unknown or repeated owner %q", owner)
		delete(predecessors, owner)
		owner = previous
	}
	require.Empty(t, owner)
	require.Empty(t, predecessors)
}
