package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const validSystemOneHandlerBody = `{"model":"jev-latest","state":"sample","questions":{"q":{"type":"noul","instructions":"Evaluate"}}}`

func newSystemOneHandlerContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/systemone", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, recorder
}

func TestSystemOneRequiresAuthentication(t *testing.T) {
	c, recorder := newSystemOneHandlerContext(validSystemOneHandlerBody)
	(&GatewayHandler{}).SystemOne(c)
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Contains(t, recorder.Body.String(), "authentication_error")
}

func TestSystemOneRejectsNonTypeSafeGroupBeforeScheduling(t *testing.T) {
	c, recorder := newSystemOneHandlerContext(validSystemOneHandlerBody)
	groupID := int64(3)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 4, UserID: 5, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 5, Concurrency: 1})

	(&GatewayHandler{cfg: &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20}}}).SystemOne(c)
	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.Contains(t, recorder.Body.String(), "only available for TypeSafe")
}

func TestSystemOneRejectsDuplicateAndCaseVariantKeys(t *testing.T) {
	for _, body := range []string{
		`{"model":"jev-pro","MODEL":"jev-latest","state":"x","questions":{"q":{"type":"noul"}}}`,
		`{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"},"q":{"type":"noul"}}}`,
		`{"model":"jev-latest","state":"x","questions":{"q":{"type":"noul"}},"stream":true}`,
	} {
		c, recorder := newSystemOneHandlerContext(body)
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 4, UserID: 5, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: service.PlatformTypeSafe}})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 5, Concurrency: 1})

		(&GatewayHandler{cfg: &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20}}}).SystemOne(c)
		require.Equal(t, http.StatusBadRequest, recorder.Code, body)
	}
}

func newTypeSafeGroupContext(t *testing.T, path, body, groupPlatform string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	c, recorder := newSystemOneHandlerContext(body)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	groupID := int64(9)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 4, UserID: 5, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: groupPlatform}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 5, Concurrency: 1})
	return c, recorder
}

func TestRejectSystemOneOnlyPlatform(t *testing.T) {
	write := func(c *gin.Context, status int, errType, message string) {
		c.JSON(status, gin.H{"type": errType, "message": message})
	}

	c, recorder := newTypeSafeGroupContext(t, "/v1/messages", `{}`, service.PlatformTypeSafe)
	require.True(t, rejectSystemOneOnlyPlatform(c, mustAPIKey(t, c), write))
	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.Contains(t, recorder.Body.String(), systemOneOnlyPlatformMessage)

	c, _ = newTypeSafeGroupContext(t, "/v1/messages", `{}`, service.PlatformComposite)
	require.False(t, rejectSystemOneOnlyPlatform(c, mustAPIKey(t, c), write))
	c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), 9, "jev-latest", service.CompositeRouteDecision{
		Matched:        true,
		TargetPlatform: service.PlatformTypeSafe,
		UpstreamModel:  "jev-latest",
	}))
	require.True(t, rejectSystemOneOnlyPlatform(c, mustAPIKey(t, c), write))

	c, _ = newTypeSafeGroupContext(t, "/v1/messages", `{}`, service.PlatformAnthropic)
	require.False(t, rejectSystemOneOnlyPlatform(c, mustAPIKey(t, c), write))

	c, recorder = newTypeSafeGroupContext(t, "/antigravity/v1/messages", `{}`, service.PlatformTypeSafe)
	c.Set(string(middleware2.ContextKeyForcePlatform), service.PlatformAntigravity)
	require.True(t, rejectSystemOneOnlyPlatform(c, mustAPIKey(t, c), write))
	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.Contains(t, recorder.Body.String(), systemOneOnlyPlatformMessage)
}

func mustAPIKey(t *testing.T, c *gin.Context) *service.APIKey {
	t.Helper()
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	require.True(t, ok)
	return apiKey
}

func TestTypeSafeGroupsRejectNonSystemOneProtocolsBeforeScheduling(t *testing.T) {
	h := &GatewayHandler{
		cfg:            &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20}},
		gatewayService: &service.GatewayService{},
	}
	oa := &OpenAIGatewayHandler{}
	for _, tc := range []struct {
		name          string
		method        string
		path          string
		body          string
		forcePlatform string
		wsHeaders     bool
		handler       func(*gin.Context)
	}{
		{"messages", http.MethodPost, "/v1/messages", `{"model":"jev-latest","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`, "", false, h.Messages},
		{"count_tokens", http.MethodPost, "/v1/messages/count_tokens", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`, "", false, h.CountTokens},
		{"chat_completions", http.MethodPost, "/v1/chat/completions", `{"model":"jev-latest","messages":[{"role":"user","content":"hi"}]}`, "", false, h.ChatCompletions},
		{"responses", http.MethodPost, "/v1/responses", `{"model":"jev-latest","input":"hi"}`, "", false, h.Responses},
		{"responses_ws_upgrade", http.MethodGet, "/v1/responses", "", "", true, oa.ResponsesWebSocket},
		{"responses_ws_plain", http.MethodGet, "/v1/responses", "", "", false, oa.ResponsesWebSocket},
		{"antigravity_messages", http.MethodPost, "/antigravity/v1/messages", `{"model":"claude-sonnet-4-6","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`, service.PlatformAntigravity, false, h.Messages},
		{"antigravity_count_tokens", http.MethodPost, "/antigravity/v1/messages/count_tokens", `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`, service.PlatformAntigravity, false, h.CountTokens},
		{"antigravity_models", http.MethodGet, "/antigravity/models", "", service.PlatformAntigravity, false, h.AntigravityModels},
		{"gemini_list_models", http.MethodGet, "/v1beta/models", "", "", false, h.GeminiV1BetaListModels},
		{"gemini_get_model", http.MethodGet, "/v1beta/models/gemini-2.5-flash", "", "", false, h.GeminiV1BetaGetModel},
		{"gemini_generate", http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "", false, h.GeminiV1BetaModels},
		{"antigravity_gemini_list_models", http.MethodGet, "/antigravity/v1beta/models", "", service.PlatformAntigravity, false, h.GeminiV1BetaListModels},
		{"antigravity_gemini_get_model", http.MethodGet, "/antigravity/v1beta/models/gemini-2.5-flash", "", service.PlatformAntigravity, false, h.GeminiV1BetaGetModel},
		{"antigravity_gemini_generate", http.MethodPost, "/antigravity/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`, service.PlatformAntigravity, false, h.GeminiV1BetaModels},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder := newTypeSafeGroupContext(t, tc.path, tc.body, service.PlatformTypeSafe)
			c.Request = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				c.Request.Header.Set("Content-Type", "application/json")
			}
			if tc.wsHeaders {
				c.Request.Header.Set("Connection", "Upgrade")
				c.Request.Header.Set("Upgrade", "websocket")
			}
			if tc.forcePlatform != "" {
				c.Set(string(middleware2.ContextKeyForcePlatform), tc.forcePlatform)
			}
			tc.handler(c)
			require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), systemOneOnlyPlatformMessage)
		})
	}
}

func TestRunContentModerationPreservesBlockedDecisionOnDecodeError(t *testing.T) {
	modCfg := &service.ContentModerationConfig{
		Enabled:      true,
		Mode:         service.ContentModerationModePreBlock,
		BaseURL:      "https://moderation.invalid",
		Model:        "omni-moderation-latest",
		APIKeys:      []string{"sk-test"},
		SampleRate:   100,
		AllGroups:    true,
		BlockStatus:  http.StatusForbidden,
		BlockMessage: "blocked invalid systemone payload",
	}
	rawCfg, err := json.Marshal(modCfg)
	require.NoError(t, err)

	modSvc := service.NewContentModerationService(
		&contentModerationHandlerSettingRepo{values: map[string]string{
			service.SettingKeyRiskControlEnabled:      "true",
			service.SettingKeyContentModerationConfig: string(rawCfg),
		}},
		&contentModerationHandlerTestRepo{},
		nil, nil, nil, nil, nil, nil,
	)

	h := &GatewayHandler{contentModerationService: modSvc}
	for _, invalidBody := range []string{"   ", `{"state":`} {
		c, _ := newTypeSafeGroupContext(t, "/v1/systemone", invalidBody, service.PlatformTypeSafe)
		apiKey := mustAPIKey(t, c)
		subject := middleware2.AuthSubject{UserID: 5, Concurrency: 1}

		legacyDec := runContentModeration(c, nil, modSvc, apiKey, subject, service.ContentModerationProtocolTypeSafeSystemOne, "jev-latest", []byte(invalidBody))
		require.NotNil(t, legacyDec, invalidBody)
		require.True(t, legacyDec.Blocked, invalidBody)
		require.Equal(t, service.ContentModerationActionError, legacyDec.Action, invalidBody)

		auditDec := h.checkSecurityAudit(c, nil, apiKey, subject, service.ContentModerationProtocolTypeSafeSystemOne, "jev-latest", []byte(invalidBody))
		require.NotNil(t, auditDec, invalidBody)
		require.Equal(t, securityaudit.DecisionBlock, auditDec.Kind, invalidBody)
		require.False(t, auditDec.AllowNextStage, invalidBody)
		require.Equal(t, http.StatusForbidden, auditDec.HTTPStatus, invalidBody)
	}
}
