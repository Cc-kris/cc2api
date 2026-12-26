package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGroupHandlerPlatformBinding(t *testing.T) {
	router, _ := setupAdminRouter()

	for _, platform := range []string{"ollama", "foo"} {
		t.Run("reject_"+platform, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"name": "invalid-platform", "platform": platform, "subscription_type": "standard",
			})
			require.NoError(t, err)
			for method, path := range map[string]string{
				http.MethodPost: "/api/v1/admin/groups",
				http.MethodPut:  "/api/v1/admin/groups/1",
			} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(method, path, bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusBadRequest, rec.Code, method)
				require.Contains(t, rec.Body.String(), "group_platform", method)
			}
		})
	}

	body, err := json.Marshal(map[string]any{
		"name": "seedace-group", "platform": "seedace", "subscription_type": "standard",
	})
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestGroupHandlerCompositePlatformBinding(t *testing.T) {
	router, _ := setupAdminRouter()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", bytes.NewBufferString(`{"name":"composite-group","platform":"composite","subscription_type":"standard"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestAccountHandlerConcretePlatformBinding(t *testing.T) {
	adminSvc := newStubAdminService()
	router := setupAccountMixedChannelRouter(adminSvc)

	for _, platform := range []string{"foo", "composite"} {
		t.Run("reject_"+platform, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"name": "invalid-platform", "platform": platform, "type": "apikey",
				"credentials": map[string]any{"api_key": "test"},
			})
			require.NoError(t, err)
			for _, path := range []string{"/api/v1/admin/accounts", "/api/v1/admin/accounts/check-mixed-channel"} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusBadRequest, rec.Code, path)
				require.Contains(t, rec.Body.String(), "concrete_platform", path)
			}
		})
	}
}

func TestQuotaPlatformBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/quota", func(c *gin.Context) {
		var req struct {
			Platform string `json:"platform" binding:"required,quota_platform"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		c.Status(http.StatusNoContent)
	})

	for _, test := range []struct {
		platform string
		want     int
	}{{"seedace", http.StatusNoContent}, {"ollama", http.StatusBadRequest}, {"foo", http.StatusBadRequest}} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/quota", bytes.NewBufferString(`{"platform":`+strconvQuote(test.platform)+`}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, test.want, rec.Code, test.platform)
	}
}

func strconvQuote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
