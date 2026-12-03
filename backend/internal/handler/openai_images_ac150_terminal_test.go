package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type ac150ImageTransport func(*http.Request) (*http.Response, error)

func (f ac150ImageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenAIImages_AC150PreservesSingleUpstreamFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		endpoint = "/v1/images/generations"
		failure  = `{"type":"response.failed","response":{"id":"resp_fixture_blocked","status":"failed","error":{"type":"image_generation_user_error","code":"moderation_blocked","param":"prompt","message":"Synthetic image request rejected"}}}`
		partial  = `{"type":"response.image_generation_call.partial_image","partial_image_index":0,"partial_image_b64":"aW1hZ2U="}`
	)
	for _, tc := range []struct {
		name   string
		stream bool
	}{
		{"buffered", false},
		{"stream_after_partial", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatches := 0
			transport := ac150ImageTransport(func(r *http.Request) (*http.Response, error) {
				dispatches++
				require.Equal(t, http.MethodPost, r.Method)
				require.Equal(t, "https://chatgpt.com/backend-api/codex/responses", r.URL.String())
				require.Equal(t, "Bearer fixture-primary", r.Header.Get("Authorization"))
				defer func() { _ = r.Body.Close() }()
				wire, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.Equal(t, "image_generation", gjson.GetBytes(wire, "tools.0.type").String())
				sse := "event: response.failed\ndata: " + failure + "\n\n"
				if tc.stream {
					sse = "event: response.image_generation_call.partial_image\ndata: " + partial + "\n\n" + sse
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}, nil
			})
			accounts := []service.Account{
				{ID: 9041, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, Credentials: map[string]any{"access_token": "fixture-primary"}},
				{ID: 9042, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1, Credentials: map[string]any{"access_token": "fixture-backup"}},
			}
			cfg := &config.Config{}
			cfg.RunMode = config.RunModeSimple
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, &openAIWSInMemoryHTTPUpstream{client: &http.Client{Transport: transport}},
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			cache := &concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			}
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
			groupID := int64(9043)
			key := &service.APIKey{
				ID: 9044, GroupID: &groupID,
				Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true},
				User:  &service.User{ID: 9045, Status: service.StatusActive},
			}
			router := gin.New()
			router.POST(endpoint, func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})
				h.Images(c)
			})
			body := fmt.Sprintf(`{"model":"gpt-image-1","prompt":"a synthetic picture","stream":%t}`, tc.stream)
			request := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, request)

			require.Equal(t, 1, dispatches, "the classified failure must not switch accounts")
			require.Empty(t, usage.created, "a partial preview is not a billable finished image")
			const errorObject = `{"type":"image_generation_user_error","code":"moderation_blocked","param":"prompt","message":"Synthetic image request rejected"}`
			if !tc.stream {
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.JSONEq(t, `{"error":`+errorObject+`}`, rec.Body.String())
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			frames := strings.Split(strings.TrimSuffix(rec.Body.String(), "\n\n"), "\n\n")
			require.Len(t, frames, 2, "only a preview and the upstream error should be written")
			preview, ok := strings.CutPrefix(frames[0], "event: image_generation.partial_image\ndata: ")
			require.True(t, ok, "unexpected preview frame: %q", frames[0])
			require.Equal(t, "aW1hZ2U=", gjson.Get(preview, "b64_json").String())
			errData, ok := strings.CutPrefix(frames[1], "event: error\ndata: ")
			require.True(t, ok, "unexpected terminal frame: %q", frames[1])
			require.JSONEq(t, `{"type":"error","error":`+errorObject+`}`, errData)
		})
	}
}
