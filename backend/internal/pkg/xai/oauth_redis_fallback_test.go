//go:build unit

package xai

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/testutil/redisfake"
	"github.com/stretchr/testify/require"
)

func TestSessionStoreRedisFallbackIsLimitedToFailedWrites(t *testing.T) {
	srv := redisfake.New(t)
	client := srv.NewClient(t)
	store := NewRedisSessionStore(client)
	defer store.Stop()
	session := func(state string) *OAuthSession { return &OAuthSession{State: state, CreatedAt: time.Now()} }

	store.Set("remote", session("remote"))
	require.NoError(t, store.remote.Delete(context.Background(), "remote"))
	_, ok := store.Get("remote")
	require.False(t, ok, "a remote miss must not revive the stale local copy")

	srv.SetDown(true)
	store.Set("local-only", session("local"))
	got, ok := store.Get("local-only")
	require.True(t, ok)
	require.Equal(t, "local", got.State)
	require.True(t, store.TryConsumeSession("local-only"))
	require.False(t, store.TryConsumeSession("local-only"))
}

func TestSessionStoreRedisCrossInstanceSingleUse(t *testing.T) {
	srv := redisfake.New(t)
	newStore := func() *SessionStore {
		store := NewRedisSessionStore(srv.NewClient(t))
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
	require.Equal(t, SessionTTL, srv.TTL("oauth:session:xai:session"))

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
	require.Equal(t, SessionTTL, srv.TTL("oauth:session:xai:used:session"))

	callback.Delete("session")
	_, ok = start.Get("session")
	require.False(t, ok, "remote deletion must be visible to the issuing instance")
	require.False(t, start.TryConsumeSession("session"))

	start.Set("expired", issued)
	srv.Advance(SessionTTL + time.Second)
	_, ok = callback.Get("expired")
	require.False(t, ok)
	require.False(t, start.TryConsumeSession("expired"))
}
