//go:build unit

package xai

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestSessionStoreRedisFallbackIsLimitedToFailedWrites(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	store := NewRedisSessionStore(client)
	defer store.Stop()
	session := func(state string) *OAuthSession { return &OAuthSession{State: state, CreatedAt: time.Now()} }

	store.Set("remote", session("remote"))
	require.NoError(t, store.remote.Delete(context.Background(), "remote"))
	_, ok := store.Get("remote")
	require.False(t, ok, "a remote miss must not revive the stale local copy")

	mr.Close()
	store.Set("local-only", session("local"))
	got, ok := store.Get("local-only")
	require.True(t, ok)
	require.Equal(t, "local", got.State)
	require.True(t, store.TryConsumeSession("local-only"))
	require.False(t, store.TryConsumeSession("local-only"))
}

func TestSessionStoreRedisCrossInstanceSingleUse(t *testing.T) {
	mr := miniredis.RunT(t)
	newStore := func() *SessionStore {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = rdb.Close() })
		store := NewRedisSessionStore(rdb)
		t.Cleanup(store.Stop)
		return store
	}
	start, callback := newStore(), newStore()
	issued := &OAuthSession{
		State: "state", CodeVerifier: "verifier", CodeChallenge: "challenge",
		ClientID: "local-client", Scope: "scope", ProxyURL: "https://proxy.example.test",
		RedirectURI: DefaultRedirectURI, CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	start.Set("session", issued)
	got, ok := callback.Get("session")
	require.True(t, ok)
	require.Equal(t, issued, got)
	require.Equal(t, SessionTTL, mr.TTL("oauth:session:xai:session"))

	var claimed atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		store := []*SessionStore{start, callback}[i%2]
		wg.Go(func() {
			if store.TryConsumeSession("session") {
				claimed.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, claimed.Load())

	callback.Delete("session")
	_, ok = start.Get("session")
	require.False(t, ok, "remote deletion must be visible to the issuing instance")
	require.False(t, start.TryConsumeSession("session"))

	start.Set("expired", issued)
	mr.FastForward(SessionTTL + time.Second)
	_, ok = callback.Get("expired")
	require.False(t, ok)
	require.False(t, start.TryConsumeSession("expired"))
}
