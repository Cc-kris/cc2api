package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type compactRetryFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
	once    sync.Once
}

func (r *compactRetryFlushRecorder) Flush() {
	r.ResponseRecorder.Flush()
	r.once.Do(func() { close(r.flushed) })
}

type compactRetryKeepaliveUpstream struct {
	service.HTTPUpstream
	waitForFlush <-chan struct{}
	accountIDs   []int64
	models       []string
}

func (u *compactRetryKeepaliveUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	u.accountIDs = append(u.accountIDs, id)
	u.models = append(u.models, gjson.GetBytes(body, "model").String())
	payload := `{"error":{"code":"content_policy","message":"final fixture rejection"}}`
	if len(u.models) == 1 {
		payload = `{"error":{"code":"model_not_found","message":"Model not found"}}`
		if u.waitForFlush != nil {
			select {
			case <-u.waitForFlush:
			case <-time.After(5 * time.Second):
				return nil, fmt.Errorf("handler did not flush the Compact keepalive")
			}
		}
	}
	return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
}

func TestOpenAICompactRetryHandlerKeepaliveCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		path      = "/v1/responses/compact"
		requested = "gpt-5.4"
		primary   = "gpt-5.4-primary-fixture"
		fallback  = "gpt-5.4-fallback-fixture"
	)
	for _, afterKeepalive := range []bool{false, true} {
		t.Run(fmt.Sprintf("after_keepalive=%t", afterKeepalive), func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Security.URLAllowlist.Enabled = true
			cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.example.test"}
			cfg.Gateway.MaxAccountSwitches = 2
			cfg.Gateway.FailoverOnAnyError = true
			rec := &compactRetryFlushRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
			upstream := &compactRetryKeepaliveUpstream{}
			if afterKeepalive {
				cfg.Gateway.StreamKeepaliveInterval = 1
				upstream.waitForFlush = rec.flushed
			}
			account := passthroughAPIKeyAccount(98152, 0, map[string]any{
				"api_protocol":          "responses",
				"model_mapping":         map[string]any{requested: primary},
				"compact_model_mapping": map[string]any{requested: fallback},
			})
			account.Extra["openai_passthrough"] = false
			account.Extra["openai_compact_supported"] = true
			group := &service.Group{ID: 4952, Platform: service.PlatformOpenAI, Status: service.StatusActive, FailoverOnAnyError: true}
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}},
				nil, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billingCache, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billingCache,
				service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			router := gin.New()
			router.POST(path, func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1952, GroupID: &group.ID, User: &service.User{ID: 1952, Status: service.StatusActive}, Group: group})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1952})
				h.Responses(c)
			})
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"`+requested+`","stream":true,"input":"fixture"}`)))

			payloads := ac13Payloads(rec.Body.String())
			require.Len(t, payloads, 1, rec.Body.String())
			require.Equal(t, "response.failed", gjson.Get(payloads[0], "type").String())
			require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
			if afterKeepalive {
				require.True(t, strings.HasPrefix(rec.Body.String(), ": keepalive\n\n"), rec.Body.String())
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, []string{primary}, upstream.models)
				require.Equal(t, []int64{account.ID}, upstream.accountIDs)
			} else {
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Equal(t, "content_policy", gjson.Get(payloads[0], "response.error.code").String())
				require.Equal(t, []string{primary, fallback}, upstream.models)
				require.Equal(t, []int64{account.ID, account.ID}, upstream.accountIDs)
			}
		})
	}
}
