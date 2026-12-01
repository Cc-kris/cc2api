package routes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac150NonJSONRaw is the synthetic plain-text body a primary account returns
// with HTTP 200. It must never reach the client.
const ac150NonJSONRaw = "<html>ac150-routes-raw-plain-text-marker</html>"

// ac150NonJSONOK is a valid completed Responses JSON body from the backup account.
const ac150NonJSONOK = `{"id":"resp_ac150_nonjson_ok","object":"response","model":"gpt-5.5","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`

// ac150NonJSONUpstream answers each dispatch with the scripted response for
// its account and records the account and path of every dispatch. It is
// in-process only: no socket or listener is opened.
type ac150NonJSONUpstream struct {
	service.HTTPUpstream

	mu         sync.Mutex
	bodies     map[int64]string
	types      map[int64]string
	accountIDs []int64
	paths      []string
}

func (u *ac150NonJSONUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.accountIDs = append(u.accountIDs, accountID)
	u.paths = append(u.paths, req.URL.Path)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{u.types[accountID]}},
		Body:       io.NopCloser(strings.NewReader(u.bodies[accountID])),
	}, nil
}

// DoWithTLS serves the Anthropic API Key passthrough path with the same scripted responses.
func (u *ac150NonJSONUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *ac150NonJSONUpstream) dispatches() ([]int64, []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accountIDs...), append([]string(nil), u.paths...)
}

// newAC150NonJSONRouter wires the real RegisterGatewayRoutes with a primary and
// a backup OpenAI API-key account in one group. The primary answers with
// plain text and the backup with valid JSON. Middleware injects a synthetic
// API key and user subject.
func newAC150NonJSONRouter(t *testing.T, platform string, primary, backup service.Account, upstream *ac150NonJSONUpstream, counter **ac150CountingWriter) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 80
	group := &service.Group{ID: groupID, Platform: platform, Status: service.StatusActive, FailoverOnAnyError: true, AllowMessagesDispatch: true, RateMultiplier: 1, Hydrated: true}
	primary.GroupIDs = []int64{groupID}
	backup.GroupIDs = []int64{groupID}
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.FailoverOnAnyError = true
	cfg.Gateway.MaxAccountSwitches = 1
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	gatewayService := service.NewOpenAIGatewayService(
		&ac150AccountRepo{accounts: []service.Account{primary, backup}},
		nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	openAIHandler := handler.NewOpenAIGatewayHandler(gatewayService, service.NewConcurrencyService(nil), billingCache,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
	// The native Anthropic gateway serves /v1/messages when the group platform is Anthropic.
	nativeHandler := &handler.GatewayHandler{}
	if platform == service.PlatformAnthropic {
		nativeService := service.NewGatewayService(
			&ac150NativeAccountRepo{ac150AccountRepo: &ac150AccountRepo{accounts: []service.Account{primary, backup}}},
			&ac150GroupRepo{group: group}, nil, nil, nil, nil, nil, nil, cfg, nil,
			service.NewConcurrencyService(nil), service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCache,
			nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		)
		nativeHandler = handler.NewGatewayHandler(nativeService, nil, nil, nil, service.NewConcurrencyService(nil), billingCache,
			nil, nil, nil, nil, nil, nil, cfg, nil)
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		*counter = &ac150CountingWriter{ResponseWriter: c.Writer}
		c.Writer = *counter
		c.Next()
	})
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: nativeHandler, OpenAIGateway: openAIHandler},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			key := &service.APIKey{
				ID: 1921, UserID: 1921, GroupID: &groupID, Group: group,
				User: &service.User{ID: 1921, Status: service.StatusActive, Balance: 10},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1921})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)
	return router
}

// ac150NonJSONAccount builds a synthetic OpenAI API-key account. passthrough
// selects the API Key passthrough mode used by the Responses route.
func ac150NonJSONAccount(id int64, priority int, passthrough bool) service.Account {
	return service.Account{
		ID: id, Name: "ac150-nonjson-acct", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"},
		Extra:       map[string]any{"openai_passthrough": passthrough, "api_protocol": "responses"},
	}
}

// serveAC150NonJSON sends one non-streaming request through the router.
func serveAC150NonJSON(router *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestAC150RoutesResponsesPassthroughNonJSON2xxFailsOverToBackup drives
// /v1/responses through the registered routes. The primary API Key passthrough
// account returns HTTP 200 text/plain, so the gateway must switch to the backup
// and return its valid JSON once.
func TestAC150RoutesResponsesPassthroughNonJSON2xxFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9911), int64(9912)
	upstream := &ac150NonJSONUpstream{
		bodies: map[int64]string{primaryID: ac150NonJSONRaw, backupID: ac150NonJSONOK},
		types:  map[int64]string{primaryID: "text/plain", backupID: "application/json"},
	}
	var counter *ac150CountingWriter
	router := newAC150NonJSONRouter(t, service.PlatformOpenAI, ac150NonJSONAccount(primaryID, 0, true), ac150NonJSONAccount(backupID, 1, true), upstream, &counter)

	rec := serveAC150NonJSON(router, "/v1/responses", `{"model":"gpt-5.5","stream":false,"input":"AC150 routes synthetic"}`)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "primary non-JSON 2xx must dispatch exactly once to backup")
	require.Equal(t, []string{"/v1/responses", "/v1/responses"}, paths)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "resp_ac150_nonjson_ok", gjson.Get(rec.Body.String(), "id").String())
	require.NotContains(t, rec.Body.String(), ac150NonJSONRaw)
	require.True(t, gjson.Valid(rec.Body.String()), "client must receive one valid JSON body")
}

// ac150NativeAccountRepo adds the plural group-and-platforms lookup that the
// native Anthropic scheduler calls. The shared fake in this package does not
// implement it.
type ac150NativeAccountRepo struct {
	*ac150AccountRepo
}

func (r *ac150NativeAccountRepo) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]service.Account, error) {
	var out []service.Account
	for _, platform := range platforms {
		accounts, err := r.ListSchedulableByGroupIDAndPlatform(ctx, groupID, platform)
		if err != nil {
			return nil, err
		}
		out = append(out, accounts...)
	}
	return out, nil
}

// ac150GroupRepo returns the synthetic group for the native Anthropic gateway.
type ac150GroupRepo struct {
	service.GroupRepository
	group *service.Group
}

func (r *ac150GroupRepo) GetByID(_ context.Context, _ int64) (*service.Group, error) {
	return r.group, nil
}

func (r *ac150GroupRepo) GetByIDLite(_ context.Context, _ int64) (*service.Group, error) {
	return r.group, nil
}

// ac150NativeOK is a valid completed Anthropic Messages JSON body from the backup account.
const ac150NativeOK = `{"id":"msg_ac150_native_ok","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"recovered"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`

// ac150NativeAccount builds a synthetic native Anthropic API-key account with
// the Anthropic API Key passthrough mode enabled.
func ac150NativeAccount(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "ac150-native-acct", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-ant-synthetic", "base_url": "https://api.example.test"},
		Extra:       map[string]any{"anthropic_passthrough": true},
	}
}

// TestAC150RoutesMessagesNativeAPIKeyPassthroughNonJSON2xxFailsOverToBackup drives
// the native Anthropic /v1/messages route on an Anthropic group. The primary
// API Key passthrough account returns HTTP 200 text/plain. The gateway must
// dispatch once to the backup, and the client must get the backup's valid
// Anthropic Messages JSON in one write without the raw text.
func TestAC150RoutesMessagesNativeAPIKeyPassthroughNonJSON2xxFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9921), int64(9922)
	upstream := &ac150NonJSONUpstream{
		bodies: map[int64]string{primaryID: ac150NonJSONRaw, backupID: ac150NativeOK},
		types:  map[int64]string{primaryID: "text/plain", backupID: "application/json"},
	}
	var counter *ac150CountingWriter
	router := newAC150NonJSONRouter(t, service.PlatformAnthropic, ac150NativeAccount(primaryID, 0), ac150NativeAccount(backupID, 1), upstream, &counter)

	rec := serveAC150NonJSON(router, "/v1/messages", `{"model":"claude-sonnet-4-6","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"AC150 routes synthetic"}]}`)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "primary non-JSON 2xx must dispatch exactly once to backup")
	require.Equal(t, []string{"/v1/messages", "/v1/messages"}, paths)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "message", gjson.Get(rec.Body.String(), "type").String(), rec.Body.String())
	require.Equal(t, "msg_ac150_native_ok", gjson.Get(rec.Body.String(), "id").String())
	require.NotContains(t, rec.Body.String(), ac150NonJSONRaw)
	require.True(t, gjson.Valid(rec.Body.String()), "client must receive one valid JSON body")
	require.NotNil(t, counter)
	require.Equal(t, 1, counter.bodyWrites, "success must write exactly one body")
}

// TestAC150RoutesResponsesNonJSON2xxExhaustionSingleTerminal makes every
// account return HTTP 200 text/plain. The client must get one terminal error
// body, the raw text must not leak, and no account beyond the pool is dispatched.
func TestAC150RoutesResponsesNonJSON2xxExhaustionSingleTerminal(t *testing.T) {
	const primaryID, backupID = int64(9931), int64(9932)
	upstream := &ac150NonJSONUpstream{
		bodies: map[int64]string{primaryID: ac150NonJSONRaw, backupID: ac150NonJSONRaw},
		types:  map[int64]string{primaryID: "text/plain", backupID: "text/plain"},
	}
	var counter *ac150CountingWriter
	router := newAC150NonJSONRouter(t, service.PlatformOpenAI, ac150NonJSONAccount(primaryID, 0, true), ac150NonJSONAccount(backupID, 1, true), upstream, &counter)

	rec := serveAC150NonJSON(router, "/v1/responses", `{"model":"gpt-5.5","stream":false,"input":"AC150 routes synthetic"}`)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids)
	require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
	require.NotContains(t, rec.Body.String(), ac150NonJSONRaw)
	require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String(), rec.Body.String())
	require.NotNil(t, counter)
	require.Equal(t, 1, counter.bodyWrites, "exhaustion must write exactly one terminal body")
}
