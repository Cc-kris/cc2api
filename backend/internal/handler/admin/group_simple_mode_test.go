//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type simpleGroupAdminStub struct {
	visibleGroups []service.Group
	stubAdminService
	created          *service.CreateGroupInput
	updated          *service.UpdateGroupInput
	deleteErr        error
	deleteEmptyCalls int
	emptyID          int64
	cascadeID        int64
}

func (s *simpleGroupAdminStub) GetAllGroupsByPlatform(_ context.Context, platform string) ([]service.Group, error) {
	var out []service.Group
	for _, g := range s.groups {
		if g.Platform == platform && g.Status == service.StatusActive {
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *simpleGroupAdminStub) ListGroups(_ context.Context, _, _ int, _, _, _ string, _ *bool, _, _ string) ([]service.Group, int64, error) {
	return s.groups, int64(len(s.groups)), nil
}

func (s *simpleGroupAdminStub) ListBasicGroups(_ context.Context, _, _ int, platform, _, _ string) ([]service.Group, int64, error) {
	var out []service.Group
	for _, g := range s.groups {
		if g.Platform != service.PlatformComposite && (platform == "" || platform == g.Platform) {
			out = append(out, g)
		}
	}
	return out, int64(len(out)), nil
}

func (s *simpleGroupAdminStub) ListGroupCandidates(_ context.Context, platform string, subscriptionOnly bool) ([]service.Group, error) {
	var out []service.Group
	for _, g := range s.groups {
		if g.Platform == service.PlatformComposite || g.Status != service.StatusActive || (platform != "" && platform != g.Platform) {
			continue
		}
		if subscriptionOnly && !g.IsSubscriptionType() {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

func (s *simpleGroupAdminStub) ScopedAdminUpdateGroupModels(_ context.Context, id int64, cfg service.GroupModelsListConfig) (*service.Group, error) {
	g, err := s.GetGroup(context.Background(), id)
	if err != nil {
		return nil, err
	}
	g.ModelsListConfig = cfg
	s.updated = &service.UpdateGroupInput{ModelsListConfig: &cfg}
	return g, nil
}

func (s *simpleGroupAdminStub) ScopedAdminListGroupModels(_ context.Context, _ pagination.PaginationParams, all bool, platform, _, _ string) ([]service.Group, int64, error) {
	groups := append([]service.Group(nil), s.groups...)
	if s.visibleGroups != nil {
		groups = append([]service.Group(nil), s.visibleGroups...)
	}
	out := make([]service.Group, 0, len(groups))
	for _, g := range groups {
		if platform != "" && g.Platform != platform {
			continue
		}
		if all && g.Status != service.StatusActive {
			continue
		}
		out = append(out, g)
	}
	return out, int64(len(out)), nil
}

func (s *simpleGroupAdminStub) GetAllGroups(_ context.Context) ([]service.Group, error) {
	var out []service.Group
	for _, g := range s.groups {
		if g.Status == service.StatusActive {
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *simpleGroupAdminStub) GetGroup(_ context.Context, id int64) (*service.Group, error) {
	for _, g := range append(append([]service.Group(nil), s.groups...), s.visibleGroups...) {
		if g.ID == id {
			return &g, nil
		}
	}
	return nil, service.ErrGroupNotFound
}

func (s *simpleGroupAdminStub) CreateGroup(_ context.Context, in *service.CreateGroupInput) (*service.Group, error) {
	s.created = in
	return &service.Group{ID: 9, Name: in.Name, Platform: in.Platform, SubscriptionType: in.SubscriptionType}, nil
}

func (s *simpleGroupAdminStub) UpdateGroup(_ context.Context, id int64, in *service.UpdateGroupInput) (*service.Group, error) {
	s.updated = in
	for i := range s.groups {
		if s.groups[i].ID != id {
			continue
		}
		applySimpleGroupUpdate(&s.groups[i], in)
		return &s.groups[i], nil
	}
	for i := range s.visibleGroups {
		if s.visibleGroups[i].ID != id {
			continue
		}
		applySimpleGroupUpdate(&s.visibleGroups[i], in)
		return &s.visibleGroups[i], nil
	}
	return nil, service.ErrGroupNotFound
}

func applySimpleGroupUpdate(group *service.Group, in *service.UpdateGroupInput) {
	if in.Name != "" {
		group.Name = in.Name
	}
	if in.Description != nil {
		group.Description = *in.Description
	}
	if in.Status != "" {
		group.Status = in.Status
	}
	if in.ModelPricing != nil {
		group.ModelPricing = in.ModelPricing
	}
}

func (s *simpleGroupAdminStub) DeleteGroupIfEmpty(_ context.Context, id int64) error {
	s.deleteEmptyCalls++
	s.emptyID = id
	return s.deleteErr
}

func (s *simpleGroupAdminStub) DeleteGroup(_ context.Context, id int64) error {
	s.cascadeID = id
	return nil
}

func sortedRawMessageKeys(values map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func simpleModeRequest(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	return rec
}

func TestAdminGroupCreateStandardModePreservesAdvancedFields(t *testing.T) {
	stubAdmin := &grokMediaGroupRepoStub{}
	svc := service.NewAdminService(nil, stubAdmin, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := NewGroupHandler(svc, nil, nil)
	r := gin.New()
	r.POST("/groups", h.Create)
	rec := simpleModeRequest(r, http.MethodPost, "/groups", `{"name":"standard-advanced","platform":"openai","rate_multiplier":1.7,"peak_rate_enabled":true,"peak_start":"18:00","peak_end":"22:00","peak_rate_multiplier":2.25,"subscription_type":"subscription"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, stubAdmin.created)
	require.Equal(t, 1.7, stubAdmin.created.RateMultiplier)
	require.True(t, stubAdmin.created.PeakRateEnabled)
	require.Equal(t, 2.25, stubAdmin.created.PeakRateMultiplier)
	require.Equal(t, service.SubscriptionTypeSubscription, stubAdmin.created.SubscriptionType)

	rec = simpleModeRequest(r, http.MethodPost, "/groups", `{"name":"standard-composite","platform":"composite","rate_multiplier":1.35,"peak_rate_enabled":true,"peak_start":"19:00","peak_end":"23:00","peak_rate_multiplier":1.8,"subscription_type":"subscription"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, stubAdmin.created)
	require.Equal(t, service.PlatformComposite, stubAdmin.created.Platform)
	require.Equal(t, 1.35, stubAdmin.created.RateMultiplier)
	require.True(t, stubAdmin.created.PeakRateEnabled)
	require.Equal(t, "19:00", stubAdmin.created.PeakStart)
	require.Equal(t, "23:00", stubAdmin.created.PeakEnd)
	require.Equal(t, 1.8, stubAdmin.created.PeakRateMultiplier)
	require.Equal(t, service.SubscriptionTypeSubscription, stubAdmin.created.SubscriptionType)
}

func TestSimpleModeGroupProjectionAndSubscriptionCandidates(t *testing.T) {
	stub := &simpleGroupAdminStub{}
	stub.groups = []service.Group{
		{ID: 1, Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription},
		{ID: 2, Platform: service.PlatformAnthropic, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription},
		{ID: 3, Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard},
		{ID: 4, Platform: service.PlatformComposite, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeSubscription},
		{ID: 5, Platform: service.PlatformOpenAI, Status: service.StatusDisabled, SubscriptionType: service.SubscriptionTypeSubscription},
	}
	for _, mode := range []string{config.RunModeStandard, config.RunModeSimple, config.RunModeStandard} {
		h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, &config.Config{RunMode: mode})
		r := gin.New()
		r.GET("/groups/all", h.GetAll)
		r.GET("/groups", h.List)
		r.GET("/groups/:id", h.GetByID)
		unfiltered := []int{1, 2, 3, 4}
		if mode == config.RunModeSimple {
			unfiltered = []int{1, 2, 3}
		}
		composite := []int{4}
		if mode == config.RunModeSimple {
			composite = []int{}
		}
		queries := []struct {
			query string
			want  []int
		}{
			{"", unfiltered},
			{"?platform=openai", []int{1, 3}},
			{"?platform=composite", composite},
			{"?subscription_type=subscription", []int{1, 2}},
			{"?platform=openai&subscription_type=subscription", []int{1}},
			{"?platform=composite&subscription_type=subscription", []int{}},
		}
		for _, tc := range queries {
			rec := simpleModeRequest(r, http.MethodGet, "/groups/all"+tc.query, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var payload struct{ Data []map[string]any }
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
			ids := make([]int, 0, len(payload.Data))
			for _, row := range payload.Data {
				ids = append(ids, int(row["id"].(float64)))
				if mode == config.RunModeSimple {
					require.Len(t, row, 8)
					require.NotContains(t, row, "subscription_type")
					require.NotContains(t, row, "rate_multiplier")
				} else {
					require.Contains(t, row, "subscription_type")
					require.Contains(t, row, "rate_multiplier")
				}
			}
			require.Equal(t, tc.want, ids, "%s %s", mode, tc.query)
		}
		rec := simpleModeRequest(r, http.MethodGet, "/groups", "")
		var page struct{ Data struct{ Total int } }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		if mode == config.RunModeSimple {
			require.Equal(t, len(stub.groups)-1, page.Data.Total)
		} else {
			require.Equal(t, len(stub.groups), page.Data.Total)
		}
		rec = simpleModeRequest(r, http.MethodGet, "/groups/4", "")
		if mode == config.RunModeSimple {
			require.Equal(t, http.StatusNotFound, rec.Code)
		} else {
			require.Equal(t, http.StatusOK, rec.Code)
		}
	}
	require.False(t, isSubscriptionGroupCandidate(&service.Group{Status: service.StatusDisabled, SubscriptionType: service.SubscriptionTypeSubscription}))
}

func TestSimpleModeGroupMutations(t *testing.T) {
	stub := &simpleGroupAdminStub{deleteErr: service.ErrGroupNotEmpty}
	stub.groups = []service.Group{{ID: 1, Platform: service.PlatformOpenAI, SubscriptionType: service.SubscriptionTypeSubscription}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, cfg)
	r := gin.New()
	r.POST("/groups", h.Create)
	r.PUT("/groups/:id", h.Update)
	r.DELETE("/groups/:id", h.Delete)

	rec := simpleModeRequest(r, http.MethodPost, "/groups", `{"name":"basic","platform":"openai","rate_multiplier":9,"peak_rate_enabled":true,"rpm_limit":600,"subscription_type":"subscription","video_model_prices":"ignored"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, &service.CreateGroupInput{Name: "basic", Platform: service.PlatformOpenAI, RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard}, stub.created)
	require.NotContains(t, rec.Body.String(), `"subscription_type"`)
	rec = simpleModeRequest(r, http.MethodPost, "/groups", `{"name":"wide","platform":"openai","model_allowlist":{"models":["secret"]},"peak_rate_enabled":true,"rpm_limit":600,"copy_accounts_from_group_ids":[99]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, &service.CreateGroupInput{Name: "wide", Platform: service.PlatformOpenAI, RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard}, stub.created)
	require.NotContains(t, rec.Body.String(), `"model_allowlist"`)
	require.NotContains(t, rec.Body.String(), `"peak_rate_enabled"`)
	require.NotContains(t, rec.Body.String(), `"subscription_type"`)
	var createResponse struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &createResponse))
	require.Equal(t, []string{"created_at", "description", "id", "name", "platform", "sort_order", "status", "updated_at"}, sortedRawMessageKeys(createResponse.Data))
	rec = simpleModeRequest(r, http.MethodPost, "/groups", `{"name":"composite","platform":"composite"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "wide", stub.created.Name)
	rec = simpleModeRequest(r, http.MethodPut, "/groups/1", `{"name":"renamed","description":"new"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	description := "new"
	require.Equal(t, &service.UpdateGroupInput{Name: "renamed", Description: &description}, stub.updated)

	rec = simpleModeRequest(r, http.MethodDelete, "/groups/1", "")
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "GROUP_NOT_EMPTY")
	require.EqualValues(t, 1, stub.emptyID)
	require.EqualValues(t, 1, stub.deleteEmptyCalls)
	require.Zero(t, stub.cascadeID)
	stub.deleteErr = nil
	require.Equal(t, http.StatusOK, simpleModeRequest(r, http.MethodDelete, "/groups/1", "").Code)
	cfg.RunMode = config.RunModeStandard
	require.Equal(t, http.StatusOK, simpleModeRequest(r, http.MethodDelete, "/groups/1", "").Code)
	require.EqualValues(t, 1, stub.cascadeID)
	require.EqualValues(t, 2, stub.deleteEmptyCalls)
}

func TestSimpleModeGroupUpdateRejectsAdvancedFieldsAndSupportsStatus(t *testing.T) {
	stub := &simpleGroupAdminStub{stubAdminService: stubAdminService{groups: []service.Group{{ID: 1, Name: "basic", Platform: service.PlatformOpenAI, Status: service.StatusActive}}}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, cfg)
	r := gin.New()
	r.PUT("/groups/:id", h.Update)
	r.GET("/groups/:id", h.GetByID)

	const pricingUpdate = `{"name":"priced","model_pricing":{"gpt-4":{"input":"0.1"}}}`
	advancedBodies := []string{
		pricingUpdate,
		`{"rate_multiplier":1.5}`,
		`{"peak_rate_enabled":true}`,
		`{"peak_rate_multiplier":2}`,
		`{"rpm_limit":60}`,
		`{"image_price_1k":1}`,
		`{"search_price_per_1k":2}`,
		`{"subscription_type":"subscription"}`,
		`{"model_allowlist":{}}`,
	}
	for _, body := range advancedBodies {
		rec := simpleModeRequest(r, http.MethodPut, "/groups/1", body)
		require.Equal(t, http.StatusForbidden, rec.Code, body+": "+rec.Body.String())
		require.Nil(t, stub.updated, body)
	}

	rec := simpleModeRequest(r, http.MethodPut, "/groups/1", `{"name":"renamed","description":"basic edit"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "renamed", stub.groups[0].Name)
	require.Equal(t, "basic edit", stub.groups[0].Description)

	rec = simpleModeRequest(r, http.MethodPut, "/groups/1", `{"status":"inactive"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var updateResponse struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updateResponse))
	require.Equal(t, "inactive", updateResponse.Data.Status)
	rec = simpleModeRequest(r, http.MethodGet, "/groups/1", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var readResponse struct {
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &readResponse))
	require.Equal(t, "inactive", readResponse.Data.Status)

	previousUpdate := stub.updated
	rec = simpleModeRequest(r, http.MethodPut, "/groups/1", `{"status":"disabled"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Same(t, previousUpdate, stub.updated)
	require.Equal(t, "inactive", stub.groups[0].Status)

	standardStub := &simpleGroupAdminStub{stubAdminService: stubAdminService{groups: []service.Group{{ID: 1, Name: "basic", Platform: service.PlatformOpenAI, Status: service.StatusActive}}}}
	standardHandler := ProvideGroupHandlerWithConfig(standardStub, nil, nil, nil, &config.Config{RunMode: config.RunModeStandard})
	standardRouter := gin.New()
	standardRouter.PUT("/groups/:id", standardHandler.Update)
	rec = simpleModeRequest(standardRouter, http.MethodPut, "/groups/1", pricingUpdate)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "0.1", standardStub.updated.ModelPricing["gpt-4"].Input)
	require.Equal(t, "priced", standardStub.groups[0].Name)
}

func TestSimpleModeRejectsAdvancedGroupEndpointsBeforeParsing(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	h := ProvideGroupHandlerWithConfig(nil, nil, nil, nil, cfg)
	for _, endpoint := range []gin.HandlerFunc{
		h.ListCompositeRoutes, h.CreateCompositeRoute, h.PreviewCompositeRoute, h.UpdateCompositeRoute, h.DeleteCompositeRoute,
		h.GetGroupRateMultipliers, h.BatchSetGroupRateMultipliers, h.ClearGroupRateMultipliers,
		h.BatchSetGroupRPMOverrides, h.ClearGroupRPMOverrides, h.GetModelsListCandidates,
		h.GetUsageSummary, h.GetCapacitySummary, h.GetStats, h.GetGroupAPIKeys, h.Duplicate, h.UpdateSortOrder,
	} {
		r := gin.New()
		r.PUT("/groups/:id", endpoint)
		require.Equal(t, http.StatusForbidden, simpleModeRequest(r, http.MethodPut, "/groups/not-an-id", "{").Code)
	}
	cfg.RunMode = config.RunModeStandard
	r := gin.New()
	r.GET("/groups/:id/stats", h.GetStats)
	require.Equal(t, http.StatusOK, simpleModeRequest(r, http.MethodGet, "/groups/1/stats", "").Code)
}

func TestScopedAdminGroupModelsAllowsReadAndWriteForBasicGroup(t *testing.T) {
	stub := &simpleGroupAdminStub{visibleGroups: []service.Group{{ID: 7, Name: "scoped", Platform: service.PlatformOpenAI, Status: service.StatusActive}}}
	h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, &config.Config{RunMode: config.RunModeStandard})
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{
			Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"groups.models.read", "groups.models.write"}, GroupIDs: []int64{7}}}},
		}))
		c.Next()
	})
	r.Use(h.ScopedAdminKeyGroupModels)
	r.GET("/api/v1/admin/groups/:id", h.GetByID)
	r.PUT("/api/v1/admin/groups/:id", h.Update)
	rec := simpleModeRequest(r, http.MethodGet, "/api/v1/admin/groups/7", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "models_list_config")
	rec = simpleModeRequest(r, http.MethodPut, "/api/v1/admin/groups/7", `{"models_list_config":{"enabled":true,"models":["gpt-5.4"]}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"models_list_config":{"enabled":true,"models":["gpt-5.4"]}`)
	require.NotNil(t, stub.updated)
}

func TestScopedAdminGroupModelsHidesCompositeInSimpleModeWithoutWrite(t *testing.T) {
	stub := &simpleGroupAdminStub{groups: []service.Group{{ID: 8, Name: "composite", Platform: service.PlatformComposite, Status: service.StatusActive}}}
	h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple})
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{
			Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"groups.models.read", "groups.models.write"}, GroupIDs: []int64{8}}}},
		}))
		c.Next()
	})
	r.Use(h.ScopedAdminKeyGroupModels)
	r.GET("/api/v1/admin/groups/:id", h.GetByID)
	r.PUT("/api/v1/admin/groups/:id", h.Update)
	rec := simpleModeRequest(r, http.MethodGet, "/api/v1/admin/groups/8", "")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	rec = simpleModeRequest(r, http.MethodPut, "/api/v1/admin/groups/8", `{"models_list_config":{"enabled":true,"models":["x"]}}`)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Nil(t, stub.updated)
}

func TestSimpleModeRestrictedGroupReadKeepsNarrowProjection(t *testing.T) {
	stub := &simpleGroupAdminStub{visibleGroups: []service.Group{{ID: 7, Name: "scoped", Platform: service.PlatformOpenAI, Status: service.StatusActive, Description: "hidden description", SortOrder: 4}}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	h := ProvideGroupHandlerWithConfig(stub, nil, nil, nil, cfg)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{
			Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"groups.list.read"}, GroupIDs: []int64{7}}}},
		}))
		c.Next()
	})
	r.Use(h.ScopedAdminKeyGroupModels)
	r.GET("/api/v1/admin/groups", h.List)
	r.GET("/api/v1/admin/groups/all", h.GetAll)
	r.GET("/api/v1/admin/groups/:id", h.GetByID)
	for _, path := range []string{"/api/v1/admin/groups", "/api/v1/admin/groups/all"} {
		rec := simpleModeRequest(r, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "description")
		require.NotContains(t, rec.Body.String(), "created_at")
		require.NotContains(t, rec.Body.String(), "models_list_config")
	}
	rec := simpleModeRequest(r, http.MethodGet, "/api/v1/admin/groups/7", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "description")
	require.NotContains(t, rec.Body.String(), "created_at")
	require.NotContains(t, rec.Body.String(), "models_list_config")
}

func TestSimpleModeDefaultSubscriptionsSaveEchoAndModeSwitch(t *testing.T) {
	stub := &simpleGroupAdminStub{}
	stub.groups = []service.Group{{ID: 11, Platform: service.PlatformOpenAI, Status: service.StatusDisabled, SubscriptionType: service.SubscriptionTypeSubscription}}
	repo := &settingHandlerRepoStub{values: map[string]string{}}
	cfg := &config.Config{RunMode: config.RunModeSimple, Default: config.DefaultConfig{UserConcurrency: 5}}
	svc := service.NewSettingService(repo, cfg)
	svc.SetDefaultSubscriptionGroupReader(simpleSubscriptionGroupReader{stub})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	r := gin.New()
	r.PUT("/settings", h.UpdateSettings)
	r.GET("/settings", h.GetSettings)
	const saved = `[{"group_id":11,"validity_days":30}]`
	rec := simpleModeRequest(r, http.MethodPut, "/settings", `{"default_subscriptions":`+saved+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, saved, repo.values[service.SettingKeyDefaultSubscriptions])
	require.Contains(t, rec.Body.String(), `"default_subscriptions":`+saved)
	for _, mode := range []string{config.RunModeStandard, config.RunModeSimple} {
		cfg.RunMode = mode
		rec = simpleModeRequest(r, http.MethodGet, "/settings", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), `"default_subscriptions":`+saved)
		require.JSONEq(t, saved, repo.values[service.SettingKeyDefaultSubscriptions])
	}
}

type simpleSubscriptionGroupReader struct{ stub *simpleGroupAdminStub }

func (r simpleSubscriptionGroupReader) GetByID(ctx context.Context, id int64) (*service.Group, error) {
	return r.stub.GetGroup(ctx, id)
}
