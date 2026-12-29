package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type gatewayModelsAccountRepoStub struct {
	service.AccountRepository

	byGroup map[int64][]service.Account
	listErr error
}

type gatewayModelsCompositeRouteRepoStub struct {
	routes  []service.CompositeModelRoute
	listErr error
}

func (r *gatewayModelsCompositeRouteRepoStub) ListByGroup(_ context.Context, groupID int64, includeDisabled bool) ([]service.CompositeModelRoute, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	var rows []service.CompositeModelRoute
	for _, route := range r.routes {
		if route.GroupID == groupID && (includeDisabled || route.Enabled) {
			rows = append(rows, route)
		}
	}
	return rows, nil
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
	if s.listErr != nil {
		return nil, s.listErr
	}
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

func compositeCatalogIDsForTest(t *testing.T, group *service.Group, accounts []service.Account, routes []service.CompositeModelRoute) []string {
	t.Helper()
	repo := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{group.ID: accounts}}
	h := newGatewayModelsHandlerForTest(repo)
	h.gatewayService.SetCompositeRouteResolver(service.NewCompositeRouteResolver(&gatewayModelsCompositeRouteRepoStub{routes: routes}))
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: group})
	h.Models(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	return modelIDsForTest(got.Data)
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

func TestGatewayModels_CompositeUnmappedAccountsFallbackToLinkedPlatformsOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(34)
	ids := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
		{ID: 2, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
	}, nil)
	require.Contains(t, ids, "gpt-5.5")
	require.Contains(t, ids, "grok-4.3")
	require.NotContains(t, ids, "claude-sonnet-4-6")
	require.NotContains(t, ids, "gemini-2.5-flash")
	require.True(t, slices.IsSorted(ids), "composite model catalog is sorted")
}

func TestGatewayModels_CompositeExplicitMappingsDoNotAddPlatformDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID = int64(35)
	ids := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"openai-custom": "gpt-5.5"}}},
		{ID: 2, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"grok-custom": "grok-4.3"}}},
	}, []service.CompositeModelRoute{
		{ID: 1, GroupID: groupID, PublicModel: "public-video", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformGrok, UpstreamModel: "grok-4.3", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
	})
	require.Equal(t, []string{"grok-custom", "openai-custom", "public-video"}, ids, "explicit account mapping keys supplement exact composite aliases without platform defaults")
}

func TestGatewayModels_CompositeNoSchedulableAccountsKeepsExactAliasesOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID = int64(36)
	ids := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, nil, []service.CompositeModelRoute{
		{ID: 1, GroupID: groupID, PublicModel: "public-only", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformOpenAI, Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
	})
	require.Equal(t, []string{"public-only"}, ids)
}

func TestGatewayModels_CompositeAllowlistFiltersFallbackDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID = int64(37)
	ids := compositeCatalogIDsForTest(t, &service.Group{
		ID: groupID, Platform: service.PlatformComposite,
		ModelAllowlist: map[string][]string{"patterns": {"gpt-5.5", "grok-4.3"}},
	}, []service.Account{
		{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
		{ID: 2, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
	}, nil)
	require.Equal(t, []string{"gpt-5.5", "grok-4.3"}, ids)
}

func TestGatewayModels_CompositeRetiredOnlyMappingStaysEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 38, Platform: service.PlatformComposite}
	ids := compositeCatalogIDsForTest(t, group, []service.Account{
		{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Credentials: map[string]any{"model_mapping": map[string]any{"gpt-5.5": "gpt-5.5"}}},
		{ID: 2, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey},
	}, nil)
	require.Contains(t, ids, "grok-4.3")
	for _, id := range openai.DefaultModelIDs() {
		require.NotContains(t, ids, id, "retirement must not restore any OpenAI defaults")
	}
}

func TestGatewayModels_CompositeOAuthRetirementFiltersDefaultsAndMappedKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 41, Platform: service.PlatformComposite}
	account := service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
	ids := compositeCatalogIDsForTest(t, group, []service.Account{account}, nil)
	require.Contains(t, ids, "gpt-5.4")
	require.NotContains(t, ids, "gpt-5.5")

	account.Credentials = map[string]any{"model_mapping": map[string]any{"retired": "gpt-5.5", "current": "gpt-5.4"}}
	ids = compositeCatalogIDsForTest(t, group, []service.Account{account}, nil)
	require.Equal(t, []string{"current"}, ids)
}

func TestGatewayModels_CompositeOpenAIPassthroughUsesDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 39, Platform: service.PlatformComposite}
	ids := compositeCatalogIDsForTest(t, group, []service.Account{
		{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"model_mapping": map[string]any{"custom": "gpt-6"}}},
		{ID: 2, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Extra:       map[string]any{"openai_passthrough": true},
			Credentials: map[string]any{"model_mapping": map[string]any{"stale": "gpt-5.5"}}},
	}, nil)
	require.ElementsMatch(t, openai.DefaultModelIDs(), ids)
}

func TestGatewayModels_CompositeCatalogReadErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 40, Platform: service.PlatformComposite}
	for _, tc := range []struct {
		name                 string
		accountErr, routeErr error
	}{
		{name: "accounts", accountErr: errors.New("account read failed")},
		{name: "routes", routeErr: errors.New("route read failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{
				byGroup: map[int64][]service.Account{group.ID: {{ID: 1, Platform: service.PlatformOpenAI}}},
				listErr: tc.accountErr,
			})
			h.gatewayService.SetCompositeRouteResolver(service.NewCompositeRouteResolver(&gatewayModelsCompositeRouteRepoStub{
				routes: []service.CompositeModelRoute{
					{GroupID: group.ID, PublicModel: "alias", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformOpenAI, Enabled: true},
					{GroupID: group.ID, PublicModel: "jev-latest", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Enabled: true},
					{GroupID: group.ID, PublicModel: "judge-alias", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Enabled: true},
				},
				listErr: tc.routeErr,
			}))
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: group})
			h.Models(c)
			require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			require.JSONEq(t, `{"error":{"type":"server_error","message":"Composite routing is unavailable"}}`, rec.Body.String())
			require.NotContains(t, rec.Body.String(), "jev-latest")
			require.NotContains(t, rec.Body.String(), "judge-alias")
		})
	}
}

func TestGatewayModels_DefaultModelIDsForPlatformUnknownReturnsNil(t *testing.T) {
	require.Empty(t, defaultModelIDsForPlatform("not-a-provider"))
	require.Contains(t, defaultModelIDsForPlatform(service.PlatformAnthropic), "claude-sonnet-4-6")
	require.Empty(t, defaultModelIDsForPlatform(service.PlatformTypeSafe))
	require.NotContains(t, defaultModelIDsForPlatform(service.PlatformComposite), "jev-latest")
}

func TestGatewayModels_TypeSafeGroupListingRequiresServableAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	future := time.Now().Add(time.Hour)

	listAndRetrieve := func(t *testing.T, repo service.AccountRepository, group *service.Group) ([]string, int) {
		t.Helper()
		h := newGatewayModelsHandlerForTest(repo)

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
		h.Models(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var models gatewayModelsResponseForTest
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &models))

		retrieveRec := httptest.NewRecorder()
		rc, _ := gin.CreateTestContext(retrieveRec)
		rc.Request = httptest.NewRequest(http.MethodGet, "/v1/models/jev-latest", nil)
		rc.Params = gin.Params{{Key: "model", Value: "jev-latest"}}
		rc.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
		h.ModelsRetrieve(rc)
		return modelIDsForTest(models.Data), retrieveRec.Code
	}

	t.Run("ordinary group with no accounts returns empty", func(t *testing.T) {
		group := &service.Group{ID: 651, Platform: service.PlatformTypeSafe}
		ids, retrieveStatus := listAndRetrieve(t, &gatewayModelsAccountRepoStub{}, group)
		require.Empty(t, ids)
		require.Equal(t, http.StatusNotFound, retrieveStatus)
	})

	t.Run("ordinary group repo query failure returns empty", func(t *testing.T) {
		group := &service.Group{ID: 652, Platform: service.PlatformTypeSafe}
		ids, retrieveStatus := listAndRetrieve(t, &gatewayModelsAccountRepoStub{listErr: errors.New("db down")}, group)
		require.Empty(t, ids)
		require.Equal(t, http.StatusNotFound, retrieveStatus)
	})

	t.Run("ordinary group with only non-schedulable or wrong-type accounts returns empty", func(t *testing.T) {
		group := &service.Group{ID: 653, Platform: service.PlatformTypeSafe}
		ids, retrieveStatus := listAndRetrieve(t, &gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				group.ID: {
					{ID: 1, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: false},
					{ID: 2, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusError, Schedulable: true},
					{ID: 3, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, RateLimitResetAt: &future},
					{ID: 4, Platform: service.PlatformTypeSafe, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true},
				},
			},
		}, group)
		require.Empty(t, ids)
		require.Equal(t, http.StatusNotFound, retrieveStatus)
	})

	t.Run("ordinary group with servable account and no custom mapping lists jev-latest", func(t *testing.T) {
		group := &service.Group{ID: 654, Platform: service.PlatformTypeSafe}
		ids, retrieveStatus := listAndRetrieve(t, &gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				group.ID: {{ID: 1, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true}},
			},
		}, group)
		require.Equal(t, []string{"jev-latest"}, ids)
		require.Equal(t, http.StatusOK, retrieveStatus)
	})

	t.Run("ordinary group with servable account and custom mapping lists mapped IDs", func(t *testing.T) {
		group := &service.Group{ID: 655, Platform: service.PlatformTypeSafe}
		ids, retrieveStatus := listAndRetrieve(t, &gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				group.ID: {{
					ID: 1, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true,
					Credentials: map[string]any{"model_mapping": map[string]any{"judge-custom": "jev-latest"}},
				}},
			},
		}, group)
		require.Equal(t, []string{"judge-custom"}, ids)
		require.Equal(t, http.StatusNotFound, retrieveStatus)
	})

	t.Run("same GatewayService reflects active -> disabled -> restored -> rate-limited transitions without cache staleness", func(t *testing.T) {
		group := &service.Group{ID: 656, Platform: service.PlatformTypeSafe}
		repo := &gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				group.ID: {{ID: 1, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true}},
			},
		}
		// Reuse a single GatewayHandler / GatewayService instance (with live 15s modelsListCache)
		// and never call InvalidateAvailableModelsCache between transitions.
		h := newGatewayModelsHandlerForTest(repo)
		query := func(modelID string) ([]string, int) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
			h.Models(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var list gatewayModelsResponseForTest
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))

			rRec := httptest.NewRecorder()
			rc, _ := gin.CreateTestContext(rRec)
			rc.Request = httptest.NewRequest(http.MethodGet, "/v1/models/"+modelID, nil)
			rc.Params = gin.Params{{Key: "model", Value: modelID}}
			rc.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{GroupID: &group.ID, Group: group})
			h.ModelsRetrieve(rc)
			return modelIDsForTest(list.Data), rRec.Code
		}

		// 1. Active & schedulable -> lists jev-latest, retrieve 200.
		ids, status := query("jev-latest")
		require.Equal(t, []string{"jev-latest"}, ids)
		require.Equal(t, http.StatusOK, status)

		// 2. Disabled immediately -> empty list, retrieve 404 (no 15s stale positive cache).
		repo.byGroup[group.ID][0].Schedulable = false
		ids, status = query("jev-latest")
		require.Empty(t, ids)
		require.Equal(t, http.StatusNotFound, status)

		// 3. Restored -> immediately lists jev-latest, retrieve 200.
		repo.byGroup[group.ID][0].Schedulable = true
		ids, status = query("jev-latest")
		require.Equal(t, []string{"jev-latest"}, ids)
		require.Equal(t, http.StatusOK, status)

		// 4. Rate-limited -> immediately empty, retrieve 404.
		repo.byGroup[group.ID][0].RateLimitResetAt = &future
		ids, status = query("jev-latest")
		require.Empty(t, ids)
		require.Equal(t, http.StatusNotFound, status)

		// 5. Restored with custom mapping, then expired -> immediately reflects both transitions.
		repo.byGroup[group.ID][0].RateLimitResetAt = nil
		repo.byGroup[group.ID][0].Credentials = map[string]any{"model_mapping": map[string]any{"judge-live": "jev-latest"}}
		ids, status = query("judge-live")
		require.Equal(t, []string{"judge-live"}, ids)
		require.Equal(t, http.StatusOK, status)

		past := time.Now().Add(-time.Minute)
		repo.byGroup[group.ID][0].AutoPauseOnExpired = true
		repo.byGroup[group.ID][0].ExpiresAt = &past
		ids, status = query("judge-live")
		require.Empty(t, ids)
		require.Equal(t, http.StatusNotFound, status)
	})
}

func TestGatewayModels_CompositeTypeSafeListingScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID = int64(66)
	future := time.Now().Add(time.Hour)
	tsRoutes := []service.CompositeModelRoute{
		{ID: 1, GroupID: groupID, PublicModel: "jev-latest", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
		{ID: 2, GroupID: groupID, PublicModel: "judge-alias", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
		{ID: 3, GroupID: groupID, PublicModel: "claude-alias", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformAnthropic, UpstreamModel: "claude-opus-4-6", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
	}

	// With a servable TypeSafe account (no custom mapping), /v1/models dynamically lists jev-latest.
	withTS := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
		{ID: 2, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
	}, nil)
	require.Contains(t, withTS, "jev-latest")
	require.Contains(t, withTS, "claude-opus-4-6")

	// With a servable TypeSafe account and explicit TypeSafe aliases, aliases are listed.
	withTSRoutes := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
		{ID: 2, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
	}, tsRoutes)
	require.Contains(t, withTSRoutes, "jev-latest")
	require.Contains(t, withTSRoutes, "judge-alias")
	require.Contains(t, withTSRoutes, "claude-alias")

	// Composite with enabled TypeSafe routes but NO TypeSafe accounts must exclude jev-latest and TypeSafe aliases.
	withoutTS := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
	}, tsRoutes)
	require.NotContains(t, withoutTS, "jev-latest")
	require.NotContains(t, withoutTS, "judge-alias")
	require.Contains(t, withoutTS, "claude-alias")

	// Composite with only non-schedulable / wrong-type TypeSafe accounts must also exclude jev-latest and TypeSafe aliases.
	unschedulableTS := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true},
		{ID: 2, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: false},
		{ID: 3, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, OverloadUntil: &future},
		{ID: 4, Platform: service.PlatformTypeSafe, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true},
	}, tsRoutes)
	require.NotContains(t, unschedulableTS, "jev-latest")
	require.NotContains(t, unschedulableTS, "judge-alias")
	require.Contains(t, unschedulableTS, "claude-alias")

	// Final merge filtering: when no servable TypeSafe account exists, models advertised by
	// another platform's model_mapping whose effective composite route (exact or prefix) still
	// belongs exclusively to PlatformTypeSafe must be filtered out; models with a non-TypeSafe
	// concrete endpoint route remain visible.
	crossPlatformRoutes := []service.CompositeModelRoute{
		{ID: 10, GroupID: groupID, PublicModel: "jev-latest", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
		{ID: 11, GroupID: groupID, PublicModel: "judge-prefix-", MatchType: service.CompositeRouteMatchPrefix, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
		{ID: 12, GroupID: groupID, PublicModel: "hybrid-model", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformTypeSafe, UpstreamModel: "jev-latest", Endpoint: service.CompositeRouteEndpointAny, Enabled: true},
		{ID: 13, GroupID: groupID, PublicModel: "hybrid-model", MatchType: service.CompositeRouteMatchExact, TargetPlatform: service.PlatformAnthropic, UpstreamModel: "claude-opus-4-6", Endpoint: service.CompositeRouteEndpointMessages, Enabled: true},
	}
	mergedFiltered := compositeCatalogIDsForTest(t, &service.Group{ID: groupID, Platform: service.PlatformComposite}, []service.Account{
		{
			ID: 20, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{
				"jev-latest":     "gpt-5.4",
				"judge-prefix-1": "gpt-5.4",
				"gpt-5.4":        "gpt-5.4",
			}},
		},
	}, crossPlatformRoutes)
	require.NotContains(t, mergedFiltered, "jev-latest")
	require.NotContains(t, mergedFiltered, "judge-prefix-1")
	require.Contains(t, mergedFiltered, "gpt-5.4")
	require.Contains(t, mergedFiltered, "hybrid-model")

	// Ownership snapshot alignment: disabled TypeSafe account + active OpenAI account both map
	// jev-latest (no explicit route). Request routing resolves jev-latest to TypeSafe via the
	// ownership snapshot (ListByGroupForCompositeOwnership + detector), so /v1/models must use
	// the same ownership snapshot and exclude jev-latest instead of drifting from request routing.
	openAIAcc := service.Account{
		ID: 30, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true,
		Credentials: map[string]any{"model_mapping": map[string]any{"jev-latest": "gpt-5.4", "gpt-5.4": "gpt-5.4"}},
	}
	disabledTSAcc := service.Account{
		ID: 31, Platform: service.PlatformTypeSafe, Type: service.AccountTypeAPIKey, Status: service.StatusDisabled, Schedulable: false,
		Credentials: map[string]any{"model_mapping": map[string]any{"jev-latest": "jev-latest"}},
	}
	ownershipRepo := &gatewayModelsOwnershipAccountRepoStub{
		gatewayModelsAccountRepoStub: gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{groupID: {openAIAcc}},
		},
		ownershipByGroup: map[int64][]service.Account{groupID: {openAIAcc, disabledTSAcc}},
	}
	hOwnership := newGatewayModelsHandlerForTest(ownershipRepo)
	hOwnership.gatewayService.SetCompositeRouteResolver(service.NewCompositeRouteResolver(&gatewayModelsCompositeRouteRepoStub{}))
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		GroupID: func() *int64 { id := groupID; return &id }(),
		Group:   &service.Group{ID: groupID, Platform: service.PlatformComposite},
	})
	hOwnership.Models(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var ownershipResp gatewayModelsResponseForTest
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ownershipResp))
	ownershipIDs := modelIDsForTest(ownershipResp.Data)
	require.NotContains(t, ownershipIDs, "jev-latest")
	require.Contains(t, ownershipIDs, "gpt-5.4")
}

type gatewayModelsOwnershipAccountRepoStub struct {
	gatewayModelsAccountRepoStub
	ownershipByGroup map[int64][]service.Account
}

func (s *gatewayModelsOwnershipAccountRepoStub) ListByGroupForCompositeOwnership(_ context.Context, groupID int64) ([]service.Account, error) {
	accounts := s.ownershipByGroup[groupID]
	out := make([]service.Account, len(accounts))
	copy(out, accounts)
	return out, nil
}

func modelIDsForTest(models []gatewayModelItemForTest) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}

// gemini 分组混合调度：组内 antigravity 账号的 gemini-* 映射也应出现在 /v1/models，
// 与路由层（listSchedulableAccountsOnce 的 useMixedScheduling）同源；claude-* 不带入，
// 非混合调度的异平台账号（anthropic）仍被过滤。
func TestGatewayModels_GeminiGroupIncludesAntigravityGeminiMappings(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(22)
	h := newGatewayModelsHandlerForTest(
		&gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				groupID: {
					{
						ID:       1,
						Platform: service.PlatformAntigravity,
						Extra:    map[string]any{"mixed_scheduling": true},
						Credentials: map[string]any{
							"model_mapping": map[string]any{
								"gemini-3.8-flash-high": "gemini-3.8-flash-high",
								"gemini-synced-custom":  "gemini-3.8-flash-high",
								"gemini-3.8-flash-low":  "gemini-3.8-flash-low",
								"claude-sonnet-4-6":     "claude-sonnet-4-6",
							},
						},
					},
					{ID: 3, Platform: service.PlatformAntigravity,
						Extra:       map[string]any{"mixed_scheduling": false},
						Credentials: map[string]any{"model_mapping": map[string]any{"gemini-disabled-only": "gemini-3.8-flash-high"}}},
					{ID: 4, Platform: service.PlatformAntigravity,
						Credentials: map[string]any{"model_mapping": map[string]any{"gemini-unset-only": "gemini-3.8-flash-high"}}},
					{ID: 5, Platform: service.PlatformGemini,
						Credentials: map[string]any{"model_mapping": map[string]any{"gemini-native-only": "gemini-2.5-pro"}}},
					{
						ID:       2,
						Platform: service.PlatformAnthropic,
						Credentials: map[string]any{
							"model_mapping": map[string]any{
								"claude-opus-4-6": "claude-opus-4-6",
							},
						},
					},
				},
			},
		},
	)

	for _, target := range []string{"/v1/models", "/models?client_version=0.147.0"} {
		t.Run(target, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodGet, target, nil)
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
				Group: &service.Group{ID: groupID, Platform: service.PlatformGemini},
			})

			h.Models(c)

			require.Equal(t, http.StatusOK, rec.Code)

			var got gatewayModelsResponseForTest
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			ids := modelIDsForTest(got.Data)
			require.Contains(t, ids, "gemini-3.8-flash-high")
			require.Contains(t, ids, "gemini-synced-custom")
			require.Contains(t, ids, "gemini-3.8-flash-low")
			require.Contains(t, ids, "gemini-native-only")
			require.NotContains(t, ids, "gemini-disabled-only")
			require.NotContains(t, ids, "gemini-unset-only")
			require.NotContains(t, ids, "claude-sonnet-4-6")
			require.NotContains(t, ids, "claude-opus-4-6")
			for _, id := range ids {
				require.True(t, strings.HasPrefix(id, "gemini-"), "unexpected non-gemini model on gemini group: %s", id)
			}
			require.NotContains(t, ids, "gemini-2.0-flash")
		})
	}
}

// antigravity 账号未配置 model_mapping 时使用 DefaultAntigravityModelMapping：
// gemini 分组应列出其中的 gemini-* 条目，而不是回落到 geminicli 静态表；claude-* 仍不出现。
func TestGatewayModels_GeminiGroupUsesAntigravityDefaultMappingWhenUnset(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(23)
	h := newGatewayModelsHandlerForTest(
		&gatewayModelsAccountRepoStub{
			byGroup: map[int64][]service.Account{
				groupID: {
					{ID: 1, Platform: service.PlatformAntigravity, Extra: map[string]any{"mixed_scheduling": true}, Credentials: map[string]any{}},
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
	ids := modelIDsForTest(got.Data)
	require.Contains(t, ids, "gemini-3.8-flash-high")
	for _, id := range ids {
		require.True(t, strings.HasPrefix(id, "gemini-"), "unexpected non-gemini model on gemini group: %s", id)
	}
	require.NotContains(t, ids, "gemini-2.0-flash")
}
