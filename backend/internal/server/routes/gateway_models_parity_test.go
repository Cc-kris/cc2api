package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	gatewayRouteParityGroupID        = int64(76)
	gatewayRouteParityToken          = "synthetic-route-parity-key"
	gatewayRouteParityUngroupedToken = "synthetic-route-parity-ungrouped"
)

type gatewayRouteParityAccountRepo struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *gatewayRouteParityAccountRepo) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]service.Account, error) {
	if groupID != gatewayRouteParityGroupID {
		return nil, nil
	}
	return append([]service.Account(nil), r.accounts...), nil
}

type gatewayRouteParitySettings struct{ service.SettingRepository }

func (gatewayRouteParitySettings) GetValue(context.Context, string) (string, error) {
	return "false", nil
}

// The synthetic auth fixture supplies grouped and ungrouped keys. The routes,
// group assignment policy, catalog service and response handlers are real.
func newGatewayRouteParityRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	repo := &gatewayRouteParityAccountRepo{accounts: []service.Account{{
		ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
	}}}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	gatewayService := service.NewGatewayService(
		repo,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{
			Gateway:       handler.NewGatewayHandler(gatewayService, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, cfg, nil),
			OpenAIGateway: &handler.OpenAIGatewayHandler{},
		},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			key := &service.APIKey{}
			switch c.GetHeader("Authorization") {
			case "Bearer " + gatewayRouteParityToken:
				groupID := gatewayRouteParityGroupID
				key.GroupID = &groupID
				key.Group = &service.Group{
					ID: groupID, Platform: service.PlatformOpenAI,
					ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: []string{"gpt-5.5"}},
				}
			case "Bearer " + gatewayRouteParityUngroupedToken:
				// A valid key without a group reaches the production group policy.
			default:
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": gin.H{"type": "authentication_error", "message": "invalid api key"}})
				return
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)
	return router
}

func serveGatewayRouteParity(router *gin.Engine, path, token string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	router.ServeHTTP(rec, req)
	return rec
}

func TestGatewayRoutesModelRetrieveRealServiceParity(t *testing.T) {
	router := newGatewayRouteParityRouter()

	idx := slices.IndexFunc(openai.DefaultModels, func(model openai.Model) bool { return model.ID == "gpt-5.5" })
	require.GreaterOrEqual(t, idx, 0)
	want, err := json.Marshal(openai.DefaultModels[idx])
	require.NoError(t, err)

	require.Contains(t, openai.DefaultModelIDs(), "gpt-5.4", "hidden model must exist in the default catalog")
	const notFound = `{"error":{"type":"invalid_request_error","code":"model_not_found","param":"model","message":"model is not available"}}`
	for _, tc := range []struct {
		name, model, token string
		status             int
		body               string
	}{
		{"visible", "gpt-5.5", gatewayRouteParityToken, http.StatusOK, string(want)},
		{"hidden", "gpt-5.4", gatewayRouteParityToken, http.StatusNotFound, notFound},
		{"unknown", "unknown-fixture-model", gatewayRouteParityToken, http.StatusNotFound, notFound},
		{"unauthenticated", "gpt-5.5", "", http.StatusUnauthorized, ""},
		{"ungrouped", "gpt-5.5", gatewayRouteParityUngroupedToken, http.StatusForbidden, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			versioned := serveGatewayRouteParity(router, "/v1/models/"+tc.model, tc.token)
			root := serveGatewayRouteParity(router, "/models/"+tc.model, tc.token)
			for _, rec := range []*httptest.ResponseRecorder{versioned, root} {
				require.Equal(t, tc.status, rec.Code, rec.Body.String())
				require.Empty(t, rec.Header().Get("ETag"))
			}
			require.JSONEq(t, versioned.Body.String(), root.Body.String())
			if tc.body != "" {
				require.JSONEq(t, tc.body, root.Body.String())
			}
		})
	}
}
