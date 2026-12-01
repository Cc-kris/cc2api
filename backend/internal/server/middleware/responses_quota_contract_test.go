//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResponsesAuthQuotaEnvelopeAndProtocolControls(t *testing.T) {
	const fixtureKey = "fixture-quota-key"
	const openAIEnvelope = `{"error":{"message":"API key 额度已用完","type":"insufficient_quota","param":null,"code":"insufficient_quota"}}`
	const legacyEnvelope = `{"code":"API_KEY_QUOTA_EXHAUSTED","message":"API key 额度已用完"}`
	for _, path := range []struct {
		value, want string
		google      bool
	}{
		{"/v1/responses", openAIEnvelope, false},
		{"/openai/v1/responses", openAIEnvelope, false},
		{"/responses/compact", openAIEnvelope, false},
		{"/backend-api/codex/responses", openAIEnvelope, false},
		{"/v1/messages", legacyEnvelope, false},
		{"/v1/chat/completions", legacyEnvelope, false},
		{"/v1beta/models/gemini-fixture:generateContent", `{"error":{"code":429,"message":"API key 额度已用完","status":"RESOURCE_EXHAUSTED"}}`, true},
	} {
		for _, status := range []string{service.StatusAPIKeyQuotaExhausted, service.StatusActive} {
			t.Run(path.value+"/"+status, func(t *testing.T) {
				cfg := &config.Config{RunMode: config.RunModeStandard}
				key := &service.APIKey{
					ID: 10, UserID: 12, Key: fixtureKey, Status: status, Quota: 1, QuotaUsed: 1,
					User: &service.User{ID: 12, Status: service.StatusActive, Balance: 10},
				}
				repo := &stubApiKeyRepo{getByKey: func(_ context.Context, value string) (*service.APIKey, error) {
					require.Equal(t, fixtureKey, value)
					return key, nil
				}}
				keyService := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
				router := gin.New()
				var capturedID int64
				router.Use(func(c *gin.Context) {
					c.Next()
					if authenticated, ok := GetAPIKeyFromContext(c); ok {
						capturedID = authenticated.ID
					}
				})
				if path.google {
					router.Use(APIKeyAuthWithSubscriptionGoogle(keyService, nil, cfg))
				} else {
					router.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(keyService, nil, cfg)))
				}
				router.POST(path.value, func(*gin.Context) { t.Error("quota rejection reached the endpoint") })
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, path.value, nil)
				req.Header.Set("Authorization", "Bearer "+fixtureKey)
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusTooManyRequests, rec.Code)
				require.JSONEq(t, path.want, rec.Body.String()) // Exactly one envelope.
				require.NotContains(t, rec.Body.String(), fixtureKey)
				require.Equal(t, key.ID, capturedID, "outer Ops middleware retains authenticated identity")
			})
		}
	}
}
