package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayMessages_AC153BedrockFailoverRebuildsNativeBody(t *testing.T) {
	const (
		bedrockID    int64 = 7603
		nativeID     int64 = 7604
		model              = "claude-opus-4-6"
		nativeModel        = "claude-sonnet-4-6"
		bedrockModel       = "us.anthropic.claude-opus-4-6-v1"
		failure            = `{"message":"fixture Bedrock rejection"}`
		success            = `{"id":"msg_fixture_native","type":"message","role":"assistant","model":"` + nativeModel + `","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":5}}`
		schema             = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`
	)

	bedrock := newStreamBillingAccount(bedrockID, 0, 0)
	bedrock.Type = service.AccountTypeBedrock
	bedrock.Credentials = map[string]any{
		"auth_mode": "apikey", "api_key": "fixture-only", "aws_region": "us-east-1",
		"model_mapping": map[string]any{model: bedrockModel},
	}
	native := newStreamBillingAccount(nativeID, 0, 1)
	native.Credentials["base_url"] = "https://ac153-anthropic.invalid"
	native.Credentials["model_mapping"] = map[string]any{model: nativeModel}
	h := newStreamBillingHarness(t, false, []*service.Account{bedrock, native}, map[int64][]streamBillingUpstreamStep{
		bedrockID: {{status: http.StatusServiceUnavailable, body: failure}},
		nativeID:  {{body: success}},
	})
	t.Cleanup(h.cleanup)
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2})
	t.Cleanup(pool.Stop)
	h.handler.usageRecordWorkerPool = pool

	// Keep the tool history non-canonical so an unintended parse/re-encode,
	// rounding of the integer, or a stale range after schema inlining is visible.
	toolUse := `{"role":"assistant", "content":[{"type":"tool_use", "id":"toolu_fixture", "name":"lookup", "input":{"id":9007199254740993, "scale":1.2300e-4}}]}`
	toolResult := `{"type":"tool_result", "tool_use_id":"toolu_fixture", "content":"保持原字节 \/ ` + strings.Repeat("x", 96<<10) + `"}`
	body := `{"model" : "` + model + `", "stream":false, "max_tokens":64, "metadata":{"user_id":"snapshot-fixture"}, ` +
		`"system":[{"type":"text","text":"Fixture system"}],"messages":[{"role":"user","content":"lookup"},` + toolUse +
		`,{"role":"user", "content":[` + toolResult + `]}],"output_config":{"format":{"type":"json_schema","schema":` + schema + `}}}`
	wantNative := []byte(strings.Replace(body, `"`+model+`"`, `"`+nativeModel+`"`, 1))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "msg_fixture_native", gjson.Get(rec.Body.String(), "id").String())
	require.NotContains(t, rec.Body.String(), "fixture Bedrock rejection")
	require.Len(t, h.upstream.requests, 2)
	first, second := h.upstream.requests[0], h.upstream.requests[1]
	require.Equal(t, bedrockID, first.accountID)
	require.Equal(t, "/model/"+bedrockModel+"/invoke", first.path)
	require.Equal(t, "bedrock-2023-05-31", gjson.GetBytes(first.body, "anthropic_version").String())
	for _, field := range []string{"model", "stream", "metadata", "output_config"} {
		require.False(t, gjson.GetBytes(first.body, field).Exists(), field)
	}
	require.Equal(t, schema, gjson.GetBytes(first.body, "messages.2.content.1.text").String(), "Bedrock must inline the output schema")
	require.True(t, gjson.GetBytes(first.body, "messages.1").Raw == toolUse, "Bedrock changed the unaffected tool call bytes")
	require.True(t, gjson.GetBytes(first.body, "messages.2.content.0").Raw == toolResult, "Bedrock changed the unaffected tool result bytes")

	require.Equal(t, nativeID, second.accountID)
	require.Equal(t, "/v1/messages", second.path)
	require.True(t, bytes.Equal(wantNative, second.body), "native retry must match the original wire body except for its model")
	parsed, ok := c.Get("parsed_request")
	require.True(t, ok)
	snapshot, ok := parsed.(*service.ParsedRequest)
	require.True(t, ok)
	require.True(t, bytes.Equal(second.body, snapshot.Body), "success must commit the native wire bytes")
	require.Nil(t, snapshot.System)
	require.Nil(t, snapshot.Messages)

	// Drain the real async pool rather than accepting an intermediate count.
	pool.Stop()
	stats := pool.Stats()
	require.EqualValues(t, 1, stats.SubmittedTasks)
	require.EqualValues(t, 1, stats.SuccessfulTasks)
	usage := h.usage.snapshot()
	require.Len(t, usage, 1)
	require.Equal(t, nativeID, usage[0].AccountID)
	require.Equal(t, 17, usage[0].InputTokens)
	require.Equal(t, 5, usage[0].OutputTokens)
	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	require.Equal(t, nativeID, applied[0].AccountID)
	require.Positive(t, applied[0].BalanceCost)
}
