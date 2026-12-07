//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestClaudeResetRedeemRouteIsRegisteredPostOnly confirms that the production
// account route registration exposes the Claude redeem endpoint as POST only,
// validates the path account ID, and refuses cleanly when no reset service is wired.
// The handler is built without a reset service, so no upstream request can happen.
func TestClaudeResetRedeemRouteIsRegisteredPostOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = "/api/v1/admin/accounts/7/claude/reset-credits/redeem"

	router := gin.New()
	router.HandleMethodNotAllowed = true
	registerAccountRoutes(
		router.Group("/api/v1/admin"),
		&handler.Handlers{Admin: &handler.AdminHandlers{Account: adminhandler.NewAccountHandler(
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		)}},
		nil,
	)

	post := httptest.NewRecorder()
	router.ServeHTTP(post, httptest.NewRequest(http.MethodPost, path, nil).WithContext(t.Context()))
	require.Equal(t, http.StatusServiceUnavailable, post.Code, post.Body.String())
	require.Contains(t, post.Body.String(), "Claude reset service unavailable")

	get := httptest.NewRecorder()
	router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, path, nil).WithContext(t.Context()))
	require.Equal(t, http.StatusMethodNotAllowed, get.Code, get.Body.String())

	invalid := httptest.NewRecorder()
	router.ServeHTTP(invalid, httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/not-a-number/claude/reset-credits/redeem", nil).WithContext(t.Context()))
	require.Equal(t, http.StatusBadRequest, invalid.Code, invalid.Body.String())
	require.Contains(t, invalid.Body.String(), "Invalid account ID")
}
