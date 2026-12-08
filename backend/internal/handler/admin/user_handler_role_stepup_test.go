//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type roleStepUpAdminServiceStub struct {
	*stubAdminService
	lastCreateInput *service.CreateUserInput
	updateErr       error
	deleteErr       error
}

func (s *roleStepUpAdminServiceStub) CreateUser(ctx context.Context, input *service.CreateUserInput) (*service.User, error) {
	s.lastCreateInput = input
	return s.stubAdminService.CreateUser(ctx, input)
}

func (s *roleStepUpAdminServiceStub) UpdateUser(ctx context.Context, id int64, input *service.UpdateUserInput) (*service.User, error) {
	if s.updateErr != nil {
		return nil, s.updateErr
	}
	return s.stubAdminService.UpdateUser(ctx, id, input)
}

func (s *roleStepUpAdminServiceStub) DeleteUser(ctx context.Context, id int64) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.stubAdminService.DeleteUser(ctx, id)
}

// 角色提升为管理员的 step-up 门控条件测试。
// 测试环境不注入认证上下文，因此门控一旦触发会以 401 中止；
// 借此区分「触发了 step-up 校验」与「直接放行到业务层（200）」。
func setupRoleStepUpRouter(t *testing.T, actorAdminID int64) (*gin.Engine, *roleStepUpAdminServiceStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	if actorAdminID > 0 {
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: actorAdminID})
			c.Next()
		})
	}
	base := newStubAdminService()
	// 追加一个已是管理员的目标用户，验证「目标已是 admin 不触发门控」。
	base.users = append(base.users, service.User{
		ID:     2,
		Email:  "admin@example.com",
		Role:   service.RoleAdmin,
		Status: service.StatusActive,
	})
	adminSvc := &roleStepUpAdminServiceStub{stubAdminService: base}

	h := NewUserHandler(adminSvc, nil, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/users", h.Create)
	router.PUT("/api/v1/admin/users/:id", h.Update)
	router.DELETE("/api/v1/admin/users/:id", h.Delete)
	return router, adminSvc
}

func doRoleJSON(t *testing.T, router *gin.Engine, method, path string, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec
}

func TestUpdateUserPromoteToAdminRequiresStepUp(t *testing.T) {
	router, _ := setupRoleStepUpRouter(t, 0)

	rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/1", map[string]any{"role": "admin"})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestUpdateUserKeepAdminRoleSkipsStepUp(t *testing.T) {
	router, _ := setupRoleStepUpRouter(t, 0)

	rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/2", map[string]any{"role": "admin"})
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestUpdateUserRegularAndLocalRolesSkipStepUp(t *testing.T) {
	for _, role := range []string{service.RoleUser, service.RoleOps, service.RoleBusiness, service.RoleSupport} {
		t.Run(role, func(t *testing.T) {
			router, _ := setupRoleStepUpRouter(t, 0)

			rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/1", map[string]any{"role": role, "email": "u@example.com"})
			require.Equal(t, http.StatusOK, rec.Code)
		})
	}
}

func TestUpdateUserSelfDemotionRejected(t *testing.T) {
	for _, role := range []string{service.RoleUser, service.RoleOps} {
		t.Run("self_demote_to_"+role, func(t *testing.T) {
			router, svc := setupRoleStepUpRouter(t, 2)

			rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/2", map[string]any{"role": role})
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "cannot demote yourself")
			require.Empty(t, svc.updatedUserIDs)
		})
	}
}

func TestUpdateUserInvalidRoleRejected(t *testing.T) {
	router, svc := setupRoleStepUpRouter(t, 2)

	rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/1", map[string]any{"role": "superadmin"})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, svc.updatedUserIDs)
}

func TestCreateAdminUserRequiresStepUp(t *testing.T) {
	router, _ := setupRoleStepUpRouter(t, 0)

	rec := doRoleJSON(t, router, http.MethodPost, "/api/v1/admin/users", map[string]any{
		"email": "new-admin@example.com", "password": "pass123", "role": "admin",
	})
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestCreateRegularAndLocalRoleUsersSkipStepUp(t *testing.T) {
	for _, role := range []string{"", service.RoleUser, service.RoleOps, service.RoleBusiness, service.RoleSupport} {
		t.Run("role_"+role, func(t *testing.T) {
			router, _ := setupRoleStepUpRouter(t, 0)
			payload := map[string]any{
				"email": "new-user@example.com", "password": "pass123",
			}
			if role != "" {
				payload["role"] = role
			}

			rec := doRoleJSON(t, router, http.MethodPost, "/api/v1/admin/users", payload)
			require.Equal(t, http.StatusOK, rec.Code)
		})
	}
}

func TestCreateUserInvalidRoleRejected(t *testing.T) {
	router, svc := setupRoleStepUpRouter(t, 0)

	rec := doRoleJSON(t, router, http.MethodPost, "/api/v1/admin/users", map[string]any{
		"email": "bad-role@example.com", "password": "pass123", "role": "superadmin",
	})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Nil(t, svc.lastCreateInput)
}

func TestCreateUserBalancePointerSemantics(t *testing.T) {
	t.Run("omitted balance passes nil", func(t *testing.T) {
		router, svc := setupRoleStepUpRouter(t, 0)

		rec := doRoleJSON(t, router, http.MethodPost, "/api/v1/admin/users", map[string]any{
			"email": "nil-balance@example.com", "password": "pass123",
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, svc.lastCreateInput)
		require.Nil(t, svc.lastCreateInput.Balance)
	})

	t.Run("explicit zero balance passes pointer to zero", func(t *testing.T) {
		router, svc := setupRoleStepUpRouter(t, 0)

		rec := doRoleJSON(t, router, http.MethodPost, "/api/v1/admin/users", map[string]any{
			"email": "zero-balance@example.com", "password": "pass123", "balance": 0,
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, svc.lastCreateInput)
		require.NotNil(t, svc.lastCreateInput.Balance)
		require.Equal(t, 0.0, *svc.lastCreateInput.Balance)
	})
}

func TestAdminUserHandler_AdminProtectionReturns400Contract(t *testing.T) {
	type errorEnvelope struct {
		Code    int    `json:"code"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
	}

	t.Run("disable admin returns 400 ADMIN_DISABLE_FORBIDDEN", func(t *testing.T) {
		router, svc := setupRoleStepUpRouter(t, 1)
		svc.updateErr = service.ErrAdminDisableForbidden

		rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/2", map[string]any{"status": "disabled"})
		require.Equal(t, http.StatusBadRequest, rec.Code)

		var body errorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, http.StatusBadRequest, body.Code)
		require.Equal(t, "ADMIN_DISABLE_FORBIDDEN", body.Reason)
		require.Contains(t, body.Message, "cannot disable admin user")
	})

	t.Run("demote last admin returns 400 LAST_ADMIN_DEMOTE_FORBIDDEN", func(t *testing.T) {
		router, svc := setupRoleStepUpRouter(t, 1)
		svc.updateErr = service.ErrLastAdminDemoteForbidden

		rec := doRoleJSON(t, router, http.MethodPut, "/api/v1/admin/users/2", map[string]any{"role": "user"})
		require.Equal(t, http.StatusBadRequest, rec.Code)

		var body errorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, http.StatusBadRequest, body.Code)
		require.Equal(t, "LAST_ADMIN_DEMOTE_FORBIDDEN", body.Reason)
		require.Contains(t, body.Message, "cannot demote the last admin user")
	})

	t.Run("delete admin returns 400 ADMIN_DELETE_FORBIDDEN", func(t *testing.T) {
		router, svc := setupRoleStepUpRouter(t, 1)
		svc.deleteErr = service.ErrAdminDeleteForbidden

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/users/2", nil)
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)

		var body errorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, http.StatusBadRequest, body.Code)
		require.Equal(t, "ADMIN_DELETE_FORBIDDEN", body.Reason)
		require.Contains(t, body.Message, "cannot delete admin user")
	})
}
