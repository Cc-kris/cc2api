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

// TestAliasUsageBuffered_ChatBillingAndWire runs the buffered Chat path over the
// same synthetic stream table as the streaming tests, so the two modes stay in
// step on billing and on the JSON usage they return.
func TestAliasUsageBuffered_ChatBillingAndWire(t *testing.T) {
	for _, tc := range aliasUsageCases() {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			resp := &http.Response{
				Header: http.Header{"x-request-id": []string{"rid_alias_chat_buf"}},
				Body:   io.NopCloser(strings.NewReader(aliasUsageStream(tc.startUsage, tc.deltaUsage))),
			}
			reasoningEffort := "medium"
			svc := &GatewayService{}
			result, err := svc.handleCCBufferedFromAnthropic(resp, c, "gpt-5", "claude-sonnet-4.5", &reasoningEffort, time.Now())
			require.NoError(t, err)
			require.NotNil(t, result)

			require.Equal(t, tc.billingIn, result.Usage.InputTokens, "billing uncached input")
			require.Equal(t, tc.billingOut, result.Usage.OutputTokens, "billing output")
			require.Equal(t, tc.billingRead, result.Usage.CacheReadInputTokens, "billing cache read")
			require.Equal(t, tc.billingCC, result.Usage.CacheCreationInputTokens, "billing cache creation")

			body := rec.Body.String()
			require.Equal(t, tc.wireTotal, gjson.Get(body, "usage.prompt_tokens").Int(), "wire prompt_tokens is the inclusive total")
			require.Equal(t, tc.wireCached, gjson.Get(body, "usage.prompt_tokens_details.cached_tokens").Int(), "wire cached_tokens")
		})
	}
}

// TestAliasUsageBuffered_ResponsesBillingAndWire is the buffered Responses
// counterpart of the Chat test above.
func TestAliasUsageBuffered_ResponsesBillingAndWire(t *testing.T) {
	for _, tc := range aliasUsageCases() {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			resp := &http.Response{
				Header: http.Header{"x-request-id": []string{"rid_alias_responses_buf"}},
				Body:   io.NopCloser(strings.NewReader(aliasUsageStream(tc.startUsage, tc.deltaUsage))),
			}
			svc := &GatewayService{}
			result, err := svc.handleResponsesBufferedStreamingResponse(resp, c, "claude-sonnet-4.5", "claude-sonnet-4.5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
			require.NoError(t, err)
			require.NotNil(t, result)

			require.Equal(t, tc.billingIn, result.Usage.InputTokens, "billing uncached input")
			require.Equal(t, tc.billingOut, result.Usage.OutputTokens, "billing output")
			require.Equal(t, tc.billingRead, result.Usage.CacheReadInputTokens, "billing cache read")
			require.Equal(t, tc.billingCC, result.Usage.CacheCreationInputTokens, "billing cache creation")

			body := rec.Body.String()
			require.Equal(t, tc.wireTotal, gjson.Get(body, "usage.input_tokens").Int(), "wire input_tokens is the inclusive total")
			require.Equal(t, tc.wireCached, gjson.Get(body, "usage.input_tokens_details.cached_tokens").Int(), "wire cached_tokens")
			require.Equal(t, tc.wireCacheCrt, gjson.Get(body, "usage.cache_creation_input_tokens").Int(), "wire cache creation")
		})
	}
}
