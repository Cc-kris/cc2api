package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T69 / AC153 — V01 request-body budget contract at the /v1/messages seam.
//
// The contract under test: a client body is rejected with the documented 413
// only when it is over the configured budget, and the rejection happens before
// account selection, before any upstream call, before the failover/retry loop
// and before usage/billing settlement. A body at the configured budget takes
// the normal handler path and settles exactly once.
//
// Layers actually exercised by this file:
//
//   - Route layer: middleware.RequestBodyLimit is mounted on POST /v1/messages
//     exactly as internal/server/routes/gateway.go mounts bodyLimit on the /v1
//     group. This covers the Content-Length pre-check and the MaxBytesReader
//     installed for the request.
//   - Handler seam: the real GatewayHandler.Messages runs, including
//     readRequestBodyWithDiagnostics → ReadRequestBodyWithPrealloc (MaxBytesReader)
//     and the post-read NormalizeLenientJSONRequestBody budget.
//   - Global wrapper composition: http.MaxBytesHandler is wrapped outside the
//     gin engine, matching the composition in server.ProvideHTTPServer. That
//     package imports handler, so a package-handler test cannot call
//     ProvideHTTPServer without an import cycle; the same stdlib wrapper is
//     applied directly here. What is asserted is that, for a gateway route with
//     a route budget smaller than the global one, the route layer's JSON 413
//     still wins and the wrapper does not rewrite the contract.
//   - Retry boundary: the same over-budget body is served on a handler with
//     any-error failover enabled and two schedulable accounts; neither account
//     is dispatched and no usage or billing record is produced.
//
// Deliberately not covered here: real TCP connection-close behavior on
// MaxBytesReader overflow, decompression-bomb limits, and non-gateway routes.
// Payloads are small synthetic JSON with low thresholds; there is no stress or
// DoS-style input in this file.

const ac153V01MessagesBody = `{"model":"claude-sonnet-4-6","max_tokens":16,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`

const ac153V01SuccessSSE = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_v01_budget","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":1}}}` + "\n\n" +
	"event: content_block_start\n" +
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}` + "\n\n" +
	"event: content_block_stop\n" +
	`data: {"type":"content_block_stop","index":0}` + "\n\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
	"event: message_stop\n" +
	`data: {"type":"message_stop"}` + "\n\n"

// ac153V01Harness reuses the existing in-memory stream billing fixture so the
// assertions can observe upstream attempts, usage logs and billing commands.
// anyError enables the any-error failover policy, so an over-budget request
// that ever reached the retry loop would visibly produce upstream calls.
func ac153V01Harness(t *testing.T, anyError bool) *streamBillingHarness {
	t.Helper()
	first := newStreamBillingAccount(153001, 7001, 0)
	second := newStreamBillingAccount(153002, 7001, 1)
	steps := map[int64][]streamBillingUpstreamStep{
		first.ID:  {{status: http.StatusOK, body: ac153V01SuccessSSE}},
		second.ID: {{status: http.StatusOK, body: ac153V01SuccessSSE}},
	}
	h := newStreamBillingHarness(t, anyError, []*service.Account{first, second}, steps)
	t.Cleanup(h.cleanup)
	return h
}

func ac153V01Router(t *testing.T, h *streamBillingHarness, limit int64, handlerCalls *int) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	// Mount the production entry limiter exactly as routes/gateway.go does.
	router.POST("/v1/messages", middleware.RequestBodyLimit(limit), func(c *gin.Context) {
		*handlerCalls = *handlerCalls + 1
		c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
		h.handler.Messages(c)
	})
	return router
}

func ac153V01Request(payload []byte, unknownLength bool) *http.Request {
	var body io.Reader = bytes.NewReader(payload)
	if unknownLength {
		// A body type httptest does not recognize models a chunked upload whose
		// size is unknown before it is read.
		body = io.NopCloser(bytes.NewReader(payload))
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", body)
	if unknownLength {
		req.ContentLength = -1
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

func ac153V01Serve(t *testing.T, h *streamBillingHarness, limit int64, payload []byte, unknownLength bool) (*httptest.ResponseRecorder, int) {
	t.Helper()
	handlerCalls := 0
	router := ac153V01Router(t, h, limit, &handlerCalls)
	req := ac153V01Request(payload, unknownLength)
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, h.group))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec, handlerCalls
}

func ac153V01Require413(t *testing.T, rec *httptest.ResponseRecorder, limit int64) {
	t.Helper()
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
	require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String(), rec.Body.String())
	require.Equal(t, buildBodyTooLargeMessage(limit), gjson.Get(rec.Body.String(), "error.message").String(), rec.Body.String())
}

// ac153V01RequireNoDispatch is the zero-scheduling / zero-upstream / zero-usage
// evidence: no account attempt, no usage log, no billing command.
func ac153V01RequireNoDispatch(t *testing.T, h *streamBillingHarness) {
	t.Helper()
	require.Empty(t, h.upstream.requests, "budget rejection must not reach any upstream")
	for _, account := range h.accounts {
		require.Zero(t, h.upstream.callCount(account.ID), "account %d must not be dispatched", account.ID)
	}
	require.Empty(t, h.usage.snapshot(), "budget rejection must not settle usage")
	_, billingCalls := h.billing.snapshot()
	require.Zero(t, billingCalls, "budget rejection must not charge billing")
}

// TestGatewayMessagesAC153T69V01BodyBudgetRouteLayer pins the boundary exactly:
// len(body) == limit is admitted and settles once; len(body) == limit+1 is the
// only case that produces 413, and it is produced by the route limiter before
// the handler is entered.
func TestGatewayMessagesAC153T69V01BodyBudgetRouteLayer(t *testing.T) {
	base := []byte(ac153V01MessagesBody)
	limit := int64(len(base)) // low synthetic budget: one small JSON body

	t.Run("at exact configured budget is admitted", func(t *testing.T) {
		h := ac153V01Harness(t, true)
		rec, handlerCalls := ac153V01Serve(t, h, limit, base, false)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, handlerCalls)
		require.Len(t, h.waitBilling(t, 1), 1)
		require.Len(t, h.upstream.requests, 1)
		_, billingCalls := h.billing.snapshot()
		require.Equal(t, 1, billingCalls)
	})

	t.Run("one byte over configured budget is rejected", func(t *testing.T) {
		h := ac153V01Harness(t, true)
		payload := append(append([]byte(nil), base...), ' ')
		require.EqualValues(t, limit+1, len(payload))
		rec, handlerCalls := ac153V01Serve(t, h, limit, payload, false)
		ac153V01Require413(t, rec, limit)
		require.Zero(t, handlerCalls, "route limiter must reject before the handler runs")
		ac153V01RequireNoDispatch(t, h)
	})
}

// TestGatewayMessagesAC153T69V01BodyBudgetChunkedBodyRejectedInHandler covers
// the case the route pre-check cannot see: a chunked body with no
// Content-Length. The handler must still return the same 413 from the read
// path, still before scheduling.
func TestGatewayMessagesAC153T69V01BodyBudgetChunkedBodyRejectedInHandler(t *testing.T) {
	base := []byte(ac153V01MessagesBody)
	limit := int64(len(base))
	h := ac153V01Harness(t, true)
	payload := append(append([]byte(nil), base...), ' ')

	rec, handlerCalls := ac153V01Serve(t, h, limit, payload, true)
	ac153V01Require413(t, rec, limit)
	require.Equal(t, 1, handlerCalls, "unknown length is only detectable inside the handler")
	ac153V01RequireNoDispatch(t, h)
}

// TestGatewayMessagesAC153T69V01BodyBudgetNormalizedExpansion covers the second
// budget gate: the raw body fits, but the lenient normalization that escapes
// control characters inside JSON strings pushes the logical body over the
// configured limit. The rejection must still be 413 and still settle nothing.
//
// The arithmetic is explicit: a BOM (3 bytes) is stripped and a raw tab inside
// a string becomes `\u0009` (6 bytes), so normalized = raw + 2. A limit of
// normalized-1 lets the raw bytes through the route layer and trips only the
// normalization budget.
func TestGatewayMessagesAC153T69V01BodyBudgetNormalizedExpansion(t *testing.T) {
	const inner = "{\"model\":\"claude-sonnet-4-6\",\"max_tokens\":16,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"a\tb\"}]}]}"
	normalized := strings.Replace(inner, "\t", `\u0009`, 1)
	require.True(t, json.Valid([]byte(normalized)), "the rejection must be about size, not invalid JSON")

	raw := append([]byte{0xef, 0xbb, 0xbf}, []byte(inner)...)
	normalizedLen := int64(len(raw) - 3 + 5)
	require.EqualValues(t, len(normalized), normalizedLen)

	t.Run("raw body fits but normalized body exceeds budget", func(t *testing.T) {
		h := ac153V01Harness(t, true)
		limit := normalizedLen - 1
		require.LessOrEqual(t, int64(len(raw)), limit, "the raw Content-Length must pass the route pre-check")
		rec, handlerCalls := ac153V01Serve(t, h, limit, raw, false)
		ac153V01Require413(t, rec, limit)
		require.Equal(t, 1, handlerCalls)
		ac153V01RequireNoDispatch(t, h)
	})

	t.Run("normalized body at budget is admitted", func(t *testing.T) {
		h := ac153V01Harness(t, true)
		rec, handlerCalls := ac153V01Serve(t, h, normalizedLen, raw, false)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, handlerCalls)
		require.Len(t, h.waitBilling(t, 1), 1)
		require.Len(t, h.upstream.requests, 1)
	})
}

// TestGatewayMessagesAC153T69V01BodyBudgetStopsBeforeRetryLoop is the retry
// boundary: the fixture enables any-error failover and offers two schedulable
// accounts, so if the rejection happened after the failover loop was entered
// the upstream would record at least one attempt. It must record none.
func TestGatewayMessagesAC153T69V01BodyBudgetStopsBeforeRetryLoop(t *testing.T) {
	base := []byte(ac153V01MessagesBody)
	limit := int64(len(base))
	h := ac153V01Harness(t, true)
	require.Len(t, h.accounts, 2)
	payload := append(append([]byte(nil), base...), ' ')

	rec, handlerCalls := ac153V01Serve(t, h, limit, payload, true)
	ac153V01Require413(t, rec, limit)
	require.Equal(t, 1, handlerCalls)
	require.Empty(t, h.upstream.requests, "413 must terminate before account selection or retry")
	for _, account := range h.accounts {
		require.Zero(t, h.upstream.callCount(account.ID))
	}
	require.Empty(t, h.usage.snapshot())
	_, billingCalls := h.billing.snapshot()
	require.Zero(t, billingCalls)
}

// TestGatewayMessagesAC153T69V01BodyBudgetRejectsBeforeSchedulingDeps runs the
// same rejection against a GatewayHandler with every dependency nil. Any touch
// of scheduling, billing, upstream or usage would nil-panic (turned into 500 by
// the Recovery middleware); a clean 413 therefore means the body gate really is
// the first dependency boundary.
func TestGatewayMessagesAC153T69V01BodyBudgetRejectsBeforeSchedulingDeps(t *testing.T) {
	base := []byte(ac153V01MessagesBody)
	limit := int64(len(base))
	apiKey := &service.APIKey{ID: 153101, UserID: 153102}

	for _, tc := range []struct {
		name          string
		unknownLength bool
	}{
		{"known content length rejected by route limiter", false},
		{"chunked body rejected before any service is touched", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			router := gin.New()
			router.Use(gin.Recovery())
			router.POST("/v1/messages", middleware.RequestBodyLimit(limit), func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
				(&GatewayHandler{}).Messages(c)
			})
			payload := append(append([]byte(nil), base...), ' ')
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, ac153V01Request(payload, tc.unknownLength))
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "expected the budget gate before any service: %s", rec.Body.String())
		})
	}
}

// TestGatewayMessagesAC153T69V01BodyBudgetUnderGlobalWrapper records the
// composition with the stdlib global wrapper. With a global limit larger than
// the route budget (the production default shape), the route limiter still
// produces the JSON 413 and nothing is scheduled.
func TestGatewayMessagesAC153T69V01BodyBudgetUnderGlobalWrapper(t *testing.T) {
	base := []byte(ac153V01MessagesBody)
	limit := int64(len(base))
	h := ac153V01Harness(t, true)
	handlerCalls := 0
	router := ac153V01Router(t, h, limit, &handlerCalls)

	payload := append(append([]byte(nil), base...), ' ')
	req := ac153V01Request(payload, false)
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, h.group))
	rec := httptest.NewRecorder()
	// Same wrapper server.ProvideHTTPServer applies around the gin engine.
	http.MaxBytesHandler(router, limit*8).ServeHTTP(rec, req)

	ac153V01Require413(t, rec, limit)
	require.Zero(t, handlerCalls, "the route limiter must still win inside the global wrapper")
	ac153V01RequireNoDispatch(t, h)
}
