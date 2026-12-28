package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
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

	for _, platform := range []string{"seedace", "command_code", "cline"} {
		t.Run("allow_"+platform, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"name": platform + "-group", "platform": platform, "subscription_type": "standard",
			})
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		})
	}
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
	}{
		{"seedace", http.StatusNoContent},
		{"command_code", http.StatusNoContent},
		{"cline", http.StatusNoContent},
		{"ollama", http.StatusBadRequest},
		{"foo", http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/quota", bytes.NewBufferString(`{"platform":`+strconvQuote(test.platform)+`}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, test.want, rec.Code, test.platform)
	}
}

type failingPlatformValidationRegistrar struct {
	failTag string
	err     error
	tags    []string
}

func (f *failingPlatformValidationRegistrar) RegisterValidation(tag string, _ validator.Func, _ ...bool) error {
	f.tags = append(f.tags, tag)
	if tag == f.failTag {
		return f.err
	}
	return nil
}

func TestRegisterPlatformValidationsPanicsOnInvalidEngineOrError(t *testing.T) {
	t.Run("nil_engine", func(t *testing.T) {
		require.PanicsWithValue(t, "platform validation requires a go-playground validator engine", func() {
			registerPlatformValidations(nil)
		})
	})

	t.Run("non_validator_engine", func(t *testing.T) {
		require.PanicsWithValue(t, "platform validation requires a go-playground validator engine", func() {
			registerPlatformValidations("not-a-validator")
		})
	})

	for _, tag := range []string{"group_platform", "concrete_platform", "quota_platform"} {
		t.Run("register_"+tag+"_error", func(t *testing.T) {
			sentinel := errors.New("registration boom")
			stub := &failingPlatformValidationRegistrar{failTag: tag, err: sentinel}
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				registerPlatformValidations(stub)
			}()
			err, ok := recovered.(error)
			require.True(t, ok, "expected error panic, got %T (%v)", recovered, recovered)
			require.ErrorIs(t, err, sentinel)
			require.Contains(t, err.Error(), tag)
		})
	}

	t.Run("concrete_and_composite_route_accept_cline_and_command_code", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.POST("/concrete", func(c *gin.Context) {
			var req struct {
				Platform string `json:"platform" binding:"required,concrete_platform"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				c.Status(http.StatusBadRequest)
				return
			}
			c.Status(http.StatusNoContent)
		})
		for _, platform := range []string{"command_code", "cline"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/concrete", bytes.NewBufferString(`{"platform":`+strconvQuote(platform)+`}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusNoContent, rec.Code, platform)

			route := &service.CompositeModelRoute{
				PublicModel:    "m",
				TargetPlatform: platform,
			}
			require.NoError(t, service.NormalizeCompositeModelRoute(route), platform)
		}
		require.Error(t, service.NormalizeCompositeModelRoute(&service.CompositeModelRoute{
			PublicModel:    "m",
			TargetPlatform: "foo",
		}))
	})
}

func strconvQuote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
