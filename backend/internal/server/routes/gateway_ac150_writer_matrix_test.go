package routes

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac150WriterUpstream answers every upstream dispatch with one scripted HTTP
// error and records the account and path of each dispatch. It is in-process
// only: no socket or listener is opened.
type ac150WriterUpstream struct {
	service.HTTPUpstream
	status int

	mu         sync.Mutex
	accountIDs []int64
	paths      []string
}

func (u *ac150WriterUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.accountIDs = append(u.accountIDs, accountID)
	u.paths = append(u.paths, req.URL.Path)
	u.mu.Unlock()
	body := `{"error":{"message":"synthetic upstream failure","type":"server_error","code":"synthetic_upstream"}}`
	return &http.Response{
		StatusCode: u.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

// ac150CountingWriter counts body Write calls that reach the gin response
// writer. A second error write from any failover branch shows up here.
type ac150CountingWriter struct {
	gin.ResponseWriter
	bodyWrites int
}

func (w *ac150CountingWriter) Write(b []byte) (int, error) {
	w.bodyWrites++
	return w.ResponseWriter.Write(b)
}

func (w *ac150CountingWriter) WriteString(s string) (int, error) {
	w.bodyWrites++
	return w.ResponseWriter.WriteString(s)
}

// newAC150WriterRouter wires the real RegisterGatewayRoutes with two OpenAI
// API-key accounts in one group. Every upstream dispatch returns status.
func newAC150WriterRouter(t *testing.T, status int) (*gin.Engine, *ac150WriterUpstream, **ac150CountingWriter) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 78
	group := &service.Group{
		ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		FailoverOnAnyError: true, AllowImageGeneration: true,
	}
	accounts := []service.Account{
		ac150Account(9801, 0),
		ac150Account(9802, 1),
	}
	for i := range accounts {
		accounts[i].GroupIDs = []int64{groupID}
	}
	upstream := &ac150WriterUpstream{status: status}
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.FailoverOnAnyError = true
	cfg.Gateway.MaxAccountSwitches = 2
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	gatewayService := service.NewOpenAIGatewayService(
		&ac150AccountRepo{accounts: accounts},
		nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	openAIHandler := handler.NewOpenAIGatewayHandler(gatewayService, service.NewConcurrencyService(nil), billingCache,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)

	var counter *ac150CountingWriter
	router := gin.New()
	router.Use(func(c *gin.Context) {
		counter = &ac150CountingWriter{ResponseWriter: c.Writer}
		c.Writer = counter
		c.Next()
	})
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: openAIHandler},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			key := &service.APIKey{
				ID: 1902, UserID: 1902, GroupID: &groupID, Group: group,
				User: &service.User{ID: 1902, Status: service.StatusActive},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1902})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)
	return router, upstream, &counter
}

// TestAC150WriterMatrixUpstreamErrorSingleWrite drives the registered routes
// through two failing accounts and checks that the gateway writes one error.
func TestAC150WriterMatrixUpstreamErrorSingleWrite(t *testing.T) {
	// For non-pool accounts a 429 gets one dispatch per account on Responses
	// passthrough, but Chat and Images currently apply two same-account retries.
	endpoints := []struct {
		name          string
		path          string
		upstreamPath  string
		perAccount429 int
		body          func(stream bool) string
	}{
		{"responses", "/v1/responses", "/v1/responses", 1, func(s bool) string {
			return fmt.Sprintf(`{"model":"gpt-5.5","stream":%t,"input":"AC150 writer matrix synthetic"}`, s)
		}},
		{"responses-alias", "/responses", "/v1/responses", 1, func(s bool) string {
			return fmt.Sprintf(`{"model":"gpt-5.5","stream":%t,"input":"AC150 writer matrix synthetic"}`, s)
		}},
		{"chat", "/v1/chat/completions", "/v1/responses", 3, func(s bool) string {
			return fmt.Sprintf(`{"model":"gpt-5.5","stream":%t,"messages":[{"role":"user","content":"AC150 writer matrix synthetic"}]}`, s)
		}},
		{"images", "/v1/images/generations", "/v1/images/generations", 3, func(s bool) string {
			return fmt.Sprintf(`{"model":"gpt-image-2","prompt":"AC150 writer matrix synthetic","n":1,"stream":%t}`, s)
		}},
	}
	cases := []struct {
		upstream   int
		wantStatus int
		wantType   string
	}{
		{http.StatusInternalServerError, http.StatusBadGateway, "upstream_error"},
		{http.StatusTooManyRequests, http.StatusTooManyRequests, "rate_limit_error"},
	}
	for _, ep := range endpoints {
		for _, tc := range cases {
			for _, stream := range []bool{false, true} {
				name := fmt.Sprintf("%s/upstream_%d/stream_%t", ep.name, tc.upstream, stream)
				t.Run(name, func(t *testing.T) {
					router, upstream, counter := newAC150WriterRouter(t, tc.upstream)
					req := httptest.NewRequest(http.MethodPost, ep.path, strings.NewReader(ep.body(stream)))
					req.Header.Set("Content-Type", "application/json")
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					perAccount := 1
					if tc.upstream == http.StatusTooManyRequests {
						perAccount = ep.perAccount429
					}
					var wantAccounts []int64
					for _, id := range []int64{9801, 9802} {
						for i := 0; i < perAccount; i++ {
							wantAccounts = append(wantAccounts, id)
						}
					}
					require.Equal(t, wantAccounts, upstream.accountIDs, "dispatch sequence, then failover stops")
					require.Len(t, upstream.paths, len(wantAccounts))
					for _, path := range upstream.paths {
						require.Equal(t, ep.upstreamPath, path, "upstream path for %s", ep.path)
					}
					require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
					require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
					require.NotNil(t, *counter)
					require.Equal(t, 1, (*counter).bodyWrites, "exactly one error body write")
					require.True(t, gjson.Valid(rec.Body.String()), rec.Body.String())
					require.Equal(t, tc.wantType, gjson.Get(rec.Body.String(), "error.type").String(), rec.Body.String())
				})
			}
		}
	}
}
