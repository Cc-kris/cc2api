package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type countTokensUpstream struct {
	t     *testing.T
	calls int
}

func (u *countTokensUpstream) Do(req *http.Request, proxyURL string, accountID int64, _ int) (*http.Response, error) {
	u.calls++
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, "https://tokens.example.test/custom/v1/responses/input_tokens", req.URL.String())
	require.Equal(u.t, "http://proxy.example.test:8080", proxyURL)
	require.EqualValues(u.t, 201, accountID)
	require.Equal(u.t, "Bearer synthetic-count-key", req.Header.Get("Authorization"))
	body, err := io.ReadAll(req.Body)
	require.NoError(u.t, err)
	require.Equal(u.t, "gpt-5.4", gjson.GetBytes(body, "model").String())
	require.True(u.t, gjson.GetBytes(body, "input").IsArray())
	for _, field := range []string{"messages", "max_tokens", "max_output_tokens", "stream"} {
		require.False(u.t, gjson.GetBytes(body, field).Exists(), field)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"input_tokens":42,"object":"response.input_tokens"}`))}, nil
}

func (u *countTokensUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

type countTokensBalanceUserRepo struct{ service.UserRepository }

func (countTokensBalanceUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Balance: 0}, nil
}

func newCountTokensTestHandler(
	t *testing.T,
	cfg *config.Config,
	upstream *countTokensUpstream,
	billing *service.BillingCacheService,
) (*OpenAIGatewayHandler, *int) {
	t.Helper()
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 201, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic-count-key", "base_url": "https://tokens.example.test/custom/v1"},
		Proxy:       &service.Proxy{Protocol: "http", Host: "proxy.example.test", Port: 8080},
	}}}
	attempts := 0
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { attempts++; return false, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { attempts++; return false, nil },
	})
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
	gateway := service.NewOpenAIGatewayService(accounts, usage, nil, nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	return h, &attempts
}

func newCountTokensContext(t *testing.T, body string, allow bool) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
	groupID := int64(1)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &groupID, User: &service.User{ID: 1, Status: service.StatusActive}, Group: &service.Group{
		ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		AllowMessagesDispatch:       allow,
		MessagesDispatchModelConfig: service.OpenAIMessagesDispatchModelConfig{SonnetMappedModel: "gpt-5.4"},
	}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 1})
	return c, w
}

func TestOpenAICountTokensDoesNotAcquireGenerationSlotsOrRecordUsage(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	upstream := &countTokensUpstream{t: t}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 201, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic-count-key", "base_url": "https://tokens.example.test/custom/v1"},
		Proxy:       &service.Proxy{Protocol: "http", Host: "proxy.example.test", Port: 8080},
	}}}
	var attempts int
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { attempts++; return false, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { attempts++; return false, nil },
	})
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	gateway := service.NewOpenAIGatewayService(accounts, usage, nil, nil, nil, nil, nil, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	groupID := int64(1)
	const canonical = `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}],"max_tokens":32}`
	const normalized = "\xef\xbb\xbf" + `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello` + "\t" + `world"}],"max_tokens":32}`
	for _, tc := range []struct {
		name, body string
		allow      bool
		want       int
	}{
		{"dispatch blocked", canonical, false, http.StatusForbidden},
		{"dispatch allowed", canonical, true, http.StatusOK},
		{"compatible JSON bytes", normalized, true, http.StatusOK},
		{"invalid structure", strings.TrimSuffix(normalized, "}"), true, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream.t = t
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(tc.body))
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &groupID, User: &service.User{ID: 1, Status: service.StatusActive}, Group: &service.Group{
				ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive,
				AllowMessagesDispatch:       tc.allow,
				MessagesDispatchModelConfig: service.OpenAIMessagesDispatchModelConfig{SonnetMappedModel: "gpt-5.4"},
			}})
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1, Concurrency: 1})
			before := upstream.calls
			h.CountTokens(c)
			require.Equal(t, tc.want, w.Code, w.Body.String())
			switch tc.want {
			case http.StatusOK:
				require.JSONEq(t, `{"input_tokens":42}`, w.Body.String())
				require.Equal(t, before+1, upstream.calls)
			case http.StatusBadRequest:
				require.Equal(t, "Failed to parse request body", gjson.Get(w.Body.String(), "error.message").String())
				require.Equal(t, before, upstream.calls)
			default:
				require.Equal(t, before, upstream.calls)
			}
			require.Zero(t, attempts)
			require.Empty(t, usage.created)
		})
	}
}

func TestOpenAICountTokensRequiresAPIKeyAndUserContext(t *testing.T) {
	h := &OpenAIGatewayHandler{}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4-5"}`))
	h.CountTokens(c)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Equal(t, "authentication_error", gjson.Get(w.Body.String(), "error.type").String())

	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4-5"}`))
	groupID := int64(1)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &groupID})
	h.CountTokens(c)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, "User context not found", gjson.Get(w.Body.String(), "error.message").String())
}

func TestOpenAICountTokensRequiresModelBeforeSelection(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	upstream := &countTokensUpstream{t: t}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	h, attempts := newCountTokensTestHandler(t, cfg, upstream, billing)

	c, w := newCountTokensContext(t, `{"messages":[{"role":"user","content":"hello"}]}`, true)
	h.CountTokens(c)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, "model is required", gjson.Get(w.Body.String(), "error.message").String())
	require.Zero(t, upstream.calls)
	require.Zero(t, *attempts)
}

// V07-AC143: billing eligibility is enforced before account selection and the
// upstream call; the failure uses the Anthropic error envelope.
func TestOpenAICountTokensBillingEligibilityBlocksBeforeSelection(t *testing.T) {
	cfg := &config.Config{}
	upstream := &countTokensUpstream{t: t}
	billing := service.NewBillingCacheService(nil, countTokensBalanceUserRepo{}, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	h, attempts := newCountTokensTestHandler(t, cfg, upstream, billing)

	c, w := newCountTokensContext(t, `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}`, true)
	h.CountTokens(c)

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, "billing_error", gjson.Get(w.Body.String(), "error.type").String())
	require.Contains(t, gjson.Get(w.Body.String(), "error.message").String(), "insufficient balance")
	require.Zero(t, upstream.calls)
	require.Zero(t, *attempts)
}
