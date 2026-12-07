//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestPasskeySessionStoreStoreAndConsumeSingleUse(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := NewPasskeySessionStore(rdb)
	ctx := context.Background()

	token, err := store.Store(ctx, &service.PasskeySession{
		Kind:   "login",
		UserID: 42,
		WebAuthn: webauthn.SessionData{
			Challenge: "test-challenge",
		},
	}, 2*time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, token)

	session, err := store.Consume(ctx, token)
	require.NoError(t, err)
	require.Equal(t, "login", session.Kind)
	require.Equal(t, int64(42), session.UserID)
	require.Equal(t, "test-challenge", session.WebAuthn.Challenge)

	// Single-use: second consume must fail with ErrPasskeySession.
	_, err = store.Consume(ctx, token)
	require.ErrorIs(t, err, service.ErrPasskeySession)

	// Empty or oversized tokens are rejected.
	_, err = store.Consume(ctx, "   ")
	require.ErrorIs(t, err, service.ErrPasskeySession)
}
