//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPromptAuditDeleteRoutesRequireStepUp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	admin := r.Group("/api/v1/admin")
	h := &handler.Handlers{
		Admin: &handler.AdminHandlers{
			PromptAudit: securityaudit.NewPromptAdminHandler(nil),
		},
	}

	var stepUpHits int
	blockingStepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) {
		stepUpHits++
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"code": "STEP_UP_REQUIRED"})
	})

	registerPromptAuditRoutes(admin, h, blockingStepUp)

	deleteRoutes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodDelete, "/api/v1/admin/prompt-audit/events/123", ""},
		{http.MethodPost, "/api/v1/admin/prompt-audit/events/batch-delete", `{"ids":[1,2]}`},
		{http.MethodPost, "/api/v1/admin/prompt-audit/events/delete-by-filter", `{"confirm":true}`},
	}

	for _, tc := range deleteRoutes {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusForbidden, w.Code, "%s %s should be blocked by stepUpAuth", tc.method, tc.path)
		require.Contains(t, w.Body.String(), "STEP_UP_REQUIRED")
	}
	require.Equal(t, len(deleteRoutes), stepUpHits)
}
