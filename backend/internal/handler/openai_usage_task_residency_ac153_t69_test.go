package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"weak"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	t69OpenAIUserAgent = "t69-http-snapshot/1.0"
	t69OpenAIClientIP  = "192.0.2.43"
)

// The synthetic transport records scalars only, so the test fixture itself
// cannot accidentally keep the forwarded upload alive.
type t69OpenAIUpstream struct {
	t       *testing.T
	path    string
	payload string
	calls   int
}

func (u *t69OpenAIUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls++
	require.Equal(u.t, "https://t69-http.invalid"+u.path, req.URL.String())
	size, err := io.Copy(io.Discard, req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	require.GreaterOrEqual(u.t, size, int64(t69ResidencyPromptBytes))
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"t69-http-upstream"}},
		Body:       io.NopCloser(strings.NewReader(u.payload)),
	}, nil
}

func (u *t69OpenAIUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func TestOpenAIHTTP_AC153T69UsageTaskResidencyAndSnapshot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, path, payload, responseID string
		serve                           func(*OpenAIGatewayHandler, *gin.Context)
		hasBillingPayloadHash           bool
	}{
		{
			name: "Responses", path: "/v1/responses", responseID: "resp_t69_http",
			payload: `{"id":"resp_t69_http","object":"response","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":17,"output_tokens":5}}`,
			serve:   (*OpenAIGatewayHandler).Responses, hasBillingPayloadHash: true,
		},
		{
			name: "Chat Completions", path: "/v1/chat/completions", responseID: "chatcmpl_t69_http",
			payload: `{"id":"chatcmpl_t69_http","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":5,"total_tokens":22}}`,
			serve:   (*OpenAIGatewayHandler).ChatCompletions,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Default.RateMultiplier = 1
			group := &service.Group{ID: 7952, Platform: service.PlatformOpenAI, Status: service.StatusActive}
			user := &service.User{ID: 7953, Status: service.StatusActive, Balance: 10}
			key := &service.APIKey{ID: 7954, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			account := service.Account{
				ID: 7955, Name: "t69-openai-http", GroupIDs: []int64{group.ID}, Platform: service.PlatformOpenAI,
				Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-token", "base_url": "https://t69-http.invalid"},
				Extra:       map[string]any{"openai_responses_supported": tc.path == "/v1/responses"},
			}
			upstream := &t69OpenAIUpstream{t: t, path: tc.path, payload: tc.payload}
			billingRepo := newStreamBillingRepo()
			usageRepo := &streamBillingUsageLogRepo{}
			billing := service.NewBillingCacheService(nil, snapshotBalanceUserRepo{}, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			svc := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}}, usageRepo, billingRepo, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			acquire := func(context.Context, int64, int, string) (bool, error) { return true, nil }
			cache := &concurrencyCacheMock{acquireUserSlotFn: acquire, acquireAccountSlotFn: acquire}
			pool, release := t69ResidencyParkedPool(t)
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, pool, nil, nil, cfg)

			before := t69ResidencyHeap()
			probe, payloadHash := t69ServeOpenAIHTTP(t, h, key, tc.path, tc.responseID, tc.serve)
			require.Equal(t, 1, upstream.calls)
			require.EqualValues(t, 2, pool.Stats().SubmittedTasks, "gate plus one usage task")
			require.Zero(t, pool.Stats().SuccessfulTasks)
			_, calls := billingRepo.snapshot()
			require.Zero(t, calls)
			require.Empty(t, usageRepo.snapshot())

			delta := int64(t69ResidencyHeap()) - int64(before)
			t.Logf("queued heap delta = %d bytes for a %d-byte prompt", delta, t69ResidencyPromptBytes)
			require.Nil(t, probe.ctx.Value(), "queued task retains the gin context")
			require.Nil(t, probe.req.Value(), "queued task retains the HTTP request")
			require.Less(t, delta, int64(t69ResidencyPromptBytes/2), "queued task retains a large request buffer")

			release()
			pool.Stop()
			require.EqualValues(t, 2, pool.Stats().SuccessfulTasks)
			require.Zero(t, pool.Stats().FailedTasks)
			applied, calls := billingRepo.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, applied, 1)
			require.Equal(t, key.ID, applied[0].APIKeyID)
			require.Equal(t, account.ID, applied[0].AccountID)
			if tc.hasBillingPayloadHash {
				require.Equal(t, payloadHash, applied[0].RequestPayloadHash)
			} else {
				// The OpenAI Chat handler historically uses the usage fingerprint without a body hash.
				require.Empty(t, applied[0].RequestPayloadHash)
			}
			logs := usageRepo.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, applied[0].RequestID, logs[0].RequestID)
			require.Equal(t, 17, logs[0].InputTokens)
			require.Equal(t, 5, logs[0].OutputTokens)
			require.NotNil(t, logs[0].UserAgent)
			require.NotNil(t, logs[0].IPAddress)
			require.Equal(t, t69OpenAIUserAgent, *logs[0].UserAgent)
			require.Equal(t, t69OpenAIClientIP, *logs[0].IPAddress)
		})
	}
}

func t69ServeOpenAIHTTP(t *testing.T, h *OpenAIGatewayHandler, key *service.APIKey, path, responseID string, serve func(*OpenAIGatewayHandler, *gin.Context)) (t69ResidencyProbe, string) {
	t.Helper()
	prefix, suffix := `{"model":"gpt-5.4","stream":false,"input":"`, `"}`
	if path == "/v1/chat/completions" {
		prefix, suffix = `{"model":"gpt-5.4","stream":false,"messages":[{"role":"user","content":"`, `"}]}`
	}
	body := prefix + strings.Repeat("p", t69ResidencyPromptBytes) + suffix
	expectedHash := service.HashUsageRequestPayload([]byte(body))
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", t69OpenAIUserAgent)
	req.RemoteAddr = t69OpenAIClientIP + ":4567"
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set(string(middleware.ContextKeyAPIKey), key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID, Concurrency: 1})

	serve(h, c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), responseID)
	c.Request.Header.Set("User-Agent", "modified-after-submit")
	c.Request.RemoteAddr = "203.0.113.77:4567"
	return t69ResidencyProbe{ctx: weak.Make(c), req: weak.Make(c.Request)}, expectedHash
}
