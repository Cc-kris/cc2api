package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type transportTempUnschedRepoStub struct {
	AccountRepository
	calls      int
	lastID     int64
	lastUntil  time.Time
	lastReason string
}

func (r *transportTempUnschedRepoStub) SetTempUnschedulable(_ context.Context, id int64, until time.Time, reason string) error {
	r.calls++
	r.lastID = id
	r.lastUntil = until
	r.lastReason = reason
	return nil
}

type failingGatewayHTTPUpstream struct {
	err   error
	calls int
}

func (u *failingGatewayHTTPUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	return nil, u.err
}

func (u *failingGatewayHTTPUpstream) DoWithTLS(_ *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.calls++
	return nil, u.err
}

func newTransportErrorTestGin(t *testing.T, path string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	return c, rec
}

func newTestAccountWithProxy(id int64, accType string, creds map[string]any) *Account {
	proxyID := int64(77)
	return &Account{
		ID:          id,
		Name:        "acc-proxy",
		Platform:    PlatformAnthropic,
		Type:        accType,
		Status:      StatusActive,
		Schedulable: true,
		ProxyID:     &proxyID,
		Proxy: &Proxy{
			ID:       proxyID,
			Name:     "tokyo-socks5",
			Protocol: "socks5",
			Host:     "127.0.0.1",
			Port:     1080,
		},
		Credentials: creds,
	}
}

func requireSingleOpsTransportEvent(t *testing.T, c *gin.Context, wantAccount *Account, wantURLSubstr string, wantPassthrough bool) *OpsUpstreamErrorEvent {
	t.Helper()
	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok, "Ops upstream error event should be recorded")
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 1)
	ev := events[0]
	require.Equal(t, wantAccount.Platform, ev.Platform)
	require.Equal(t, wantAccount.ID, ev.AccountID)
	require.Equal(t, wantAccount.Name, ev.AccountName)
	require.Equal(t, 0, ev.UpstreamStatusCode)
	require.Equal(t, "request_error", ev.Kind)
	require.Equal(t, wantPassthrough, ev.Passthrough)
	if wantURLSubstr != "" {
		require.Contains(t, ev.UpstreamURL, wantURLSubstr)
	}
	if wantAccount.ProxyID != nil && wantAccount.Proxy != nil {
		require.NotNil(t, ev.ProxyID)
		require.Equal(t, *wantAccount.ProxyID, *ev.ProxyID)
		require.Equal(t, wantAccount.Proxy.Name, ev.ProxyName)
	}
	return ev
}

// TestHandleUpstreamTransportError_TransientFailsOverWithoutEviction pins the
// contract for transient transport blips (EOF / connection reset): the request
// fails over to another account, the current account stays schedulable, Ops
// attribution is preserved, and nothing is written to the response.
func TestHandleUpstreamTransportError_TransientFailsOverWithoutEviction(t *testing.T) {
	repo := &transportTempUnschedRepoStub{}
	s := &GatewayService{accountRepo: repo}
	c, rec := newTransportErrorTestGin(t, "/v1/messages")
	account := newTestAccountWithProxy(149, AccountTypeAPIKey, nil)

	err := s.handleUpstreamTransportError(context.Background(), c, account,
		errors.New(`Post "http://upstream/v1/messages?beta=true": EOF`),
		OpsUpstreamErrorEvent{UpstreamURL: "http://upstream/v1/messages", Passthrough: true})

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Equal(t, string(gatewayTransportFailoverBody), string(failoverErr.ResponseBody))
	require.True(t, failoverErr.ShouldRetryNextAccount())
	require.True(t, failoverErr.SameAccountRetryBudgetExhausted, "transient transport failover must block same-account retry even under failover_on_any_error")
	require.Zero(t, repo.calls, "transient error must not evict account")
	require.False(t, c.Writer.Written(), "handler owns the response; service must not write on transport failover")
	require.Empty(t, rec.Body.String())

	requireSingleOpsTransportEvent(t, c, account, "http://upstream/v1/messages", true)
}

// TestHandleUpstreamTransportError_PersistentEvictsAccount pins the contract
// for durable faults (dead endpoint / DNS / proxy credentials): fail over AND
// temporarily unschedule the account for 10 minutes, regardless of OpenAI's
// V12-R03 disable_openai_transport_error_cooldown toggle.
func TestHandleUpstreamTransportError_PersistentEvictsAccount(t *testing.T) {
	dnsErr := &url.Error{
		Op:  "Post",
		URL: "https://api.anthropic.com/v1/messages",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{
			Err: "no such host", Name: "api.anthropic.com", IsNotFound: true,
		}},
	}
	cases := []struct {
		name               string
		err                error
		disableOpenAICool  bool
	}{
		{name: "connection_refused", err: errors.New(`dial tcp 1.2.3.4:443: connect: connection refused`)},
		{name: "dns_not_found_ignores_openai_toggle", err: dnsErr, disableOpenAICool: true},
		{name: "socks5_auth_failed_ignores_openai_toggle", err: errors.New(`socks connect: username/password authentication failed`), disableOpenAICool: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &transportTempUnschedRepoStub{}
			s := &GatewayService{
				accountRepo: repo,
				cfg: &config.Config{
					Gateway: config.GatewayConfig{
						DisableOpenAITransportErrorCooldown: tc.disableOpenAICool,
					},
				},
			}
			c, _ := newTransportErrorTestGin(t, "/v1/messages")
			account := newTestAccountWithProxy(149, AccountTypeAPIKey, nil)

			before := time.Now()
			err := s.handleUpstreamTransportError(context.Background(), c, account, tc.err, OpsUpstreamErrorEvent{
				UpstreamURL: "https://api.anthropic.com/v1/messages",
			})

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.Equal(t, 1, repo.calls, "persistent error must evict account even when OpenAI cooldown toggle is disabled")
			require.Equal(t, account.ID, repo.lastID)
			wantUntil := before.Add(gatewayTransportErrorTempUnschedDuration)
			require.WithinDuration(t, wantUntil, repo.lastUntil, time.Minute)
			require.True(t, strings.HasPrefix(repo.lastReason, "upstream transport error (proxy/network): "))
			require.False(t, c.Writer.Written())
			requireSingleOpsTransportEvent(t, c, account, "https://api.anthropic.com/v1/messages", false)
		})
	}
}

// TestHandleUpstreamTransportError_ClientCanceledNoOpsNoFailoverNoEviction pins
// that client cancellation short-circuits before Ops recording, failover, and
// eviction.
func TestHandleUpstreamTransportError_ClientCanceledNoOpsNoFailoverNoEviction(t *testing.T) {
	cases := []struct {
		name      string
		cancelCtx bool
		inErr     error
	}{
		{name: "direct_canceled", inErr: context.Canceled},
		{name: "wrapped_canceled", inErr: &url.Error{Op: "Post", URL: "https://api.anthropic.com/v1/messages", Err: context.Canceled}},
		{name: "canceled_request_context", cancelCtx: true, inErr: errors.New("connection refused")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &transportTempUnschedRepoStub{}
			s := &GatewayService{accountRepo: repo}
			c, _ := newTransportErrorTestGin(t, "/v1/messages")
			ctx := context.Background()
			if tc.cancelCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			account := newTestAccountWithProxy(149, AccountTypeAPIKey, nil)

			err := s.handleUpstreamTransportError(ctx, c, account, tc.inErr, OpsUpstreamErrorEvent{
				UpstreamURL: "https://api.anthropic.com/v1/messages",
			})

			var failoverErr *UpstreamFailoverError
			require.NotErrorAs(t, err, &failoverErr, "canceled client must not fail over")
			require.ErrorIs(t, err, tc.inErr)
			require.Zero(t, repo.calls, "canceled client must not evict account")
			_, hasOps := c.Get(OpsUpstreamErrorsKey)
			require.False(t, hasOps, "canceled client must not record Ops upstream error")
			require.False(t, c.Writer.Written())
		})
	}
}

// TestHandleUpstreamTransportError_UpstreamDeadlineStillFailsOver pins that an
// upstream-side timeout on a live request context is treated as transient
// failover, whereas a caller-expired deadline does not fail over.
func TestHandleUpstreamTransportError_UpstreamDeadlineStillFailsOver(t *testing.T) {
	t.Run("live_request_ctx_fails_over", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		s := &GatewayService{accountRepo: repo}
		c, _ := newTransportErrorTestGin(t, "/v1/messages")
		account := newTestAccountWithProxy(149, AccountTypeAPIKey, nil)

		err := s.handleUpstreamTransportError(context.Background(), c, account, context.DeadlineExceeded, OpsUpstreamErrorEvent{
			UpstreamURL: "https://api.anthropic.com/v1/messages",
		})

		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
		require.Zero(t, repo.calls)
		requireSingleOpsTransportEvent(t, c, account, "https://api.anthropic.com/v1/messages", false)
	})

	t.Run("expired_caller_ctx_no_failover", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		s := &GatewayService{accountRepo: repo}
		c, _ := newTransportErrorTestGin(t, "/v1/messages")
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		account := newTestAccountWithProxy(149, AccountTypeAPIKey, nil)

		err := s.handleUpstreamTransportError(ctx, c, account, context.DeadlineExceeded, OpsUpstreamErrorEvent{})

		var failoverErr *UpstreamFailoverError
		require.NotErrorAs(t, err, &failoverErr)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Zero(t, repo.calls)
	})
}

func TestForward_UpstreamTransportError_FailoverAndEviction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantEvicts int
	}{
		{name: "transient_eof", err: errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`), wantEvicts: 0},
		{name: "persistent_refused", err: errors.New(`dial tcp 10.0.0.1:443: connect: connection refused`), wantEvicts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &transportTempUnschedRepoStub{}
			upstream := &failingGatewayHTTPUpstream{err: tc.err}
			svc := &GatewayService{
				accountRepo:  repo,
				httpUpstream: upstream,
				cfg: &config.Config{
					Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
				},
			}
			account := newTestAccountWithProxy(301, AccountTypeAPIKey, map[string]any{
				"api_key":  "sk-ant-test",
				"base_url": "https://api.anthropic.com",
			})
			c, rec := newTransportErrorTestGin(t, "/v1/messages")
			body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
			parsed := &ParsedRequest{Body: body, Model: "claude-sonnet-4-5", Stream: false}

			res, err := svc.Forward(context.Background(), c, account, parsed)
			require.Nil(t, res)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.Equal(t, tc.wantEvicts, repo.calls)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
			requireSingleOpsTransportEvent(t, c, account, "https://api.anthropic.com/v1/messages", false)
		})
	}
}

func TestAnthropicPassthrough_UpstreamTransportError_FailoverAndEviction(t *testing.T) {
	repo := &transportTempUnschedRepoStub{}
	upstream := &failingGatewayHTTPUpstream{err: errors.New(`dial tcp 10.0.0.1:443: connect: connection refused`)}
	svc := &GatewayService{
		accountRepo:  repo,
		httpUpstream: upstream,
		cfg: &config.Config{
			Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
		},
	}
	account := newTestAccountWithProxy(302, AccountTypeAPIKey, map[string]any{
		"api_key":  "sk-ant-test",
		"base_url": "https://passthrough.example.com",
	})
	c, rec := newTransportErrorTestGin(t, "/v1/messages")

	res, err := svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, account, []byte(`{"model":"claude-sonnet-4-5"}`), "claude-sonnet-4-5", "claude-sonnet-4-5", false, time.Now())
	require.Nil(t, res)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Equal(t, 1, repo.calls)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
	requireSingleOpsTransportEvent(t, c, account, "https://passthrough.example.com/v1/messages", true)
}

func TestBedrock_UpstreamTransportError_FailoverAndEviction(t *testing.T) {
	repo := &transportTempUnschedRepoStub{}
	upstream := &failingGatewayHTTPUpstream{err: errors.New(`dial tcp 10.0.0.1:443: connect: connection refused`)}
	svc := &GatewayService{
		accountRepo:  repo,
		httpUpstream: upstream,
		cfg:          &config.Config{},
	}
	account := newTestAccountWithProxy(303, AccountTypeBedrock, map[string]any{
		"auth_mode":  "apikey",
		"api_key":    "bedrock-key",
		"aws_region": "us-east-1",
	})
	c, rec := newTransportErrorTestGin(t, "/v1/messages")

	resp, err := svc.executeBedrockUpstream(context.Background(), c, account, []byte(`{"messages":[]}`), "anthropic.claude-3-5-sonnet-20241022-v2:0", "us-east-1", false, nil, "bedrock-key", account.Proxy.URL())
	require.Nil(t, resp)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Equal(t, 1, repo.calls)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
	requireSingleOpsTransportEvent(t, c, account, "bedrock-runtime.us-east-1.amazonaws.com", false)
}

func TestForwardAsResponses_UpstreamTransportError_FailoverAndEviction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantEvicts int
	}{
		{name: "transient_eof", err: errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`), wantEvicts: 0},
		{name: "persistent_refused", err: errors.New(`dial tcp 10.0.0.1:443: connect: connection refused`), wantEvicts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &transportTempUnschedRepoStub{}
			upstream := &failingGatewayHTTPUpstream{err: tc.err}
			svc := &GatewayService{
				accountRepo:  repo,
				httpUpstream: upstream,
				cfg: &config.Config{
					Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
				},
			}
			account := newTestAccountWithProxy(304, AccountTypeAPIKey, map[string]any{
				"api_key":  "sk-ant-test",
				"base_url": "https://api.anthropic.com",
			})
			c, rec := newTransportErrorTestGin(t, "/v1/responses")
			body := []byte(`{"model":"claude-sonnet-4-5","input":"hello"}`)

			res, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
			require.Nil(t, res)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.Equal(t, tc.wantEvicts, repo.calls)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
			requireSingleOpsTransportEvent(t, c, account, "https://api.anthropic.com/v1/messages", false)
		})
	}
}

func TestForwardAsChatCompletions_UpstreamTransportError_FailoverAndEviction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantEvicts int
	}{
		{name: "transient_eof", err: errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`), wantEvicts: 0},
		{name: "persistent_refused", err: errors.New(`dial tcp 10.0.0.1:443: connect: connection refused`), wantEvicts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &transportTempUnschedRepoStub{}
			upstream := &failingGatewayHTTPUpstream{err: tc.err}
			svc := &GatewayService{
				accountRepo:  repo,
				httpUpstream: upstream,
				cfg: &config.Config{
					Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
				},
			}
			account := newTestAccountWithProxy(305, AccountTypeAPIKey, map[string]any{
				"api_key":  "sk-ant-test",
				"base_url": "https://api.anthropic.com",
			})
			c, rec := newTransportErrorTestGin(t, "/v1/chat/completions")
			body := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}`)

			res, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
			require.Nil(t, res)
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
			require.True(t, failoverErr.SameAccountRetryBudgetExhausted)
			require.Equal(t, tc.wantEvicts, repo.calls)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
			requireSingleOpsTransportEvent(t, c, account, "https://api.anthropic.com/v1/messages", false)
		})
	}
}

type rectifierSettingRepoStub struct {
	SettingRepository
}

func (rectifierSettingRepoStub) GetValue(_ context.Context, _ string) (string, error) {
	return "", ErrSettingNotFound
}

func (rectifierSettingRepoStub) GetMultiple(_ context.Context, _ []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type scriptedSequenceHTTPUpstream struct {
	responses []struct {
		resp *http.Response
		err  error
	}
	calls int
}

func (u *scriptedSequenceHTTPUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.next()
}

func (u *scriptedSequenceHTTPUpstream) DoWithTLS(_ *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.next()
}

func (u *scriptedSequenceHTTPUpstream) next() (*http.Response, error) {
	idx := u.calls
	u.calls++
	if idx >= len(u.responses) {
		return nil, errors.New("unexpected extra upstream call")
	}
	return u.responses[idx].resp, u.responses[idx].err
}

func hasOpsEventKind(c *gin.Context, kind string) bool {
	raw, ok := c.Get(OpsUpstreamErrorsKey)
	if !ok {
		return false
	}
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	if !ok {
		return false
	}
	for _, ev := range events {
		if ev != nil && ev.Kind == kind {
			return true
		}
	}
	return false
}

func TestForward_InternalRectifierRetries_UpstreamTransportErrorClassificationAndCancel(t *testing.T) {
	newServiceAndAccount := func(upstream HTTPUpstream, repo AccountRepository) (*GatewayService, *Account) {
		settingSvc := &SettingService{settingRepo: rectifierSettingRepoStub{}}
		svc := &GatewayService{
			accountRepo:    repo,
			httpUpstream:   upstream,
			settingService: settingSvc,
			cfg: &config.Config{
				Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
			},
		}
		acc := newTestAccountWithProxy(401, AccountTypeOAuth, map[string]any{
			"access_token": "tok-rectifier-test",
		})
		return svc, acc
	}

	http400 := func(msg string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"` + msg + `"}}`)),
		}
	}

	t.Run("thinking_signature_retry_persistent_evicts_and_preserves_400", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("Invalid signature in thinking block")},
				{err: errors.New(`dial tcp 10.0.0.1:443: connect: connection refused`)},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, rec := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode, "业务降级重试失败必须保留返回原 400 的语义")
		require.Contains(t, string(failoverErr.ResponseBody), "Invalid signature in thinking block")
		require.Equal(t, 2, upstream.calls)
		require.Equal(t, 1, repo.calls, "持久传输故障必须摘号")
		require.True(t, hasOpsEventKind(c, "signature_retry_request_error"))
		require.False(t, c.Writer.Written())
		_ = rec
	})

	t.Run("thinking_signature_retry_transient_keeps_schedulable_and_preserves_400", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("Invalid signature in thinking block")},
				{err: errors.New(`Post "https://api.anthropic.com/v1/messages": EOF`)},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, _ := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode)
		require.Equal(t, 2, upstream.calls)
		require.Zero(t, repo.calls, "瞬时传输故障不得摘号")
		require.True(t, hasOpsEventKind(c, "signature_retry_request_error"))
	})

	t.Run("thinking_signature_retry_canceled_skips_ops_and_eviction", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("Invalid signature in thinking block")},
				{err: context.Canceled},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, rec := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 2, upstream.calls)
		require.Zero(t, repo.calls, "客户端取消不得摘号")
		require.False(t, hasOpsEventKind(c, "signature_retry_request_error"), "客户端取消不得记传输错误 Ops")
		require.False(t, hasOpsEventKind(c, "http_error"), "客户端取消不得继续写入原 400 Ops")
		require.False(t, c.Writer.Written())
		require.Empty(t, rec.Body.String())
	})

	t.Run("tool_downgrade_retry_persistent_evicts_and_preserves_400", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("Invalid signature in thinking block")},
				{resp: http400("Invalid signature in tool_use block")},
				{err: errors.New(`dial tcp: lookup dead-proxy.invalid: no such host`)},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, rec := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode, "工具降级重试失败必须保留返回阶段一 400 的语义")
		require.Contains(t, string(failoverErr.ResponseBody), "Invalid signature in tool_use block")
		require.Equal(t, 3, upstream.calls)
		require.Equal(t, 1, repo.calls, "工具降级重试遇持久故障必须摘号")
		require.True(t, hasOpsEventKind(c, "signature_retry_tools_request_error"))
		require.False(t, c.Writer.Written())
		_ = rec
	})

	t.Run("tool_downgrade_retry_canceled_skips_ops_and_eviction", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("Invalid signature in thinking block")},
				{resp: http400("Invalid signature in tool_use block")},
				{err: &url.Error{Op: "Post", URL: "https://api.anthropic.com/v1/messages", Err: context.Canceled}},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, rec := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 3, upstream.calls)
		require.Zero(t, repo.calls)
		require.False(t, hasOpsEventKind(c, "signature_retry_tools_request_error"), "工具降级重试遇 context.Canceled 不得记 Ops")
		require.False(t, hasOpsEventKind(c, "http_error"))
		require.False(t, c.Writer.Written())
		require.Empty(t, rec.Body.String())
	})

	t.Run("budget_rectifier_retry_persistent_evicts_and_preserves_400", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("thinking.budget_tokens: Input should be greater than or equal to 1024")},
				{err: errors.New(`socks connect: username/password authentication failed`)},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, rec := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":512,"thinking":{"type":"enabled","budget_tokens":256},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode, "预算修正重试失败必须保留返回原 400 的语义")
		require.Contains(t, string(failoverErr.ResponseBody), "budget_tokens")
		require.Equal(t, 2, upstream.calls)
		require.Equal(t, 1, repo.calls, "预算修正重试遇持久故障必须摘号")
		require.True(t, hasOpsEventKind(c, "budget_rectifier_retry_request_error"))
		require.False(t, c.Writer.Written())
		_ = rec
	})

	t.Run("budget_rectifier_retry_canceled_skips_ops_and_eviction", func(t *testing.T) {
		repo := &transportTempUnschedRepoStub{}
		upstream := &scriptedSequenceHTTPUpstream{
			responses: []struct {
				resp *http.Response
				err  error
			}{
				{resp: http400("thinking.budget_tokens: Input should be greater than or equal to 1024")},
				{err: context.Canceled},
			},
		}
		svc, acc := newServiceAndAccount(upstream, repo)
		c, rec := newTransportErrorTestGin(t, "/v1/messages")
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":512,"thinking":{"type":"enabled","budget_tokens":256},"messages":[{"role":"user","content":"hi"}]}`)

		res, err := svc.Forward(context.Background(), c, acc, &ParsedRequest{Body: body, Model: "claude-sonnet-4-5"})
		require.Nil(t, res)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, 2, upstream.calls)
		require.Zero(t, repo.calls)
		require.False(t, hasOpsEventKind(c, "budget_rectifier_retry_request_error"))
		require.False(t, hasOpsEventKind(c, "http_error"))
		require.False(t, c.Writer.Written())
		require.Empty(t, rec.Body.String())
	})
}
