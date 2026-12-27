package repository

import (
	"context"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserRepositoryListWithFilters_APIKeyGroupID_SQLite(t *testing.T) {
	userRepo, client := newUserEntRepo(t)
	apiKeyRepo := newAPIKeyRepositoryWithSQL(client, nil)
	ctx := context.Background()

	mustUser := func(email, status string) *service.User {
		u := &service.User{
			Email:        email,
			PasswordHash: "hash",
			Role:         service.RoleUser,
			Status:       status,
			Concurrency:  5,
		}
		require.NoError(t, userRepo.Create(ctx, u))
		return u
	}
	mustGroup := func(name, status string) *dbent.Group {
		return client.Group.Create().SetName(name).SetStatus(status).SaveX(ctx)
	}
	mustKey := func(userID int64, key, name string, groupID *int64) *service.APIKey {
		k := &service.APIKey{
			UserID:  userID,
			Key:     key,
			Name:    name,
			GroupID: groupID,
			Status:  service.StatusActive,
		}
		require.NoError(t, apiKeyRepo.Create(ctx, k))
		return k
	}
	ids := func(users []service.User) []int64 {
		out := make([]int64, len(users))
		for i := range users {
			out[i] = users[i].ID
		}
		return out
	}

	targetGrp := mustGroup("grp-target", service.StatusActive)
	disabledGrp := mustGroup("grp-disabled", service.StatusDisabled)
	otherGrp := mustGroup("grp-other", service.StatusActive)

	hitActive := mustUser("hit-active@test.com", service.StatusActive)
	hitDisabledUser := mustUser("hit-disabled@test.com", service.StatusDisabled)
	softDeletedOnly := mustUser("soft-deleted-key@test.com", service.StatusActive)
	otherUser := mustUser("other-group@test.com", service.StatusActive)
	disabledGrpUser := mustUser("disabled-group-key@test.com", service.StatusActive)

	// Multiple keys on same user: must deduplicate to a single user row.
	mustKey(hitActive.ID, "sk-hit-1", "k1", &targetGrp.ID)
	mustKey(hitActive.ID, "sk-hit-2", "k2", &targetGrp.ID)
	mustKey(hitActive.ID, "sk-hit-other", "k3", &otherGrp.ID)
	mustKey(hitDisabledUser.ID, "sk-hit-disabled", "kd", &targetGrp.ID)

	softKey := mustKey(softDeletedOnly.ID, "sk-soft-del", "ks", &targetGrp.ID)
	require.NoError(t, apiKeyRepo.Delete(ctx, softKey.ID))

	mustKey(otherUser.ID, "sk-other", "ko", &otherGrp.ID)
	mustKey(disabledGrpUser.ID, "sk-disabled-grp", "kdg", &disabledGrp.ID)

	// Filter by target group: includes active & disabled users with live keys in targetGrp, excludes soft-deleted key user & other users.
	got, page, err := userRepo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 50}, service.UserListFilters{
		APIKeyGroupID: targetGrp.ID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), page.Total)
	require.ElementsMatch(t, []int64{hitActive.ID, hitDisabledUser.ID}, ids(got))

	// Combined filter: APIKeyGroupID + Status = active.
	gotActive, _, err := userRepo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 50}, service.UserListFilters{
		APIKeyGroupID: targetGrp.ID,
		Status:        service.StatusActive,
	})
	require.NoError(t, err)
	require.Equal(t, []int64{hitActive.ID}, ids(gotActive))

	// Disabled group filter still finds users whose keys remain bound to that disabled group.
	gotDisabledGrp, _, err := userRepo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 50}, service.UserListFilters{
		APIKeyGroupID: disabledGrp.ID,
	})
	require.NoError(t, err)
	require.Equal(t, []int64{disabledGrpUser.ID}, ids(gotDisabledGrp))

	// Zero APIKeyGroupID applies no key-group filter.
	gotAll, _, err := userRepo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 50}, service.UserListFilters{})
	require.NoError(t, err)
	require.Len(t, gotAll, 5)

	// SearchAPIKeys strictly isolates keys to the selected user.
	userKeys, err := apiKeyRepo.SearchAPIKeys(ctx, hitActive.ID, "k", 20)
	require.NoError(t, err)
	require.Len(t, userKeys, 3)
	for _, k := range userKeys {
		require.Equal(t, hitActive.ID, k.UserID)
	}
}
