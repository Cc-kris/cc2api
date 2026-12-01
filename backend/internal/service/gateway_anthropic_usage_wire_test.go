//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// aliasUsageCase describes one synthetic Anthropic stream. billing* are the
// expected uncached-input billing buckets. wire* are the client-visible totals.
type aliasUsageCase struct {
	name         string
	startUsage   string
	deltaUsage   string
	billingIn    int
	billingOut   int
	billingRead  int
	billingCC    int
	wireTotal    int64
	wireCached   int64
	wireCacheCrt int64
}

func aliasUsageCases() []aliasUsageCase {
	return []aliasUsageCase{
		{
			name:         "canonical control keeps anthropic buckets",
			startUsage:   `{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":8,"cache_read_input_tokens":15,"cache_creation_input_tokens":0}`,
			billingIn:    20,
			billingOut:   8,
			billingRead:  15,
			billingCC:    4,
			wireTotal:    39,
			wireCached:   15,
			wireCacheCrt: 4,
		},
		{
			name:         "zero miss is authoritative uncached input",
			startUsage:   `{"prompt_tokens":30,"prompt_cache_hit_tokens":15,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":8,"prompt_cache_miss_tokens":0}`,
			billingIn:    0,
			billingOut:   8,
			billingRead:  15,
			billingCC:    4,
			wireTotal:    19,
			wireCached:   15,
			wireCacheCrt: 4,
		},
		{
			name:         "hit-only late event preserves input and creation",
			startUsage:   `{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":8,"prompt_cache_hit_tokens":15}`,
			billingIn:    20,
			billingOut:   8,
			billingRead:  15,
			billingCC:    4,
			wireTotal:    39,
			wireCached:   15,
			wireCacheCrt: 4,
		},
		{
			name:         "cache-only after authoritative zero uses reconciled buckets",
			startUsage:   `{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":0,"cached_tokens":15,"prompt_cache_miss_tokens":0}`,
			billingRead:  15,
			billingCC:    4,
			wireTotal:    19,
			wireCached:   15,
			wireCacheCrt: 4,
		},
		{
			name:         "explicit miss without total sets uncached input",
			startUsage:   `{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":8,"prompt_cache_miss_tokens":7}`,
			billingIn:    7,
			billingOut:   8,
			billingRead:  11,
			billingCC:    4,
			wireTotal:    22,
			wireCached:   11,
			wireCacheCrt: 4,
		},
		{
			name:         "invalid and zero counts never erase prior values",
			startUsage:   `{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":8,"input_tokens":-5,"cache_read_input_tokens":0,"cached_tokens":-2,"cache_creation_input_tokens":-1,"prompt_tokens":-3,"prompt_cache_miss_tokens":-1,"prompt_cache_hit_tokens":-4}`,
			billingIn:    20,
			billingOut:   8,
			billingRead:  11,
			billingCC:    4,
			wireTotal:    35,
			wireCached:   11,
			wireCacheCrt: 4,
		},
		{
			name:         "prompt total without cache buckets clamps at zero",
			startUsage:   `{"prompt_tokens":10,"cached_tokens":15}`,
			deltaUsage:   `{"output_tokens":8}`,
			billingIn:    0,
			billingOut:   8,
			billingRead:  15,
			billingCC:    0,
			wireTotal:    15,
			wireCached:   15,
			wireCacheCrt: 0,
		},
		{
			// A non-integer alias beside valid counts must not drop the frame.
			name:         "malformed alias neighbor keeps canonical output and valid cache alias",
			startUsage:   `{"input_tokens":20,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":8,"prompt_tokens":"40","cached_tokens":15,"prompt_cache_hit_tokens":"x","prompt_cache_miss_tokens":1.5}`,
			billingIn:    20,
			billingOut:   8,
			billingRead:  15,
			billingCC:    4,
			wireTotal:    39,
			wireCached:   15,
			wireCacheCrt: 4,
		},
		{
			name:         "zero terminal output does not erase earlier output usage",
			startUsage:   `{"input_tokens":20,"output_tokens":8,"cache_read_input_tokens":11,"cache_creation_input_tokens":4}`,
			deltaUsage:   `{"output_tokens":0,"prompt_cache_hit_tokens":15}`,
			billingIn:    20,
			billingOut:   8,
			billingRead:  15,
			billingCC:    4,
			wireTotal:    39,
			wireCached:   15,
			wireCacheCrt: 4,
		},
	}
}

// aliasUsageStream builds the synthetic Anthropic SSE body for one case.
func aliasUsageStream(startUsage, deltaUsage string) string {
	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_alias\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4.5\",\"stop_reason\":\"\",\"usage\":" + startUsage + "}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"hello\"}}",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":" + deltaUsage + "}",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}",
	}
	return strings.Join(events, "\n\n") + "\n\n"
}

// aliasDataPayloads returns the JSON payloads of all "data:" lines in an SSE body.
func aliasDataPayloads(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		out = append(out, payload)
	}
	return out
}

func TestAliasUsageStream_ChatBillingAndWire(t *testing.T) {
	for _, tc := range aliasUsageCases() {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			resp := &http.Response{
				Header: http.Header{"x-request-id": []string{"rid_alias_chat"}},
				Body:   io.NopCloser(strings.NewReader(aliasUsageStream(tc.startUsage, tc.deltaUsage))),
			}
			reasoningEffort := "medium"
			svc := &GatewayService{}
			result, err := svc.handleCCStreamingFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now(), true)
			require.NoError(t, err)
			require.NotNil(t, result)

			require.Equal(t, tc.billingIn, result.Usage.InputTokens, "billing uncached input")
			require.Equal(t, tc.billingOut, result.Usage.OutputTokens, "billing output")
			require.Equal(t, tc.billingRead, result.Usage.CacheReadInputTokens, "billing cache read")
			require.Equal(t, tc.billingCC, result.Usage.CacheCreationInputTokens, "billing cache creation")

			var usagePayload string
			for _, p := range aliasDataPayloads(rec.Body.String()) {
				if gjson.Get(p, "usage.prompt_tokens").Exists() {
					usagePayload = p
				}
			}
			require.NotEmpty(t, usagePayload, "chat stream carries a usage chunk")
			require.Equal(t, tc.wireTotal, gjson.Get(usagePayload, "usage.prompt_tokens").Int(), "wire prompt_tokens is the inclusive total")
			require.Equal(t, tc.wireCached, gjson.Get(usagePayload, "usage.prompt_tokens_details.cached_tokens").Int(), "wire cached_tokens")
			require.Equal(t, int64(tc.billingOut), gjson.Get(usagePayload, "usage.completion_tokens").Int(), "wire completion count matches billing")
			require.Equal(t, int64(tc.billingIn+tc.billingRead+tc.billingCC), gjson.Get(usagePayload, "usage.prompt_tokens").Int(),
				"wire total equals billing buckets summed")
			require.Contains(t, rec.Body.String(), "[DONE]")
		})
	}
}

func TestAliasUsageStream_ResponsesBillingAndWire(t *testing.T) {
	for _, tc := range aliasUsageCases() {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			resp := &http.Response{
				Header: http.Header{"x-request-id": []string{"rid_alias_responses"}},
				Body:   io.NopCloser(strings.NewReader(aliasUsageStream(tc.startUsage, tc.deltaUsage))),
			}
			svc := &GatewayService{}
			result, err := svc.handleResponsesStreamingResponse(resp, c, "claude-sonnet-4.5", "claude-sonnet-4.5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
			require.NoError(t, err)
			require.NotNil(t, result)

			require.Equal(t, tc.billingIn, result.Usage.InputTokens, "billing uncached input")
			require.Equal(t, tc.billingOut, result.Usage.OutputTokens, "billing output")
			require.Equal(t, tc.billingRead, result.Usage.CacheReadInputTokens, "billing cache read")
			require.Equal(t, tc.billingCC, result.Usage.CacheCreationInputTokens, "billing cache creation")

			var completed string
			for _, p := range aliasDataPayloads(rec.Body.String()) {
				if gjson.Get(p, "type").String() == "response.completed" {
					completed = p
				}
			}
			require.NotEmpty(t, completed, "response.completed is emitted")
			require.Equal(t, tc.wireTotal, gjson.Get(completed, "response.usage.input_tokens").Int(), "wire input_tokens is the inclusive total")
			require.Equal(t, tc.wireCached, gjson.Get(completed, "response.usage.input_tokens_details.cached_tokens").Int(), "wire cached_tokens")
			require.Equal(t, tc.wireCacheCrt, gjson.Get(completed, "response.usage.cache_creation_input_tokens").Int(), "wire cache creation")
			require.Equal(t, int64(tc.billingOut), gjson.Get(completed, "response.usage.output_tokens").Int(), "wire output matches billing")
		})
	}
}

// TestAliasUsageStream_ResponsesOverflowSaturates checks that huge counts cap at
// MaxInt64 on the wire instead of wrapping negative. Billing keeps the raw input.
func TestAliasUsageStream_ResponsesOverflowSaturates(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_alias_overflow"}},
		Body: io.NopCloser(strings.NewReader(aliasUsageStream(
			`{"input_tokens":9223372036854775807,"cache_read_input_tokens":1}`,
			`{"output_tokens":1}`,
		))),
	}
	svc := &GatewayService{}
	result, err := svc.handleResponsesStreamingResponse(resp, c, "claude-sonnet-4.5", "claude-sonnet-4.5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.Usage.CacheReadInputTokens)

	var completed string
	for _, p := range aliasDataPayloads(rec.Body.String()) {
		if gjson.Get(p, "type").String() == "response.completed" {
			completed = p
		}
	}
	require.NotEmpty(t, completed)
	require.Equal(t, int64(9223372036854775807), gjson.Get(completed, "response.usage.input_tokens").Int(), "total saturates at MaxInt64")
	require.Equal(t, int64(9223372036854775807), gjson.Get(completed, "response.usage.total_tokens").Int(), "total_tokens saturates at MaxInt64")
}

// TestAliasUsageStream_ChatOverflowSaturates checks the streamed Chat total on the
// alias path. The raw JSON must hold MaxInt64 rather than a wrapped negative value.
func TestAliasUsageStream_ChatOverflowSaturates(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_alias_chat_overflow"}},
		Body: io.NopCloser(strings.NewReader(aliasUsageStream(
			`{"input_tokens":9223372036854775807,"cache_read_input_tokens":1}`,
			`{"output_tokens":1}`,
		))),
	}
	reasoningEffort := "medium"
	svc := &GatewayService{}
	result, err := svc.handleCCStreamingFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now(), true)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.Usage.CacheReadInputTokens)

	var usagePayload string
	for _, p := range aliasDataPayloads(rec.Body.String()) {
		if gjson.Get(p, "usage.prompt_tokens").Exists() {
			usagePayload = p
		}
	}
	require.NotEmpty(t, usagePayload, "chat stream carries a usage chunk")
	require.Equal(t, "9223372036854775807", gjson.Get(usagePayload, "usage.prompt_tokens").Raw, "prompt_tokens saturates at MaxInt64")
	require.Equal(t, "9223372036854775807", gjson.Get(usagePayload, "usage.total_tokens").Raw, "total_tokens saturates at MaxInt64")
}

// TestAliasUsageStream_ChatNormalTotalControl pins the non-overflow Chat total so
// the saturating path cannot change ordinary counts.
func TestAliasUsageStream_ChatNormalTotalControl(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_alias_chat_normal"}},
		Body: io.NopCloser(strings.NewReader(aliasUsageStream(
			`{"input_tokens":10,"cache_read_input_tokens":5}`,
			`{"output_tokens":3}`,
		))),
	}
	reasoningEffort := "medium"
	svc := &GatewayService{}
	result, err := svc.handleCCStreamingFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now(), true)
	require.NoError(t, err)
	require.NotNil(t, result)

	var usagePayload string
	for _, p := range aliasDataPayloads(rec.Body.String()) {
		if gjson.Get(p, "usage.prompt_tokens").Exists() {
			usagePayload = p
		}
	}
	require.NotEmpty(t, usagePayload, "chat stream carries a usage chunk")
	require.Equal(t, "15", gjson.Get(usagePayload, "usage.prompt_tokens").Raw)
	require.Equal(t, "18", gjson.Get(usagePayload, "usage.total_tokens").Raw)
}
