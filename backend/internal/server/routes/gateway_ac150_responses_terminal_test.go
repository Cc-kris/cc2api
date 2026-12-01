package routes

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC150 wiring: a normal Responses request routed by RegisterGatewayRoutes must
// reach the handler terminal writer once, with no second-account dispatch.
func TestAC150GatewayRoutesResponsesSingleTerminal(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/responses"} {
		t.Run(path, func(t *testing.T) {
			rec, upstream := serveAC150ResponsesRoute(t, path)
			require.Equal(t, 1, upstream.calls, "terminal failure must not dispatch again")
			payloads := ac150Payloads(rec.Body.String())
			terminals := 0
			for _, payload := range payloads {
				switch gjson.Get(payload, "type").String() {
				case "response.completed", "response.failed", "response.incomplete":
					terminals++
				}
			}
			require.Equal(t, 1, terminals, rec.Body.String())
			require.NotEmpty(t, payloads, rec.Body.String())
			last := payloads[len(payloads)-1]
			require.Equal(t, "response.failed", gjson.Get(last, "type").String(), rec.Body.String())
			require.Equal(t, "resp_ac150_routes", gjson.Get(last, "response.id").String())
		})
	}
}

func serveAC150ResponsesRoute(t *testing.T, path string) (*httptest.ResponseRecorder, *ac150Upstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 77
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, FailoverOnAnyError: true}
	accounts := []service.Account{
		ac150Account(9701, 0),
		ac150Account(9702, 1),
	}
	for i := range accounts {
		accounts[i].GroupIDs = []int64{groupID}
	}
	upstream := &ac150Upstream{body: ac150Created("resp_ac150_routes", 60) + ac150Failed("resp_ac150_routes", 61)}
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

	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: openAIHandler},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			key := &service.APIKey{
				ID: 1901, UserID: 1901, GroupID: &groupID, Group: group,
				User: &service.User{ID: 1901, Status: service.StatusActive},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1901})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5.5","stream":true,"input":"AC150 routes synthetic"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec, upstream
}

func ac150Account(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "ac150-acct", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"},
		Extra:       map[string]any{"openai_passthrough": true, "api_protocol": "responses"},
	}
}

type ac150AccountRepo struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *ac150AccountRepo) ListByGroup(_ context.Context, groupID int64) ([]service.Account, error) {
	var out []service.Account
	for _, account := range r.accounts {
		for _, id := range account.GroupIDs {
			if id == groupID {
				out = append(out, account)
				break
			}
		}
	}
	return out, nil
}

func (r *ac150AccountRepo) ListSchedulableByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	var out []service.Account
	for _, account := range r.accounts {
		if account.Platform == platform {
			out = append(out, account)
		}
	}
	return out, nil
}

func (r *ac150AccountRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]service.Account, error) {
	return r.ListSchedulableByPlatform(ctx, platform)
}

func (r *ac150AccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			account := r.accounts[i]
			return &account, nil
		}
	}
	return nil, fmt.Errorf("account %d not found", id)
}

// ac150Upstream scripts one in-process SSE response with a terminal failure.
type ac150Upstream struct {
	service.HTTPUpstream
	body  string
	calls int
}

func (u *ac150Upstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.calls++
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func ac150Frame(data string) string { return "data: " + data + "\n\n" }

func ac150Created(id string, seq int) string {
	return ac150Frame(fmt.Sprintf(`{"type":"response.created","sequence_number":%d,"response":{"id":%q,"object":"response","created_at":1794848626,"status":"in_progress","output":[]}}`, seq, id))
}

func ac150Failed(id string, seq int) string {
	return ac150Frame(fmt.Sprintf(`{"type":"response.failed","sequence_number":%d,"response":{"id":%q,"object":"response","created_at":1794848626,"status":"failed","output":[],"error":{"code":"content_policy","message":"synthetic terminal failure"}}}`, seq, id))
}

func ac150Payloads(body string) []string {
	var result []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "data: ") {
			result = append(result, strings.TrimPrefix(line, "data: "))
		}
	}
	return result
}
