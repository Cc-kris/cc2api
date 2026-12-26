package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminUsageSearchUsers_IncludesSoftDeletedUsers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deletedAt := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	adminSvc := &stubAdminService{
		users: []service.User{
			{ID: 1, Email: "active@example.com", Status: service.StatusActive},
			{ID: 2, Email: "former@example.com", Status: service.StatusDisabled, DeletedAt: &deletedAt},
		},
	}
	h := NewUsageHandler(nil, nil, adminSvc, nil)
	router := gin.New()
	router.GET("/admin/usage/search-users", h.SearchUsers)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/usage/search-users?q=example.com", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.True(t, adminSvc.lastListUsers.filters.IncludeDeleted, "SearchUsers must set IncludeDeleted=true")

	var resp struct {
		Code int `json:"code"`
		Data []struct {
			ID      int64  `json:"id"`
			Email   string `json:"email"`
			Deleted bool   `json:"deleted"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 2)
	require.False(t, resp.Data[0].Deleted)
	require.True(t, resp.Data[1].Deleted)
}

func TestAdminUserGetByID_IncludeDeletedFlag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deletedAt := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	adminSvc := &stubAdminService{
		users: []service.User{
			{ID: 2, Email: "former@example.com", Status: service.StatusDisabled, DeletedAt: &deletedAt},
		},
	}
	h := NewUserHandler(adminSvc, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.GET("/admin/users/:id", h.GetByID)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/users/2?include_deleted=true", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"deleted_at":"2026-09-10T12:00:00Z"`)
}
