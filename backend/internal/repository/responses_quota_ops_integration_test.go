//go:build integration

package repository

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The middleware contract test covers additional Responses paths. This fixture
// exercises the registered routes and reads committed Ops rows, not logger calls.
func TestResponsesAuthQuotaPersistsOneOpsRow(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Email: "ac103-" + uuid.NewString() + "@example.invalid", Balance: 10})
	cfg := &config.Config{
		RunMode: config.RunModeStandard,
		Ops:     config.OpsConfig{Enabled: true},
		Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize},
	}
	keys := service.NewAPIKeyService(NewAPIKeyRepository(client, integrationDB), nil, nil, nil, nil, nil, cfg)
	ops := service.NewOpsService(NewOpsRepository(integrationDB), nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	routes.RegisterGatewayRoutes(router, &handler.Handlers{
		Gateway:       &handler.GatewayHandler{},
		OpenAIGateway: &handler.OpenAIGatewayHandler{},
	}, middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg), keys, nil, ops, nil, cfg)

	const quotaMessage = "API key 额度已用完"
	const openAIEnvelope = `{"error":{"message":"` + quotaMessage + `","type":"insufficient_quota","param":null,"code":"insufficient_quota"}}`
	const legacyEnvelope = `{"code":"API_KEY_QUOTA_EXHAUSTED","message":"` + quotaMessage + `"}`
	const googleEnvelope = `{"error":{"code":429,"message":"` + quotaMessage + `","status":"RESOURCE_EXHAUSTED"}}`
	for _, protocol := range []struct {
		name, path, platform, envelope string
	}{
		{"responses", "/v1/responses", service.PlatformOpenAI, openAIEnvelope},
		{"responses compact", "/responses/compact", service.PlatformOpenAI, openAIEnvelope},
		{"codex responses", "/backend-api/codex/responses", service.PlatformOpenAI, openAIEnvelope},
		{"codex responses compact", "/backend-api/codex/responses/compact", service.PlatformOpenAI, openAIEnvelope},
		{"messages", "/v1/messages", service.PlatformAnthropic, legacyEnvelope},
		{"chat", "/v1/chat/completions", service.PlatformOpenAI, legacyEnvelope},
		{"gemini", "/v1beta/models/gemini-fixture:generateContent", service.PlatformGemini, googleEnvelope},
	} {
		group := mustCreateGroup(t, client, &service.Group{Name: "ac103-" + uuid.NewString(), Platform: protocol.platform, RateMultiplier: 1})
		for _, state := range []struct {
			name, status string
			used         float64
		}{
			{"stored exhaustion below usage limit", service.StatusAPIKeyQuotaExhausted, 0},
			{"active at usage limit", service.StatusActive, 1},
		} {
			t.Run(protocol.name+"/"+state.name, func(t *testing.T) {
				key := mustCreateApiKey(t, client, &service.APIKey{
					UserID: user.ID, GroupID: &group.ID, Key: "fixture-quota-" + uuid.NewString(),
					Status: state.status, Quota: 1, QuotaUsed: state.used,
				})
				requestID := uuid.NewString()
				req := httptest.NewRequest(http.MethodPost, protocol.path, nil)
				req = req.WithContext(context.WithValue(req.Context(), ctxkey.ClientRequestID, requestID))
				if protocol.platform == service.PlatformGemini {
					req.Header.Set("x-goog-api-key", key.Key)
				} else {
					req.Header.Set("Authorization", "Bearer "+key.Key)
				}
				rec := httptest.NewRecorder()
				enqueued, processed := handler.OpsErrorLogEnqueuedTotal(), handler.OpsErrorLogProcessedTotal()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusTooManyRequests, rec.Code)
				require.JSONEq(t, protocol.envelope, rec.Body.String())
				require.NotContains(t, rec.Body.String(), key.Key)

				// Enqueue is synchronous and the worker increments Processed only
				// after the repository call. Neither counter proves a committed row.
				require.Equal(t, enqueued+1, handler.OpsErrorLogEnqueuedTotal())
				require.Eventually(t, func() bool {
					return handler.OpsErrorLogProcessedTotal() >= processed+1
				}, 5*time.Second, 10*time.Millisecond, "Ops worker did not process the rejection")

				var count, status int
				var keyID, userID, groupID int64
				var path, platform, phase, owner, source, message, body string
				var limited, noUpstream bool
				err := integrationDB.QueryRowContext(ctx, `
SELECT count(*) OVER (), status_code, api_key_id, user_id, group_id,
       request_path, platform, error_phase, error_owner, error_source, error_message, error_body,
       is_business_limited, account_id IS NULL AND upstream_status_code IS NULL
FROM ops_error_logs WHERE client_request_id = $1`, requestID).Scan(
					&count, &status, &keyID, &userID, &groupID, &path, &platform,
					&phase, &owner, &source, &message, &body, &limited, &noUpstream,
				)
				require.NoError(t, err, "no persisted Ops row for %s", requestID)
				require.Equal(t, 1, count)
				require.Equal(t, http.StatusTooManyRequests, status)
				require.Equal(t, key.ID, keyID)
				require.Equal(t, user.ID, userID)
				require.Equal(t, group.ID, groupID)
				require.Equal(t, protocol.path, path)
				require.Equal(t, protocol.platform, platform)
				require.Equal(t, "request", phase)
				require.Equal(t, "client", owner)
				require.Equal(t, "client_request", source)
				require.True(t, limited)
				require.True(t, noUpstream)
				require.Equal(t, quotaMessage, message)
				require.JSONEq(t, protocol.envelope, body)
				require.NotContains(t, body, key.Key)
			})
		}
	}
}
