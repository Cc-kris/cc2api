//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type compositeHTTPGroups struct {
	service.GroupRepository
	calls    int
	platform string
}

func (r *compositeHTTPGroups) GetByIDLite(_ context.Context, id int64) (*service.Group, error) {
	r.calls++
	if id == 404 {
		return nil, service.ErrGroupNotFound
	}
	return &service.Group{ID: id, Platform: r.platform}, nil
}

type compositeHTTPStore struct {
	routes map[int64]service.CompositeModelRoute
	next   int64
	calls  int
}

func (s *compositeHTTPStore) ListByGroup(_ context.Context, g int64, disabled bool) ([]service.CompositeModelRoute, error) {
	s.calls++
	out := []service.CompositeModelRoute{}
	for _, r := range s.routes {
		if r.GroupID == g && (disabled || r.Enabled) {
			out = append(out, r)
		}
	}
	return out, nil
}
func (s *compositeHTTPStore) Create(_ context.Context, r *service.CompositeModelRoute) error {
	s.calls++
	for _, v := range s.routes {
		if v.GroupID == r.GroupID && v.PublicModel == r.PublicModel && v.Endpoint == r.Endpoint && v.MatchType == r.MatchType {
			return service.ErrCompositeRouteExists
		}
	}
	s.next++
	r.ID = s.next
	s.routes[r.ID] = *r
	return nil
}
func (s *compositeHTTPStore) Update(_ context.Context, r *service.CompositeModelRoute) error {
	s.calls++
	v, ok := s.routes[r.ID]
	if !ok || v.GroupID != r.GroupID {
		return service.ErrCompositeRouteNotFound
	}
	for id, existing := range s.routes {
		if id != r.ID && existing.GroupID == r.GroupID && existing.PublicModel == r.PublicModel && existing.Endpoint == r.Endpoint && existing.MatchType == r.MatchType {
			return service.ErrCompositeRouteExists
		}
	}
	s.routes[r.ID] = *r
	return nil
}
func (s *compositeHTTPStore) Delete(_ context.Context, g, id int64) error {
	s.calls++
	v, ok := s.routes[id]
	if !ok || v.GroupID != g {
		return service.ErrCompositeRouteNotFound
	}
	delete(s.routes, id)
	return nil
}
func compositeHTTPRouter(restricted bool) (*gin.Engine, *compositeHTTPGroups, *compositeHTTPStore) {
	return compositeHTTPRouterWithAccounts(restricted, nil)
}

func compositeHTTPRouterWithAccounts(restricted bool, accounts service.AccountRepository) (*gin.Engine, *compositeHTTPGroups, *compositeHTTPStore) {
	gin.SetMode(gin.TestMode)
	groups := &compositeHTTPGroups{platform: service.PlatformComposite}
	store := &compositeHTTPStore{routes: map[int64]service.CompositeModelRoute{}}
	svc := service.NewCompositeRouteService(store, groups, accounts, service.NewCompositeRouteResolver(store))
	h := ProvideGroupHandler(nil, nil, nil, svc)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{Policy: adminaccess.Policy{FullAccess: !restricted, GlobalPermissions: []string{"groups.models.read", "groups.models.write"}}}))
		c.Next()
	})
	r.GET("/groups/:id/composite-routes", h.ListCompositeRoutes)
	r.POST("/groups/:id/composite-routes", h.CreateCompositeRoute)
	r.POST("/groups/:id/composite-routes/preview", h.PreviewCompositeRoute)
	r.PUT("/groups/:id/composite-routes/:route_id", h.UpdateCompositeRoute)
	r.DELETE("/groups/:id/composite-routes/:route_id", h.DeleteCompositeRoute)
	return r, groups, store
}
func compositeHTTPRequest(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}
func TestCompositeRoutesHTTPCRUDPreview(t *testing.T) {
	r, groups, store := compositeHTTPRouter(false)
	w := compositeHTTPRequest(r, http.MethodPost, "/groups/1/composite-routes", `{"public_model":"company-model","target_platform":"antigravity","upstream_model":"gemini-4-argon-high"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	route := store.routes[1]
	require.Equal(t, int64(1), route.GroupID)
	require.Equal(t, 100, route.Priority)
	require.True(t, route.Enabled)
	require.Equal(t, "exact", route.MatchType)
	require.Equal(t, "any", route.Endpoint)
	w = compositeHTTPRequest(r, http.MethodPost, "/groups/1/composite-routes/preview", `{"model":"company-model","endpoint":"gemini"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	var envelope struct {
		Data compositePreviewResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.Equal(t, "route", envelope.Data.Source)
	require.Equal(t, "antigravity", *envelope.Data.TargetPlatform)
	require.Equal(t, "gemini-4-argon-high", *envelope.Data.UpstreamModel)
	require.NotNil(t, envelope.Data.Rule)
	require.Equal(t, int64(1), envelope.Data.Rule.ID)
	w = compositeHTTPRequest(r, http.MethodPost, "/groups/1/composite-routes", `{"public_model":"company-model","target_platform":"openai"}`)
	require.Equal(t, 400, w.Code, w.Body.String())
	w = compositeHTTPRequest(r, http.MethodPut, "/groups/2/composite-routes/1", `{"public_model":"alias","target_platform":"openai"}`)
	require.Equal(t, 404, w.Code, w.Body.String())
	require.Equal(t, route, store.routes[1])
	w = compositeHTTPRequest(r, http.MethodDelete, "/groups/2/composite-routes/1", "")
	require.Equal(t, 404, w.Code)
	w = compositeHTTPRequest(r, http.MethodPut, "/groups/1/composite-routes/1", `{"public_model":"company-model","target_platform":"openai","enabled":false,"priority":0}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.False(t, store.routes[1].Enabled)
	require.Zero(t, store.routes[1].Priority)
	w = compositeHTTPRequest(r, http.MethodGet, "/groups/1/composite-routes", "")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"enabled":false`)
	w = compositeHTTPRequest(r, http.MethodPut, "/groups/1/composite-routes/1", `{"enabled":true}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	const preview = `{"model":"company-model","endpoint":"gemini"}`
	w = compositeHTTPRequest(r, http.MethodPost, "/groups/1/composite-routes/preview", preview)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.True(t, gjson.GetBytes(w.Body.Bytes(), "data.matched").Bool())
	w = compositeHTTPRequest(r, http.MethodDelete, "/groups/1/composite-routes/1", "")
	require.Equal(t, 200, w.Code)
	require.Empty(t, store.routes)
	w = compositeHTTPRequest(r, http.MethodGet, "/groups/1/composite-routes", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `[]`, gjson.GetBytes(w.Body.Bytes(), "data").Raw)
	w = compositeHTTPRequest(r, http.MethodPost, "/groups/1/composite-routes/preview", preview)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"matched":false,"rule":null,"target_platform":null,"upstream_model":null,"source":"none"}`, mustCompositeDataJSON(t, w))
	for _, body := range []string{`{}`, `{"public_model":"alias","target_platform":"composite"}`, `{"public_model":"alias","target_platform":"openai","endpoint":"typo"}`} {
		calls := store.calls
		w = compositeHTTPRequest(r, http.MethodPost, "/groups/1/composite-routes", body)
		require.Equal(t, 400, w.Code, w.Body.String())
		require.Equal(t, calls, store.calls)
	}
	calls := store.calls
	w = compositeHTTPRequest(r, http.MethodGet, "/groups/404/composite-routes", "")
	require.Equal(t, 404, w.Code)
	require.Equal(t, calls, store.calls)
	groups.platform = service.PlatformOpenAI
	w = compositeHTTPRequest(r, http.MethodGet, "/groups/1/composite-routes", "")
	require.Equal(t, 409, w.Code)
	require.Equal(t, calls, store.calls)
}
func compositeHTTPData(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	return envelope.Data
}

func TestCompositeRoutesHTTPPartialUpdateAndResponseContract(t *testing.T) {
	r, _, store := compositeHTTPRouter(false)
	w := compositeHTTPRequest(r, "POST", "/groups/1/composite-routes", `{"public_model":" alias ","target_platform":"openai","upstream_model":" model ","endpoint":"responses","notes":" 备注 "}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"id":1,"public_model":"alias","match_type":"exact","target_platform":"openai","upstream_model":"model","endpoint":"responses","priority":100,"enabled":true,"notes":"备注"}`, mustCompositeDataJSON(t, w))
	before := store.routes[1]
	w = compositeHTTPRequest(r, "PUT", "/groups/1/composite-routes/1", `{}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, before, store.routes[1])
	w = compositeHTTPRequest(r, "PUT", "/groups/1/composite-routes/1", `{"enabled":false,"priority":0}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	before.Enabled, before.Priority = false, 0
	require.Equal(t, before, store.routes[1])
	w = compositeHTTPRequest(r, "POST", "/groups/1/composite-routes", `{"public_model":"alias","target_platform":"anthropic","endpoint":"responses"}`)
	require.Equal(t, 400, w.Code, w.Body.String(), "disabled routes still reserve the unique key")
	w = compositeHTTPRequest(r, "POST", "/groups/1/composite-routes", `{"public_model":"other","target_platform":"openai","endpoint":"responses"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	w = compositeHTTPRequest(r, "PUT", "/groups/1/composite-routes/2", `{"public_model":"alias"}`)
	require.Equal(t, 400, w.Code, w.Body.String())
	require.Equal(t, "other", store.routes[2].PublicModel)
	w = compositeHTTPRequest(r, "DELETE", "/groups/1/composite-routes/1", "")
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"id":1,"deleted":true}`, mustCompositeDataJSON(t, w))
	for _, method := range []string{"DELETE", "PUT"} {
		w = compositeHTTPRequest(r, method, "/groups/1/composite-routes/1", `{}`)
		require.Equal(t, 404, w.Code, w.Body.String())
	}
}

func mustCompositeDataJSON(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	data, err := json.Marshal(compositeHTTPData(t, w))
	require.NoError(t, err)
	return string(data)
}

func TestCompositeRoutesHTTPStrictValidation(t *testing.T) {
	r, _, store := compositeHTTPRouter(false)
	w := compositeHTTPRequest(r, "POST", "/groups/1/composite-routes", `{"public_model":"alias","target_platform":"openai"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	valid := `"public_model":"new-alias","target_platform":"openai"`
	for _, name := range compositeRouteFieldNames {
		for _, method := range []string{"POST", "PUT"} {
			t.Run(method+"/null/"+name, func(t *testing.T) {
				path := "/groups/1/composite-routes"
				if method == "PUT" {
					path += "/1"
				}
				before := store.routes[1]
				w := compositeHTTPRequest(r, method, path, `{"`+name+`":null}`)
				require.Equal(t, 400, w.Code, w.Body.String())
				require.Equal(t, before, store.routes[1])
			})
		}
	}
	for _, body := range []string{
		`null`, `[]`, `{} {}`, `{` + valid + `,"id":9}`, `{` + valid + `,"group_id":9}`,
		`{` + valid + `,"Enabled":false}`, `{` + valid + `,"priority":1.5}`, `{` + valid + `,"priority":2147483648}`,
		`{` + valid + `,"priority":-2147483649}`, `{` + valid + `,"enabled":"false"}`,
		`{"public_model":"` + strings.Repeat("字", 201) + `","target_platform":"openai"}`,
		`{` + valid + `,"upstream_model":"` + strings.Repeat("字", 201) + `"}`,
		`{` + valid + `,"notes":"` + strings.Repeat("字", 2001) + `"}`,
	} {
		for _, method := range []string{"POST", "PUT"} {
			path := "/groups/1/composite-routes"
			if method == "PUT" {
				path += "/1"
			}
			before := store.routes[1]
			w := compositeHTTPRequest(r, method, path, body)
			require.Equal(t, 400, w.Code, w.Body.String())
			require.Equal(t, before, store.routes[1])
		}
	}
	w = compositeHTTPRequest(r, "PUT", "/groups/1/composite-routes/1", `{"public_model":" `+strings.Repeat("字", 200)+` ","upstream_model":"`+strings.Repeat("模", 200)+`","notes":" `+strings.Repeat("注", 2000)+` ","priority":-2147483648}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, strings.Repeat("注", 2000), store.routes[1].Notes)
	w = compositeHTTPRequest(r, "PUT", "/groups/1/composite-routes/1", `{"priority":2147483647}`)
	require.Equal(t, 200, w.Code, w.Body.String())
}

func TestCompositeRoutesHTTPPreviewContract(t *testing.T) {
	r, _, store := compositeHTTPRouter(false)
	for _, body := range []string{`{}`, `{"model":null}`, `{"model":"x","endpoint":null}`, `{"model":"x","unknown":1}`, `{"model":"x","endpoint":"typo"}`, `{"model":"` + strings.Repeat("字", 201) + `"}`} {
		w := compositeHTTPRequest(r, "POST", "/groups/1/composite-routes/preview", body)
		require.Equal(t, 400, w.Code, w.Body.String())
	}
	w := compositeHTTPRequest(r, "POST", "/groups/1/composite-routes/preview", `{"model":"unknown-model"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"matched":false,"rule":null,"target_platform":null,"upstream_model":null,"source":"none"}`, mustCompositeDataJSON(t, w))
	w = compositeHTTPRequest(r, "POST", "/groups/1/composite-routes/preview", `{"model":" gpt-5.4 "}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"matched":true,"rule":null,"target_platform":"openai","upstream_model":"gpt-5.4","source":"detector"}`, mustCompositeDataJSON(t, w))
	store.routes[1] = service.CompositeModelRoute{ID: 1, GroupID: 1, PublicModel: "alias", MatchType: "exact", TargetPlatform: "openai", Endpoint: "any", Enabled: true}
	store.routes[2] = store.routes[1]
	second := store.routes[2]
	second.ID, second.TargetPlatform = 2, "anthropic"
	store.routes[2] = second
	w = compositeHTTPRequest(r, "POST", "/groups/1/composite-routes/preview", `{"model":"alias"}`)
	require.Equal(t, 400, w.Code, w.Body.String(), "legacy contradictory rows must not choose a winner")
	require.Len(t, store.routes, 2, "preview must not mutate storage")
	second.Enabled = false
	store.routes[2] = second
	w = compositeHTTPRequest(r, "POST", "/groups/1/composite-routes/preview", `{"model":"alias"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	data := compositeHTTPData(t, w)
	require.Len(t, data, 5)
	require.Equal(t, "route", data["source"])
	rule := data["rule"].(map[string]any)
	require.Len(t, rule, 9)
	require.NotContains(t, rule, "group_id")
}

type compositeHTTPAccounts struct {
	service.AccountRepository
	owners []service.Account
}

func (a *compositeHTTPAccounts) ListByGroup(context.Context, int64) ([]service.Account, error) {
	return a.owners, nil
}

func TestCompositeRoutesHTTPPreviewOwnershipAC88(t *testing.T) {
	accounts := &compositeHTTPAccounts{}
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformKimi} {
		accounts.owners = append(accounts.owners, service.Account{Platform: platform, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"model_mapping": map[string]any{"company-model": "mapped", "gpt-5.4": "mapped"}}})
	}
	r, _, _ := compositeHTTPRouterWithAccounts(false, accounts)
	const path = "/groups/1/composite-routes/preview"
	w := compositeHTTPRequest(r, "POST", path, `{"model":"company-model"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"matched":false,"source":"ambiguity","ambiguous":true,"candidate_platforms":["kimi","openai"],"rule":null,"target_platform":null,"upstream_model":null}`, mustCompositeDataJSON(t, w))
	w = compositeHTTPRequest(r, "POST", path, `{"model":"gpt-5.4"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"matched":true,"source":"detector","rule":null,"target_platform":"openai","upstream_model":"gpt-5.4"}`, mustCompositeDataJSON(t, w))
	accounts.owners[0].Type = service.AccountTypeOAuth
	w = compositeHTTPRequest(r, "POST", path, `{"model":"gpt-5.4"}`)
	require.Equal(t, 400, w.Code, w.Body.String())
	var failure struct{ Message, Reason string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &failure))
	require.Equal(t, "INVALID_COMPOSITE_ROUTE", failure.Reason)
	require.Equal(t, `Model "gpt-5.4" is mapped on multiple provider platforms; configure an explicit composite route`, failure.Message)
	accounts.owners = accounts.owners[1:]
	w = compositeHTTPRequest(r, "POST", path, `{"model":"gpt-5.4"}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"matched":true,"source":"account_model","rule":null,"target_platform":"kimi","upstream_model":"gpt-5.4"}`, mustCompositeDataJSON(t, w))
}

func TestCompositeRoutesHTTPRestrictedKeysStopBeforeLookup(t *testing.T) {
	r, groups, store := compositeHTTPRouter(true)
	for _, tc := range []struct{ method, path string }{{"GET", "/groups/1/composite-routes"}, {"POST", "/groups/1/composite-routes"}, {"POST", "/groups/1/composite-routes/preview"}, {"PUT", "/groups/1/composite-routes/1"}, {"DELETE", "/groups/1/composite-routes/1"}} {
		w := compositeHTTPRequest(r, tc.method, tc.path, `{invalid`)
		require.Equal(t, 403, w.Code, tc.method+tc.path)
	}
	require.Zero(t, groups.calls)
	require.Zero(t, store.calls)
}
