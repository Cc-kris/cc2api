package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGrokVideoCreate_AC57PreservesBillingModelInTaskBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		requestedModel = "grok-imagine-video-1.5"
		baseModel      = "grok-imagine-video"
		mappedModel    = "fixture-vendor-video"
		origin         = "https://video-forward-fixture.invalid"
		inputVideo     = `,"video":{"url":"https://input-fixture.invalid/clip.mp4"}`
		groupID        = int64(5700)
		keyID          = int64(5701)
		userID         = int64(5702)
		accountID      = int64(5703)
	)
	for _, tc := range []struct {
		name, path, billingModel, extra string
		reply, taskID                   string
		handler                         func(*OpenAIGatewayHandler, *gin.Context)
	}{
		{"text_generation", "/v1/videos/generations", requestedModel, "",
			`{"request_id":123456789,"id":"not-the-task","status":"pending"}`, "123456789", (*OpenAIGatewayHandler).GrokVideoGeneration},
		{"edit", "/v1/videos/edits", requestedModel, inputVideo,
			`{"request_id":"fixture-video-task","status":"pending"}`, "fixture-video-task", (*OpenAIGatewayHandler).GrokVideoEdit},
		{"extension", "/v1/videos/extensions", requestedModel, inputVideo,
			`{"data":{"request_id":"nested-task"},"video":{"id":"not-the-task"},"status":"pending"}`, "nested-task", (*OpenAIGatewayHandler).GrokVideoExtension},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gid := groupID
			newAccount := func(id int64, priority int, from, to string) service.Account {
				return service.Account{
					ID: id, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{gid}, Priority: priority,
					Credentials: map[string]any{
						"api_key": "fixture-video-key", "base_url": origin, "model_mapping": map[string]any{from: to},
					},
				}
			}
			wrongModel := baseModel
			if tc.billingModel == baseModel {
				wrongModel = requestedModel
			}
			accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{
				// A higher-priority account supports only the wrong model for this endpoint.
				newAccount(accountID+1, 1, wrongModel, "fixture-wrong-model"),
				newAccount(accountID, 2, tc.billingModel, mappedModel),
			}}
			rec := httptest.NewRecorder()
			repo := &ac57VideoBindingRepo{streamBillingUsageLogRepo: &streamBillingUsageLogRepo{}, bind: func(key, user int64, group *int64, task string, account int64, snapshot service.GrokVideoBillingSnapshot) {
				require.Empty(t, rec.Body.String(), "the task must be bound before exposing its success body")
				require.Equal(t, keyID, key)
				require.Equal(t, userID, user)
				require.NotNil(t, group)
				require.Equal(t, groupID, *group)
				require.Equal(t, tc.taskID, task)
				require.Equal(t, accountID, account)
				require.Equal(t, service.GrokVideoBillingSnapshot{
					Model: requestedModel, BillingModel: tc.billingModel, UpstreamModel: mappedModel, Resolution: "720p", Duration: 6,
				}, snapshot)
			}}
			var dispatches int
			upstream := ac57VideoUpstream(func(req *http.Request, proxy string, account int64, _ int) (*http.Response, error) {
				dispatches++
				require.Equal(t, accountID, account)
				require.Empty(t, proxy)
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, origin+tc.path, req.URL.String())
				require.Equal(t, "Bearer fixture-video-key", req.Header.Get("Authorization"))
				require.Equal(t, "application/json", req.Header.Get("Content-Type"))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.NoError(t, req.Body.Close())
				require.JSONEq(t, `{"model":"`+mappedModel+`","prompt":"fixture","resolution":"720p","duration":6`+tc.extra+`}`, string(body))
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.reply))}, nil
			})
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			cache := &concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			}
			concurrency := service.NewConcurrencyService(cache)
			gateway := service.NewOpenAIGatewayService(accounts, repo, nil, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
			router := gin.New()
			router.POST(tc.path, func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: keyID, GroupID: &gid, Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
					User: &service.User{ID: userID, Status: service.StatusActive},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 1})
				tc.handler(h, c)
			})
			body := `{"model":"` + requestedModel + `","prompt":"fixture","resolution":"720p","duration":6` + tc.extra + `}`
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.JSONEq(t, tc.reply, rec.Body.String())
			require.Equal(t, 1, dispatches)
			require.Equal(t, 1, repo.binds)
			require.Empty(t, repo.snapshot(), "pending video creation must not record usage")
		})
	}
}

type ac57VideoUpstream func(*http.Request, string, int64, int) (*http.Response, error)

func (u ac57VideoUpstream) Do(req *http.Request, proxy string, account int64, concurrency int) (*http.Response, error) {
	return u(req, proxy, account, concurrency)
}

func (u ac57VideoUpstream) DoWithTLS(req *http.Request, proxy string, account int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u(req, proxy, account, concurrency)
}

type ac57VideoBindingRepo struct {
	*streamBillingUsageLogRepo
	bind  func(int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot)
	binds int
}

func (r *ac57VideoBindingRepo) CreateGrokVideoTaskWithBilling(_ context.Context, key, user int64, group *int64, task string, account int64, snapshot service.GrokVideoBillingSnapshot) error {
	r.binds++
	r.bind(key, user, group, task, account, snapshot)
	return nil
}

func (*ac57VideoBindingRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*service.GrokVideoTaskBinding, error) {
	return nil, service.ErrUsageLogNotFound
}

func (*ac57VideoBindingRepo) ObserveGrokVideoTaskCompletion(context.Context, int64, int64, *int64, string, int64, time.Time) (time.Time, error) {
	panic("pending video creation must not observe completion")
}
