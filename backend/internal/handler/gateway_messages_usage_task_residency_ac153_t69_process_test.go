package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Opt-in process measurement for V06-T69 usage-task residency. Each mode runs in its own
// process, and every mode is skipped unless SUB2API_T69_RESIDENCY_MODE is set.

// t69ResidencyControlSubmit captures a 24 MiB buffer in a queued task. It is the sensitivity
// control for the process-level measurement: a real retention of that size must be visible.
func t69ResidencyControlSubmit(pool *service.UsageRecordWorkerPool) service.UsageRecordSubmitMode {
	payload := make([]byte, t69ResidencyPromptBytes)
	return pool.Submit(func(context.Context) {
		runtime.KeepAlive(payload)
	})
}

func t69ResidencyReadOnly(t *testing.T) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(t69ResidencyRawBody()))
	raw, err := httputil.ReadRequestBodyWithPrealloc(req)
	require.NoError(t, err)
	require.Len(t, raw, len(t69ResidencyRawBody()))
}

func t69ResidencyParseOnly(t *testing.T) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(t69ResidencyRawBody()))
	raw, err := httputil.ReadRequestBodyWithPrealloc(req)
	require.NoError(t, err)
	parsed, err := service.ParseGatewayRequest(raw, domain.PlatformAnthropic)
	require.NoError(t, err)
	require.Equal(t, t69ResidencyModel, parsed.Model)
}

func t69ResidencyHeap() uint64 {
	t69ResidencyGC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// TestGatewayMessages_AC153T69UsageTaskResidencyProcess is an isolated-process measurement.
// It runs only when SUB2API_T69_RESIDENCY_MODE is set: "real" measures the handler path, and
// "control" measures a deliberately retained 24 MiB buffer. Run each mode in its own process.
func TestGatewayMessages_AC153T69UsageTaskResidencyProcess(t *testing.T) {
	mode := os.Getenv("SUB2API_T69_RESIDENCY_MODE")
	if mode == "" {
		t.Skip("set SUB2API_T69_RESIDENCY_MODE=real or control to run the isolated-process measurement")
	}
	h := t69ResidencyHarness(t)
	pool, release := t69ResidencyBlockedPool(t, h)
	baseline := t69ResidencyHeap()

	switch mode {
	case "real":
		code, _, _ := t69ResidencyServe(t, h)
		require.Equal(t, http.StatusOK, code)
	case "real-drained", "real-drained-cleared", "real-drained-logs-only", "real-drained-billing-only":
		// Diagnostic only: the usage task runs and finishes before measurement, which
		// separates queue retention from retention by the harness or the handler itself.
		// "real-drained-cleared" also empties the harness recorders before measuring.
		code, _, probe := t69ResidencyServe(t, h)
		require.Equal(t, http.StatusOK, code)
		release()
		pool.Stop()
		_, calls := h.billing.snapshot()
		require.Equal(t, 1, calls)
		if mode == "real-drained-billing-only" {
			h.billing.mu.Lock()
			h.billing.applied = map[string]*service.UsageBillingCommand{}
			h.billing.calls = nil
			h.billing.mu.Unlock()
		}
		if mode == "real-drained-logs-only" {
			h.usage.mu.Lock()
			h.usage.logs = nil
			h.usage.mu.Unlock()
		}
		if mode == "real-drained-cleared" {
			h.billing.mu.Lock()
			h.billing.applied = map[string]*service.UsageBillingCommand{}
			h.billing.calls = nil
			h.billing.mu.Unlock()
			h.usage.mu.Lock()
			h.usage.logs = nil
			h.usage.mu.Unlock()
		}
		t69ResidencyGC()
		t.Logf("diag prompt_alive=%t upstream_alive=%t raw_alive=%t ctx_alive=%t req_alive=%t parsed_alive=%t", probe.prompt.Value() != nil, probe.upstream.Value() != nil, probe.raw.Value() != nil, probe.ctx.Value() != nil, probe.req.Value() != nil, probe.parsed.Value() != nil)
		if path := os.Getenv("SUB2API_T69_HEAPPROF"); path != "" {
			t69ResidencyGC()
			f, err := os.Create(path)
			require.NoError(t, err)
			require.NoError(t, pprof.WriteHeapProfile(f))
			require.NoError(t, f.Close())
		}
	case "read-only":
		// Bisection: only the HTTP body read, then the result is dropped.
		t69ResidencyReadOnly(t)
	case "parse-only":
		// Bisection: HTTP body read plus ParseGatewayRequest, both dropped afterwards.
		t69ResidencyParseOnly(t)
	case "control":
		require.Equal(t, service.UsageRecordSubmitModeEnqueued, t69ResidencyControlSubmit(pool))
	default:
		t.Fatalf("unknown mode %q", mode)
	}
	after := t69ResidencyHeap()
	delta := int64(after) - int64(baseline)
	t.Logf("mode=%s goos=%s goarch=%s heap_baseline=%d heap_after_queued=%d delta_bytes=%d delta_kib=%.1f",
		mode, runtime.GOOS, runtime.GOARCH, baseline, after, delta, float64(delta)/1024)
	// Make the A/B self-validating: the control must visibly retain the queued buffer,
	// and the real path must not retain the request graph. Without these bounds a
	// control that silently stopped retaining would make the "real" figure meaningless.
	switch mode {
	case "control":
		require.Greaterf(t, delta, int64(t69ResidencyPromptBytes/2),
			"control did not retain the queued %d-byte buffer (delta=%d)", t69ResidencyPromptBytes, delta)
	case "real":
		require.Lessf(t, delta, int64(t69ResidencyPromptBytes/2),
			"queued usage task retained the request graph (delta=%d)", delta)
	}
	if mode == "real-drained" || mode == "real-drained-cleared" || mode == "real-drained-logs-only" || mode == "real-drained-billing-only" {
		return
	}

	release()
	pool.Stop()
	if mode == "real" {
		_, calls := h.billing.snapshot()
		require.Equal(t, 1, calls)
	}
}
