package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type gatewayModelsAccountRepoStub struct {
	service.AccountRepository

	byGroup map[int64][]service.Account
}

type gatewayModelsResponseForTest struct {
	Object string                    `json:"object"`
	Data   []gatewayModelItemForTest `json:"data"`
}

type gatewayModelItemForTest struct {
	ID                      string                                `json:"id"`
	SupportsReasoningEffort bool                                  `json:"supportsReasoningEffort"`
	ReasoningEffort         string                                `json:"reasoningEffort"`
	ReasoningEfforts        []gatewayReasoningEffortOptionForTest `json:"reasoningEfforts"`
}

type gatewayReasoningEffortOptionForTest struct {
	Value   string `json:"value"`
	Label   string `json:"label"`
	Default bool   `json:"default"`
}

func (s *gatewayModelsAccountRepoStub) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]service.Account, error) {
	accounts, ok := s.byGroup[groupID]
	if !ok {
		return nil, nil
	}
	out := make([]service.Account, len(accounts))
	copy(out, accounts)
	return out, nil
}

func (s *gatewayModelsAccountRepoStub) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]service.Account, error) {
	accounts, err := s.ListSchedulableByGroupID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	out := accounts[:0]
	for _, account := range accounts {
		if slices.Contains(platforms, account.Platform) {
			out = append(out, account)
		}
	}
	return out, nil
}

func newGatewayModelsHandlerForTest(repo service.AccountRepository) *GatewayHandler {
	return &GatewayHandler{
		gatewayService: service.NewGatewayService(
			repo,
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		),
	}
}

func TestGatewayModelsRetrieveMatchesPublicCatalog(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, platform, visible, hidden string
		accounts                        []service.Account
		wantOfficialOpenAI              bool
	}{
		{name: "official OpenAI metadata", platform: service.PlatformOpenAI, visible: "gpt-5.5", wantOfficialOpenAI: true, accounts: []service.Account{{
			ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		}}},
		{name: "Grok metadata", platform: service.PlatformGrok, visible: "grok-4.5"},
		{name: "Gemini metadata", platform: service.PlatformGemini, visible: "gemini-3.5-flash"},
		{name: "mapped public name", platform: service.PlatformAnthropic, visible: "public-alias", hidden: "claude-sonnet-4-6", accounts: []service.Account{{
			ID: 1, Platform: service.PlatformAnthropic,
			Credentials: map[string]any{"model_mapping": map[string]any{"public-alias": "claude-sonnet-4-6"}},
		}}},
		{name: "retired model stays hidden", platform: service.PlatformOpenAI, hidden: "gpt-5.5", accounts: []service.Account{{
			ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.5": "gpt-5.5"}},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const groupID = int64(76)
			h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{groupID: tc.accounts}})
			r := gin.New()
			r.Use(func(c *gin.Context) {
				c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{ID: groupID, Platform: tc.platform}})
			})
			r.GET("/v1/models", h.Models)
			r.GET("/v1/models/:model", h.ModelsRetrieve)
			get := func(path, ifNoneMatch string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if ifNoneMatch != "" {
					req.Header.Set("If-None-Match", ifNoneMatch)
				}
				r.ServeHTTP(rec, req)
				return rec
			}
			list := get("/v1/models", "")
			require.Equal(t, http.StatusOK, list.Code)
			collectionTag := list.Header().Get("ETag")
			if collectionTag == "" {
				collectionTag = `"collection-tag"`
			}
			var catalog struct {
				Data []json.RawMessage `json:"data"`
			}
			require.NoError(t, json.Unmarshal(list.Body.Bytes(), &catalog))
			var expected json.RawMessage
			for _, entry := range catalog.Data {
				var item struct {
					ID string `json:"id"`
				}
				require.NoError(t, json.Unmarshal(entry, &item))
				if item.ID == tc.visible {
					expected = entry
				}
				require.NotEqual(t, tc.hidden, item.ID)
			}
			if tc.visible != "" {
				require.NotEmpty(t, expected)
				entry := get("/v1/models/"+tc.visible, collectionTag)
				require.Equal(t, http.StatusOK, entry.Code)
				require.Empty(t, entry.Header().Get("ETag"))
				require.JSONEq(t, string(expected), entry.Body.String())
				if tc.wantOfficialOpenAI {
					idx := slices.IndexFunc(openai.DefaultModels, func(model openai.Model) bool { return model.ID == tc.visible })
					require.GreaterOrEqual(t, idx, 0)
					official, err := json.Marshal(openai.DefaultModels[idx])
					require.NoError(t, err)
					require.JSONEq(t, string(official), entry.Body.String())
				}
			}
			for _, id := range []string{"unknown-fixture-model", tc.hidden} {
				if id == "" {
					continue
				}
				entry := get("/v1/models/"+id, collectionTag)
				require.Equal(t, http.StatusNotFound, entry.Code)
				require.Empty(t, entry.Header().Get("ETag"))
				require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"model_not_found","param":"model","message":"model is not available"}}`, entry.Body.String())
			}
		})
	}
}

func TestGatewayModels_GeminiGroupFallsBackToGeminiModels(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(20)
	h := newGatewayModelsHandlerForTest(
		&gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				groupID: {
					{ID: 1, Platform: service.PlatformGemini},
				},
			},
		},
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{ID: groupID, Platform: service.PlatformGemini},
	})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)

	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "list", got.Object)
	require.Contains(t, modelIDsForTest(got.Data), "gemini-3.5-flash")
	require.NotContains(t, modelIDsForTest(got.Data), "claude-sonnet-4-6")
}

func TestGatewayModels_GrokGroupFallsBackToXAIModels(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(44)
	h := newGatewayModelsHandlerForTest(
		&gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				groupID: {{ID: 1, Platform: service.PlatformGrok}},
			},
		},
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok},
	})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)
	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Contains(t, modelIDsForTest(got.Data), "grok-4.5")
	require.NotContains(t, modelIDsForTest(got.Data), "claude-sonnet-4-6")
}

func TestGatewayModels_Grok45AdvertisesReasoningEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(45)
	h := newGatewayModelsHandlerForTest(
		&gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				groupID: {{
					ID:       1,
					Platform: service.PlatformGrok,
					Credentials: map[string]any{
						"model_mapping": map[string]any{"grok-4.5": "grok-4.5"},
					},
				}},
			},
		},
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok},
	})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)
	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Data, 1)
	require.True(t, got.Data[0].SupportsReasoningEffort)
	require.Equal(t, "high", got.Data[0].ReasoningEffort)
	require.Equal(t, []gatewayReasoningEffortOptionForTest{
		{Value: "low", Label: "Low"},
		{Value: "medium", Label: "Medium"},
		{Value: "high", Label: "High", Default: true},
	}, got.Data[0].ReasoningEfforts)
}

func TestGatewayModels_GrokBuildAdvertisesXHighOnlyOnExact46IDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	models := []string{"grok-4.6", "xai/GROK-4.6-LATEST", "grok-4.5", "grok-latest", "grok-build-0.1", "grok-4.6-build", "grok-4.6-1101"}
	writeGrokModels(c, models, "")
	require.Equal(t, http.StatusOK, rec.Code)
	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Data, len(models))
	for i, item := range got.Data {
		require.Equal(t, models[i], item.ID)
		var xhigh bool
		for _, option := range item.ReasoningEfforts {
			if option.Value == "xhigh" {
				xhigh = true
				require.False(t, option.Default)
			}
		}
		require.Equal(t, i < 2, xhigh, item.ID)
		if xhigh {
			require.True(t, item.SupportsReasoningEffort)
			require.Equal(t, "high", item.ReasoningEffort)
		}
	}
}

func TestGatewayModels_GeminiGroupFiltersMappedModelsByPlatform(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(21)
	h := newGatewayModelsHandlerForTest(
		&gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				groupID: {
					{
						ID:       1,
						Platform: service.PlatformAnthropic,
						Credentials: map[string]any{
							"model_mapping": map[string]any{
								"claude-sonnet-4-6": "claude-sonnet-4-6",
							},
						},
					},
					{
						ID:       2,
						Platform: service.PlatformGemini,
						Credentials: map[string]any{
							"model_mapping": map[string]any{
								"gemini-2.5-flash": "gemini-2.5-flash",
							},
						},
					},
				},
			},
		},
	)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		Group: &service.Group{ID: groupID, Platform: service.PlatformGemini},
	})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)

	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, []string{"gemini-2.5-flash"}, modelIDsForTest(got.Data))
}

func modelIDsForTest(models []gatewayModelItemForTest) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}
