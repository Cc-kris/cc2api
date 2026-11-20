package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Gemini API-key accounts with an explicit model_mapping must list each mapped
// requested model once. Known models keep their curated DefaultModels metadata
// (display name, type), and unknown mapped models fall back to their raw ID.
func TestAccountHandlerGetAvailableModels_GeminiAPIKeyMergesExplicitMappingWithMetadata(t *testing.T) {
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID:       43,
			Name:     "gemini-key",
			Platform: service.PlatformGemini,
			Type:     service.AccountTypeAPIKey,
			Status:   service.StatusActive,
			Credentials: map[string]any{
				"api_key": "synthetic-key",
				"model_mapping": map[string]any{
					"gemini-2.5-pro":  "synthetic-upstream-a",
					"custom-gemini-x": "synthetic-upstream-b",
				},
			},
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/43/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data []struct {
			ID          string `json:"id"`
			Type        string `json:"type"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 2)

	byID := make(map[string]struct {
		Type        string
		DisplayName string
	}, len(resp.Data))
	for _, m := range resp.Data {
		_, dup := byID[m.ID]
		require.False(t, dup, "model %q listed more than once", m.ID)
		byID[m.ID] = struct {
			Type        string
			DisplayName string
		}{Type: m.Type, DisplayName: m.DisplayName}
	}

	known, ok := byID["gemini-2.5-pro"]
	require.True(t, ok)
	require.Equal(t, "model", known.Type)
	require.Equal(t, "Gemini 2.5 Pro", known.DisplayName)

	custom, ok := byID["custom-gemini-x"]
	require.True(t, ok)
	require.Equal(t, "model", custom.Type)
	require.Equal(t, "custom-gemini-x", custom.DisplayName)
}

func TestAccountHandlerGetAvailableModels_GeminiGoogleOneMapping(t *testing.T) {
	for _, tt := range []struct {
		name        string
		credentials map[string]any
		want        []geminicli.Model
	}{
		{"Google One default", map[string]any{"oauth_type": "google_one"}, geminicli.GoogleOneModels},
		{"Google One explicit mapping", map[string]any{"oauth_type": "google_one", "model_mapping": map[string]any{"fixture-alias": "gemini-2.5-pro"}}, []geminicli.Model{{ID: "fixture-alias", Type: "model", DisplayName: "fixture-alias"}}},
		{"Code Assist unchanged", map[string]any{"oauth_type": "code_assist"}, geminicli.DefaultModels},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := &availableModelsAdminService{
				stubAdminService: newStubAdminService(),
				account: service.Account{
					ID: 43, Platform: service.PlatformGemini, Type: service.AccountTypeOAuth,
					Credentials: tt.credentials,
				},
			}
			rec := httptest.NewRecorder()
			setupAvailableModelsRouter(svc).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/43/models", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			var resp struct{ Data []geminicli.Model }
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.ElementsMatch(t, tt.want, resp.Data)
		})
	}
}
