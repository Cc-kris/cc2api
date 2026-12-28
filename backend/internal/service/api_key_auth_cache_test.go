package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthCacheAllowLiveSnapshotRoundTripAndVersionBump(t *testing.T) {
	svc := &APIKeyService{}

	// Stale v21 snapshot (pre-AllowLive) must be rejected so cached keys rebuild.
	staleKey, ok, err := svc.applyAuthCacheEntry("k-stale-v21", &APIKeyAuthCacheEntry{
		Snapshot: &APIKeyAuthSnapshot{Version: 21},
	})
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, staleKey)

	groupID := int64(77)
	for _, allowLive := range []bool{true, false} {
		apiKey := &APIKey{
			ID:      10,
			UserID:  20,
			GroupID: &groupID,
			Status:  StatusActive,
			User:    &User{ID: 20, Status: StatusActive, Role: RoleUser},
			Group: &Group{
				ID:               groupID,
				Name:             "openai-live",
				Platform:         PlatformOpenAI,
				Status:           StatusActive,
				SubscriptionType: SubscriptionTypeStandard,
				RateMultiplier:   1,
				AllowLive:        allowLive,
			},
		}

		snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
		require.NotNil(t, snapshot)
		require.NotNil(t, snapshot.Group)
		require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
		require.Equal(t, allowLive, snapshot.Group.AllowLive)

		restored, hit, err := (&APIKeyService{}).applyAuthCacheEntry("k-current-live", &APIKeyAuthCacheEntry{
			Snapshot: snapshot,
		})
		require.NoError(t, err)
		require.True(t, hit)
		require.NotNil(t, restored)
		require.NotNil(t, restored.Group)
		require.Equal(t, allowLive, restored.Group.AllowLive)
	}
}
