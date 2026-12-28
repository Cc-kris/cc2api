//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthCache_RejectsV21SnapshotAfterAudioPricingAdded(t *testing.T) {
	svc := &APIKeyService{}
	require.Equal(t, 22, apiKeyAuthSnapshotVersion)

	apiKey, ok, err := svc.applyAuthCacheEntry("k-v21-stale", &APIKeyAuthCacheEntry{
		Snapshot: &APIKeyAuthSnapshot{Version: 21},
	})
	require.NoError(t, err)
	require.False(t, ok, "v21 snapshot must be invalidated when version is bumped to v22")
	require.Nil(t, apiKey)
}

func TestAPIKeyAuthCache_AudioPricingSnapshotRoundTrip(t *testing.T) {
	svc := &APIKeyService{}
	groupID := int64(362)
	rt := 0.08
	ttsFree := 0.0
	// AudioSTTPricePerHour intentionally left nil to verify default fallback preservation.

	src := &APIKey{
		ID:      101,
		UserID:  202,
		GroupID: &groupID,
		Status:  StatusActive,
		User:    &User{ID: 202, Status: StatusActive, Role: RoleUser},
		Group: &Group{
			ID:                           groupID,
			Name:                         "grok-voice",
			Platform:                     PlatformGrok,
			Status:                       StatusActive,
			SubscriptionType:             SubscriptionTypeStandard,
			RateMultiplier:               1.2,
			AudioRealtimePricePerMin:     &rt,
			AudioTTSPricePerMillionChars: &ttsFree,
			AudioSTTPricePerHour:         nil,
		},
	}

	snapshot := svc.snapshotFromAPIKey(context.Background(), src)
	require.NotNil(t, snapshot)
	require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
	require.NotNil(t, snapshot.Group)
	require.NotNil(t, snapshot.Group.AudioRealtimePricePerMin)
	require.Equal(t, 0.08, *snapshot.Group.AudioRealtimePricePerMin)
	require.NotNil(t, snapshot.Group.AudioTTSPricePerMillionChars)
	require.Equal(t, 0.0, *snapshot.Group.AudioTTSPricePerMillionChars)
	require.Nil(t, snapshot.Group.AudioSTTPricePerHour)

	// Mutating source pointers must not mutate snapshot.
	*src.Group.AudioRealtimePricePerMin = 99.0
	*src.Group.AudioTTSPricePerMillionChars = 88.0
	require.Equal(t, 0.08, *snapshot.Group.AudioRealtimePricePerMin)
	require.Equal(t, 0.0, *snapshot.Group.AudioTTSPricePerMillionChars)

	restored, ok, err := (&APIKeyService{}).applyAuthCacheEntry("k-v22-current", &APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, restored)
	require.NotNil(t, restored.Group)
	require.NotNil(t, restored.Group.AudioRealtimePricePerMin)
	require.Equal(t, 0.08, *restored.Group.AudioRealtimePricePerMin)
	require.NotNil(t, restored.Group.AudioTTSPricePerMillionChars)
	require.Equal(t, 0.0, *restored.Group.AudioTTSPricePerMillionChars)
	require.Nil(t, restored.Group.AudioSTTPricePerHour)
}
