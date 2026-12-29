package routes

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	openai_compat "github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const compositeTestGroup int64 = 801

type compositeSettingRepo struct{}

func (*compositeSettingRepo) Get(context.Context, string) (*service.Setting, error) {
	return nil, nil
}
func (*compositeSettingRepo) GetValue(context.Context, string) (string, error) { return "false", nil }
func (*compositeSettingRepo) Set(context.Context, string, string) error        { return nil }
func (*compositeSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (*compositeSettingRepo) SetMultiple(context.Context, map[string]string) error { return nil }
func (*compositeSettingRepo) GetAll(context.Context) (map[string]string, error) {
	return map[string]string{}, nil
}
func (*compositeSettingRepo) Delete(context.Context, string) error { return nil }

type compositeRouteFixture struct {
	routes []service.CompositeModelRoute
	reads  int
	err    error
}

func (r *compositeRouteFixture) ListByGroup(_ context.Context, id int64, includeDisabled bool) ([]service.CompositeModelRoute, error) {
	r.reads++
	if r.err != nil {
		return nil, r.err
	}
	var out []service.CompositeModelRoute
	for _, row := range r.routes {
		if row.GroupID == id && (includeDisabled || row.Enabled) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (r *compositeRouteFixture) Create(context.Context, *service.CompositeModelRoute) error {
	return errors.New("fixture is read-only")
}

func (r *compositeRouteFixture) Update(context.Context, *service.CompositeModelRoute) error {
	return errors.New("fixture is read-only")
}

func (r *compositeRouteFixture) Delete(context.Context, int64, int64) error {
	return errors.New("fixture is read-only")
}

type compositeVideoUsageRepo struct{ service.UsageLogRepository }

func (*compositeVideoUsageRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) error {
	return nil
}
func (*compositeVideoUsageRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*service.GrokVideoTaskBinding, error) {
	return nil, service.ErrUsageLogNotFound
}
func (*compositeVideoUsageRepo) ObserveGrokVideoTaskCompletion(context.Context, int64, int64, *int64, string, int64, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

type compositePoolQuery struct {
	group    int64
	platform string
}

type compositeAccounts struct {
	ac150AccountRepo
	queries []compositePoolQuery
}

func (r *compositeAccounts) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]service.Account, error) {
	accounts, err := r.ListByGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	var out []service.Account
	for _, account := range accounts {
		if account.IsSchedulable() {
			out = append(out, account)
		}
	}
	return out, nil
}

func (r *compositeAccounts) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]service.Account, error) {
	r.queries = append(r.queries, compositePoolQuery{groupID, platform})
	accounts, _ := r.ListByGroup(ctx, groupID)
	var out []service.Account
	for _, account := range accounts {
		if account.Platform == platform && account.IsSchedulable() {
			out = append(out, account)
		}
	}
	return out, nil
}

func (r *compositeAccounts) ListSchedulableByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	r.queries = append(r.queries, compositePoolQuery{0, platform})
	return r.ac150AccountRepo.ListSchedulableByPlatform(ctx, platform)
}

func (r *compositeAccounts) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]service.Account, error) {
	var out []service.Account
	for _, platform := range platforms {
		r.queries = append(r.queries, compositePoolQuery{groupID, platform})
		accounts, _ := r.ListByGroup(ctx, groupID)
		for _, account := range accounts {
			if account.Platform == platform && account.IsSchedulable() {
				out = append(out, account)
			}
		}
	}
	return out, nil
}

type compositeBlockedUpstream struct {
	service.HTTPUpstream
	calls         atomic.Int32
	accountIDs    []int64
	outboundModel []string
	statusCode    int
	responseBody  string
	contentType   string
	byAccount     map[int64]compositeReply
	byPath        map[string]compositeReply
	onRequest     func(accountID int64, body []byte)
}

type compositeReply struct {
	status int
	body   string
}

func (u *compositeBlockedUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls.Add(1)
	u.accountIDs = append(u.accountIDs, accountID)
	if req != nil && req.Body != nil {
		body, _ := io.ReadAll(req.Body)
		if u.onRequest != nil {
			u.onRequest(accountID, body)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		model := gjson.GetBytes(body, "model").String()
		if strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/form-data") {
			if err := req.ParseMultipartForm(1 << 20); err != nil {
				return nil, err
			}
			defer func() { _ = req.MultipartForm.RemoveAll() }()
			model = req.PostForm.Get("model")
		}
		u.outboundModel = append(u.outboundModel, model)
	}
	statusCode, body := u.statusCode, u.responseBody
	if reply, ok := u.byAccount[accountID]; ok {
		statusCode, body = reply.status, reply.body
	}
	if req != nil && req.URL != nil {
		if reply, ok := u.byPath[req.URL.Path]; ok {
			statusCode, body = reply.status, reply.body
		}
	}
	if statusCode == 0 {
		statusCode = http.StatusBadGateway
	}
	contentType := u.contentType
	if contentType == "" {
		contentType = "application/json"
	}
	return &http.Response{
		StatusCode: statusCode,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (u *compositeBlockedUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

type compositeSlots struct {
	service.ConcurrencyCache
	selected              []int64
	businessLimited       []bool
	businessLimitedReason []any
}

func (s *compositeSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	s.selected = append(s.selected, id)
	return true, nil
}

func (*compositeSlots) ReleaseAccountSlot(context.Context, int64, string) error { return nil }
func (*compositeSlots) IncrementWaitCount(context.Context, int64, int) (bool, error) {
	return true, nil
}
func (*compositeSlots) DecrementWaitCount(context.Context, int64) error         { return nil }
func (*compositeSlots) GetUserConcurrency(context.Context, int64) (int, error)  { return 0, nil }
func (*compositeSlots) GetUserWaitingCount(context.Context, int64) (int, error) { return 0, nil }

func compositeRouteRouter(t *testing.T, platform string, routes *compositeRouteFixture, accounts *compositeAccounts) (*gin.Engine, *compositeBlockedUpstream, *compositeSlots) {
	t.Helper()
	return compositeRouteRouterWithImageGeneration(t, platform, routes, accounts, false, false)
}

func compositeRouteRouterWithImageGeneration(t *testing.T, platform string, routes *compositeRouteFixture, accounts *compositeAccounts, anyError, allowImageGeneration bool) (*gin.Engine, *compositeBlockedUpstream, *compositeSlots) {
	t.Helper()
	return compositeRouteRouterWithOptions(t, platform, routes, accounts, anyError, allowImageGeneration, nil)
}

func compositeRouteRouterWithOptions(t *testing.T, platform string, routes *compositeRouteFixture, accounts *compositeAccounts, anyError, allowImageGeneration bool, passthrough *service.ErrorPassthroughService) (*gin.Engine, *compositeBlockedUpstream, *compositeSlots) {
	t.Helper()
	group := &service.Group{ID: compositeTestGroup, Platform: platform, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1, AllowMessagesDispatch: true, FailoverOnAnyError: anyError, AllowImageGeneration: allowImageGeneration}
	return compositeRouteRouterWithAuth(t, routes, accounts, passthrough, nil, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
			ID: 1, UserID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 1, Status: service.StatusActive, Balance: 10},
		})
		c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1})
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
		c.Next()
	}))
}

func compositeRouteRouterWithUsageRepo(t *testing.T, platform string, routes *compositeRouteFixture, accounts *compositeAccounts, anyError, allowImageGeneration bool, passthrough *service.ErrorPassthroughService, usageRepo service.UsageLogRepository) (*gin.Engine, *compositeBlockedUpstream, *compositeSlots) {
	t.Helper()
	group := &service.Group{ID: compositeTestGroup, Platform: platform, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1, AllowMessagesDispatch: true, FailoverOnAnyError: anyError, AllowImageGeneration: allowImageGeneration}
	return compositeRouteRouterWithAuthAndUsageRepo(t, routes, accounts, passthrough, nil, usageRepo, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
			ID: 1, UserID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 1, Status: service.StatusActive, Balance: 10},
		})
		c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1})
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
		c.Next()
	}))
}

func compositeRouteRouterWithAuth(t *testing.T, routes *compositeRouteFixture, accounts *compositeAccounts, passthrough *service.ErrorPassthroughService, keyRepo service.APIKeyRepository, auth servermiddleware.APIKeyAuthMiddleware) (*gin.Engine, *compositeBlockedUpstream, *compositeSlots) {
	return compositeRouteRouterWithAuthAndUsageRepo(t, routes, accounts, passthrough, keyRepo, &compositeVideoUsageRepo{}, auth)
}

func compositeRouteRouterWithAuthAndUsageRepo(t *testing.T, routes *compositeRouteFixture, accounts *compositeAccounts, passthrough *service.ErrorPassthroughService, keyRepo service.APIKeyRepository, usageRepo service.UsageLogRepository, auth servermiddleware.APIKeyAuthMiddleware) (*gin.Engine, *compositeBlockedUpstream, *compositeSlots) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize, TextMaxBodySize: config.DefaultMaxRequestBodySize, FailoverOnAnyError: true, FailoverSameAccountRetries: 0}}
	if keyRepo != nil {
		cfg.APIKeyAuth = config.APIKeyAuthCacheConfig{L1Size: 100, L1TTLSeconds: 60}
	}
	cfg.Default.RateMultiplier = 1
	settings := service.NewSettingService(&compositeSettingRepo{}, cfg)
	billing := service.NewBillingService(cfg, nil)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	slots := &compositeSlots{}
	concurrency := service.NewConcurrencyService(slots)
	keys := service.NewAPIKeyService(keyRepo, nil, nil, nil, nil, nil, cfg)
	if auth == nil {
		auth = servermiddleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)
	}
	upstream := &compositeBlockedUpstream{}
	var resolver *service.CompositeRouteResolver
	if routes != nil {
		resolver = service.NewCompositeRouteResolver(routes)
	}
	gateway := service.ProvideGatewayService(
		accounts, nil, nil, nil, nil, nil, nil, nil, cfg, nil,
		concurrency, billing, nil, billingCache, nil, upstream, &service.DeferredService{}, nil, nil, nil,
		nil, settings, nil, nil, nil, nil, nil, nil, resolver,
	)
	openai := service.NewOpenAIGatewayService(
		accounts, usageRepo, nil, nil, nil, nil, nil, cfg, nil, concurrency,
		billing, nil, billingCache, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	openai.SetCompositeRouteResolver(resolver)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Next()
		slots.businessLimited = append(slots.businessLimited, service.HasOpsClientBusinessLimited(c))
		reason, _ := c.Get(service.OpsClientBusinessLimitedReasonKey)
		slots.businessLimitedReason = append(slots.businessLimitedReason, reason)
	})
	RegisterGatewayRoutes(router, &handler.Handlers{
		Gateway:       handler.ProvideGatewayHandler(gateway, nil, nil, nil, concurrency, billingCache, nil, keys, nil, passthrough, nil, nil, cfg, settings, nil, nil),
		OpenAIGateway: handler.NewOpenAIGatewayHandler(openai, concurrency, billingCache, keys, nil, passthrough, nil, cfg),
	}, auth, nil, nil, nil, settings, cfg)
	return router, upstream, slots
}

func compositeRouteRequest(router *gin.Engine, method, path, payload string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec
}

func compositeRouteMultipartImageEditRequest(t *testing.T, router *gin.Engine, models ...string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	require.NoError(t, form.WriteField("prompt", "edit image"))
	image, err := form.CreateFormFile("image", "fixture.png")
	require.NoError(t, err)
	_, err = image.Write([]byte("fixture image bytes"))
	require.NoError(t, err)
	for _, model := range models {
		require.NoError(t, form.WriteField("model", model))
	}
	require.NoError(t, form.Close())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	router.ServeHTTP(rec, req)
	return rec
}

func compositeRouteRow(id int64, model, match, platform, upstream string) service.CompositeModelRoute {
	return service.CompositeModelRoute{ID: id, GroupID: compositeTestGroup, PublicModel: model, MatchType: match,
		TargetPlatform: platform, UpstreamModel: upstream, Endpoint: service.CompositeRouteEndpointAny, Enabled: true}
}

func compositeRouteAccount(id, group int64, platform, kind, public, upstream string) service.Account {
	account := service.Account{ID: id, GroupIDs: []int64{group}, Platform: platform, Type: kind,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1}
	if kind == service.AccountTypeAPIKey {
		account.Credentials = map[string]any{"api_key": "sk-synthetic-invalid", "base_url": "https://api.example.test"}
		if platform == service.PlatformAnthropic {
			account.Credentials["api_key"] = "sk-ant-synthetic-invalid"
			account.Extra = map[string]any{"anthropic_passthrough": true}
		} else if platform == service.PlatformOpenAI {
			account.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}
		}
	}
	if public != "" {
		if account.Credentials == nil {
			account.Credentials = make(map[string]any)
		}
		account.Credentials["model_mapping"] = map[string]any{public: upstream}
	}
	return account
}

func TestCompositeTargetWithoutAccountsDoesNotFallbackAcrossPlatforms(t *testing.T) {
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(41, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", ""),
	}}}
	rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{
		compositeRouteRow(1, "opaque-model", service.CompositeRouteMatchExact, service.PlatformOpenAI, "upstream-model"),
	}}
	router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, rules, accounts)
	resp := compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"opaque-model","messages":[{"role":"user","content":"test"}]}`)
	require.Equal(t, http.StatusServiceUnavailable, resp.Code, resp.Body.String())
	require.Contains(t, resp.Body.String(), "Service temporarily unavailable", "the explicit OpenAI target must return its no-available-account error")
	require.Contains(t, accounts.queries, compositePoolQuery{compositeTestGroup, service.PlatformOpenAI}, "only the explicit target pool may be searched")
	require.NotContains(t, accounts.queries, compositePoolQuery{compositeTestGroup, service.PlatformAnthropic}, "non-target account must not be a candidate query")
	require.Empty(t, slots.selected, "no wrong-platform account may be selected")
	require.Zero(t, upstream.calls.Load(), "no wrong-platform upstream dispatch")

	// AC03: the configured pool exists but all OpenAI accounts are disabled.
	disabled := compositeRouteAccount(42, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", "")
	disabled.Schedulable = false
	accounts.accounts = append(accounts.accounts, disabled)
	accounts.queries = nil
	rules.routes[0].PublicModel = "gpt-5.4"
	resp = compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-5.4","messages":[{"role":"user","content":"test"}]}`)
	require.Equal(t, http.StatusServiceUnavailable, resp.Code, resp.Body.String())
	require.Equal(t, "Service temporarily unavailable", gjson.Get(resp.Body.String(), "error.message").String())
	require.NotEmpty(t, accounts.queries)
	for _, query := range accounts.queries {
		require.Equal(t, compositePoolQuery{compositeTestGroup, service.PlatformOpenAI}, query)
	}
	require.Empty(t, slots.selected)
	require.Zero(t, upstream.calls.Load())
}

func TestCompositeDisabledOwnerDoesNotFallbackToDetectorAC88(t *testing.T) {
	kimi := compositeRouteAccount(43, compositeTestGroup, service.PlatformKimi, service.AccountTypeAPIKey, "gpt-5.4", "mapped")
	kimi.Status = service.StatusDisabled
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		kimi, compositeRouteAccount(44, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
	}}}
	router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, &compositeRouteFixture{}, accounts)
	resp := compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-5.4","messages":[{"role":"user","content":"test"}]}`)
	require.Equal(t, http.StatusServiceUnavailable, resp.Code, resp.Body.String())
	require.NotEmpty(t, accounts.queries)
	for _, query := range accounts.queries {
		require.Equal(t, compositePoolQuery{compositeTestGroup, service.PlatformKimi}, query)
	}
	require.Empty(t, slots.selected)
	require.Zero(t, upstream.calls.Load())
}

func TestCompositeRegisteredPreviewDispatchTieBreakAC219(t *testing.T) {
	winner := compositeRouteRow(30, "gpt-5", "prefix", service.PlatformOpenAI, "resolved-winner")
	loser := compositeRouteRow(1, "gpt-5", "prefix", service.PlatformAnthropic, "wrong-model")
	// Duplicate keys for priority/ID must agree on the destination; contradictory
	// legacy duplicates are invalid. The preview rule ID distinguishes these ties.
	duplicate := winner
	duplicate.ID = 1
	for _, tc := range []struct {
		name, model string
		configure   func(a, b *service.CompositeModelRoute)
	}{
		{"exact over endpoint prefix", "gpt-5.4", func(a, b *service.CompositeModelRoute) {
			a.MatchType, a.PublicModel, b.Endpoint = "exact", "gpt-5.4", "responses"
		}},
		{"endpoint over length", "gpt-5.4-pro", func(a, b *service.CompositeModelRoute) { a.Endpoint, b.PublicModel = "responses", "gpt-5.4" }},
		{"length over priority", "gpt-5.4-pro", func(a, b *service.CompositeModelRoute) { a.PublicModel, b.Priority = "gpt-5.4", -10 }},
		{"priority over ID", "gpt-5.4", func(a, b *service.CompositeModelRoute) { *b = duplicate; a.Priority = -1 }},
		{"ID", "gpt-5.4", func(a, b *service.CompositeModelRoute) { *b = duplicate; b.ID = 31 }},
		{"star is not glob", "gpt-5.4", func(a, b *service.CompositeModelRoute) { b.PublicModel = "gpt-5*" }},
		{"literal star", "gpt-5*literal", func(a, b *service.CompositeModelRoute) { a.PublicModel = "gpt-5*" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := winner, loser
			tc.configure(&a, &b)
			rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{b, a}}
			pool := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				compositeRouteAccount(11, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
				compositeRouteAccount(12, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", ""),
			}}}
			router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, rules, pool)
			registerCompositePreview(router, rules, pool)
			resp := compositeRouteRequest(router, http.MethodPost, "/api/v1/admin/groups/801/composite-routes/preview", `{"model":"`+tc.model+`","endpoint":"responses"}`)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			data := gjson.GetBytes(resp.Body.Bytes(), "data")
			require.True(t, data.Get("matched").Bool())
			require.Equal(t, "route", data.Get("source").String())
			require.Equal(t, a.ID, data.Get("rule.id").Int())
			require.Equal(t, a.TargetPlatform, data.Get("target_platform").String())
			require.Equal(t, a.UpstreamModel, data.Get("upstream_model").String())
			require.Empty(t, slots.selected)
			require.Zero(t, upstream.calls.Load())
			upstream.statusCode, upstream.contentType = http.StatusOK, "text/event-stream"
			upstream.responseBody = ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)
			resp = compositeRouteRequest(router, http.MethodPost, "/v1/responses", `{"model":"`+tc.model+`","stream":true,"input":"test"}`)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			require.Equal(t, []int64{11}, slots.selected)
			require.Equal(t, slots.selected, upstream.accountIDs)
			require.Equal(t, []string{data.Get("upstream_model").String()}, upstream.outboundModel)
			require.Equal(t, 2, rules.reads)
			require.NotEmpty(t, pool.queries)
			for _, query := range pool.queries {
				require.Equal(t, compositePoolQuery{compositeTestGroup, data.Get("target_platform").String()}, query)
			}
		})
	}
}

func TestCompositeRegisteredRoutesDispatchOnlyResolvedProviderAndModel(t *testing.T) {
	for _, tc := range []struct {
		name           string
		path           string
		payload        string
		targetPlatform string
		targetModel    string
		targetAccount  int64
		decoyPlatform  string
		decoyAccount   int64
	}{
		{
			name:           "OpenAI chat dispatch",
			path:           "/v1/chat/completions",
			payload:        `{"model":"public-openai","stream":false,"messages":[{"role":"user","content":"test"}]}`,
			targetPlatform: service.PlatformOpenAI, targetModel: "upstream-openai", targetAccount: 21,
			decoyPlatform: service.PlatformAnthropic, decoyAccount: 22,
		},
		{
			name:           "Anthropic messages dispatch",
			path:           "/v1/messages",
			payload:        `{"model":"public-anthropic","max_tokens":16,"messages":[{"role":"user","content":"test"}]}`,
			targetPlatform: service.PlatformAnthropic, targetModel: "upstream-anthropic", targetAccount: 31,
			decoyPlatform: service.PlatformOpenAI, decoyAccount: 32,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				compositeRouteAccount(tc.targetAccount, compositeTestGroup, tc.targetPlatform, service.AccountTypeAPIKey, "", ""),
				compositeRouteAccount(tc.decoyAccount, compositeTestGroup, tc.decoyPlatform, service.AccountTypeAPIKey, "", ""),
			}}}
			rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{
				compositeRouteRow(1, "public-", service.CompositeRouteMatchPrefix, tc.decoyPlatform, "wrong-model"),
				compositeRouteRow(2, strings.TrimSpace(gjson.Get(tc.payload, "model").String()), service.CompositeRouteMatchExact, tc.targetPlatform, tc.targetModel),
			}}
			router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, rules, accounts)
			upstream.statusCode = http.StatusOK
			if tc.targetPlatform == service.PlatformAnthropic {
				upstream.contentType = "application/json"
				upstream.responseBody = `{"id":"msg_composite_fixture","type":"message","role":"assistant","model":"upstream-anthropic","content":[{"type":"text","text":"fixture"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
			} else {
				upstream.contentType = "text/event-stream"
				upstream.responseBody = ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)
			}
			resp := compositeRouteRequest(router, http.MethodPost, tc.path, tc.payload)

			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			require.True(t, gjson.Valid(resp.Body.String()), resp.Body.String())
			require.EqualValues(t, 1, upstream.calls.Load(), "exactly one target upstream dispatch")
			require.Equal(t, []int64{tc.targetAccount}, upstream.accountIDs)
			require.Equal(t, []string{tc.targetModel}, upstream.outboundModel)
			require.Contains(t, accounts.queries, compositePoolQuery{compositeTestGroup, tc.targetPlatform})
			require.NotContains(t, accounts.queries, compositePoolQuery{compositeTestGroup, tc.decoyPlatform})
			require.Equal(t, []int64{tc.targetAccount}, slots.selected)
		})
	}

	t.Run("ordinary OpenAI group keeps requested model", func(t *testing.T) {
		const accountID = int64(51)
		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(accountID, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
		}}}
		router, upstream, slots := compositeRouteRouter(t, service.PlatformOpenAI, nil, accounts)
		upstream.statusCode = http.StatusOK
		upstream.contentType = "text/event-stream"
		upstream.responseBody = ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)
		resp := compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"ordinary-model","stream":false,"messages":[{"role":"user","content":"test"}]}`)

		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		require.True(t, gjson.Valid(resp.Body.String()), resp.Body.String())
		require.EqualValues(t, 1, upstream.calls.Load())
		require.Equal(t, []int64{accountID}, upstream.accountIDs)
		require.Equal(t, []string{"ordinary-model"}, upstream.outboundModel)
		require.Equal(t, []int64{accountID}, slots.selected)
	})
}

func TestCompositeRoutingValidationOmitsEmptyCode(t *testing.T) {
	router, _, _ := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, &compositeRouteFixture{}, &compositeAccounts{}, false, true)
	for _, path := range []string{"/v1/responses", "/v1/messages", "/v1/images/generations", "/v1/videos/generations"} {
		resp := compositeRouteRequest(router, http.MethodPost, path, `{}`)
		require.Equal(t, http.StatusBadRequest, resp.Code, path)
		require.Equal(t, "invalid_request_error", gjson.GetBytes(resp.Body.Bytes(), "error.type").String(), path)
		require.False(t, gjson.GetBytes(resp.Body.Bytes(), "error.code").Exists(), path)
	}
}

func TestCompositeRegisteredRoutesFailBeforeAccountSelection(t *testing.T) {
	for _, tt := range []struct {
		name    string
		routes  *compositeRouteFixture
		status  int
		message string
	}{
		{"missing resolver", nil, 500, "Composite routing is unavailable"},
		{"no matching provider", &compositeRouteFixture{routes: []service.CompositeModelRoute{
			compositeRouteRow(1, "opaque*", service.CompositeRouteMatchPrefix, service.PlatformOpenAI, ""),
		}}, 400, "No provider"},
		{"contradictory rules", &compositeRouteFixture{routes: []service.CompositeModelRoute{
			compositeRouteRow(1, "opaque-model", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
			compositeRouteRow(2, "opaque-model", service.CompositeRouteMatchExact, service.PlatformAnthropic, ""),
		}}, 400, "contradictory"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			accounts := &compositeAccounts{}
			router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, tt.routes, accounts)
			resp := compositeRouteRequest(router, http.MethodPost, "/v1/responses", `{"model":"opaque-model","input":"test"}`)
			require.Equal(t, tt.status, resp.Code, resp.Body.String())
			require.Contains(t, resp.Body.String(), tt.message)
			wantType := "invalid_request_error"
			if tt.status >= http.StatusInternalServerError {
				wantType = "server_error"
			}
			require.Equal(t, wantType, gjson.GetBytes(resp.Body.Bytes(), "error.type").String())
			require.Empty(t, accounts.queries)
			require.Empty(t, slots.selected)
			require.Zero(t, upstream.calls.Load())
		})
	}
}

func TestCompositeRegisteredResolverErrors(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rules         *compositeRouteFixture
		status        int
		kind, message string
		errorCode     string
		closeCode     websocket.StatusCode
	}{
		{"missing resolver", nil, 500, "server_error", "Composite routing is unavailable", "", websocket.StatusInternalError},
		{"internal error", &compositeRouteFixture{err: errors.New("fixture resolver failure")}, 500, "server_error", "Composite routing is unavailable", "", websocket.StatusInternalError},
		{"missing group AC210", &compositeRouteFixture{err: service.ErrGroupNotFound}, 404, "invalid_request_error", "group not found", "GROUP_NOT_FOUND", websocket.StatusPolicyViolation},
		{"live group with zero routes and no provider match", &compositeRouteFixture{}, 400, "invalid_request_error", "No provider matches this model; configure an explicit composite route", "COMPOSITE_ROUTE_REQUIRED", websocket.StatusPolicyViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := &compositeAccounts{}
			router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, tc.rules, accounts)
			checkError := func(body []byte) {
				t.Helper()
				require.Equal(t, tc.kind, gjson.GetBytes(body, "error.type").String(), string(body))
				require.Equal(t, tc.message, gjson.GetBytes(body, "error.message").String(), string(body))
				if tc.errorCode != "" {
					require.Equal(t, tc.errorCode, gjson.GetBytes(body, "error.code").String(), string(body))
				}
			}
			for _, path := range []string{"/v1/responses", "/v1/messages", "/v1/messages/count_tokens"} {
				resp := compositeRouteRequest(router, http.MethodPost, path, `{"model":"opaque-model","input":"test"}`)
				require.Equal(t, tc.status, resp.Code, resp.Body.String())
				checkError(resp.Body.Bytes())
				if path != "/v1/responses" {
					require.Equal(t, "error", gjson.GetBytes(resp.Body.Bytes(), "type").String())
				}
			}
			if tc.status == http.StatusInternalServerError {
				for _, path := range []string{"/v1/models", "/v1/models?client_version=1.0.0"} {
					resp := compositeRouteRequest(router, http.MethodGet, path, "")
					require.Equal(t, tc.status, resp.Code, resp.Body.String())
					require.Equal(t, tc.kind, gjson.GetBytes(resp.Body.Bytes(), "error.type").String(), path)
				}
			}

			client, finished := compositePipeClient(t, router)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws://route-test.invalid/responses", &websocket.DialOptions{HTTPClient: client})
			require.NoError(t, err)
			defer conn.CloseNow()
			require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"opaque-model","input":"test"}`)))
			_, frame, err := conn.Read(ctx)
			require.NoError(t, err)
			require.Equal(t, "error", gjson.GetBytes(frame, "type").String())
			require.EqualValues(t, tc.status, gjson.GetBytes(frame, "status").Int(), string(frame))
			checkError(frame)
			_, _, err = conn.Read(ctx)
			require.Equal(t, tc.closeCode, websocket.CloseStatus(err))
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("registered WebSocket handler did not return")
			}
			require.Empty(t, accounts.queries)
			require.Empty(t, slots.selected)
			require.Zero(t, upstream.calls.Load())
		})
	}
}

func TestCompositeRegisteredCountTokensAndEmbeddingsRewriteModel(t *testing.T) {
	for _, tc := range []struct {
		name, path, endpoint, payload, response string
	}{
		{"count tokens", "/v1/messages/count_tokens", service.CompositeRouteEndpointCountTokens,
			`{"model":"public-model","messages":[{"role":"user","content":"hello"}]}`, `{"input_tokens":7}`},
		{"embeddings", "/v1/embeddings", service.CompositeRouteEndpointEmbeddings,
			`{"model":"public-model","input":"hello"}`, `{"object":"list","data":[],"usage":{"prompt_tokens":4,"total_tokens":4}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := compositeRouteRow(1, "public-model", service.CompositeRouteMatchExact, service.PlatformOpenAI, "upstream-model")
			rule.Endpoint = tc.endpoint
			accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				compositeRouteAccount(71, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "upstream-model", "upstream-model"),
			}}}
			router, upstream, _ := compositeRouteRouter(t, service.PlatformComposite, &compositeRouteFixture{routes: []service.CompositeModelRoute{rule}}, accounts)
			upstream.statusCode, upstream.responseBody = http.StatusOK, tc.response
			resp := compositeRouteRequest(router, http.MethodPost, tc.path, tc.payload)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			require.Equal(t, []string{"upstream-model"}, upstream.outboundModel)
			require.EqualValues(t, 1, upstream.calls.Load())
		})
	}
}

func TestCompositeRegisteredVideoAnyRouteRewritesModel(t *testing.T) {
	for _, tc := range []struct{ name, path, payload string }{
		{"generation", "/v1/videos/generations", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`},
		{"create alias", "/v1/videos", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`},
		{"edits", "/v1/videos/edits", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6,"video":{"url":"https://fixture.invalid/video.mp4"}}`},
		{"extensions", "/v1/videos/extensions", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6,"video":{"url":"https://fixture.invalid/video.mp4"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := compositeRouteRow(1, "public-video", service.CompositeRouteMatchExact, service.PlatformGrok, "upstream-video")
			accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				compositeRouteAccount(81, compositeTestGroup, service.PlatformGrok, service.AccountTypeAPIKey, "upstream-video", "upstream-video"),
			}}}
			router, upstream, _ := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, &compositeRouteFixture{routes: []service.CompositeModelRoute{rule}}, accounts, false, true)
			upstream.statusCode = http.StatusOK
			upstream.responseBody = `{"request_id":"fixture-video-task","status":"pending"}`
			resp := compositeRouteRequest(router, http.MethodPost, tc.path, tc.payload)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			require.Equal(t, []string{"upstream-video"}, upstream.outboundModel)
		})
	}
}

// AC04 (TestCompositeModelsList): expose exact aliases, never upstream names.
func TestGrokRegisteredCodexManifestUsesLegacyUpstreamPath(t *testing.T) {
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(91, compositeTestGroup, service.PlatformGrok, service.AccountTypeAPIKey, "", ""),
	}}}
	router, upstream, slots := compositeRouteRouter(t, service.PlatformGrok, nil, accounts)
	upstream.statusCode = http.StatusOK
	upstream.responseBody = `{"object":"list","data":[{"id":"grok-4.5"}]}`

	resp := compositeRouteRequest(router, http.MethodGet, "/v1/models?client_version=1.0.0", "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.JSONEq(t, `["grok-4.5"]`, gjson.GetBytes(resp.Body.Bytes(), "models.#.slug").Raw)
	require.EqualValues(t, 1, upstream.calls.Load(), "ordinary Grok groups must keep fetching their existing Codex catalog")
	require.NotContains(t, accounts.queries, compositePoolQuery{group: compositeTestGroup, platform: service.PlatformComposite})
	require.NotEmpty(t, slots.selected)
}

func TestCompositeRegisteredRoutesCatalog(t *testing.T) {
	rows := []service.CompositeModelRoute{
		compositeRouteRow(1, "zeta", service.CompositeRouteMatchExact, service.PlatformAnthropic, "private-upstream"),
		compositeRouteRow(2, "alpha", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
		compositeRouteRow(3, "theta", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
		compositeRouteRow(4, "prefix-", service.CompositeRouteMatchPrefix, service.PlatformOpenAI, ""),
		compositeRouteRow(5, "disabled", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
		compositeRouteRow(6, "other-group", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
	}
	rows[4].Enabled = false
	rows[5].GroupID++
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(1, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "account-only", "private-upstream"),
	}}}
	rules := &compositeRouteFixture{routes: rows}
	router, upstream, _ := compositeRouteRouter(t, service.PlatformComposite, rules, accounts)
	resp := compositeRouteRequest(router, http.MethodGet, "/v1/models", "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.NotContains(t, resp.Body.String(), "private-upstream")
	require.Equal(t, "list", gjson.GetBytes(resp.Body.Bytes(), "object").String())
	require.JSONEq(t, `["account-only","alpha","theta","zeta"]`, gjson.GetBytes(resp.Body.Bytes(), "data.#.id").Raw)
	require.Empty(t, accounts.queries)
	require.Zero(t, upstream.calls.Load())

	manifest := compositeRouteRequest(router, http.MethodGet, "/v1/models?client_version=1.0.0", "")
	require.Equal(t, http.StatusOK, manifest.Code, manifest.Body.String())
	require.True(t, gjson.GetBytes(manifest.Body.Bytes(), "models").IsArray(), manifest.Body.String())
	require.JSONEq(t, `["alpha","theta"]`, gjson.GetBytes(manifest.Body.Bytes(), "models.#.slug").Raw)

	ordinaryAccounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(2, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "ordinary-codex-model", "ordinary-upstream"),
	}}}
	ordinaryRouter, _, _ := compositeRouteRouter(t, service.PlatformOpenAI, nil, ordinaryAccounts)
	ordinaryManifest := compositeRouteRequest(ordinaryRouter, http.MethodGet, "/v1/models?client_version=1.0.0", "")
	require.Equal(t, http.StatusOK, ordinaryManifest.Code, ordinaryManifest.Body.String())
	require.Equal(t, "ordinary-codex-model", gjson.GetBytes(ordinaryManifest.Body.Bytes(), "models.0.slug").String())

	// Remove only alpha. Both catalogs must reflect the change on the very next GET.
	rules.routes = append(rows[:1], rows[2:]...)
	resp = compositeRouteRequest(router, http.MethodGet, "/v1/models", "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.JSONEq(t, `["account-only","theta","zeta"]`, gjson.GetBytes(resp.Body.Bytes(), "data.#.id").Raw)
	manifest = compositeRouteRequest(router, http.MethodGet, "/v1/models?client_version=1.0.0", "")
	require.Equal(t, http.StatusOK, manifest.Code, manifest.Body.String())
	require.JSONEq(t, `["theta"]`, gjson.GetBytes(manifest.Body.Bytes(), "models.#.slug").Raw)
	require.Zero(t, upstream.calls.Load())
}

func registerCompositePreview(router *gin.Engine, rules *compositeRouteFixture, pool *compositeAccounts) {
	groups := &ac150GroupRepo{group: &service.Group{ID: compositeTestGroup, Platform: service.PlatformComposite}}
	preview := service.NewCompositeRouteService(rules, groups, pool, service.NewCompositeRouteResolver(rules))
	admin := &handler.AdminHandlers{Group: adminhandler.ProvideGroupHandler(nil, nil, nil, preview), Account: &adminhandler.AccountHandler{}}
	RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: admin}, func(c *gin.Context) {
		c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{Policy: adminaccess.Policy{FullAccess: true}}))
		c.Next()
	}, nil, func(c *gin.Context) { c.Next() }, nil)
}

// AC12/14: test both the specified mixed claimant pair and two OAuth accounts.
func TestCompositeWebSocketAlias(t *testing.T) {
	row := compositeRouteRow(1, "codex-public-", service.CompositeRouteMatchPrefix, service.PlatformOpenAI, "gpt-5.6")
	row.Endpoint = service.CompositeRouteEndpointResponses
	rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{row}}
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(61, compositeTestGroup, service.PlatformKimi, service.AccountTypeAPIKey, "", ""),
	}}}
	router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, rules, accounts)
	client, finished := compositePipeClient(t, router)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws://route-test.invalid/responses", &websocket.DialOptions{HTTPClient: client})
	require.NoError(t, err)
	defer conn.CloseNow()
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"codex-public-k3","input":"test"}`)))
	_, _, err = conn.Read(ctx)
	require.Equal(t, websocket.StatusTryAgainLater, websocket.CloseStatus(err))
	require.ErrorContains(t, err, "no available account")
	require.Equal(t, 1, rules.reads, "the unversioned /responses WebSocket alias must resolve the Responses endpoint")
	require.Contains(t, accounts.queries, compositePoolQuery{compositeTestGroup, service.PlatformOpenAI}, "the prefix alias must dispatch only to its configured OpenAI target")
	require.NotContains(t, accounts.queries, compositePoolQuery{compositeTestGroup, service.PlatformKimi}, "the decoy provider must not be selected")
	require.Empty(t, slots.selected)
	require.Zero(t, upstream.calls.Load())
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("registered WebSocket handler did not return")
	}
}

func TestCompositeRegisteredRoutesOAuthAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name, platform, kind string
		limited              bool
	}{
		{"active", service.PlatformDeepSeek, service.AccountTypeAPIKey, false},
		{"rate-limited claimant", service.PlatformDeepSeek, service.AccountTypeAPIKey, true},
		{"two OAuth", service.PlatformAnthropic, service.AccountTypeOAuth, false},
		{"two OAuth rate-limited claimant", service.PlatformAnthropic, service.AccountTypeOAuth, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const model = "gpt-5.4"
			oauth := compositeRouteAccount(31, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeOAuth, model, model)
			if tc.limited {
				reset := time.Now().Add(time.Hour)
				oauth.RateLimitResetAt = &reset
				require.False(t, oauth.IsSchedulable())
			}
			accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				oauth, compositeRouteAccount(32, compositeTestGroup, tc.platform, tc.kind, model, "claimed-model"),
			}}}
			rules := &compositeRouteFixture{}
			router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, rules, accounts, false, true)
			registerCompositePreview(router, rules, accounts)
			preview := compositeRouteRequest(router, http.MethodPost, "/api/v1/admin/groups/801/composite-routes/preview", `{"model":"gpt-5.4","endpoint":"responses"}`)
			require.Equal(t, http.StatusBadRequest, preview.Code, preview.Body.String())
			reason := gjson.GetBytes(preview.Body.Bytes(), "reason").String()
			require.Equal(t, "INVALID_COMPOSITE_ROUTE", reason)
			for _, path := range []string{
				"/v1/responses", "/v1/responses/input_tokens", "/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens",
				"/v1/images/generations", "/v1/images/edits",
			} {
				resp := compositeRouteRequest(router, http.MethodPost, path, `{"model":"gpt-5.4","input":"test"}`)
				require.Equal(t, http.StatusBadRequest, resp.Code, "%s: %s", path, resp.Body.String())
				require.Contains(t, resp.Body.String(), "configure an explicit composite route")
				require.Equal(t, reason, gjson.GetBytes(resp.Body.Bytes(), "error.code").String(), path)
				require.Equal(t, "invalid_request_error", gjson.GetBytes(resp.Body.Bytes(), "error.type").String(), path)
				if strings.HasPrefix(path, "/v1/messages") {
					require.Equal(t, "error", gjson.GetBytes(resp.Body.Bytes(), "type").String(), path)
				}
			}

			client, finished := compositePipeClient(t, router)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws://route-test.invalid/v1/responses", &websocket.DialOptions{HTTPClient: client})
			require.NoError(t, err)
			defer conn.CloseNow()
			require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","input":"test"}`)))
			_, frame, err := conn.Read(ctx)
			require.NoError(t, err)
			require.EqualValues(t, http.StatusBadRequest, gjson.GetBytes(frame, "status").Int(), string(frame))
			require.Contains(t, string(frame), "configure an explicit composite route")
			require.Equal(t, reason, gjson.GetBytes(frame, "error.code").String())
			_, _, err = conn.Read(ctx)
			require.Equal(t, websocket.StatusPolicyViolation, websocket.CloseStatus(err))
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("registered WebSocket handler did not return")
			}
			require.Empty(t, accounts.queries)
			require.Empty(t, slots.selected)
			require.Zero(t, upstream.calls.Load())
		})
	}
}

func TestCompositeRegisteredRoutesAC01Prefixes(t *testing.T) {
	rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{
		compositeRouteRow(1, "gpt-5", "prefix", service.PlatformOpenAI, "resolved-openai"),
		compositeRouteRow(2, "claude-", "prefix", service.PlatformAnthropic, "resolved-anthropic"),
		compositeRouteRow(3, "gpt-5*", "prefix", service.PlatformAnthropic, "wrong-glob"),
	}}
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(1, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
		compositeRouteAccount(2, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", ""),
	}}}
	router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, rules, accounts)
	upstream.statusCode = http.StatusOK
	upstream.contentType = "text/event-stream"
	upstream.responseBody = ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)
	resp := compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-5.4","messages":[{"role":"user","content":"test"}]}`)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	upstream.contentType = "application/json"
	upstream.responseBody = `{"id":"msg_test","type":"message","role":"assistant","model":"resolved-anthropic","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	resp = compositeRouteRequest(router, http.MethodPost, "/v1/messages", `{"model":"claude-sonnet-5","max_tokens":16,"messages":[{"role":"user","content":"test"}]}`)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.Equal(t, []int64{1, 2}, slots.selected)
	require.Equal(t, slots.selected, upstream.accountIDs)
	require.Equal(t, []string{"resolved-openai", "resolved-anthropic"}, upstream.outboundModel)
}

func TestCompositeRegisteredRoutesAC13APIKeyAmbiguity(t *testing.T) {
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
		compositeRouteAccount(31, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "gpt-5.4", "gpt-5.4"),
		compositeRouteAccount(32, compositeTestGroup, service.PlatformDeepSeek, service.AccountTypeAPIKey, "gpt-5.4", "deepseek-chat"),
	}}}
	router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, &compositeRouteFixture{}, accounts)
	upstream.statusCode = http.StatusOK
	upstream.contentType = "text/event-stream"
	upstream.responseBody = ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)
	resp := compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-5.4","messages":[{"role":"user","content":"test"}]}`)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.Equal(t, []int64{31}, slots.selected)
	require.Equal(t, slots.selected, upstream.accountIDs)
	require.Equal(t, []string{"gpt-5.4"}, upstream.outboundModel)
}

func TestCompositeRegisteredRoutesImagesAC07(t *testing.T) {
	const model = "gpt-image-2"
	accounts := func() *compositeAccounts {
		return &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(91, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
		}}}
	}
	route := compositeRouteRow(1, model, service.CompositeRouteMatchExact, service.PlatformOpenAI, model)

	t.Run("disabled composite rejects before route resolution and selection", func(t *testing.T) {
		rules, pool := &compositeRouteFixture{routes: []service.CompositeModelRoute{route}}, accounts()
		router, upstream, slots := compositeRouteRouter(t, service.PlatformComposite, rules, pool)
		for _, path := range []string{"/v1/images/generations", "/v1/images/edits"} {
			resp := compositeRouteRequest(router, http.MethodPost, path, `{"model":"gpt-image-2","prompt":"draw"}`)
			require.Equal(t, http.StatusForbidden, resp.Code, resp.Body.String())
			require.Contains(t, resp.Body.String(), service.ImageGenerationPermissionMessage())
		}
		require.Equal(t, []bool{true, true}, slots.businessLimited)
		require.Equal(t, []any{service.OpsClientBusinessLimitedReasonLocalFeatureGate, service.OpsClientBusinessLimitedReasonLocalFeatureGate}, slots.businessLimitedReason)
		require.Zero(t, rules.reads)
		require.Empty(t, pool.queries)
		require.Empty(t, slots.selected)
		require.Zero(t, upstream.calls.Load())
	})

	t.Run("ordinary OpenAI disabled rejects and marks local feature gate", func(t *testing.T) {
		rules, pool := &compositeRouteFixture{routes: []service.CompositeModelRoute{route}}, accounts()
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformOpenAI, rules, pool, false, false)
		resp := compositeRouteRequest(router, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-2","prompt":"draw"}`)
		require.Equal(t, http.StatusForbidden, resp.Code, resp.Body.String())
		require.Equal(t, "permission_error", gjson.Get(resp.Body.String(), "error.type").String())
		require.Contains(t, resp.Body.String(), service.ImageGenerationPermissionMessage())
		require.Equal(t, []bool{true}, slots.businessLimited)
		require.Equal(t, []any{service.OpsClientBusinessLimitedReasonLocalFeatureGate}, slots.businessLimitedReason)
		require.Zero(t, rules.reads)
		require.Empty(t, pool.queries)
		require.Empty(t, slots.selected)
		require.Zero(t, upstream.calls.Load())
	})

	t.Run("ordinary OpenAI enabled keeps Images dispatch", func(t *testing.T) {
		rules, pool := &compositeRouteFixture{}, accounts()
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformOpenAI, rules, pool, false, true)
		upstream.statusCode = http.StatusOK
		upstream.responseBody = `{"created":1710000007,"data":[{"b64_json":"aGVsbG8="}]}`
		resp := compositeRouteRequest(router, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-2","prompt":"draw"}`)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		require.Equal(t, []int64{91}, slots.selected)
		require.Equal(t, []int64{91}, upstream.accountIDs)
		require.Equal(t, []string{model}, upstream.outboundModel)
		require.Zero(t, rules.reads)
	})

	for _, tc := range []struct{ platform, path string }{
		{service.PlatformAnthropic, "/v1/images/generations"},
	} {
		t.Run(tc.platform+tc.path+" remains unsupported", func(t *testing.T) {
			rules, pool := &compositeRouteFixture{routes: []service.CompositeModelRoute{route}}, accounts()
			router, upstream, slots := compositeRouteRouterWithImageGeneration(t, tc.platform, rules, pool, false, true)
			resp := compositeRouteRequest(router, http.MethodPost, tc.path, `{"model":"gpt-image-2","prompt":"draw"}`)
			require.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
			require.Equal(t, "not_found_error", gjson.Get(resp.Body.String(), "error.type").String())
			require.Zero(t, rules.reads)
			require.Empty(t, pool.queries)
			require.Empty(t, slots.selected)
			require.Zero(t, upstream.calls.Load())
		})
	}

	t.Run("missing or duplicated model fails before routing", func(t *testing.T) {
		rules, pool := &compositeRouteFixture{routes: []service.CompositeModelRoute{route}}, accounts()
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, rules, pool, false, true)
		for _, resp := range []*httptest.ResponseRecorder{
			compositeRouteMultipartImageEditRequest(t, router),
			compositeRouteMultipartImageEditRequest(t, router, model, "other"),
			compositeRouteRequest(router, http.MethodPost, "/v1/images/generations", `{"model":"gpt-image-2","model":"other"}`),
		} {
			require.Equal(t, http.StatusBadRequest, resp.Code, resp.Body.String())
		}
		require.Zero(t, rules.reads)
		require.Empty(t, pool.queries)
		require.Empty(t, slots.selected)
		require.Zero(t, upstream.calls.Load())
	})

	t.Run("enabled composite with explicit OpenAI route reaches Images", func(t *testing.T) {
		alias := compositeRouteRow(1, "public-image", service.CompositeRouteMatchExact, service.PlatformOpenAI, model)
		alias.Endpoint = service.CompositeRouteEndpointImages
		rules, pool := &compositeRouteFixture{routes: []service.CompositeModelRoute{alias}}, accounts()
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, rules, pool, false, true)
		upstream.statusCode = http.StatusOK
		upstream.responseBody = `{"created":1710000007,"data":[{"b64_json":"aGVsbG8="}]}`
		resp := compositeRouteRequest(router, http.MethodPost, "/v1/images/generations", `{"model":"public-image","prompt":"draw"}`)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		resp = compositeRouteRequest(router, http.MethodPost, "/images/generations", `{"model":"public-image","prompt":"draw"}`)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		resp = compositeRouteMultipartImageEditRequest(t, router, "public-image")
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		require.Equal(t, []int64{91, 91, 91}, slots.selected)
		require.Equal(t, []int64{91, 91, 91}, upstream.accountIDs)
		require.Equal(t, []string{model, model, model}, upstream.outboundModel)
		require.Equal(t, 3, rules.reads)
		for _, query := range pool.queries {
			require.Equal(t, compositePoolQuery{compositeTestGroup, service.PlatformOpenAI}, query)
		}
	})

	for _, tc := range []struct {
		name  string
		model string
		route []service.CompositeModelRoute
	}{
		{name: "detector-only OpenAI model is unsupported", model: model, route: nil},
		{name: "unmatched model is unsupported", model: "opaque-image-model", route: nil},
		{name: "non-OpenAI explicit route is unsupported", model: model, route: []service.CompositeModelRoute{
			compositeRouteRow(2, model, service.CompositeRouteMatchExact, service.PlatformAnthropic, "claude-image-model"),
		}},
	} {
		t.Run("enabled composite "+tc.name, func(t *testing.T) {
			rules, pool := &compositeRouteFixture{routes: tc.route}, accounts()
			router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, rules, pool, false, true)
			resp := compositeRouteRequest(router, http.MethodPost, "/v1/images/generations", `{"model":"`+tc.model+`","prompt":"draw"}`)
			require.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
			require.Contains(t, resp.Body.String(), "Images API is not supported")
			require.Equal(t, "not_found_error", gjson.Get(resp.Body.String(), "error.type").String())
			require.Equal(t, 1, rules.reads)
			require.Empty(t, pool.queries)
			require.Empty(t, slots.selected)
			require.Zero(t, upstream.calls.Load())
		})
	}

	t.Run("enabled composite account-model-only mapping is unsupported", func(t *testing.T) {
		account := compositeRouteAccount(92, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "account-image", model)
		pool := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{account}}}
		rules := &compositeRouteFixture{}
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, rules, pool, false, true)
		resp := compositeRouteRequest(router, http.MethodPost, "/v1/images/generations", `{"model":"account-image","prompt":"draw"}`)
		require.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
		require.Contains(t, resp.Body.String(), "Images API is not supported")
		require.Empty(t, pool.queries)
		require.Empty(t, slots.selected)
		require.Zero(t, upstream.calls.Load())
	})
}

type ac71PassthroughRepo struct {
	service.ErrorPassthroughRepository
}

func (ac71PassthroughRepo) List(context.Context) ([]*model.ErrorPassthroughRule, error) {
	return []*model.ErrorPassthroughRule{{
		Enabled: true, ErrorCodes: []int{http.StatusTeapot}, MatchMode: model.MatchModeAny,
		PassthroughCode: true, PassthroughBody: true,
	}}, nil
}

// 仅验证非流式请求；流式续写沿用既有 failover 守卫，不在本测试范围。
func TestCompositeFailoverAnyErrorAC71(t *testing.T) {
	// By default exhausted 418s become 502. Match only 418 to observe the
	// terminal upstream rejection through the real passthrough handler.
	passthrough := service.NewErrorPassthroughService(ac71PassthroughRepo{}, nil)
	rejected := compositeReply{http.StatusTeapot, `{"error":{"type":"upstream_error","message":"fixture rejected"}}`}
	// 500 triggers ordinary failover without the default same-account retries for 503.
	transient := compositeReply{http.StatusInternalServerError, `{"error":{"message":"primary unavailable"}}`}
	assertFailure := func(t *testing.T, resp *httptest.ResponseRecorder, status int, message string) {
		t.Helper()
		require.Equal(t, status, resp.Code, resp.Body.String())
		require.Equal(t, "upstream_error", gjson.Get(resp.Body.String(), "error.type").String(), resp.Body.String())
		require.Equal(t, message, gjson.Get(resp.Body.String(), "error.message").String())
	}
	for _, tc := range []struct {
		name    string
		enabled bool
		rules   *service.ErrorPassthroughService
	}{
		{"Anthropic does not expand to mixed Antigravity", true, passthrough},
		{"Anthropic default error mapping", true, nil},
		{"Anthropic disabled still switches on transient failure", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const model = "claude-sonnet-5"
			mixed := compositeRouteAccount(3, compositeTestGroup, service.PlatformAntigravity, service.AccountTypeOAuth, model, model)
			mixed.Extra = map[string]any{"mixed_scheduling": true}
			accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				compositeRouteAccount(1, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", ""),
				compositeRouteAccount(2, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", ""),
				mixed,
			}}}
			rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{
				compositeRouteRow(1, "alias", "exact", service.PlatformAnthropic, model),
			}}
			accounts.accounts[1].Priority = 10 // avoid randomized ties with account 1
			router, upstream, slots := compositeRouteRouterWithOptions(t, service.PlatformComposite, rules, accounts, tc.enabled, false, tc.rules)
			upstream.byAccount = map[int64]compositeReply{1: rejected, 2: rejected}
			if !tc.enabled {
				upstream.byAccount[1] = transient
				upstream.byAccount[2] = compositeReply{http.StatusOK, `{"id":"msg_backup","type":"message","role":"assistant","model":"claude-sonnet-5","content":[{"type":"text","text":"backup"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`}
			}
			resp := compositeRouteRequest(router, http.MethodPost, "/v1/messages", `{"model":"alias","max_tokens":16,"messages":[{"role":"user","content":"test"}]}`)
			switch {
			case !tc.enabled:
				require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
				require.Equal(t, "msg_backup", gjson.Get(resp.Body.String(), "id").String())
			case tc.rules == nil:
				assertFailure(t, resp, http.StatusBadGateway, "Upstream request failed")
			default:
				assertFailure(t, resp, http.StatusTeapot, "fixture rejected")
			}
			require.Equal(t, int32(2), upstream.calls.Load())
			require.Equal(t, []int64{1, 2}, upstream.accountIDs)
			require.Equal(t, upstream.accountIDs, slots.selected)
			require.NotContains(t, slots.selected, mixed.ID)
			require.NotContains(t, upstream.accountIDs, mixed.ID)
			require.Equal(t, []string{model, model}, upstream.outboundModel)
			require.Equal(t, 1, rules.reads)
			require.NotEmpty(t, accounts.queries)
			for _, query := range accounts.queries {
				require.Equal(t, compositePoolQuery{compositeTestGroup, service.PlatformAnthropic}, query)
			}
		})
	}
	for _, platform := range []string{service.PlatformComposite, service.PlatformOpenAI} {
		for _, tc := range []struct {
			name    string
			enabled bool
			first   compositeReply
			wantIDs []int64
		}{
			{"enabled", true, rejected, []int64{1, 2}},
			// 418 alone does not qualify for ordinary failover, but 500 still does.
			{"disabled", false, rejected, []int64{1}},
			{"disabled transient", false, transient, []int64{1, 2}},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
					compositeRouteAccount(1, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
					compositeRouteAccount(2, compositeTestGroup, service.PlatformOpenAI, service.AccountTypeAPIKey, "", ""),
					compositeRouteAccount(3, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", ""),
				}}}
				rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{
					compositeRouteRow(1, "gpt-5.4", "exact", service.PlatformOpenAI, "resolved-model"),
				}}
				accounts.accounts[1].Priority = 10
				router, upstream, slots := compositeRouteRouterWithOptions(t, platform, rules, accounts, tc.enabled, false, passthrough)
				upstream.byAccount = map[int64]compositeReply{1: tc.first, 2: rejected}
				resp := compositeRouteRequest(router, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-5.4","messages":[{"role":"user","content":"test"}]}`)
				assertFailure(t, resp, http.StatusTeapot, "fixture rejected")
				require.Equal(t, len(tc.wantIDs), int(upstream.calls.Load()))
				require.Equal(t, tc.wantIDs, upstream.accountIDs)
				require.Equal(t, tc.wantIDs, slots.selected)
				require.Len(t, upstream.outboundModel, len(tc.wantIDs))
				model := "gpt-5.4"
				if platform == service.PlatformComposite {
					model = "resolved-model"
					require.Equal(t, 1, rules.reads)
					for _, query := range accounts.queries {
						require.Equal(t, compositePoolQuery{compositeTestGroup, service.PlatformOpenAI}, query)
					}
				} else {
					require.Zero(t, rules.reads)
				}
				for _, sent := range upstream.outboundModel {
					require.Equal(t, model, sent)
				}
			})
		}
	}
}

func TestCompositeStreamContinuationAC71(t *testing.T) {
	const model = "claude-sonnet-4-6"
	// The first stream ends after a visible text delta, without message_stop.
	partial := func(id, text string) string {
		return `event: message_start
data: {"type":"message_start","message":{"id":"` + id + `","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}}

`
	}
	backup := partial("msg_b", "second-part") + `event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}

event: message_stop
data: {"type":"message_stop"}

`
	for _, tc := range []struct {
		name               string
		enabled, hasBackup bool
	}{
		{"continue within target", true, true},
		{"target exhausted", true, false},
		{"disabled after output", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mixed := compositeRouteAccount(3, compositeTestGroup, service.PlatformAntigravity, service.AccountTypeOAuth, model, model)
			mixed.Extra = map[string]any{"mixed_scheduling": true}
			mixed.Priority = 2 // would outrank the backup in a mixed pool
			pool := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{mixed}}}
			for _, id := range []int64{1, 2} {
				if id == 2 && !tc.hasBackup {
					continue
				}
				a := compositeRouteAccount(id, compositeTestGroup, service.PlatformAnthropic, service.AccountTypeAPIKey, "", "")
				a.Extra["anthropic_passthrough"] = false // only standard Messages supports stitching
				a.Priority = int(id)*2 - 1
				pool.accounts = append(pool.accounts, a)
			}
			rules := &compositeRouteFixture{routes: []service.CompositeModelRoute{compositeRouteRow(1, "alias", "exact", service.PlatformAnthropic, model)}}
			router, upstream, slots := compositeRouteRouterWithOptions(t, service.PlatformComposite, rules, pool, tc.enabled, false, nil)
			upstream.contentType = "text/event-stream"
			upstream.byAccount = map[int64]compositeReply{1: {200, partial("msg_a", "first-part")}, 2: {200, backup}}
			rec := httptest.NewRecorder()
			upstream.onRequest = func(id int64, body []byte) {
				if id == 2 {
					require.True(t, rec.Flushed)
					require.Contains(t, rec.Body.String(), "first-part")
					require.Equal(t, "assistant", gjson.GetBytes(body, "messages.1.role").String())
					require.Equal(t, "first-part", gjson.GetBytes(body, "messages.1.content.0.text").String())
				}
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"alias","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"test"}]}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			out := rec.Body.String()
			require.Equal(t, http.StatusOK, rec.Code, out)
			require.Equal(t, 1, strings.Count(out, "event: message_start"), out)
			require.Equal(t, 1, strings.Count(out, "event: content_block_start"), out)
			require.Equal(t, 1, strings.Count(out, "first-part"), out)
			want := []int64{1}
			if tc.enabled && tc.hasBackup {
				want = append(want, 2)
				require.Equal(t, 1, strings.Count(out, "second-part"), out)
				require.Equal(t, 1, strings.Count(out, "event: message_stop"), out)
				require.NotContains(t, out, `"type":"error"`)
			} else {
				require.NotContains(t, out, "second-part")
				require.NotContains(t, out, "event: message_stop")
				if tc.enabled {
					require.Equal(t, 1, strings.Count(out, `"type":"error"`), out)
				}
			}
			require.Equal(t, want, upstream.accountIDs)
			require.Equal(t, want, slots.selected)
			require.Equal(t, 1, rules.reads)
			require.NotEmpty(t, pool.queries)
			for _, query := range pool.queries {
				require.Equal(t, compositePoolQuery{compositeTestGroup, service.PlatformAnthropic}, query)
			}
			for _, sent := range upstream.outboundModel {
				require.Equal(t, model, sent)
			}
		})
	}
}

type compositePipeListener struct {
	address net.Addr
	conn    net.Conn
	done    chan struct{}
	once    sync.Once
}

func (l *compositePipeListener) Accept() (net.Conn, error) {
	if l.conn != nil {
		conn := l.conn
		l.conn = nil
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *compositePipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *compositePipeListener) Addr() net.Addr { return l.address }

func compositePipeClient(t *testing.T, router http.Handler) (*http.Client, <-chan struct{}) {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	listener := &compositePipeListener{address: serverConn.LocalAddr(), conn: serverConn, done: make(chan struct{})}
	finished := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		router.ServeHTTP(w, r)
	})}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(listener) }()
	var dialed atomic.Bool
	client := &http.Client{Transport: &http.Transport{DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
		if address != "route-test.invalid:80" || dialed.Swap(true) {
			return nil, errors.New("unexpected in-memory dial")
		}
		return clientConn, nil
	}}}
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
		_ = srv.Close()
		<-served
	})
	return client, finished
}
