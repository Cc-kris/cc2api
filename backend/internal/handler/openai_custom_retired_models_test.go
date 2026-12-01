//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// An OAuth OpenAI group whose only mapping is the retired gpt-5.5 lists nothing,
// even when the custom list selects gpt-5.5. The empty result must not fall back.
func TestGatewayModels_CustomOpenAIRetiredOnlyMappingStaysEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(65)
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{groupID: {{
		ID:          1,
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeOAuth,
		Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.5": "gpt-5.5"}},
	}}}})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{
		ID:               groupID,
		Platform:         service.PlatformOpenAI,
		ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: []string{"gpt-5.5", "gpt-5.4"}},
	}})
	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"object":"list","data":[]}`, rec.Body.String())
}
