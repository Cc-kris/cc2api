//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthSnapshotExclusiveGroupRoundTrip(t *testing.T) {
	groupID := int64(22)
	apiKey := &APIKey{ID: 3, UserID: 4, GroupID: &groupID, Status: StatusActive, User: &User{ID: 4, Status: StatusActive, Role: RoleUser, AllowedGroups: []int64{22, 33}, RestrictPublicGroups: true}, Group: &Group{ID: groupID, Name: "exclusive", Status: StatusActive, IsExclusive: true}}
	svc := &APIKeyService{}
	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
	require.Equal(t, []int64{22, 33}, snapshot.User.AllowedGroups)
	require.True(t, snapshot.User.RestrictPublicGroups)
	require.True(t, snapshot.Group.IsExclusive)
	restored, ok, err := svc.applyAuthCacheEntry(apiKey.Key, &APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []int64{22, 33}, restored.User.AllowedGroups)
	require.True(t, restored.User.RestrictPublicGroups)
	require.True(t, restored.Group.IsExclusive)
}

func TestAPIKeyAuthSnapshotRejectsVersion20(t *testing.T) {
	apiKey, ok, err := (&APIKeyService{}).applyAuthCacheEntry("legacy", &APIKeyAuthCacheEntry{Snapshot: &APIKeyAuthSnapshot{Version: 20}})
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, apiKey)
}

func TestAdminServiceUpdateUserAllowedGroupsInvalidatesAuthCache(t *testing.T) {
	user := &User{ID: 6, Role: RoleUser, Status: StatusActive, Concurrency: 1, AllowedGroups: []int64{1}}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{userRepo: &restrictUpdateUserRepoStub{user: user}, authCacheInvalidator: invalidator}
	groups := []int64{2}
	_, err := svc.UpdateUser(context.Background(), user.ID, &UpdateUserInput{AllowedGroups: &groups})
	require.NoError(t, err)
	require.Equal(t, []int64{user.ID}, invalidator.userIDs)
	invalidator.userIDs = nil
	groups = []int64{2}
	_, err = svc.UpdateUser(context.Background(), user.ID, &UpdateUserInput{AllowedGroups: &groups})
	require.NoError(t, err)
	require.Empty(t, invalidator.userIDs)
}
