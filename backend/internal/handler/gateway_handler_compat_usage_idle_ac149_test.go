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
	"testing/synctest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac149UsageScript is one scripted upstream response. With stallAfter set, the body
// yields body and then blocks in Read until the gateway closes it, so only the
// stream data interval timer can end the read (an in-process idle, no sockets).
type ac149UsageScript struct {
	body       string
	stallAfter bool
	// readErr, when set, is returned by the first Read after body instead of EOF.
	readErr error
	// onStall, when set, runs once on the first Read after body, before the stall or
	// readErr. The gateway only issues that read after it has finished writing the
	// preceding lines, so a hook here observes a point with no in-flight downstream write.
	onStall func()
}

// ac149UsageStallBody yields its scripted prefix, then returns readErr or blocks until Close.
type ac149UsageStallBody struct {
	reader  *strings.Reader
	release chan struct{}
	once    sync.Once
	readErr error
	onStall func()
}

func (b *ac149UsageStallBody) Read(p []byte) (int, error) {
	if b.reader.Len() > 0 {
		return b.reader.Read(p)
	}
	if b.onStall != nil {
		hook := b.onStall
		b.onStall = nil
		hook()
	}
	if b.readErr != nil {
		return 0, b.readErr
	}
	<-b.release
	return 0, io.EOF
}

func (b *ac149UsageStallBody) Close() error {
	b.once.Do(func() { close(b.release) })
	return nil
}

// ac149UsageUpstream serves scripted bodies per account and counts calls. An account
// without a script fails the request, so an unexpected fallback is visible as a count.
// Each account serves its scripts in order; a call past the last script repeats it.
type ac149UsageUpstream struct {
	mu      sync.Mutex
	scripts map[int64][]ac149UsageScript
	calls   map[int64]int
}

func (u *ac149UsageUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if req != nil && req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
	}
	idx := u.calls[accountID]
	u.calls[accountID]++
	steps := u.scripts[accountID]
	if len(steps) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if idx >= len(steps) {
		idx = len(steps) - 1
	}
	script := steps[idx]
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	header.Set("X-Request-Id", "upstream-req-ac149-usage")
	var body io.ReadCloser = io.NopCloser(strings.NewReader(script.body))
	if script.stallAfter || script.readErr != nil || script.onStall != nil {
		body = &ac149UsageStallBody{
			reader:  strings.NewReader(script.body),
			release: make(chan struct{}),
			readErr: script.readErr,
			onStall: script.onStall,
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: body}, nil
}

func (u *ac149UsageUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *ac149UsageUpstream) callCount(accountID int64) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[accountID]
}

const (
	ac149FirstAccountID    int64 = 14971
	ac149FallbackAccountID int64 = 14972
	ac149FallbackSSE             = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fallback\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
)

// ac149UsageHarness wires the real GatewayHandler and GatewayService to the scripted
// upstream and in-memory billing and usage-log repositories. Nothing here opens a socket.
type ac149UsageHarness struct {
	handler  *GatewayHandler
	upstream *ac149UsageUpstream
	billing  *streamBillingRepo
	usage    *streamBillingUsageLogRepo
	group    *service.Group
	apiKey   *service.APIKey
	cleanup  func()
}

// newAC149UsageHarness mirrors newStreamBillingHarnessWithRepositories, but serves
// scripted bodies that can stall after their prefix and sets a 1 second data interval.
func newAC149UsageHarness(t *testing.T, anyError bool, scripts map[int64]ac149UsageScript) *ac149UsageHarness {
	t.Helper()
	steps := make(map[int64][]ac149UsageScript, len(scripts))
	for id, script := range scripts {
		steps[id] = []ac149UsageScript{script}
	}
	return newAC149UsageHarnessSteps(t, anyError, steps)
}

// newAC149UsageHarnessSteps is newAC149UsageHarness with an ordered script list per account,
// for flows that span more than one upstream attempt.
func newAC149UsageHarnessSteps(t *testing.T, anyError bool, scripts map[int64][]ac149UsageScript) *ac149UsageHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	groupID := int64(7003)
	accounts := []*service.Account{
		newStreamBillingAccount(ac149FirstAccountID, groupID, 1),
		newStreamBillingAccount(ac149FallbackAccountID, groupID, 2),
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

	upstream := &ac149UsageUpstream{scripts: scripts, calls: map[int64]int{}}
	billingRepo := newStreamBillingRepo()
	usageRepo := &streamBillingUsageLogRepo{}

	schedulerSnapshot := service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: accounts}, nil, nil, nil, nil)
	// Admission is out of scope for this harness, as in the existing streamBilling harness.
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
		ID:      8001,
		UserID:  9001,
		GroupID: &groupID,
		Status:  service.StatusActive,
		User:    &service.User{ID: 9001, Concurrency: 10, Balance: 10, Status: service.StatusActive},
		Group:   group,
	}
	return &ac149UsageHarness{
		handler:  h,
		upstream: upstream,
		billing:  billingRepo,
		usage:    usageRepo,
		group:    group,
		apiKey:   apiKey,
		cleanup:  billingCacheSvc.Stop,
	}
}

// Upstream Anthropic SSE with exact usage: input 11 and output 1 at message_start,
// then output 7 at message_delta. Expected billed tokens are input 11 and output 7.
const ac149MessageStartUsage = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ac149_usage\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\n"

const ac149MessageDeltaOutput = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"\"},\"usage\":{\"output_tokens\":7}}\n\n"

// Usage-only message_delta with no message_start: the Responses converter emits no events for it.
const ac149MessageDeltaUsageOnly = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"\"},\"usage\":{\"input_tokens\":11,\"output_tokens\":7}}\n\n"

// serveAC149Usage sends one request through the real handler, with a synthetic client request id.
func serveAC149Usage(t *testing.T, h *ac149UsageHarness, path, body, requestID string, handle func(*GatewayHandler, *gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, requestID)
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	handle(h.handler, c)
	return rec
}

// TestGatewayHandlerResponses_AC149StreamingUsageWithoutMessageStartIdleWritesJSON502
// is the reachable branch: the Responses streaming converter emits nothing for a
// usage-only message_delta, so the writer stays uncommitted while usage is observed.
// Expect one JSON 502 with no SSE frame, one billing command and one usage log with
// the exact observed tokens (mock repository capture, not SQL settlement).
func TestGatewayHandlerResponses_AC149StreamingUsageWithoutMessageStartIdleWritesJSON502(t *testing.T) {
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: ac149MessageDeltaUsageOnly, stallAfter: true},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/responses", `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-ac149-usage-resp-stream", func(gh *GatewayHandler, c *gin.Context) {
			gh.Responses(c)
		})

		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"),
			"uncommitted idle 502 must replace the SSE content type, got %q", rec.Header().Get("Content-Type"))
		wire := rec.Body.String()
		require.True(t, gjson.Valid(wire), "idle 502 must be one valid JSON object: %q", wire)
		require.NotContains(t, wire, "event: ")
		require.NotContains(t, wire, "data: ")
		require.NotContains(t, wire, "response.completed")
		require.NotContains(t, wire, "msg_fallback")
		require.Equal(t, "Upstream stream data interval timeout", gjson.Get(wire, "error.message").String())
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 7, applied[0].OutputTokens)

		logs := h.usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, 11, logs[0].InputTokens)
		require.Equal(t, 7, logs[0].OutputTokens)
		require.Equal(t, applied[0].RequestID, logs[0].RequestID)
	})
}

// TestGatewayHandlerCompat_AC149ChatStreamingMessageStartUsageIdleStaysCommitted is the
// closest reachable control for Chat. Every non-ping Chat event flushes, so usage
// observed from message_start commits a 200 SSE before the idle. The gateway must not
// rewrite that as a JSON 502, must not fail over, and must bill the observed tokens.
func TestGatewayHandlerCompat_AC149ChatStreamingMessageStartUsageIdleStaysCommitted(t *testing.T) {
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: ac149MessageStartUsage + ac149MessageDeltaOutput, stallAfter: true},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "fixture-ac149-usage-chat-stream", func(gh *GatewayHandler, c *gin.Context) {
			gh.ChatCompletions(c)
		})

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"),
			"committed Chat stream must not become a JSON 502, got %q", rec.Header().Get("Content-Type"))
		require.NotContains(t, wire, "msg_fallback")
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 7, applied[0].OutputTokens)

		logs := h.usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, 11, logs[0].InputTokens)
		require.Equal(t, 7, logs[0].OutputTokens)
	})
}

// TestGatewayHandlerCompat_AC149BufferedUsageThenIdleBillsObservedTokens covers the
// buffered (stream:false) handlers. Usage is observed and the writer is uncommitted when
// the idle hits. The buffered idle returns the observed usage as a non-stream result, and
// the handler bills it once with stream=false. The writer stays a single JSON 502.
func TestGatewayHandlerCompat_AC149BufferedUsageThenIdleBillsObservedTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		path string
		body string
		call func(*GatewayHandler, *gin.Context)
	}{
		{
			name: "responses buffered",
			path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-6","stream":false,"input":"hello"}`,
			call: func(gh *GatewayHandler, c *gin.Context) { gh.Responses(c) },
		},
		{
			name: "chat buffered",
			path: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hello"}]}`,
			call: func(gh *GatewayHandler, c *gin.Context) { gh.ChatCompletions(c) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
				ac149FirstAccountID:    {body: ac149MessageStartUsage + ac149MessageDeltaOutput, stallAfter: true},
				ac149FallbackAccountID: {body: ac149FallbackSSE},
			})
			t.Cleanup(h.cleanup)

			synctest.Test(t, func(t *testing.T) {
				rec := serveAC149Usage(t, h, tc.path, tc.body, "fixture-ac149-usage-buffered", tc.call)

				require.Equal(t, http.StatusBadGateway, rec.Code)
				wire := rec.Body.String()
				require.True(t, gjson.Valid(wire), "buffered idle must be one valid JSON 502: %q", wire)
				require.NotContains(t, wire, "event: response.failed")
				require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID), "buffered idle must not fail over")
				require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

				applied, calls := h.billing.snapshot()
				require.Equal(t, 1, calls, "observed usage must be billed once before the idle error")
				require.Len(t, applied, 1)
				require.Equal(t, 11, applied[0].InputTokens)
				require.Equal(t, 7, applied[0].OutputTokens)

				logs := h.usage.snapshot()
				require.Len(t, logs, 1)
				require.Equal(t, 11, logs[0].InputTokens)
				require.Equal(t, 7, logs[0].OutputTokens)
				require.False(t, logs[0].Stream, "buffered request must record stream=false")
				require.NotEmpty(t, applied[0].RequestID)
				require.Equal(t, applied[0].RequestID, logs[0].RequestID, "billing and usage log must share one request id")
			})
		})
	}
}

// TestGatewayHandlerCompat_AC149BufferedZeroUsageIdleBillsNothing keeps the zero-usage
// buffered timeout as zero records: no billing command and no usage log, one JSON 502,
// and no fallback.
func TestGatewayHandlerCompat_AC149BufferedZeroUsageIdleBillsNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: "event: ping\ndata: {\"type\":\"ping\"}\n\n", stallAfter: true},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/responses", `{"model":"claude-sonnet-4-6","stream":false,"input":"hello"}`, "fixture-ac149-zero-usage-buffered", func(gh *GatewayHandler, c *gin.Context) {
			gh.Responses(c)
		})

		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.True(t, gjson.Valid(rec.Body.String()), "must be one valid JSON 502: %q", rec.Body.String())
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		_, calls := h.billing.snapshot()
		require.Zero(t, calls, "zero observed usage must not be billed")
		require.Empty(t, h.usage.snapshot(), "zero observed usage must not write a usage log")
	})
}

// ac149R73DataFrames returns the payload of every SSE data line in wire, in order.
func ac149R73DataFrames(wire string) []string {
	var out []string
	for _, frame := range strings.Split(strings.TrimSpace(wire), "\n\n") {
		for _, line := range strings.Split(frame, "\n") {
			if payload, ok := strings.CutPrefix(line, "data: "); ok {
				out = append(out, payload)
			}
		}
	}
	return out
}

// TestGatewayHandlerCompat_R73ChatCommittedIdleWritesErrorFrame is output-then-stall on
// Chat streaming. The role chunk commits a 200 SSE, the upstream then stalls with no
// terminal, so the gateway must end the still-online stream with exactly one Chat error
// frame. It must not synthesize [DONE] or a stop chunk, and must not fail over.
func TestGatewayHandlerCompat_R73ChatCommittedIdleWritesErrorFrame(t *testing.T) {
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: ac149MessageStartUsage + ac149MessageDeltaOutput, stallAfter: true},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, "fixture-r73-chat-committed-idle", func(gh *GatewayHandler, c *gin.Context) {
			gh.ChatCompletions(c)
		})

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "committed stream must stay SSE, got %q", rec.Header().Get("Content-Type"))
		frames := ac149R73DataFrames(wire)
		require.NotEmpty(t, frames, "wire: %q", wire)
		last := frames[len(frames)-1]
		require.Equal(t, "stream_timeout", gjson.Get(last, "error.type").String(), "last frame must be the Chat error, wire: %q", wire)
		require.Contains(t, gjson.Get(last, "error.message").String(), "idle")
		require.Equal(t, 1, strings.Count(wire, `"error":`), "exactly one error frame, wire: %q", wire)
		require.NotContains(t, wire, "[DONE]")
		require.NotContains(t, wire, `"finish_reason":"stop"`)
		require.NotContains(t, wire, "msg_fallback")
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 7, applied[0].OutputTokens)

		logs := h.usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, 11, logs[0].InputTokens)
		require.Equal(t, 7, logs[0].OutputTokens)
		require.True(t, logs[0].Stream, "streaming request must record stream=true")
	})
}

// ac149R73ResponsesPrefix is output-then-stall for Responses: message_start with usage,
// a text block whose delta commits the 200 SSE, then a usage-only message_delta with no
// stop_reason, so no terminal is ever sent.
const ac149R73ResponsesPrefix = ac149MessageStartUsage +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
	ac149MessageDeltaOutput

// TestGatewayHandlerResponses_R73CommittedIdleWritesResponseFailed is output-then-stall
// on Responses streaming. The committed stream must end with one response.failed that
// reuses the response id of response.created, continues sequence_number without a gap,
// and never emits response.completed.
func TestGatewayHandlerResponses_R73CommittedIdleWritesResponseFailed(t *testing.T) {
	h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
		ac149FirstAccountID:    {body: ac149R73ResponsesPrefix, stallAfter: true},
		ac149FallbackAccountID: {body: ac149FallbackSSE},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec := serveAC149Usage(t, h, "/v1/responses", `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-responses-committed-idle", func(gh *GatewayHandler, c *gin.Context) {
			gh.Responses(c)
		})

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "committed stream must stay SSE, got %q", rec.Header().Get("Content-Type"))
		require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)
		require.NotContains(t, wire, "response.completed")
		require.NotContains(t, wire, "msg_fallback")

		frames := ac149R73DataFrames(wire)
		require.NotEmpty(t, frames, "wire: %q", wire)
		createdID := ""
		for _, f := range frames {
			if gjson.Get(f, "type").String() == "response.created" {
				createdID = gjson.Get(f, "response.id").String()
			}
		}
		require.NotEmpty(t, createdID, "response.created must precede the failure, wire: %q", wire)
		last := frames[len(frames)-1]
		require.Equal(t, "response.failed", gjson.Get(last, "type").String(), "wire: %q", wire)
		require.Equal(t, createdID, gjson.Get(last, "response.id").String(), "failed event must reuse the created response id")
		for i, f := range frames {
			require.True(t, gjson.Get(f, "sequence_number").Exists(), "frame %d lacks sequence_number: %q", i, f)
			if i > 0 {
				require.Equal(t, gjson.Get(frames[i-1], "sequence_number").Int()+1, gjson.Get(f, "sequence_number").Int(), "sequence gap at frame %d", i)
			}
		}
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))

		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 7, applied[0].OutputTokens)

		logs := h.usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, 11, logs[0].InputTokens)
		require.Equal(t, 7, logs[0].OutputTokens)
		require.True(t, logs[0].Stream, "streaming request must record stream=true")
	})
}
