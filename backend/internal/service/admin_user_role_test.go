//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

// roleGuardUserRepoStub 在 rpmUserRepoStub 之上提供可控的管理员计数，
// 用于测试"最后一个管理员不可降级"守卫。
type roleGuardUserRepoStub struct {
	*rpmUserRepoStub
	adminTotal  int64
	listCalls   int
	lastFilters UserListFilters
}

func (s *roleGuardUserRepoStub) ListWithFilters(_ context.Context, _ pagination.PaginationParams, filters UserListFilters) ([]User, *pagination.PaginationResult, error) {
	s.listCalls++
	s.lastFilters = filters
	return nil, &pagination.PaginationResult{Total: s.adminTotal}, nil
}

func TestAdminService_CreateUser_CanonicalRoles(t *testing.T) {
	for _, role := range []string{RoleAdmin, RoleUser, RoleOps, RoleBusiness, RoleSupport} {
		t.Run(role, func(t *testing.T) {
			repo := &userRepoStub{nextID: 1}
			svc := &adminServiceImpl{userRepo: repo}

			user, err := svc.CreateUser(context.Background(), &CreateUserInput{
				Email:    role + "@example.com",
				Password: "strong-pass",
				Role:     role,
			})
			require.NoError(t, err)
			require.Equal(t, role, user.Role)
			require.Len(t, repo.created, 1)
			require.Equal(t, role, repo.created[0].Role)
		})
	}
}

func TestAdminService_CreateUser_DefaultRoleAndInvalidRoleRejected(t *testing.T) {
	t.Run("empty role defaults to user", func(t *testing.T) {
		repo := &userRepoStub{nextID: 1}
		svc := &adminServiceImpl{userRepo: repo}

		user, err := svc.CreateUser(context.Background(), &CreateUserInput{
			Email:    "default@example.com",
			Password: "strong-pass",
		})
		require.NoError(t, err)
		require.Equal(t, RoleUser, user.Role)
	})

	for _, invalidRole := range []string{"superadmin", "operator", "客服"} {
		t.Run("reject_"+invalidRole, func(t *testing.T) {
			repo := &userRepoStub{nextID: 1}
			svc := &adminServiceImpl{userRepo: repo}

			_, err := svc.CreateUser(context.Background(), &CreateUserInput{
				Email:    "bad@example.com",
				Password: "strong-pass",
				Role:     invalidRole,
			})
			require.Error(t, err)
			require.Equal(t, 400, infraerrors.Code(err))
			require.Empty(t, repo.created)
		})
	}
}

func TestAdminService_UpdateUser_OmittedRolePreservesLegacyAlias(t *testing.T) {
	base := &userRepoStub{user: &User{ID: 42, Email: "op@example.com", Role: "operator", Notes: "before"}}
	repo := &rpmUserRepoStub{userRepoStub: base}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		userRepo:             repo,
		redeemCodeRepo:       &redeemRepoStub{},
		authCacheInvalidator: invalidator,
	}

	newNotes := "after"
	updated, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{
		Notes: &newNotes,
	})
	require.NoError(t, err)
	require.Equal(t, "operator", updated.Role)
	require.NotNil(t, repo.lastUpdated)
	require.Equal(t, "operator", repo.lastUpdated.Role, "未传 role 时不应改写老用户的旧别名角色")
	require.Equal(t, "after", repo.lastUpdated.Notes)
	require.Empty(t, invalidator.userIDs)
}

func TestAdminService_UpdateUser_CanonicalLocalRoles(t *testing.T) {
	for _, role := range []string{RoleOps, RoleBusiness, RoleSupport} {
		t.Run(role, func(t *testing.T) {
			base := &userRepoStub{user: &User{ID: 42, Email: "u@example.com", Role: RoleUser}}
			repo := &rpmUserRepoStub{userRepoStub: base}
			invalidator := &authCacheInvalidatorStub{}
			svc := &adminServiceImpl{
				userRepo:             repo,
				redeemCodeRepo:       &redeemRepoStub{},
				authCacheInvalidator: invalidator,
			}

			updated, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Role: role})
			require.NoError(t, err)
			require.Equal(t, role, updated.Role)
			require.Equal(t, []int64{42}, invalidator.userIDs)
		})
	}
}

func TestAdminService_UpdateUser_InvalidRoleRejected(t *testing.T) {
	base := &userRepoStub{user: &User{ID: 42, Email: "u@example.com", Role: RoleUser}}
	repo := &rpmUserRepoStub{userRepoStub: base}
	svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}

	_, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Role: "superadmin"})
	require.Error(t, err)
	require.Equal(t, 400, infraerrors.Code(err))
	require.Nil(t, repo.lastUpdated, "非法角色不应触发持久化")
}

func TestAdminService_UpdateUser_DemoteLastAdminRejected(t *testing.T) {
	for _, targetRole := range []string{RoleUser, RoleOps} {
		t.Run("demote_to_"+targetRole, func(t *testing.T) {
			base := &userRepoStub{user: &User{ID: 42, Email: "a@example.com", Role: RoleAdmin, Status: StatusActive}}
			repo := &roleGuardUserRepoStub{rpmUserRepoStub: &rpmUserRepoStub{userRepoStub: base}, adminTotal: 1}
			svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}

			_, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Role: targetRole})
			require.ErrorIs(t, err, ErrLastAdminDemoteForbidden)
			require.Equal(t, 400, infraerrors.Code(err))
			require.Equal(t, "LAST_ADMIN_DEMOTE_FORBIDDEN", infraerrors.Reason(err))
			require.Nil(t, repo.lastUpdated, "最后一个管理员不应被降级持久化")
			require.Equal(t, 1, repo.listCalls, "降级路径应触发管理员计数")
			require.Equal(t, RoleAdmin, repo.lastFilters.Role)
			require.Equal(t, StatusActive, repo.lastFilters.Status)
		})
	}
}

func TestAdminService_UpdateUser_DemoteAdminAllowedWhenOthersExist(t *testing.T) {
	base := &userRepoStub{user: &User{ID: 42, Email: "a@example.com", Role: RoleAdmin, Status: StatusActive}}
	repo := &roleGuardUserRepoStub{rpmUserRepoStub: &rpmUserRepoStub{userRepoStub: base}, adminTotal: 2}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		userRepo:             repo,
		redeemCodeRepo:       &redeemRepoStub{},
		authCacheInvalidator: invalidator,
	}

	updated, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Role: RoleUser})
	require.NoError(t, err)
	require.Equal(t, RoleUser, updated.Role)
	require.NotNil(t, repo.lastUpdated)
	require.Equal(t, RoleUser, repo.lastUpdated.Role, "存在其他管理员时允许降级")
	require.Equal(t, []int64{42}, invalidator.userIDs)
}

func TestAdminService_UpdateUser_PromoteDoesNotCountAdmins(t *testing.T) {
	base := &userRepoStub{user: &User{ID: 42, Email: "u@example.com", Role: RoleUser}}
	repo := &roleGuardUserRepoStub{rpmUserRepoStub: &rpmUserRepoStub{userRepoStub: base}, adminTotal: 1}
	svc := &adminServiceImpl{
		userRepo:             repo,
		redeemCodeRepo:       &redeemRepoStub{},
		authCacheInvalidator: &authCacheInvalidatorStub{},
	}

	updated, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Role: RoleAdmin})
	require.NoError(t, err)
	require.Equal(t, RoleAdmin, updated.Role)
	require.Equal(t, 0, repo.listCalls, "升级路径不应触发管理员计数")
}

func TestAdminService_UpdateUser_DisableAdminStillRejected(t *testing.T) {
	base := &userRepoStub{user: &User{ID: 42, Email: "a@example.com", Role: RoleAdmin, Status: StatusActive}}
	repo := &rpmUserRepoStub{userRepoStub: base}
	svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}

	_, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Status: StatusDisabled})
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
	require.Equal(t, "ADMIN_DISABLE_FORBIDDEN", infraerrors.Reason(err))
	require.Contains(t, err.Error(), "cannot disable admin user")
	require.Nil(t, repo.lastUpdated)
}

func TestAdminService_UpdateUser_AdminGuardsAreClientErrors(t *testing.T) {
	base := &userRepoStub{user: &User{ID: 42, Email: "a@example.com", Role: RoleAdmin, Status: StatusActive}}
	repo := &roleGuardUserRepoStub{rpmUserRepoStub: &rpmUserRepoStub{userRepoStub: base}, adminTotal: 1}
	svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}

	_, err := svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Status: StatusDisabled})
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
	require.Equal(t, "ADMIN_DISABLE_FORBIDDEN", infraerrors.Reason(err))

	_, err = svc.UpdateUser(context.Background(), 42, &UpdateUserInput{Role: RoleUser})
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
	require.Equal(t, "LAST_ADMIN_DEMOTE_FORBIDDEN", infraerrors.Reason(err))
	require.Nil(t, repo.lastUpdated)
}
