package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type v13StubAPIKeyRepo struct {
	service.APIKeyRepository
	getByKey func(ctx context.Context, key string) (*service.APIKey, error)
}

func (r *v13StubAPIKeyRepo) GetByKey(ctx context.Context, key string) (*service.APIKey, error) {
	if r.getByKey != nil {
		return r.getByKey(ctx, key)
	}
	return nil, errors.New("not implemented")
}

func (r *v13StubAPIKeyRepo) GetByKeyForAuth(ctx context.Context, key string) (*service.APIKey, error) {
	return r.GetByKey(ctx, key)
}

func v13RequireAPIKeyAuthError(t *testing.T, w *httptest.ResponseRecorder, code, message string) {
	t.Helper()
	var resp ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, code, resp.Code)
	require.Equal(t, message, resp.Message)
}

func newV13QuotaAuthTestRouter(apiKeyService *service.APIKeyService, cfg *config.Config) *gin.Engine {
	router := gin.New()
	router.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(apiKeyService, nil, cfg)))
	ok := func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
	router.POST("/v1/responses", ok)
	router.POST("/openai/v1/responses", ok)
	router.POST("/responses", ok)
	router.POST("/backend-api/codex/responses", ok)
	router.POST("/v1/messages", ok)
	router.POST("/v1/chat/completions", ok)
	router.POST("/v1beta/models/gemini-2.5-pro:generateContent", ok)
	return router
}

func newV13QuotaExhaustedAPIKeyService(platform string) (*service.APIKeyService, *config.Config, string) {
	user := &service.User{ID: 11, Role: service.RoleUser, Status: service.StatusActive, Balance: 10}
	group := &service.Group{ID: 8, Platform: platform, Status: service.StatusActive}
	apiKey := &service.APIKey{
		ID:      105,
		UserID:  user.ID,
		Key:     "v13-quota-exhausted-key",
		Status:  service.StatusAPIKeyQuotaExhausted,
		User:    user,
		Group:   group,
		GroupID: &group.ID,
	}
	apiKeyRepo := &v13StubAPIKeyRepo{getByKey: func(ctx context.Context, key string) (*service.APIKey, error) {
		if key != apiKey.Key {
			return nil, service.ErrAPIKeyNotFound
		}
		clone := *apiKey
		userClone := *user
		groupClone := *group
		clone.User = &userClone
		clone.Group = &groupClone
		return &clone, nil
	}}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	return service.NewAPIKeyService(apiKeyRepo, nil, nil, nil, nil, nil, cfg), cfg, apiKey.Key
}

// V13-R01 (upstream 604b764cf5): Responses endpoints must return 429 with
// OpenAI-standard insufficient_quota envelope when an API key's quota is exhausted.
func TestV13R01_APIKeyAuthOpenAIQuotaErrorFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	apiKeySvc, cfg, key := newV13QuotaExhaustedAPIKeyService(service.PlatformOpenAI)
	router := newV13QuotaAuthTestRouter(apiKeySvc, cfg)

	for _, path := range []string{
		"/v1/responses",
		"/openai/v1/responses",
		"/responses",
		"/backend-api/codex/responses",
	} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("x-api-key", key)
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusTooManyRequests, w.Code)
			var response struct {
				Error struct {
					Message string  `json:"message"`
					Type    string  `json:"type"`
					Param   *string `json:"param"`
					Code    string  `json:"code"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.Equal(t, "API key 额度已用完", response.Error.Message)
			require.Equal(t, "insufficient_quota", response.Error.Type)
			require.Nil(t, response.Error.Param)
			require.Equal(t, "insufficient_quota", response.Error.Code)
		})
	}
}

// V13-R01 (upstream 604b764cf5): Non-Responses endpoints (Messages, Chat, Gemini)
// must retain the legacy API_KEY_QUOTA_EXHAUSTED error envelope.
func TestV13R01_APIKeyAuthQuotaErrorKeepsLegacyFormatOutsideResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name     string
		platform string
		path     string
	}{
		{name: "messages", platform: service.PlatformOpenAI, path: "/v1/messages"},
		{name: "chat_completions", platform: service.PlatformOpenAI, path: "/v1/chat/completions"},
		{name: "gemini", platform: service.PlatformGemini, path: "/v1beta/models/gemini-2.5-pro:generateContent"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			apiKeySvc, cfg, key := newV13QuotaExhaustedAPIKeyService(tc.platform)
			router := newV13QuotaAuthTestRouter(apiKeySvc, cfg)

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.path, nil)
			req.Header.Set("x-api-key", key)
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusTooManyRequests, w.Code)
			v13RequireAPIKeyAuthError(t, w, "API_KEY_QUOTA_EXHAUSTED", "API key 额度已用完")
		})
	}
}
