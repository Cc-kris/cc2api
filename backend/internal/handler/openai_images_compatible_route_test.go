package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type compatibleImagesRouteUpstream struct {
	mu     sync.Mutex
	bodies [][]byte
	reqs   []*http.Request
}

func (u *compatibleImagesRouteUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	u.mu.Lock()
	u.reqs = append(u.reqs, r)
	u.bodies = append(u.bodies, body)
	u.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"compatible-route-test"}},
		Body:       io.NopCloser(strings.NewReader(`{"created":1710000000,"data":[{"b64_json":"aW1hZ2U="}]}`)),
	}, nil
}

func (u *compatibleImagesRouteUpstream) snapshot() ([]*http.Request, [][]byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]*http.Request(nil), u.reqs...), append([][]byte(nil), u.bodies...)
}

// V07-AC74：真实 handler + scheduler 路由。Gemini 兼容模型必须选中 API Key
// 账号；generation / JSON edit / multipart / 账号映射都透传解析后的模型；
// native-only / restricted / disabled 场景零上游调用、零 usage。
func TestCompatibleImagesRouteEndToEnd(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "gemini-3.1-flash-image"
	groupID := int64(9401)
	price := 0.17
	group := &service.Group{
		ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		AllowImageGeneration: true, RateMultiplier: 1,
		ImagePrice1K: &price, ImagePrice2K: &price, ImagePrice4K: &price,
	}
	for _, scenario := range []string{"generation", "json_edit", "multipart_edit", "account_mapping", "native_only", "restricted", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			requestModel := model
			if scenario == "account_mapping" {
				requestModel = "gpt-image-2"
			}
			accounts := []service.Account{
				{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Priority: 0, GroupIDs: []int64{groupID}, Credentials: map[string]any{"access_token": "unused-native-token"}},
				{ID: 2, Platform: service.PlatformOpenAI, Type: service.AccountTypeSetupToken, Status: service.StatusActive, Schedulable: true, Priority: 1, GroupIDs: []int64{groupID}, Credentials: map[string]any{"access_token": "unused-native-token"}},
				{ID: 3, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: 2, GroupIDs: []int64{groupID}, Credentials: map[string]any{"api_key": "fixture-image-key", "base_url": "https://compatible.example/v1"}},
			}
			if scenario == "native_only" {
				accounts = accounts[:2]
			}
			if scenario == "account_mapping" {
				accounts = accounts[2:]
			}
			if scenario == "restricted" {
				accounts = accounts[2:]
				accounts[0].Credentials["model_mapping"] = map[string]any{model: "gpt-5.5"}
			}
			if scenario == "account_mapping" {
				accounts[0].Credentials["model_mapping"] = map[string]any{requestModel: model}
			}
			requestGroup := *group
			if scenario == "disabled" {
				requestGroup.AllowImageGeneration = false
			}

			upstream := &compatibleImagesRouteUpstream{}
			usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
			cfg := &config.Config{}
			cfg.RunMode = config.RunModeSimple
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, &openAIWSInMemoryHTTPUpstream{client: &http.Client{Transport: upstream}},
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			cache := &concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			}
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
			key := &service.APIKey{
				ID: 9402, GroupID: &groupID, Group: &requestGroup,
				User: &service.User{ID: 9403, Status: service.StatusActive},
			}
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID})
			})
			router.POST("/v1/images/generations", h.Images)
			router.POST("/v1/images/edits", h.Images)

			endpoint, contentType := "/v1/images/generations", "application/json"
			body := []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw","size":"1024x1024"}`, requestModel))
			if scenario == "json_edit" {
				endpoint = "/v1/images/edits"
				body = []byte(fmt.Sprintf(`{"model":%q,"prompt":"draw","images":[{"image_url":"https://source.example/input.png"}]}`, requestModel))
			}
			if scenario == "multipart_edit" {
				endpoint = "/v1/images/edits"
				var buf bytes.Buffer
				writer := multipart.NewWriter(&buf)
				require.NoError(t, writer.WriteField("model", requestModel))
				require.NoError(t, writer.WriteField("prompt", "draw"))
				part, err := writer.CreateFormFile("image", "input.png")
				require.NoError(t, err)
				_, err = part.Write([]byte("fixture-image"))
				require.NoError(t, err)
				require.NoError(t, writer.Close())
				body, contentType = buf.Bytes(), writer.FormDataContentType()
			}
			request := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
			request.Header.Set("Content-Type", contentType)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, request)

			if scenario == "native_only" || scenario == "restricted" {
				require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
				reqs, _ := upstream.snapshot()
				require.Empty(t, reqs)
				require.Empty(t, usage.created)
				return
			}
			if scenario == "disabled" {
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				reqs, _ := upstream.snapshot()
				require.Empty(t, reqs)
				require.Empty(t, usage.created)
				return
			}

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "aW1hZ2U=")
			reqs, bodies := upstream.snapshot()
			require.Len(t, reqs, 1, "a compatible image request must reach exactly one API-key upstream")
			if scenario == "multipart_edit" {
				r := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodies[0]))
				r.Header.Set("Content-Type", reqs[0].Header.Get("Content-Type"))
				require.NoError(t, r.ParseMultipartForm(1<<20))
				require.Equal(t, model, r.FormValue("model"))
				file, _, err := r.FormFile("image")
				require.NoError(t, err)
				defer file.Close()
				data, err := io.ReadAll(file)
				require.NoError(t, err)
				require.Equal(t, "fixture-image", string(data))
			} else {
				require.Equal(t, model, gjson.GetBytes(bodies[0], "model").String())
			}
			select {
			case log := <-usage.created:
				require.Equal(t, 1, log.ImageCount)
				require.Equal(t, requestModel, log.RequestedModel)
				require.Equal(t, requestModel, log.Model)
			default:
				t.Fatal("compatible image request must record usage")
			}
		})
	}
}
