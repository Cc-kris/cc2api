//go:build unit

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type customCatalogOpenAIItemForTest struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

func serveCustomModelsForTest(t *testing.T, h *GatewayHandler, group *service.Group) (int, []byte) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: group})
	h.Models(c)
	return rec.Code, rec.Body.Bytes()
}

func TestGatewayModels_CustomGrokKeepsReasoningMetadata(t *testing.T) {
	groupID := int64(60)
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{
		byGroup: map[int64][]service.Account{groupID: {{
			ID:          1,
			Platform:    service.PlatformGrok,
			Credentials: map[string]any{"model_mapping": map[string]any{"grok-4.5": "grok-4.5"}},
		}}},
	})

	code, body := serveCustomModelsForTest(t, h, &service.Group{
		ID:               groupID,
		Platform:         service.PlatformGrok,
		ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: []string{"grok-4.5"}},
	})

	require.Equal(t, http.StatusOK, code)
	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(body, &got))
	require.Equal(t, []string{"grok-4.5"}, modelIDsForTest(got.Data))
	require.True(t, got.Data[0].SupportsReasoningEffort)
	require.Equal(t, "high", got.Data[0].ReasoningEffort)
	require.NotEmpty(t, got.Data[0].ReasoningEfforts)
}

func TestGatewayModels_CustomOpenAIKeepsCreatedAndOwnedBy(t *testing.T) {
	groupID := int64(61)
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{
		byGroup: map[int64][]service.Account{groupID: {{
			ID:          1,
			Platform:    service.PlatformOpenAI,
			Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.5": "gpt-5.5"}},
		}}},
	})

	code, body := serveCustomModelsForTest(t, h, &service.Group{
		ID:               groupID,
		Platform:         service.PlatformOpenAI,
		ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: []string{"gpt-5.5"}},
	})

	require.Equal(t, http.StatusOK, code)
	var got struct {
		Data []customCatalogOpenAIItemForTest `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &got))
	require.Len(t, got.Data, 1)
	require.Equal(t, "gpt-5.5", got.Data[0].ID)
	require.Equal(t, int64(1776873600), got.Data[0].Created)
	require.Equal(t, "openai", got.Data[0].OwnedBy)
}

func TestGatewayModels_CustomAbsentAvailableKeepsSelectionOrder(t *testing.T) {
	ids := openai.DefaultModelIDs()
	require.GreaterOrEqual(t, len(ids), 2)
	selected := []string{ids[1], ids[0]}

	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{})
	code, body := serveCustomModelsForTest(t, h, &service.Group{
		ID:               62,
		Platform:         service.PlatformOpenAI,
		ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: selected},
	})

	require.Equal(t, http.StatusOK, code)
	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(body, &got))
	require.Equal(t, selected, modelIDsForTest(got.Data))
}

func TestWriteCustomCatalog_RetiredEmptySelectionStaysEmptyList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)

	writeCustomCatalog(c, service.PlatformOpenAI, []string{}, "")

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"object":"list","data":[]}`, rec.Body.String())
}

func TestGatewayModels_CustomAnthropicOAuthUnionsDefaultsWithMapping(t *testing.T) {
	oauthGroupID := int64(63)
	apiKeyOnlyGroupID := int64(64)
	mapping := map[string]any{"model_mapping": map[string]any{"public-alias": "upstream-x"}}
	repo := &gatewayModelsAccountRepoStub{
		byGroup: map[int64][]service.Account{
			oauthGroupID: {
				{ID: 1, Platform: service.PlatformAnthropic, Credentials: mapping},
				{ID: 2, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth},
			},
			apiKeyOnlyGroupID: {
				{ID: 3, Platform: service.PlatformAnthropic, Credentials: mapping},
			},
		},
	}
	h := newGatewayModelsHandlerForTest(repo)
	selected := []string{"public-alias", "claude-sonnet-4-6"}

	code, body := serveCustomModelsForTest(t, h, &service.Group{
		ID:               oauthGroupID,
		Platform:         service.PlatformAnthropic,
		ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: selected},
	})
	require.Equal(t, http.StatusOK, code)
	var withOAuth gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(body, &withOAuth))
	require.Equal(t, selected, modelIDsForTest(withOAuth.Data))

	code, body = serveCustomModelsForTest(t, h, &service.Group{
		ID:               apiKeyOnlyGroupID,
		Platform:         service.PlatformAnthropic,
		ModelsListConfig: service.GroupModelsListConfig{Enabled: true, Models: selected},
	})
	require.Equal(t, http.StatusOK, code)
	var withoutOAuth gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(body, &withoutOAuth))
	require.Equal(t, []string{"public-alias"}, modelIDsForTest(withoutOAuth.Data))
}
