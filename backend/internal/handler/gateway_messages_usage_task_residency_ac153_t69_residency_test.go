package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"
	"weak"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V06-T69 / AC153 usage-task residency. The real Messages handler submits its usage
// record to UsageRecordWorkerPool. A gate task keeps the only worker blocked, so the
// usage closure stays queued after the request has returned and its context is released.
// Any request object still reachable through that closure keeps a weak pointer alive.

const (
	t69ResidencyPromptBytes       = 24 << 20
	t69ResidencyAccountID   int64 = 7951
	t69ResidencyModel             = "claude-sonnet-4-6"
	t69ResidencySuccessBody       = `{"id":"msg_t69_residency","type":"message","role":"assistant","model":"claude-sonnet-4-6",` +
		`"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":5}}`
)

type t69ResidencyProbe struct {
	ctx    weak.Pointer[gin.Context]
	req    weak.Pointer[http.Request]
	parsed weak.Pointer[service.ParsedRequest]
	// Diagnostics: backing arrays of the test-built prompt and the harness's upstream copy.
	prompt   weak.Pointer[byte]
	upstream weak.Pointer[byte]
	raw      weak.Pointer[byte]
}

func t69ResidencyHarness(t *testing.T) *streamBillingHarness {
	t.Helper()
	account := newStreamBillingAccount(t69ResidencyAccountID, 0, 0)
	h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
		t69ResidencyAccountID: {{body: t69ResidencySuccessBody}},
	})
	t.Cleanup(h.cleanup)
	return h
}

// t69ResidencyBlockedPool returns a one-worker pool whose worker is parked on release.
// Usage tasks submitted afterwards wait in the queue until release is closed.
func t69ResidencyBlockedPool(t *testing.T, h *streamBillingHarness) (*service.UsageRecordWorkerPool, func()) {
	t.Helper()
	pool, release := t69ResidencyParkedPool(t)
	h.handler.usageRecordWorkerPool = pool
	return pool, release
}

func t69ResidencyParkedPool(t *testing.T) (*service.UsageRecordWorkerPool, func()) {
	t.Helper()
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 4})
	t.Cleanup(pool.Stop)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	// Cleanups run last-in first-out, so this releases the gate before pool.Stop waits on it.
	t.Cleanup(release)
	started := make(chan struct{})
	require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
		close(started)
		<-gate
	}))
	<-started
	return pool, release
}

// t69ResidencyServe runs one 24 MiB Messages request through the real handler. The request
// objects are created and dropped inside this function, and the upstream recorder's copy of
// the forwarded body is cleared before return.
func t69ResidencyServe(t *testing.T, h *streamBillingHarness) (int, string, t69ResidencyProbe) {
	t.Helper()
	body := t69ResidencyRawBody()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = context.WithValue(ctx, ctxkey.Group, h.group)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

	h.handler.Messages(c)

	parsed, ok := c.Get("parsed_request")
	require.True(t, ok, "Messages handler must publish its parsed request")
	pr, ok := parsed.(*service.ParsedRequest)
	require.True(t, ok && pr != nil, "invalid parsed request type %T", parsed)
	require.Len(t, pr.Body, len(body), "probe must cover the actual request body")
	probe := t69ResidencyProbe{
		ctx: weak.Make(c), req: weak.Make(c.Request), parsed: weak.Make(pr),
		raw: weak.Make(&pr.Body[0]), prompt: weak.Make(unsafe.StringData(body)),
	}
	h.upstream.mu.Lock()
	if len(h.upstream.requests) > 0 && len(h.upstream.requests[0].body) > 0 {
		probe.upstream = weak.Make(&h.upstream.requests[0].body[0])
	}
	h.upstream.requests = nil
	h.upstream.mu.Unlock()
	return rec.Code, rec.Body.String(), probe
}

// TestGatewayMessages_AC153T69WeakProbeSeesQueuedRetention proves the weak-pointer probe
// can observe a retained request graph. It queues a task that keeps a parsed request alive
// and expects the probe to stay non-nil until that task is released.
func TestGatewayMessages_AC153T69WeakProbeSeesQueuedRetention(t *testing.T) {
	h := t69ResidencyHarness(t)
	pool, release := t69ResidencyBlockedPool(t, h)
	parsed := &service.ParsedRequest{Model: t69ResidencyModel}
	probe := weak.Make(parsed)
	require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(t69ResidencyCapture(parsed)))
	parsed = nil
	t69ResidencyGC()
	require.NotNil(t, probe.Value(), "a queued task that captures the object must keep the probe alive")
	release()
	pool.Stop()
	t69ResidencyGC()
	require.Nil(t, probe.Value(), "after the queued task finishes, the probe must release")
}

// TestGatewayMessages_AC153T69WeakProbeSeesRawBodyRetention is the sensitivity control for the
// raw-array probe. It keeps only the body's backing array alive and expects the probe to see it.
func TestGatewayMessages_AC153T69WeakProbeSeesRawBodyRetention(t *testing.T) {
	retained := []byte(t69ResidencyRawBody())
	probe := weak.Make(&retained[0])
	t69ResidencyGC()
	require.NotNil(t, probe.Value(), "a live body array must keep the raw probe alive")
	// The array is referenced up to here, then dropped, so the probe must clear.
	runtime.KeepAlive(retained)
	retained = nil
	t69ResidencyGC()
	require.Nil(t, probe.Value(), "a released body array must clear the raw probe")
}

// t69ResidencyCapture returns a task that holds p until the task runs. p is a parameter that
// is never reassigned, so the closure captures it by value and keeps the object reachable.
func t69ResidencyCapture(p *service.ParsedRequest) service.UsageRecordTask {
	return func(context.Context) {
		runtime.KeepAlive(p)
	}
}

func t69ResidencyGC() {
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
}

// TestGatewayMessages_AC153T69UsageTaskDoesNotRetainRequestGraph drives the real Messages
// handler and checks that the queued usage task does not keep the gin context, request, or
// parsed graph alive after the request ends.
func TestGatewayMessages_AC153T69UsageTaskDoesNotRetainRequestGraph(t *testing.T) {
	h := t69ResidencyHarness(t)
	pool, release := t69ResidencyBlockedPool(t, h)

	code, wire, probe := t69ResidencyServe(t, h)
	require.Equal(t, http.StatusOK, code, wire)
	require.Contains(t, wire, "msg_t69_residency")
	require.EqualValues(t, 2, pool.Stats().SubmittedTasks, "gate plus one usage task")
	require.EqualValues(t, 0, pool.Stats().SuccessfulTasks, "worker is still parked on the gate")
	_, calls := h.billing.snapshot()
	require.Zero(t, calls, "usage must not settle while its task is queued")

	t69ResidencyGC()
	require.Nil(t, probe.ctx.Value(), "queued usage task keeps the gin context alive")
	require.Nil(t, probe.req.Value(), "queued usage task keeps the http request alive")
	require.Nil(t, probe.parsed.Value(), "queued usage task keeps the parsed request graph alive")
	require.Nil(t, probe.raw.Value(), "queued usage task keeps the raw request body array alive")

	release()
	pool.Stop()
	stats := pool.Stats()
	require.EqualValues(t, 2, stats.SuccessfulTasks, "gate and queued usage task must both finish")
	require.EqualValues(t, 0, stats.FailedTasks)
	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls, "the queued task performs the real settlement")
	require.Len(t, applied, 1)
	require.Equal(t, t69ResidencyAccountID, applied[0].AccountID)
	require.Len(t, h.usage.snapshot(), 1)
}

func t69ResidencyRawBody() string {
	return `{"model":"` + t69ResidencyModel + `","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"` +
		strings.Repeat("p", t69ResidencyPromptBytes) + `"}]}`
}
