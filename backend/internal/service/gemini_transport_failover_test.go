package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiTransportTempUnschedRepoStub struct {
	AccountRepository
	calls      int
	lastID     int64
	lastUntil  time.Time
	lastReason string
	returnErr  error
}

func (r *geminiTransportTempUnschedRepoStub) SetTempUnschedulable(_ context.Context, id int64, until time.Time, reason string) error {
	r.calls++
	r.lastID = id
	r.lastUntil = until
	r.lastReason = reason
	return r.returnErr
}

const geminiTransportNativeReqBody = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

func newGeminiTransportTestAccount() *Account {
	return &Account{
		ID:       700,
		Name:     "gemini-transport-acc",
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":   "test-key",
			"pool_mode": true,
		},
	}
}

func newGeminiTransportTestService(upstreamErr error) (*GeminiMessagesCompatService, *geminiCompatHTTPUpstreamStub, *geminiTransportTempUnschedRepoStub) {
	httpStub := &geminiCompatHTTPUpstreamStub{err: upstreamErr}
	repo := &geminiTransportTempUnschedRepoStub{}
	svc := &GeminiMessagesCompatService{
		accountRepo:  repo,
		httpUpstream: httpStub,
		cfg:          &config.Config{},
	}
	return svc, httpStub, repo
}

func newGeminiTransportNativeContext(t *testing.T, ctx context.Context) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(geminiTransportNativeReqBody))
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	c.Request = req
	return c, rec
}

func requireGeminiTransportFailoverErr(t *testing.T, err error) *UpstreamFailoverError {
	t.Helper()
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "传输层错误应返回 *UpstreamFailoverError，got %T: %v", err, err)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Equal(t, string(geminiTransportFailoverBody), string(failoverErr.ResponseBody))
	require.True(t, failoverErr.ShouldRetryNextAccount())
	require.False(t, failoverErr.RetryableOnSameAccount, "传输层错误不做同账号重试")
	return failoverErr
}

func TestClassifyUpstreamTransportError(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		persistent bool
	}{
		{"nil", nil, false},
		{"eof_transient", errors.New("EOF"), false},
		{"reset_transient", errors.New("read tcp 10.0.0.1:1234->1.2.3.4:443: connection reset by peer"), false},
		{"timeout_transient", errors.New("context deadline exceeded (Client.Timeout exceeded while awaiting headers)"), false},
		{"dns_temporary_transient", &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}, false},
		{"syscall_econnrefused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), true},
		{"syscall_ehostunreach", fmt.Errorf("dial: %w", syscall.EHOSTUNREACH), true},
		{"syscall_enetunreach", fmt.Errorf("dial: %w", syscall.ENETUNREACH), true},
		{"dns_not_found", &net.DNSError{Err: "no such host", Name: "dead.proxy", IsNotFound: true}, true},
		{"socks5_auth_failed", errors.New("socks connect tcp 1.2.3.4:1080: username/password authentication failed"), true},
		{"http_proxy_407", errors.New("proxyconnect tcp: Proxy Authentication Required"), true},
		{"string_connection_refused", errors.New("dial tcp 1.2.3.4:443: connect: connection refused"), true},
		{"string_no_route", errors.New("dial tcp 1.2.3.4:443: connect: no route to host"), true},
		{"string_network_unreachable", errors.New("dial tcp 1.2.3.4:443: connect: network is unreachable"), true},
		{"string_no_such_host", errors.New("lookup bad.proxy: no such host"), true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.persistent, classifyUpstreamTransportError(tc.err).Persistent)
		})
	}
}

func TestTempUnscheduleAccountForTransportError(t *testing.T) {
	account := newGeminiTransportTestAccount()

	t.Run("sets_10m_temp_unschedule", func(t *testing.T) {
		repo := &geminiTransportTempUnschedRepoStub{}
		before := time.Now()
		tempUnscheduleAccountForTransportError(context.Background(), repo, account, "connection refused")
		require.Equal(t, 1, repo.calls)
		require.Equal(t, account.ID, repo.lastID)
		require.Contains(t, repo.lastReason, "connection refused")
		require.WithinDuration(t, before.Add(10*time.Minute), repo.lastUntil, 5*time.Second)
	})

	t.Run("nil_repo_or_account_no_panic", func(t *testing.T) {
		require.NotPanics(t, func() {
			tempUnscheduleAccountForTransportError(context.Background(), nil, account, "err")
			tempUnscheduleAccountForTransportError(context.Background(), &geminiTransportTempUnschedRepoStub{}, nil, "err")
		})
	})

	t.Run("db_error_handled_gracefully", func(t *testing.T) {
		repo := &geminiTransportTempUnschedRepoStub{returnErr: errors.New("db unavailable")}
		require.NotPanics(t, func() {
			tempUnscheduleAccountForTransportError(context.Background(), repo, account, "connection refused")
		})
		require.Equal(t, 1, repo.calls)
	})
}

func TestGeminiForwardNative_TransientTransportErrorFailsOverWithoutRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name string
		err  error
	}{
		{"eof", errors.New(`Post "https://upstream/v1beta/models/gemini-2.5-flash:generateContent": EOF`)},
		{"connection_reset", errors.New("read tcp 10.0.0.1:1234->1.2.3.4:443: read: connection reset by peer")},
		{"upstream_timeout", context.DeadlineExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, httpStub, repo := newGeminiTransportTestService(tc.err)
			c, rec := newGeminiTransportNativeContext(t, context.Background())

			start := time.Now()
			result, err := svc.ForwardNative(context.Background(), c, newGeminiTransportTestAccount(),
				"gemini-2.5-flash", "generateContent", false, []byte(geminiTransportNativeReqBody))

			require.Nil(t, result)
			requireGeminiTransportFailoverErr(t, err)
			require.Equal(t, 1, httpStub.calls, "不应在同账号上退避重试")
			require.Less(t, time.Since(start), geminiRetryBaseDelay, "不应进入退避等待")
			require.Zero(t, repo.calls, "瞬时传输故障不应临时摘号")
			require.False(t, c.Writer.Written(), "换号场景不应写客户端响应")
			require.Zero(t, rec.Body.Len())

			raw, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok, "应记录 ops 上游错误事件")
			events := raw.([]*OpsUpstreamErrorEvent)
			require.Len(t, events, 1)
			require.Equal(t, "request_error", events[0].Kind)
			require.Equal(t, int64(700), events[0].AccountID)
			require.Zero(t, events[0].UpstreamStatusCode)
		})
	}
}

func TestGeminiForwardNative_PersistentTransportErrorEvictsAccountFor10Minutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name string
		err  error
	}{
		{"connection_refused", errors.New(`dial tcp 1.2.3.4:443: connect: connection refused`)},
		{"dns_not_found", &net.DNSError{Err: "no such host", Name: "bad.proxy", IsNotFound: true}},
		{"socks5_auth_failed", errors.New("socks connect tcp 1.2.3.4:1080: username/password authentication failed")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, httpStub, repo := newGeminiTransportTestService(tc.err)
			c, _ := newGeminiTransportNativeContext(t, context.Background())
			account := newGeminiTransportTestAccount()

			before := time.Now()
			_, err := svc.ForwardNative(context.Background(), c, account,
				"gemini-2.5-flash", "streamGenerateContent", true, []byte(geminiTransportNativeReqBody))

			requireGeminiTransportFailoverErr(t, err)
			require.Equal(t, 1, httpStub.calls)
			require.Equal(t, 1, repo.calls, "持久性传输故障应临时摘号")
			require.Equal(t, account.ID, repo.lastID)
			require.WithinDuration(t, before.Add(gatewayTransportErrorTempUnschedDuration), repo.lastUntil, 5*time.Second)
			require.False(t, c.Writer.Written())
		})
	}
}

func TestGeminiForwardNative_ClientCanceledDoesNotFailoverOrEvict(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("request_context_canceled_skips_ops_event", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		wrappedCancel := &url.Error{Op: "Post", URL: "https://upstream/v1beta/models/gemini-2.5-flash:generateContent", Err: context.Canceled}
		svc, httpStub, repo := newGeminiTransportTestService(wrappedCancel)
		c, _ := newGeminiTransportNativeContext(t, ctx)

		_, err := svc.ForwardNative(ctx, c, newGeminiTransportTestAccount(),
			"gemini-2.5-flash", "generateContent", false, []byte(geminiTransportNativeReqBody))

		require.ErrorIs(t, err, context.Canceled)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr), "客户端断开不应换号")
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, repo.calls, "客户端断开不应摘号")
		require.False(t, c.Writer.Written())
		_, recorded := c.Get(OpsUpstreamErrorsKey)
		require.False(t, recorded, "客户端主动断开不应记为上游故障")
	})

	t.Run("live_context_canceled_err_no_failover_no_evict", func(t *testing.T) {
		svc, httpStub, repo := newGeminiTransportTestService(context.Canceled)
		c, _ := newGeminiTransportNativeContext(t, context.Background())

		_, err := svc.ForwardNative(context.Background(), c, newGeminiTransportTestAccount(),
			"gemini-2.5-flash", "generateContent", false, []byte(geminiTransportNativeReqBody))

		require.ErrorIs(t, err, context.Canceled)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr))
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, repo.calls)
		require.False(t, c.Writer.Written())
	})

	t.Run("caller_deadline_exceeded_no_failover", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		svc, httpStub, repo := newGeminiTransportTestService(context.DeadlineExceeded)
		c, _ := newGeminiTransportNativeContext(t, ctx)

		_, err := svc.ForwardNative(ctx, c, newGeminiTransportTestAccount(),
			"gemini-2.5-flash", "generateContent", false, []byte(geminiTransportNativeReqBody))

		require.ErrorIs(t, err, context.DeadlineExceeded)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr))
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, repo.calls)
	})
}

func TestGeminiForwardNative_CountTokensTransportErrorFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("unbound_falls_back_to_local_estimate", func(t *testing.T) {
		svc, httpStub, _ := newGeminiTransportTestService(errors.New("EOF"))
		c, rec := newGeminiTransportNativeContext(t, context.Background())

		result, err := svc.ForwardNative(context.Background(), c, newGeminiTransportTestAccount(),
			"gemini-2.5-flash", "countTokens", false, []byte(geminiTransportNativeReqBody))

		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 1, httpStub.calls)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"totalTokens"`)
	})

	t.Run("canceled_does_not_fallback_to_estimate", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		svc, httpStub, _ := newGeminiTransportTestService(context.Canceled)
		c, rec := newGeminiTransportNativeContext(t, ctx)

		result, err := svc.ForwardNative(ctx, c, newGeminiTransportTestAccount(),
			"gemini-2.5-flash", "countTokens", false, []byte(geminiTransportNativeReqBody))

		require.Nil(t, result)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, rec.Body.Len())
	})

	t.Run("bound_cached_content_does_not_fallback_to_estimate", func(t *testing.T) {
		svc, httpStub, _ := newGeminiTransportTestService(errors.New("EOF"))
		boundCtx := WithGeminiCachedContentBound(context.Background(), &GeminiCachedContent{
			AccountID:    700,
			PublicID:     "pub1",
			UpstreamName: "cachedContents/up1",
		})
		c, rec := newGeminiTransportNativeContext(t, boundCtx)

		result, err := svc.ForwardNative(boundCtx, c, newGeminiTransportTestAccount(),
			"gemini-2.5-flash", "countTokens", false, []byte(geminiTransportNativeReqBody))

		require.Nil(t, result)
		requireGeminiTransportFailoverErr(t, err)
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, rec.Body.Len())
	})
}

func TestGeminiForward_TransportErrorFailsOverAndEvictsOnPersistent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gemini-2.5-flash","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`)

	t.Run("transient_reset_fails_over_without_evict", func(t *testing.T) {
		svc, httpStub, repo := newGeminiTransportTestService(errors.New("read tcp 10.0.0.1:1234->1.2.3.4:443: read: connection reset by peer"))
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

		result, err := svc.Forward(context.Background(), c, newGeminiTransportTestAccount(), body)

		require.Nil(t, result)
		requireGeminiTransportFailoverErr(t, err)
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, repo.calls)
		require.False(t, c.Writer.Written())
	})

	t.Run("persistent_refused_fails_over_and_evicts", func(t *testing.T) {
		svc, httpStub, repo := newGeminiTransportTestService(errors.New("dial tcp 1.2.3.4:443: connect: connection refused"))
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

		result, err := svc.Forward(context.Background(), c, newGeminiTransportTestAccount(), body)

		require.Nil(t, result)
		requireGeminiTransportFailoverErr(t, err)
		require.Equal(t, 1, httpStub.calls)
		require.Equal(t, 1, repo.calls)
		require.False(t, c.Writer.Written())
	})
}

func TestGeminiForwardAsChatCompletions_TransportErrorFailsOverAndEvictsOnPersistent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`)

	t.Run("transient_eof_fails_over_without_evict", func(t *testing.T) {
		svc, httpStub, repo := newGeminiTransportTestService(errors.New("EOF"))
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, newGeminiTransportTestAccount(), body)

		require.Nil(t, result)
		requireGeminiTransportFailoverErr(t, err)
		require.Equal(t, 1, httpStub.calls)
		require.Zero(t, repo.calls)
		require.False(t, c.Writer.Written())
	})

	t.Run("persistent_no_route_fails_over_and_evicts", func(t *testing.T) {
		svc, httpStub, repo := newGeminiTransportTestService(errors.New("dial tcp 1.2.3.4:443: connect: no route to host"))
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, newGeminiTransportTestAccount(), body)

		require.Nil(t, result)
		requireGeminiTransportFailoverErr(t, err)
		require.Equal(t, 1, httpStub.calls)
		require.Equal(t, 1, repo.calls)
		require.False(t, c.Writer.Written())
	})
}
