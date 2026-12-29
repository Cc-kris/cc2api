package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiPoolModeRepoStub struct {
	AccountRepository
}

func newGeminiPoolModeAccount(extra map[string]any) *Account {
	creds := map[string]any{
		"api_key":   "test-key",
		"pool_mode": true,
	}
	for k, v := range extra {
		creds[k] = v
	}
	return &Account{
		ID:          720,
		Name:        "gemini-pool-acc",
		Platform:    PlatformGemini,
		Type:        AccountTypeAPIKey,
		Credentials: creds,
	}
}

func newGeminiPoolModeService(status int, body string, failoverAnyError bool) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamStub) {
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		},
	}
	cfg := &config.Config{}
	cfg.Gateway.FailoverOnAnyError = failoverAnyError
	svc := &GeminiMessagesCompatService{
		accountRepo:      &geminiPoolModeRepoStub{},
		httpUpstream:     httpStub,
		rateLimitService: NewRateLimitService(&geminiPoolModeRepoStub{}, nil, cfg, nil, nil),
		cfg:              cfg,
	}
	return svc, httpStub
}

func TestGeminiPoolModeDefaultsPreserved(t *testing.T) {
	acc := newGeminiPoolModeAccount(nil)
	// 本地基线硬性约束：默认重试次数 2（非上游 3），默认状态码 [400,401,403,429,502,503,504,529]。
	require.Equal(t, 2, acc.GetPoolModeRetryCount())
	for _, code := range []int{400, 401, 403, 429, 502, 503, 504, 529} {
		require.True(t, acc.IsPoolModeRetryableStatus(code), "local default should include %d", code)
	}
	require.False(t, acc.IsPoolModeRetryableStatus(500), "500 is not in local default retry status codes")
	require.False(t, acc.IsPoolModeRetryableStatus(404), "404 is not in local default retry status codes")
}

func TestGeminiPoolModeSkippedFailoverError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name              string
		failoverAnyError  bool
		account           *Account
		statusCode        int
		expectFailover    bool
		expectSameAccount bool
	}{
		{
			name:              "default_pool_500_failover_without_same_account_retry",
			account:           newGeminiPoolModeAccount(nil),
			statusCode:        500,
			expectFailover:    true,
			expectSameAccount: false,
		},
		{
			name:              "default_pool_429_failover_with_same_account_retry",
			account:           newGeminiPoolModeAccount(nil),
			statusCode:        429,
			expectFailover:    true,
			expectSameAccount: true,
		},
		{
			name:              "default_pool_502_failover_with_same_account_retry",
			account:           newGeminiPoolModeAccount(nil),
			statusCode:        502,
			expectFailover:    true,
			expectSameAccount: true,
		},
		{
			name:              "custom_retry_codes_500_enables_same_account_retry",
			account:           newGeminiPoolModeAccount(map[string]any{"pool_mode_retry_status_codes": []any{float64(500)}}),
			statusCode:        500,
			expectFailover:    true,
			expectSameAccount: true,
		},
		{
			name:              "explicit_excluded_502_no_failover_when_any_error_off",
			failoverAnyError:  false,
			account:           newGeminiPoolModeAccount(map[string]any{"pool_mode_retry_status_codes": []any{float64(429)}}),
			statusCode:        502,
			expectFailover:    false,
			expectSameAccount: false,
		},
		{
			name:              "explicit_excluded_502_failover_no_retry_when_any_error_on",
			failoverAnyError:  true,
			account:           newGeminiPoolModeAccount(map[string]any{"pool_mode_retry_status_codes": []any{float64(429)}}),
			statusCode:        502,
			expectFailover:    true,
			expectSameAccount: false,
		},
		{
			name:              "default_pool_400_with_any_error_on_retries_same_account",
			failoverAnyError:  true,
			account:           newGeminiPoolModeAccount(nil),
			statusCode:        400,
			expectFailover:    true,
			expectSameAccount: true,
		},
		{
			name: "non_pool_returns_nil",
			account: &Account{
				ID:       721,
				Platform: PlatformGemini,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"custom_error_codes_enabled": true,
					"custom_error_codes":         []any{float64(429)},
				},
			},
			statusCode:     500,
			expectFailover: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.FailoverOnAnyError = tt.failoverAnyError
			svc := &GeminiMessagesCompatService{cfg: cfg}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			body := []byte(`{"error":{"code":500,"message":"upstream error"}}`)
			failoverErr := svc.poolModeSkippedFailoverError(context.Background(), c, tt.account, tt.statusCode, body, "req-pool-1")

			if !tt.expectFailover {
				require.Nil(t, failoverErr)
				return
			}
			require.NotNil(t, failoverErr)
			require.Equal(t, tt.statusCode, failoverErr.StatusCode)
			require.Equal(t, GatewayFailureReasonPoolStatus, failoverErr.Reason)
			require.Equal(t, body, failoverErr.ResponseBody)
			require.Equal(t, tt.expectSameAccount, failoverErr.RetryableOnSameAccount)
			require.True(t, failoverErr.ShouldRetryNextAccount())
		})
	}
}

func TestGeminiPoolModeRetry_AllThreeForwardPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)

	forwarders := []struct {
		name string
		run  func(t *testing.T, svc *GeminiMessagesCompatService, acc *Account) (error, *httptest.ResponseRecorder)
	}{
		{
			name: "native",
			run: func(t *testing.T, svc *GeminiMessagesCompatService, acc *Account) (error, *httptest.ResponseRecorder) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(geminiTransportNativeReqBody))
				_, err := svc.ForwardNative(context.Background(), c, acc, "gemini-2.5-flash", "generateContent", false, []byte(geminiTransportNativeReqBody))
				return err, rec
			},
		},
		{
			name: "claude_compat",
			run: func(t *testing.T, svc *GeminiMessagesCompatService, acc *Account) (error, *httptest.ResponseRecorder) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				body := []byte(`{"model":"gemini-2.5-flash","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
				_, err := svc.Forward(context.Background(), c, acc, body)
				return err, rec
			},
		},
		{
			name: "chat_completions_compat",
			run: func(t *testing.T, svc *GeminiMessagesCompatService, acc *Account) (error, *httptest.ResponseRecorder) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				body := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
				_, err := svc.ForwardAsChatCompletions(context.Background(), c, acc, body)
				return err, rec
			},
		},
	}

	const errBody = `{"error":{"code":502,"message":"upstream temporary error"}}`

	for _, fw := range forwarders {
		t.Run(fw.name+"/default_pool_502_retryable_on_same_account", func(t *testing.T) {
			svc, upstream := newGeminiPoolModeService(http.StatusBadGateway, errBody, false)
			err, rec := fw.run(t, svc, newGeminiPoolModeAccount(nil))

			var fo *UpstreamFailoverError
			require.True(t, errors.As(err, &fo), "got %T: %v", err, err)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, http.StatusBadGateway, fo.StatusCode)
			require.Equal(t, GatewayFailureReasonPoolStatus, fo.Reason)
			require.True(t, fo.RetryableOnSameAccount)
			require.False(t, fo.SameAccountRetryBudgetExhausted)
			require.Zero(t, rec.Body.Len())
		})

		t.Run(fw.name+"/default_pool_500_failover_without_same_account_retry", func(t *testing.T) {
			svc, upstream := newGeminiPoolModeService(http.StatusInternalServerError, errBody, false)
			err, rec := fw.run(t, svc, newGeminiPoolModeAccount(nil))

			var fo *UpstreamFailoverError
			require.True(t, errors.As(err, &fo), "got %T: %v", err, err)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, http.StatusInternalServerError, fo.StatusCode)
			require.Equal(t, GatewayFailureReasonPoolStatus, fo.Reason)
			require.False(t, fo.RetryableOnSameAccount)
			require.Zero(t, rec.Body.Len())
		})

		t.Run(fw.name+"/custom_pool_500_retryable_on_same_account", func(t *testing.T) {
			svc, upstream := newGeminiPoolModeService(http.StatusInternalServerError, errBody, false)
			acc := newGeminiPoolModeAccount(map[string]any{
				"pool_mode_retry_status_codes": []any{float64(500)},
			})
			err, rec := fw.run(t, svc, acc)

			var fo *UpstreamFailoverError
			require.True(t, errors.As(err, &fo), "got %T: %v", err, err)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, GatewayFailureReasonPoolStatus, fo.Reason)
			require.True(t, fo.RetryableOnSameAccount)
			require.Zero(t, rec.Body.Len())
		})

		t.Run(fw.name+"/excluded_status_with_any_error_on_fails_over_without_retry", func(t *testing.T) {
			svc, upstream := newGeminiPoolModeService(http.StatusBadGateway, errBody, true)
			acc := newGeminiPoolModeAccount(map[string]any{
				"pool_mode_retry_status_codes": []any{},
			})
			err, rec := fw.run(t, svc, acc)

			var fo *UpstreamFailoverError
			require.True(t, errors.As(err, &fo), "got %T: %v", err, err)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, GatewayFailureReasonPoolStatus, fo.Reason)
			require.False(t, fo.RetryableOnSameAccount)
			require.Zero(t, rec.Body.Len())
		})

		t.Run(fw.name+"/excluded_status_with_any_error_off_writes_direct", func(t *testing.T) {
			svc, upstream := newGeminiPoolModeService(http.StatusBadGateway, errBody, false)
			acc := newGeminiPoolModeAccount(map[string]any{
				"pool_mode_retry_status_codes": []any{},
			})
			err, rec := fw.run(t, svc, acc)

			require.Error(t, err)
			var fo *UpstreamFailoverError
			require.False(t, errors.As(err, &fo))
			require.Equal(t, 1, upstream.calls)
			require.NotZero(t, rec.Body.Len())
		})
	}
}
