package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T69 / AC153: /v1/messages on a Gemini group goes through the real Messages handler
// into GeminiMessagesCompatService.Forward. Each failover attempt must rebuild the Gemini
// body and model from the client's original Messages body, and the usage record must
// attribute the successful attempt's account and mapped model.

const (
	t69GeminiClientModel      = "claude-sonnet-4-6"
	t69GeminiFirstAccountID   = int64(79501)
	t69GeminiSecondAccountID  = int64(79502)
	t69GeminiPathPrefix       = "/v1beta/models/"
	t69GeminiAction           = ":generateContent"
	t69GeminiSuccessBody      = `{"responseId":"t69-gemini-response","candidates":[{"content":{"role":"model","parts":[{"text":"t69 fixture success"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":17,"candidatesTokenCount":5,"totalTokenCount":22}}`
	t69GeminiRejectionBody    = `{"error":{"code":429,"message":"t69 fixture rejection","status":"RESOURCE_EXHAUSTED"}}`
	t69GeminiMappedFirstModel = "gemini-2.5-pro"
	t69GeminiMappedLastModel  = "gemini-3.1-pro"
)

type t69GeminiRateLimitRepo struct {
	service.AccountRepository
	rateLimited []int64
}

func (r *t69GeminiRateLimitRepo) SetRateLimited(_ context.Context, id int64, _ time.Time) error {
	r.rateLimited = append(r.rateLimited, id)
	return nil
}

// t69GeminiAccount builds a Gemini API-key account. A nil mapping means the account has no
// model_mapping credential, so the client model is sent upstream unchanged.
func t69GeminiAccount(id int64, priority int, mapping map[string]any) *service.Account {
	account := newStreamBillingAccount(id, 0, priority)
	account.Platform = service.PlatformGemini
	account.Credentials = map[string]any{
		"api_key":  "t69-fixture-only",
		"base_url": "https://t69-gemini.invalid",
	}
	if mapping != nil {
		account.Credentials["model_mapping"] = mapping
	}
	return account
}

// t69GeminiMessagesBody is the client's original Messages body. It carries a system prompt,
// multi-byte text, and a numeric field that a rebuild must not alter.
func t69GeminiMessagesBody() []byte {
	return []byte(`{"model":"` + t69GeminiClientModel + `","max_tokens":64,"stream":false,` +
		`"system":"t69 system 保持原文",` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"` + strings.Repeat("界", 4<<10) + `"}]}],` +
		`"metadata":{"user_id":"t69-user-stable"},"opaque":9007199254740993}`)
}

// t69GeminiServe runs one Messages request on a Gemini group and returns the recorder.
func t69GeminiServe(t *testing.T, first, second *service.Account, steps map[int64][]streamBillingUpstreamStep, body []byte) (*streamBillingHarness, *httptest.ResponseRecorder, *t69GeminiRateLimitRepo) {
	t.Helper()
	h := newStreamBillingHarness(t, false, []*service.Account{first, second}, steps)
	t.Cleanup(h.cleanup)
	h.group.Platform = service.PlatformGemini

	accounts := &t69GeminiRateLimitRepo{}
	limiter := service.NewRateLimitService(accounts, nil, h.handler.cfg, nil, nil)
	h.handler.geminiCompatService = service.NewGeminiMessagesCompatService(accounts, nil, nil, nil, nil, limiter, h.upstream, nil, h.handler.cfg)

	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2})
	t.Cleanup(pool.Stop)
	h.handler.usageRecordWorkerPool = pool

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := context.WithValue(t.Context(), ctxkey.Group, h.group)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Messages(c)

	pool.Stop()
	return h, rec, accounts
}

func t69GeminiPath(model string) string {
	return t69GeminiPathPrefix + model + t69GeminiAction
}

// t69GeminiAssertSwitch checks the shared invariants for a two-attempt switch: the first
// account is rate limited, the second account serves the request, each attempt targets the
// model its own account maps to, and every attempt receives the same rebuilt body bytes.
func t69GeminiAssertSwitch(t *testing.T, h *streamBillingHarness, rec *httptest.ResponseRecorder, accounts *t69GeminiRateLimitRepo, wantFirstModel, wantSecondModel string) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "t69 fixture success", gjson.Get(rec.Body.String(), "content.0.text").String(), rec.Body.String())
	require.NotContains(t, rec.Body.String(), "t69 fixture rejection")

	// The Gemini compat service records one 429 at two sites (early mark and error-policy path),
	// so the count may exceed one. The contract is which accounts get limited, not how often.
	require.NotEmpty(t, accounts.rateLimited)
	for _, id := range accounts.rateLimited {
		require.Equal(t, t69GeminiFirstAccountID, id, "only the rejected account may be rate limited")
	}

	require.Len(t, h.upstream.requests, 2)
	first, second := h.upstream.requests[0], h.upstream.requests[1]
	require.Equal(t, t69GeminiFirstAccountID, first.accountID)
	require.Equal(t, t69GeminiPath(wantFirstModel), first.path, "first attempt must use its own account's model")
	require.Equal(t, t69GeminiSecondAccountID, second.accountID)
	require.Equal(t, t69GeminiPath(wantSecondModel), second.path, "second attempt must use its own account's model")
	require.NotEmpty(t, first.body)
	require.True(t, bytes.Equal(first.body, second.body),
		"each attempt must rebuild the Gemini body from the original Messages body")
}

// t69GeminiAssertUsage checks that exactly one usage record and one billing command are
// attributed to the successful account, with the client model and that account's upstream model.
func t69GeminiAssertUsage(t *testing.T, h *streamBillingHarness, body []byte, wantUpstreamModel string) {
	t.Helper()
	usage := h.waitBilling(t, 1)
	require.Len(t, usage, 1)
	require.Equal(t, t69GeminiSecondAccountID, usage[0].AccountID)
	require.Equal(t, t69GeminiClientModel, usage[0].RequestedModel)
	// UpstreamModel is stored only when it differs from the requested model (optionalNonEqualStringPtr),
	// so an unmapped attempt leaves it nil.
	if wantUpstreamModel == t69GeminiClientModel {
		require.Nil(t, usage[0].UpstreamModel)
	} else {
		require.NotNil(t, usage[0].UpstreamModel)
		require.Equal(t, wantUpstreamModel, *usage[0].UpstreamModel)
	}
	require.Equal(t, 17, usage[0].InputTokens)
	require.Equal(t, 5, usage[0].OutputTokens)

	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	require.Equal(t, t69GeminiSecondAccountID, applied[0].AccountID)
	require.Equal(t, service.HashUsageRequestPayload(body), applied[0].RequestPayloadHash,
		"payload hash must come from the original client body, not from the last attempt's rebuilt body")
	require.Positive(t, applied[0].BalanceCost)
}

func t69GeminiSteps() map[int64][]streamBillingUpstreamStep {
	return map[int64][]streamBillingUpstreamStep{
		t69GeminiFirstAccountID:  {{status: http.StatusTooManyRequests, body: t69GeminiRejectionBody}},
		t69GeminiSecondAccountID: {{body: t69GeminiSuccessBody}},
	}
}

func TestGatewayMessagesGemini_AC153T69SwitchMappingToMapping(t *testing.T) {
	body := t69GeminiMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})

	h, rec, accounts := t69GeminiServe(t, first, second, t69GeminiSteps(), body)
	t69GeminiAssertSwitch(t, h, rec, accounts, t69GeminiMappedFirstModel, t69GeminiMappedLastModel)
	t69GeminiAssertUsage(t, h, body, t69GeminiMappedLastModel)
}

func TestGatewayMessagesGemini_AC153T69SwitchMappingToNone(t *testing.T) {
	body := t69GeminiMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 0, map[string]any{t69GeminiClientModel: t69GeminiMappedFirstModel})
	second := t69GeminiAccount(t69GeminiSecondAccountID, 1, nil)

	h, rec, accounts := t69GeminiServe(t, first, second, t69GeminiSteps(), body)
	t69GeminiAssertSwitch(t, h, rec, accounts, t69GeminiMappedFirstModel, t69GeminiClientModel)
	t69GeminiAssertUsage(t, h, body, t69GeminiClientModel)
}

func TestGatewayMessagesGemini_AC153T69SwitchNoneToMapping(t *testing.T) {
	body := t69GeminiMessagesBody()
	first := t69GeminiAccount(t69GeminiFirstAccountID, 0, nil)
	second := t69GeminiAccount(t69GeminiSecondAccountID, 1, map[string]any{t69GeminiClientModel: t69GeminiMappedLastModel})

	h, rec, accounts := t69GeminiServe(t, first, second, t69GeminiSteps(), body)
	t69GeminiAssertSwitch(t, h, rec, accounts, t69GeminiClientModel, t69GeminiMappedLastModel)
	t69GeminiAssertUsage(t, h, body, t69GeminiMappedLastModel)
}
