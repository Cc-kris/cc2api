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

func TestV06AC02SeedaceGroupDispatchAndVideoCreatePoll(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		groupID    int64 = 2
		accountID  int64 = 17
		videoPath        = "/v1/video/generations"
		taskID           = "ac02-fixture-task"
		createBody       = `{"model":"seedance-2.0-720","duration":4}`
		created          = `{"data":{"task_id":"ac02-fixture-task"}}`
		polled           = `{"data":{"status":"succeeded","video_url":"https://video.invalid/ac02.mp4"}}`
	)
	price := 0.03
	group := &service.Group{ID: groupID, Platform: service.PlatformSeedace, RateMultiplier: 1, VideoPrice720P: &price}
	key := &service.APIKey{ID: 3, UserID: 4, User: &service.User{ID: 4, Balance: 10}, GroupID: &group.ID, Group: group}
	accounts := ac02SeedaceAccounts{groupID: groupID, account: service.Account{
		ID: accountID, Platform: service.PlatformSeedace, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://seedace.invalid/v1", "api_key": "fixture-account-key"},
		Extra:       map[string]any{"url_relay_enabled": true},
	}}
	var calls []string
	upstream := ac02SeedaceUpstream{do: func(req *http.Request, id int64) (*http.Response, error) {
		require.Equal(t, accountID, id)
		require.Equal(t, "seedace.invalid", req.URL.Host)
		require.Equal(t, "Bearer fixture-account-key", req.Header.Get("Authorization"))
		call := req.Method + " " + req.URL.Path
		calls = append(calls, call)
		var status int
		var payload string
		switch call {
		case "POST " + videoPath:
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, createBody, string(body))
			status, payload = http.StatusAccepted, created
		case "GET " + videoPath + "/" + taskID:
			require.Nil(t, req.Body)
			status, payload = http.StatusOK, polled
		default:
			t.Fatalf("unexpected upstream call: %s", call)
		}
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(payload)),
		}, nil
	}}
	cfg := &config.Config{RunMode: config.RunModeStandard, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	settings := service.NewSettingService(ac02SeedaceSettings{}, cfg)
	billing := &ac02SeedaceBilling{}
	video := service.NewSeedaceVideoService(accounts, nil, billing, nil, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, nil, &service.DeferredService{}, nil, nil, upstream, cfg, settings)
	router := gin.New()
	RegisterGatewayRoutes(router, &handler.Handlers{
		Gateway:       &handler.GatewayHandler{},
		OpenAIGateway: &handler.OpenAIGatewayHandler{},
		SeedaceVideo:  handler.NewSeedaceVideoHandler(video),
	}, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
		c.Set(string(servermiddleware.ContextKeyAPIKey), key)
		c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: key.UserID})
		c.Next()
	}), nil, nil, nil, nil, cfg)

	request := func(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	openAIControl := newGatewayRoutesTestRouterForPlatform(service.PlatformOpenAI)
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		// An empty JSON object reaches the generic model validator for Seedace;
		// the zero-value OpenAI handler instead fails its dependency guard.
		w := request(router, http.MethodPost, path, `{}`)
		require.Equal(t, http.StatusBadRequest, w.Code, path)
		require.Equal(t, "model is required", gjson.GetBytes(w.Body.Bytes(), "error.message").String(), path)
		control := request(openAIControl, http.MethodPost, path, `{}`)
		require.Equal(t, http.StatusServiceUnavailable, control.Code, path)
		require.Equal(t, "Service temporarily unavailable", gjson.GetBytes(control.Body.Bytes(), "error.message").String(), path)
	}
	require.Empty(t, calls)

	w := request(router, http.MethodPost, videoPath, createBody)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.JSONEq(t, created, w.Body.String())
	require.Equal(t, 1, billing.calls, "create must submit one charge")
	id := gjson.GetBytes(w.Body.Bytes(), "data.task_id").String()
	w = request(router, http.MethodGet, videoPath+"/"+id, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, polled, w.Body.String())
	require.Equal(t, []string{"POST " + videoPath, "GET " + videoPath + "/" + taskID}, calls)
	require.Equal(t, 1, billing.calls, "poll must not submit another charge")
}

type ac02SeedaceAccounts struct {
	service.AccountRepository
	groupID int64
	account service.Account
}

func (r ac02SeedaceAccounts) ListSchedulableByGroupIDAndPlatform(_ context.Context, id int64, platform string) ([]service.Account, error) {
	if id != r.groupID || platform != service.PlatformSeedace {
		return nil, nil
	}
	return []service.Account{r.account}, nil
}

type ac02SeedaceSettings struct{ service.SettingRepository }

func (ac02SeedaceSettings) GetValue(_ context.Context, key string) (string, error) {
	if key != service.SettingKeySalesPricingResolverEnabled {
		return "", fmt.Errorf("unexpected setting: %s", key)
	}
	return "false", nil
}

type ac02SeedaceBilling struct{ calls int }

func (b *ac02SeedaceBilling) Apply(context.Context, *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	b.calls++
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

type ac02SeedaceUpstream struct {
	service.HTTPUpstream
	do func(*http.Request, int64) (*http.Response, error)
}

func (u ac02SeedaceUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	return u.do(req, accountID)
}
