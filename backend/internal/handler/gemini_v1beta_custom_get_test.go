//go:build unit

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/gemini"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func geminiGetModelForTest(t *testing.T, forcePlatform string, selected []string, modelName string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1beta/models/"+modelName, nil)
	c.Params = gin.Params{{Key: "model", Value: modelName}}
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{
			Platform: service.PlatformGemini,
			ModelsListConfig: service.GroupModelsListConfig{
				Enabled: true,
				Models:  selected,
			},
		},
	})
	if forcePlatform != "" {
		c.Set(string(middleware.ContextKeyForcePlatform), forcePlatform)
	}
	(&GatewayHandler{}).GeminiV1BetaGetModel(c)
	return rec
}

func TestGeminiV1BetaGetModel_CustomListReturnsListedModel(t *testing.T) {
	rec := geminiGetModelForTest(t, "", []string{"gemini-2.5-pro"}, "gemini-2.5-pro")

	require.Equal(t, http.StatusOK, rec.Code)
	var got gemini.Model
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "models/gemini-2.5-pro", got.Name)
}

func TestGeminiV1BetaGetModel_CustomListHidesUnlistedModel(t *testing.T) {
	// gemini-3-flash is in the built-in catalog but not in the custom list.
	rec := geminiGetModelForTest(t, "", []string{"gemini-2.5-pro"}, "gemini-3-flash")

	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGeminiV1BetaGetModel_ForcedAntigravityIgnoresCustomList(t *testing.T) {
	// Control: forced Antigravity keeps its own single-model catalog.
	rec := geminiGetModelForTest(t, service.PlatformAntigravity, []string{"gemini-2.5-pro"}, "gemini-3-flash")

	require.Equal(t, http.StatusOK, rec.Code)
	var got gemini.Model
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "models/gemini-3-flash", got.Name)
}
