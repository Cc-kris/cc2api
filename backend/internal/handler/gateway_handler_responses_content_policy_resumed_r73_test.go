package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac149CPThirdAccountID is the unused third account. It has a successful script, so any
// dispatch to it is visible as a call count rather than as a silent pass.
const ac149CPThirdAccountID int64 = 14973

// ac149CPPolicyBody is an explicit content policy rejection with error.code set.
const ac149CPPolicyBody = `{"error":{"code":"content_policy_violation","message":"synthetic content policy fixture"}}`

// ac149CPStep is one scripted HTTP response for an account.
type ac149CPStep struct {
	status int
	body   string
}

// ac149CPUpstream serves one scripted status and body per account and call. A call past
// the last script repeats it. An account without a script fails the dispatch.
type ac149CPUpstream struct {
	mu    sync.Mutex
	steps map[int64][]ac149CPStep
	calls map[int64]int
}

func (u *ac149CPUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if req != nil && req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
	}
	idx := u.calls[accountID]
	u.calls[accountID]++
	steps := u.steps[accountID]
	if len(steps) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	step := steps[idx]
	contentType := "text/event-stream"
	if step.status >= http.StatusBadRequest {
		contentType = "application/json"
	}
	header := http.Header{"Content-Type": []string{contentType}}
	return &http.Response{StatusCode: step.status, Header: header, Body: io.NopCloser(strings.NewReader(step.body))}, nil
}

func (u *ac149CPUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *ac149CPUpstream) callCount(accountID int64) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[accountID]
}

// ac149CPHarness wires the real GatewayHandler and GatewayService to the status-aware
// upstream, with three accounts in one group. Nothing here opens a socket.
type ac149CPHarness struct {
	handler  *GatewayHandler
	upstream *ac149CPUpstream
	billing  *streamBillingRepo
	usage    *streamBillingUsageLogRepo
	group    *service.Group
	apiKey   *service.APIKey
	cleanup  func()
}

// newAC149CPHarness builds the three-account group. anyError sets FailoverOnAnyError on both
// the global config and the group, so the any-error policy is the only failover trigger.
func newAC149CPHarness(t *testing.T, anyError bool, steps map[int64][]ac149CPStep) *ac149CPHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	groupID := int64(7004)
	accounts := []*service.Account{
		newStreamBillingAccount(ac149FirstAccountID, groupID, 1),
		newStreamBillingAccount(ac149FallbackAccountID, groupID, 2),
		newStreamBillingAccount(ac149CPThirdAccountID, groupID, 3),
	}
	for _, account := range accounts {
		account.AccountGroups = []service.AccountGroup{{AccountID: account.ID, GroupID: groupID}}
	}
	group := &service.Group{
		ID:                 groupID,
		Hydrated:           true,
		Platform:           service.PlatformAnthropic,
		Status:             service.StatusActive,
		RateMultiplier:     1,
		FailoverOnAnyError: anyError,
	}

	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.MaxLineSize = 1 << 20
	cfg.Gateway.FailoverOnAnyError = anyError
	cfg.Gateway.FailoverSameAccountRetries = 0
	cfg.Gateway.StreamDataIntervalTimeout = 1

	upstream := &ac149CPUpstream{steps: steps, calls: map[int64]int{}}
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}

	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)
	gwSvc := service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: group}, usageRepo, billingRepo,
		nil, nil, nil, nil, cfg, schedulerSnapshot, nil,
		service.NewBillingService(cfg, nil), &service.RateLimitService{}, billingCacheSvc,
		nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)

	h := &GatewayHandler{
		gatewayService:      gwSvc,
		billingCacheService: billingCacheSvc,
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{
			acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
				return true, nil
			},
		}), SSEPingFormatClaude, 0),
		maxAccountSwitches:       3,
		maxAccountSwitchesGemini: 3,
		cfg:                      cfg,
	}

	apiKey := &service.APIKey{
		ID:      8004,
		UserID:  9004,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9004, Concurrency: 10, Balance: 10, Status: service.StatusActive},
		Group:   group,
	}
	return &ac149CPHarness{
		handler:  h,
		upstream: upstream,
		billing:  billingRepo,
		usage:    usageRepo,
		group:    group,
		apiKey:   apiKey,
		cleanup:  billingCacheSvc.Stop,
	}
}

// serveAC149CP sends one /v1/responses stream request through the real handler.
func serveAC149CP(h *ac149CPHarness, body, requestID string) (*httptest.ResponseRecorder, *gin.Context) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, requestID)
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Responses(c)
	return rec, c
}

// ac149CPPrimaryPrefix is the output-then-end attempt: text "ALPHA " with no terminal event.
// Like the R73 explicit-error fixture, it is a recoverable interruption, so the gateway resumes.
var ac149CPPrimaryPrefix = ac149R73ResumeAttemptOne

// ac149CPCompleteFallback is a complete successful Anthropic stream for the third account.
var ac149CPCompleteFallback = ac149R73CompleteStream

// TestGatewayHandlerResponses_AC149CPPreOutputPolicyRejectionIsNotRetried covers the control
// case: the first account rejects with content_policy_violation before any output. The
// gateway must return that status once as JSON, dispatch to no other account, and write nothing else.
func TestGatewayHandlerResponses_AC149CPPreOutputPolicyRejectionIsNotRetried(t *testing.T) {
	h := newAC149CPHarness(t, true, map[int64][]ac149CPStep{
		ac149FirstAccountID:    {{status: http.StatusBadRequest, body: ac149CPPolicyBody}},
		ac149FallbackAccountID: {{status: http.StatusOK, body: ac149CPCompleteFallback}},
		ac149CPThirdAccountID:  {{status: http.StatusOK, body: ac149CPCompleteFallback}},
	})
	t.Cleanup(h.cleanup)

	rec, _ := serveAC149CP(h, `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-ac149-cp-pre-output")

	require.Equal(t, http.StatusBadRequest, rec.Code, "pre-output policy rejection must keep its HTTP status, body: %q", rec.Body.String())
	require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "got %q", rec.Header().Get("Content-Type"))
	require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
	require.Zero(t, h.upstream.callCount(ac149FallbackAccountID), "content policy rejection must not fail over")
	require.Zero(t, h.upstream.callCount(ac149CPThirdAccountID), "content policy rejection must not fail over")
	require.NotContains(t, rec.Body.String(), "event: ", "a pre-output rejection must not write SSE")
	require.JSONEq(t, `{"error":{"code":"server_error","message":"synthetic content policy fixture"}}`, rec.Body.String())
}

// TestGatewayHandlerResponses_AC149CPResumedPolicyRejectionWritesOneFailed covers the target
// case: the primary account emits "ALPHA " and ends, the resumed attempt on the second account
// returns HTTP 400 with error.code content_policy_violation, and the third account is unused.
// The gateway must keep the committed SSE, add no raw JSON, and end with one response.failed.
func TestGatewayHandlerResponses_AC149CPResumedPolicyRejectionWritesOneFailed(t *testing.T) {
	h := newAC149CPHarness(t, true, map[int64][]ac149CPStep{
		ac149FirstAccountID:    {{status: http.StatusOK, body: ac149CPPrimaryPrefix}},
		ac149FallbackAccountID: {{status: http.StatusBadRequest, body: ac149CPPolicyBody}},
		ac149CPThirdAccountID:  {{status: http.StatusOK, body: ac149CPCompleteFallback}},
	})
	t.Cleanup(h.cleanup)

	rec, c := serveAC149CP(h, `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-ac149-cp-resumed")
	wire := rec.Body.String()

	require.Equal(t, http.StatusOK, rec.Code, "committed stream keeps 200, wire: %q", wire)
	require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "committed stream must stay SSE, got %q", rec.Header().Get("Content-Type"))
	require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
	require.Equal(t, 1, h.upstream.callCount(ac149FallbackAccountID), "the policy rejection on the resumed attempt is one dispatch")
	require.Zero(t, h.upstream.callCount(ac149CPThirdAccountID), "policy rejection must not fail over to the third account")

	require.Contains(t, wire, "ALPHA ", "committed text must reach the client, wire: %q", wire)
	require.NotContains(t, wire, "content_policy_violation", "upstream policy error must not leak to the client, wire: %q", wire)
	require.NotContains(t, wire, "response.completed", "no success terminal, wire: %q", wire)
	require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)

	// Check the entire wire: extracting only data lines would miss standalone JSON.
	stream, terminated := strings.CutSuffix(wire, "\n\n")
	require.True(t, terminated, "unterminated SSE frame: %q", wire)
	var last string
	for i, frame := range strings.Split(stream, "\n\n") {
		eventLine, dataLine, found := strings.Cut(frame, "\n")
		require.True(t, found, "frame %d has no data line: %q", i, frame)
		event, eventOK := strings.CutPrefix(eventLine, "event: ")
		data, dataOK := strings.CutPrefix(dataLine, "data: ")
		require.True(t, eventOK && dataOK && !strings.Contains(data, "\n"), "malformed SSE frame %d: %q", i, frame)
		require.True(t, gjson.Valid(data), "invalid data in frame %d: %q", i, data)
		require.Equal(t, event, gjson.Get(data, "type").String(), "frame %d", i)
		sequence := gjson.Get(data, "sequence_number")
		require.Equal(t, gjson.Number, sequence.Type, "missing numeric sequence in frame %d: %q", i, frame)
		require.EqualValues(t, i, sequence.Int(), "sequence gap in frame %d: %q", i, frame)
		last = data
	}
	require.Equal(t, "response.failed", gjson.Get(last, "type").String(), "wire: %q", wire)
	require.Equal(t, "msg_A", gjson.Get(last, "response.id").String(), "failed event must reuse the original id, wire: %q", wire)

	require.Equal(t, "Upstream rejected the continuation", gjson.Get(last, "response.error.message").String())
	attempts := usageUpstreamAttemptsSnapshot(c)
	require.Len(t, attempts, 1, "retain the interrupted attempt's observed usage")
	require.Equal(t, ac149FirstAccountID, attempts[0].AccountID)
	require.EqualValues(t, 11, attempts[0].InputTokens)
	require.EqualValues(t, 1, attempts[0].OutputTokens)
}
