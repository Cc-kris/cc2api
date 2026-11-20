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

// Buffered alias-path overflow: the first intermediate input+cache sum and the
// total must saturate at MaxInt64 on the wire. Billing buckets stay raw.
const t65MaxInt64 = "9223372036854775807"

func TestAliasUsageBuffered_ChatOverflowSaturatesWire(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_alias_chat_buf_overflow"}},
		Body: io.NopCloser(strings.NewReader(aliasUsageStream(
			`{"input_tokens":9223372036854775807,"cache_read_input_tokens":1}`,
			`{"output_tokens":1}`,
		))),
	}
	reasoningEffort := "medium"
	svc := &GatewayService{}
	result, err := svc.handleCCBufferedFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.Usage.CacheReadInputTokens)
	require.Equal(t, 9223372036854775807, result.Usage.InputTokens, "billing keeps raw uncached input")

	body := rec.Body.String()
	require.Equal(t, t65MaxInt64, gjson.Get(body, "usage.prompt_tokens").Raw, "prompt_tokens saturates at MaxInt64")
	require.Equal(t, t65MaxInt64, gjson.Get(body, "usage.total_tokens").Raw, "total_tokens saturates at MaxInt64")
	require.Equal(t, "1", gjson.Get(body, "usage.completion_tokens").Raw)
	require.Equal(t, "1", gjson.Get(body, "usage.prompt_tokens_details.cached_tokens").Raw)
}

func TestAliasUsageBuffered_ResponsesOverflowSaturatesWire(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{
		Header: http.Header{"x-request-id": []string{"rid_alias_resp_buf_overflow"}},
		Body: io.NopCloser(strings.NewReader(aliasUsageStream(
			`{"input_tokens":9223372036854775807,"cache_read_input_tokens":1}`,
			`{"output_tokens":1}`,
		))),
	}
	svc := &GatewayService{}
	result, err := svc.handleResponsesBufferedStreamingResponse(resp, c, "claude-sonnet-4.5", "claude-sonnet-4.5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.Usage.CacheReadInputTokens)
	require.Equal(t, 9223372036854775807, result.Usage.InputTokens, "billing keeps raw uncached input")

	body := rec.Body.String()
	require.Equal(t, t65MaxInt64, gjson.Get(body, "usage.input_tokens").Raw, "input_tokens saturates at MaxInt64")
	require.Equal(t, t65MaxInt64, gjson.Get(body, "usage.total_tokens").Raw, "total_tokens saturates at MaxInt64")
	require.Equal(t, "1", gjson.Get(body, "usage.output_tokens").Raw)
	require.Equal(t, "1", gjson.Get(body, "usage.input_tokens_details.cached_tokens").Raw)
}

// Normal control: exact raw values must not change on the buffered alias paths.
func TestAliasUsageBuffered_NormalTotalsExactRaw(t *testing.T) {
	stream := func(rid string) (*http.Response, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		_ = c
		return &http.Response{
			Header: http.Header{"x-request-id": []string{rid}},
			Body: io.NopCloser(strings.NewReader(aliasUsageStream(
				`{"input_tokens":10,"cache_read_input_tokens":5}`,
				`{"output_tokens":3}`,
			))),
		}, rec
	}

	t.Run("chat", func(t *testing.T) {
		resp, rec := stream("rid_alias_chat_buf_normal")
		c, _ := gin.CreateTestContext(rec)
		reasoningEffort := "medium"
		svc := &GatewayService{}
		_, err := svc.handleCCBufferedFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now())
		require.NoError(t, err)
		body := rec.Body.String()
		require.Equal(t, "15", gjson.Get(body, "usage.prompt_tokens").Raw)
		require.Equal(t, "18", gjson.Get(body, "usage.total_tokens").Raw)
		require.Equal(t, "3", gjson.Get(body, "usage.completion_tokens").Raw)
	})

	t.Run("responses", func(t *testing.T) {
		resp, rec := stream("rid_alias_resp_buf_normal")
		c, _ := gin.CreateTestContext(rec)
		svc := &GatewayService{}
		_, err := svc.handleResponsesBufferedStreamingResponse(resp, c, "claude-sonnet-4.5", "claude-sonnet-4.5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
		require.NoError(t, err)
		body := rec.Body.String()
		require.Equal(t, "15", gjson.Get(body, "usage.input_tokens").Raw)
		require.Equal(t, "18", gjson.Get(body, "usage.total_tokens").Raw)
		require.Equal(t, "3", gjson.Get(body, "usage.output_tokens").Raw)
	})
}
