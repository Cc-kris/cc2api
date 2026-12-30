//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthCache_RejectsStaleSnapshotsAfterV11GroupFieldsAdded(t *testing.T) {
	svc := &APIKeyService{}
	require.Equal(t, 24, apiKeyAuthSnapshotVersion)

	for _, staleVer := range []int{21, 22, 23} {
		apiKey, ok, err := svc.applyAuthCacheEntry("k-stale", &APIKeyAuthCacheEntry{
			Snapshot: &APIKeyAuthSnapshot{Version: staleVer},
		})
		require.NoError(t, err)
		require.False(t, ok, "stale v%d snapshot must be invalidated when version is bumped to v24", staleVer)
		require.Nil(t, apiKey)
	}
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

	restored, ok, err := (&APIKeyService{}).applyAuthCacheEntry("k-v23-current", &APIKeyAuthCacheEntry{Snapshot: snapshot})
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

func TestAPIKeyAuthCacheAllowLiveSnapshotRoundTripAndVersionBump(t *testing.T) {
	svc := &APIKeyService{}

	// Stale v21/v22 snapshots (pre-AllowLive) must be rejected so cached keys rebuild.
	for _, staleVer := range []int{21, 22} {
		staleKey, ok, err := svc.applyAuthCacheEntry("k-stale", &APIKeyAuthCacheEntry{
			Snapshot: &APIKeyAuthSnapshot{Version: staleVer},
		})
		require.NoError(t, err)
		require.False(t, ok)
		require.Nil(t, staleKey)
	}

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

func TestAPIKeyAuthCache_RequirePrivacySetRoundTrip(t *testing.T) {
	svc := &APIKeyService{}
	groupID := int64(88)

	for _, requirePrivacy := range []bool{true, false} {
		apiKey := &APIKey{
			ID:      12,
			UserID:  22,
			GroupID: &groupID,
			Status:  StatusActive,
			User:    &User{ID: 22, Status: StatusActive, Role: RoleUser},
			Group: &Group{
				ID:                groupID,
				Name:              "openai-privacy",
				Platform:          PlatformOpenAI,
				Status:            StatusActive,
				SubscriptionType:  SubscriptionTypeStandard,
				RateMultiplier:    1,
				RequirePrivacySet: requirePrivacy,
			},
		}

		snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
		require.NotNil(t, snapshot)
		require.NotNil(t, snapshot.Group)
		require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
		require.Equal(t, requirePrivacy, snapshot.Group.RequirePrivacySet)

		restored, hit, err := (&APIKeyService{}).applyAuthCacheEntry("k-current-privacy", &APIKeyAuthCacheEntry{
			Snapshot: snapshot,
		})
		require.NoError(t, err)
		require.True(t, hit)
		require.NotNil(t, restored)
		require.NotNil(t, restored.Group)
		require.Equal(t, requirePrivacy, restored.Group.RequirePrivacySet)
	}
}
