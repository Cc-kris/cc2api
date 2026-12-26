//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// V09-T18 / AC34：受限用户只能绑定显式授权的分组；公共分组默认不可用。
func TestRestrictPublicGroupsCanBindGroup(t *testing.T) {
	restricted := &User{ID: 1, AllowedGroups: []int64{101}, RestrictPublicGroups: true}
	unrestricted := &User{ID: 2, AllowedGroups: []int64{101}}

	require.True(t, restricted.CanBindGroup(101, false), "allowed public group stays usable")
	require.False(t, restricted.CanBindGroup(102, false), "unlisted public group is denied")
	require.False(t, restricted.CanBindGroup(102, true), "unlisted exclusive group is still denied")

	require.True(t, unrestricted.CanBindGroup(102, false), "zero value keeps public groups open")
	require.False(t, unrestricted.CanBindGroup(102, true), "zero value keeps exclusive groups gated")
	require.True(t, unrestricted.CanBindGroup(101, true), "explicit allowance is unchanged")
}

// 缺省 false 必须完全等价于历史行为。
func TestRestrictPublicGroupsZeroValueBackwardCompatible(t *testing.T) {
	user := &User{ID: 3}
	require.False(t, user.RestrictPublicGroups)
	require.True(t, user.CanBindGroup(1, false))
	require.True(t, user.CanBindGroup(2, false))
}

type restrictGroupsRepoStub struct {
	GroupRepository
	groups []Group
}

func (s *restrictGroupsRepoStub) ListActive(context.Context) ([]Group, error) {
	return append([]Group(nil), s.groups...), nil
}

type restrictSubsRepoStub struct{ UserSubscriptionRepository }

func (restrictSubsRepoStub) ListActiveByUserID(context.Context, int64) ([]UserSubscription, error) {
	return nil, nil
}

type restrictUserRepoStub struct {
	UserRepository
	user *User
}

func (s *restrictUserRepoStub) GetByID(context.Context, int64) (*User, error) { return s.user, nil }

func newRestrictAvailableGroupsService(user *User) *APIKeyService {
	return &APIKeyService{
		userRepo:    &restrictUserRepoStub{user: user},
		groupRepo:   &restrictGroupsRepoStub{groups: []Group{{ID: 101, Name: "A"}, {ID: 102, Name: "B"}}},
		userSubRepo: restrictSubsRepoStub{},
	}
}

func TestRestrictPublicGroupsGetAvailableGroups(t *testing.T) {
	svc := newRestrictAvailableGroupsService(&User{ID: 1, AllowedGroups: []int64{101}, RestrictPublicGroups: true})
	groups, err := svc.GetAvailableGroups(context.Background(), 1)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	require.Equal(t, int64(101), groups[0].ID)

	svc = newRestrictAvailableGroupsService(&User{ID: 2, AllowedGroups: []int64{101}})
	groups, err = svc.GetAvailableGroups(context.Background(), 2)
	require.NoError(t, err)
	require.Len(t, groups, 2, "unrestricted users keep every public group")
}

// 模型广场必须与绑定列表同口径，否则受限用户仍能在广场看到未授权分组。
func TestRestrictPublicGroupsModelSquareFiltersGroups(t *testing.T) {
	svc := newModelSquareServiceForTest()
	svc.groups = &modelSquareGroupRepoStub{groups: []Group{
		{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.2, SortOrder: 1},
		{ID: 11, Name: "Other", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.2, SortOrder: 2},
	}}

	restricted := &modelSquareUserRepoStub{user: &User{ID: 1, AllowedGroups: []int64{10}, RestrictPublicGroups: true}}
	svc.users = restricted
	result, err := svc.ListGroups(context.Background(), 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 1)
	require.Equal(t, int64(10), result.Groups[0].ID)

	svc.users = &modelSquareUserRepoStub{user: &User{ID: 2}}
	result, err = svc.ListGroups(context.Background(), 2, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 2)
}

// 管理端 PATCH 必须读写该开关；nil 表示不修改。
func TestRestrictPublicGroupsAdminUpdate(t *testing.T) {
	user := &User{ID: 5, Role: RoleUser, Status: StatusActive, Concurrency: 1}
	svc := &adminServiceImpl{userRepo: &restrictUpdateUserRepoStub{user: user}}

	enabled := true
	updated, err := svc.UpdateUser(context.Background(), 5, &UpdateUserInput{RestrictPublicGroups: &enabled})
	require.NoError(t, err)
	require.True(t, updated.RestrictPublicGroups)

	updated, err = svc.UpdateUser(context.Background(), 5, &UpdateUserInput{})
	require.NoError(t, err)
	require.True(t, updated.RestrictPublicGroups, "omitting the field keeps the current value")
}

// AC34：开关切换后旧鉴权快照必须失效；未切换时不做无谓的缓存失效。

func TestRestrictPublicGroupsToggleInvalidatesAuthCache(t *testing.T) {
	user := &User{ID: 6, Role: RoleUser, Status: StatusActive, Concurrency: 1}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		userRepo:             &restrictUpdateUserRepoStub{user: user},
		authCacheInvalidator: invalidator,
	}

	enabled := true
	_, err := svc.UpdateUser(context.Background(), 6, &UpdateUserInput{RestrictPublicGroups: &enabled})
	require.NoError(t, err)
	require.Equal(t, []int64{6}, invalidator.userIDs, "flipping the flag reaches old auth snapshots")

	invalidator.userIDs = nil
	_, err = svc.UpdateUser(context.Background(), 6, &UpdateUserInput{Notes: ptrString("unchanged flag")})
	require.NoError(t, err)
	require.Empty(t, invalidator.userIDs, "an unrelated update keeps the cache")

	disabled := false
	_, err = svc.UpdateUser(context.Background(), 6, &UpdateUserInput{RestrictPublicGroups: &disabled})
	require.NoError(t, err)
	require.Equal(t, []int64{6}, invalidator.userIDs)
}

type restrictUpdateUserRepoStub struct {
	UserRepository
	user *User
}

func (s *restrictUpdateUserRepoStub) GetByID(context.Context, int64) (*User, error) {
	return s.user, nil
}

func (s *restrictUpdateUserRepoStub) Update(_ context.Context, in *User, _ UserUpdateFields) error {
	s.user = in
	return nil
}

// AC34：可见性读取失败不得退化到匿名广场（返回错误，而不是把全部分组当成可见）。
type restrictFailingUserRepoStub struct{ UserRepository }

func (restrictFailingUserRepoStub) GetByID(context.Context, int64) (*User, error) {
	return nil, errRestrictVisibilityRead
}

var errRestrictVisibilityRead = errors.New("visibility read failed")

func TestRestrictPublicGroupsVisibilityReadFailureDoesNotDegrade(t *testing.T) {
	svc := newModelSquareServiceForTest()
	svc.groups = &modelSquareGroupRepoStub{groups: []Group{
		{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.2, SortOrder: 1},
		{ID: 11, Name: "Other", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.2, SortOrder: 2},
	}}
	svc.users = restrictFailingUserRepoStub{}

	result, err := svc.ListGroups(context.Background(), 1, "")
	require.ErrorIs(t, err, errRestrictVisibilityRead)
	require.Nil(t, result, "a failed visibility read must not fall back to every public group")
}
