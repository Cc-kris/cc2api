package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWriteCodexPATCreateErrorMapsMixedChannelTo409WithoutLeaks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest("POST", "/api/v1/admin/openai/create-from-codex-pat", nil)

	err := fmt.Errorf("create account: %w", &service.MixedChannelError{
		GroupID:         9,
		GroupName:       "Secret Group",
		CurrentPlatform: "openai",
		OtherPlatform:   "anthropic",
	})
	writeCodexPATCreateError(c, err)

	require.Equal(t, 409, recorder.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, "mixed_channel_warning", body["error"])
	require.Equal(t, "mixed_channel_warning", body["reason"])
	raw := recorder.Body.String()
	for _, leak := range []string{"Secret Group", "anthropic", "at-", "access_token"} {
		require.NotContains(t, raw, leak)
	}
}

// nilProxyAdminService reports every proxy ID as unresolved (nil, nil).
type nilProxyAdminService struct {
	*stubAdminService
}

func (nilProxyAdminService) GetProxy(context.Context, int64) (*service.Proxy, error) {
	return nil, nil
}

func TestCodexPATProxyURLFailsClosedWhenProxyIDIsNotResolved(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/api/v1/admin/openai/create-from-codex-pat", nil)
	h := NewOpenAIOAuthHandler(nil, nilProxyAdminService{&stubAdminService{}}, nil, nil)

	got, err := h.codexPATProxyURL(c, nil)
	require.NoError(t, err)
	require.Empty(t, got)

	missing := int64(99)
	got, err = h.codexPATProxyURL(c, &missing)
	require.Error(t, err)
	require.Empty(t, got)
	require.False(t, strings.Contains(err.Error(), "at-"))
}

func TestCodexPATCredentialExtrasCannotOverrideProtectedFields(t *testing.T) {
	extras := sanitizeCodexImportCredentialExtras(map[string]any{
		"refresh_token":  "rt-injected",
		"id_token":       "id-injected",
		"expires_at":     "2030-01-01T00:00:00Z",
		"client_id":      "client-injected",
		"access_token":   "at-injected",
		"auth_mode":      "apiKey",
		"custom_routing": "kept",
	})
	require.NotContains(t, extras, "refresh_token")
	require.NotContains(t, extras, "id_token")
	require.NotContains(t, extras, "expires_at")
	require.NotContains(t, extras, "client_id")
	require.NotContains(t, extras, "access_token")
	require.Equal(t, "kept", extras["custom_routing"])

	built := (&service.OpenAIOAuthService{}).BuildCodexPATAccountCredentials("at-real", &service.CodexPATWhoami{
		Email: "user@example.com", ChatGPTAccountID: "acct-1", ChatGPTUserID: "user-1", PlanType: "plus",
	})
	merged := mergeCodexImportMap(extras, built)
	require.Equal(t, "at-real", merged["access_token"])
	require.Equal(t, service.OpenAIAuthModePersonalAccessToken, merged["auth_mode"])
	require.NotContains(t, merged, "refresh_token")
	require.NotContains(t, merged, "id_token")
}

func TestCodexPATAccountDTORedactsAccessToken(t *testing.T) {
	account := &service.Account{
		ID:       11,
		Name:     "pat",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "at-super-secret-value",
			"auth_mode":    service.OpenAIAuthModePersonalAccessToken,
			"email":        "user@example.com",
		},
	}
	raw, err := json.Marshal(dto.AccountFromService(account))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "at-super-secret-value")
}
