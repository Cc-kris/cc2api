//go:build unit

package service

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V07-T50 / AC109-AC112: Responses failure terminals, per-turn usage rules and
// per-turn Ops snapshots.

func TestV07T50EffectiveOpenAISSEEventType(t *testing.T) {
	t.Parallel()

	require.Equal(t, "response.failed", effectiveOpenAISSEEventType([]byte(`{"type":"response.failed"}`), "error"))
	require.Equal(t, "error", effectiveOpenAISSEEventType([]byte(`{"error":{"message":"failed"}}`), " error "))
	require.Equal(t, " response.done ", effectiveOpenAISSEEventType([]byte(`{"type":" response.done "}`), "error"))
}

func TestV07T50ForEachOpenAISSEFramePrefersPayloadType(t *testing.T) {
	t.Parallel()

	var types []string
	forEachOpenAISSEFrame(strings.Join([]string{
		"event: response.in_progress",
		`data: {"type":"response.completed","response":{"id":"resp_1"}}`,
		"",
	}, "\n"), func(eventType string, _ []byte) {
		types = append(types, eventType)
	})
	require.Equal(t, []string{"response.completed"}, types)
}

func TestV07T50ParseSSEUsageEffectiveTerminalRules(t *testing.T) {
	t.Parallel()

	svc := &OpenAIGatewayService{}
	usage := &OpenAIUsage{}
	svc.parseSSEUsageBytesWithType([]byte(`{"usage":{"input_tokens":17,"output_tokens":5,"input_tokens_details":{"cached_tokens":3}}}`), "response.in_progress", usage)
	svc.parseSSEUsageBytesWithType([]byte(`{"response":{"id":"resp_1"}}`), "response.completed", usage)
	require.Equal(t, OpenAIUsage{InputTokens: 17, OutputTokens: 5, CacheReadInputTokens: 3}, *usage)

	// An all-zero terminal cannot erase a non-zero progressive observation.
	svc.parseSSEUsageBytesWithType([]byte(`{"response":{"usage":{"input_tokens":0,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}}`), "response.completed", usage)
	require.Equal(t, OpenAIUsage{InputTokens: 17, OutputTokens: 5, CacheReadInputTokens: 3}, *usage)

	// A terminal carrying any tokens is authoritative as a whole.
	svc.parseSSEUsageBytesWithType([]byte(`{"response":{"usage":{"input_tokens":2,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}}`), "response.completed", usage)
	require.Equal(t, OpenAIUsage{InputTokens: 2}, *usage)
}

func TestV07T50SampleOpenAIMissingUsageLogRateLimitsAndCounts(t *testing.T) {
	var sampler openAIMissingUsageLogSampler
	now := time.Unix(100, 0)
	logNow, total, suppressed := sampler.sample(now)
	require.True(t, logNow)
	require.Equal(t, uint64(1), total)
	require.Zero(t, suppressed)

	logNow, total, _ = sampler.sample(now.Add(time.Second))
	require.False(t, logNow)
	require.Equal(t, uint64(2), total)

	logNow, total, suppressed = sampler.sample(now.Add(openAIMissingUsageLogInterval))
	require.True(t, logNow)
	require.Equal(t, uint64(3), total)
	require.Equal(t, uint64(1), suppressed)
}

func TestV07T50OpenAIWSMessageShouldParseUsage(t *testing.T) {
	t.Parallel()

	require.False(t, openAIWSMessageShouldParseUsage("response.in_progress", []byte(`{"type":"response.in_progress"}`)))
	require.True(t, openAIWSMessageShouldParseUsage("response.in_progress", []byte(`{"type":"response.in_progress","usage":{}}`)))
	require.False(t, openAIWSMessageShouldParseUsage("response.output_text.delta", []byte(`{"type":"response.output_text.delta","usage":{}}`)))
	require.True(t, openAIWSMessageShouldParseUsage("response.failed", []byte(`{"type":"response.failed","response":{"usage":{"input_tokens":1}}}`)))
	require.True(t, openAIWSMessageShouldParseUsage("error", []byte(`{"type":"error","usage":{"input_tokens":1}}`)))
}

func TestV07T50EventHeaderBareErrorSynthesizesOneFailed(t *testing.T) {
	oauth := &Account{ID: 5501, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	for _, passthrough := range []bool{false, true} {
		body := "event: error\n" +
			`data: {"error":{"code":"content_policy","message":"synthetic bare error"}}` + "\n\n" +
			"data: [DONE]\n\n"
		_, hasResult, err, out := t51RunStreaming(t, passthrough, body, oauth)
		require.Error(t, err, "passthrough=%v", passthrough)
		require.True(t, hasResult, "passthrough=%v", passthrough)
		require.Equal(t, []string{"response.failed"}, t51TerminalTypes(out), "passthrough=%v body: %s", passthrough, out)
		require.NotContains(t, out, `"type":"error"`, "passthrough=%v body: %s", passthrough, out)
		require.NotContains(t, out, "event: error", "passthrough=%v body: %s", passthrough, out)
		require.Equal(t, 1, strings.Count(out, `"type":"response.failed"`), "passthrough=%v body: %s", passthrough, out)
	}
}

func TestV07T50DuplicateFailedDeliveredOnce(t *testing.T) {
	oauth := &Account{ID: 5502, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	failed := `data: {"type":"response.failed","response":{"id":"resp_dup","status":"failed","error":{"type":"invalid_request_error","code":"unknown_parameter","message":"synthetic"}}}` + "\n\n"
	for _, passthrough := range []bool{false, true} {
		body := failed + failed + "data: [DONE]\n\n"
		_, _, err, out := t51RunStreaming(t, passthrough, body, oauth)
		require.Error(t, err, "passthrough=%v", passthrough)
		require.Equal(t, []string{"response.failed"}, t51TerminalTypes(out), "passthrough=%v body: %s", passthrough, out)
		require.Equal(t, 1, strings.Count(out, `"type":"response.failed"`), "passthrough=%v body: %s", passthrough, out)
	}
}

func TestV07T50FailedAfterTextPreservesTextAndNoAccessStateWrite(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"fixture partial text"}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_text","status":"failed","error":{"code":"deactivated_workspace","message":"fixture workspace deactivated"}}}` + "\n\n"
	oauth := &Account{ID: 5503, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	for _, passthrough := range []bool{false, true} {
		_, _, err, out := t51RunStreaming(t, passthrough, delta+failed+"data: [DONE]\n\n", oauth)
		require.Error(t, err, "passthrough=%v", passthrough)
		require.Equal(t, 1, strings.Count(out, "fixture partial text"), "passthrough=%v body: %s", passthrough, out)
		require.Equal(t, 1, strings.Count(out, `"code":"deactivated_workspace"`), "passthrough=%v body: %s", passthrough, out)
	}
}

func TestV07T50OpsPerTurnSnapshotIsolation(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)

	BeginOpsStreamTurn(c, 1)
	SetOpsAccountID(c, 11)
	SetOpsUpstreamModel(c, "gpt-5.1-mapped")
	setOpsUpstreamError(c, http.StatusForbidden, "workspace deactivated", "")
	MarkOpsStreamFailure(c, "authentication_error", "deactivated_workspace", "workspace deactivated", http.StatusForbidden)
	// A repeated failure in the same turn must not add another entry.
	MarkOpsStreamFailure(c, "rate_limit_error", "rate_limit_exceeded", "slow down", http.StatusTooManyRequests)

	BeginOpsStreamTurn(c, 2)
	SetOpsAccountID(c, 22)
	SetOpsUpstreamModel(c, "gpt-5.2-mapped")
	setOpsUpstreamError(c, http.StatusTooManyRequests, "slow down", "")
	MarkOpsStreamFailure(c, "rate_limit_error", "rate_limit_exceeded", "slow down", http.StatusTooManyRequests)

	errs := GetOpsStreamErrors(c)
	require.Len(t, errs, 2)
	require.Equal(t, 1, errs[0].Turn)
	require.Equal(t, int64(11), errs[0].AccountID)
	require.Equal(t, "gpt-5.1-mapped", errs[0].UpstreamModel)
	require.Equal(t, http.StatusForbidden, errs[0].UpstreamStatus)
	require.Equal(t, 2, errs[1].Turn)
	require.Equal(t, int64(22), errs[1].AccountID)
	require.Equal(t, "gpt-5.2-mapped", errs[1].UpstreamModel)
	require.Equal(t, http.StatusTooManyRequests, errs[1].UpstreamStatus)

	// The turn-scoped attribution is cleared on the next turn.
	BeginOpsStreamTurn(c, 3)
	value, _ := c.Get(OpsUpstreamModelKey)
	require.Equal(t, "", value)
}

func TestV07T50OpsPerTurnCapKeepsLatest(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	for turn := 1; turn <= maxOpsStreamErrorsPerRequest+6; turn++ {
		BeginOpsStreamTurn(c, turn)
		MarkOpsStreamFailure(c, "server_error", "boom", "synthetic", http.StatusBadGateway)
	}
	errs := GetOpsStreamErrors(c)
	require.Len(t, errs, maxOpsStreamErrorsPerRequest)
	require.Equal(t, 7, errs[0].Turn)
	require.Equal(t, maxOpsStreamErrorsPerRequest+6, errs[len(errs)-1].Turn)
}

func TestV07T50OpsStreamFailureSkipMonitoringIsPerTurn(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)

	BeginOpsStreamTurn(c, 1)
	c.Set(OpsSkipPassthroughKey, true)
	MarkOpsStreamFailure(c, "server_error", "boom", "synthetic", http.StatusBadGateway)

	BeginOpsStreamTurn(c, 2)
	MarkOpsStreamFailure(c, "server_error", "boom", "synthetic", http.StatusBadGateway)

	errs := GetOpsStreamErrors(c)
	require.Len(t, errs, 2)
	require.True(t, errs[0].SkipMonitoring)
	require.False(t, errs[1].SkipMonitoring)
}

func TestV07T50MarkOpenAIWSClientVisibleFailure(t *testing.T) {
	t.Run("response.failed nested error", func(t *testing.T) {
		c, _ := gin.CreateTestContext(nil)
		markOpenAIWSClientVisibleFailure(c, "response.failed", []byte(`{"type":"response.failed","response":{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too long","status_code":400}}}`))
		got, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.True(t, got.CountTowardsSLA)
		require.Equal(t, http.StatusBadRequest, got.IntendedStatus)
		require.Equal(t, "invalid_request_error", got.ErrType)
		require.Equal(t, "context_length_exceeded", got.Code)
		require.Equal(t, "too long", got.Message)
	})

	t.Run("completed does not mark", func(t *testing.T) {
		c, _ := gin.CreateTestContext(nil)
		markOpenAIWSClientVisibleFailure(c, "response.completed", []byte(`{"type":"response.completed"}`))
		_, ok := GetOpsStreamError(c)
		require.False(t, ok)
	})

	t.Run("sensitive query parameters are redacted", func(t *testing.T) {
		c, _ := gin.CreateTestContext(nil)
		markOpenAIWSClientVisibleFailure(c, "error", []byte(`{"type":"error","error":{"code":"invalid_api_key","message":"bad key ?api_key=sk-secret"}}`))
		got, ok := GetOpsStreamError(c)
		require.True(t, ok)
		require.NotContains(t, got.Message, "sk-secret")
		require.Contains(t, got.Message, "api_key=***")
	})
}

func TestV07T50SetOpsUpstreamModelStoresOnlyTrimmedModelSlug(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	SetOpsUpstreamModel(c, "  gpt-5.6-sol  ")
	value, ok := c.Get(OpsUpstreamModelKey)
	require.True(t, ok)
	require.Equal(t, "gpt-5.6-sol", value)

	SetOpsUpstreamModel(c, "  ")
	value, ok = c.Get(OpsUpstreamModelKey)
	require.True(t, ok)
	require.Equal(t, "gpt-5.6-sol", value)

	ClearOpsUpstreamModel(c)
	value, ok = c.Get(OpsUpstreamModelKey)
	require.True(t, ok)
	require.Equal(t, "", value)
}
