//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const grokCompactWireRequest = `{"model":"grok","stream":false,"store":true,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"tool_choice":"required","metadata":{"large_id":9007199254740993},"input":[{"type":"compaction","encrypted_content":"old-opaque","summary":[{"type":"summary_text","text":"prior summary"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"latest question"}]}]}`

func TestForwardGrokCompactWire(t *testing.T) {
	for _, encrypted := range []bool{true, false} {
		t.Run(fmt.Sprintf("encrypted=%t", encrypted), func(t *testing.T) {
			output := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"new summary"}]}`
			if encrypted {
				output = `{"type":"reasoning","encrypted_content":"new-opaque"},` + output
			}
			upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, `{"id":"resp_compact","object":"response","model":"grok-4.5","status":"completed","metadata":{"large_id":9007199254740993},"output":[`+output+`],"usage":{"input_tokens":12,"output_tokens":3}}`)}
			rec, c, svc, account := setupGrokCompactWire(t, upstream)
			result, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(grokCompactWireRequest), "grok", false, time.Now())
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
			wire := gjson.ParseBytes(upstream.lastBody)
			require.Equal(t, gjson.False, wire.Get("stream").Type)
			require.Equal(t, gjson.False, wire.Get("store").Type)
			// Compact prohibits tool calls without dropping the declarations in the request.
			require.Equal(t, "none", wire.Get("tool_choice").String())
			require.JSONEq(t, gjson.Get(grokCompactWireRequest, "tools").Raw, wire.Get("tools").Raw)
			require.Equal(t, "reasoning.encrypted_content", wire.Get("include.0").String())
			require.Equal(t, "reasoning", wire.Get("input.0.type").String())
			require.Equal(t, "old-opaque", wire.Get("input.0.encrypted_content").String())
			require.Equal(t, "<conversation_summary>\nprior summary\n</conversation_summary>", wire.Get("input.1.content.0.text").String())
			require.Equal(t, "latest question", wire.Get("input.2.content.0.text").String())
			require.Equal(t, grokCompactSummaryPrompt, wire.Get("input.3.content.0.text").String())
			require.Equal(t, "9007199254740993", wire.Get("metadata.large_id").Raw)
			if !encrypted {
				require.ErrorContains(t, err, "response has no reasoning.encrypted_content")
				require.Nil(t, result)
				require.False(t, c.Writer.Written())
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "resp_compact", result.ResponseID)
			require.Equal(t, 12, result.Usage.InputTokens)
			client := gjson.Parse(rec.Body.String())
			require.Equal(t, int64(1), client.Get("output.#").Int())
			require.Equal(t, "compaction", client.Get("output.0.type").String())
			require.Equal(t, "new-opaque", client.Get("output.0.encrypted_content").String())
			require.Equal(t, "new summary", client.Get("output.0.summary.0.text").String())
			require.Equal(t, "9007199254740993", client.Get("metadata.large_id").Raw)
		})
	}
}

func TestForwardGrokCompactRecoveryWire(t *testing.T) {
	for _, tc := range []struct {
		name, body    string
		status, calls int
	}{
		{"flat encrypted", `{"code":"invalid_encrypted_content","error":"invalid encrypted content"}`, http.StatusBadRequest, 2},
		{"nested compaction", `{"error":{"code":"invalid_compaction","message":"compaction rejected"}}`, http.StatusUnprocessableEntity, 2},
		{"flat decode", `{"code":"compaction_decode_error","message":"compaction rejected"}`, http.StatusBadRequest, 2},
		{"message-only compaction blob", `{"error":{"code":"invalid-argument","message":"Could not decode the compaction blob."}}`, http.StatusBadRequest, 2},
		{"top-level encrypted message", `{"code":"invalid-argument","error":{"type":"invalid_request_error"},"message":"Could not decrypt encrypted_content because it was modified"}`, http.StatusBadRequest, 2},
		{"top-level compaction detail", `{"error":{"type":"invalid_request_error"},"detail":"failed to deserialize compaction summary history"}`, http.StatusBadRequest, 2},
		{"ordinary bad request", `{"error":{"code":"invalid-argument","message":"temperature out of range"}}`, http.StatusBadRequest, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{responses: []*http.Response{grokCompactWireReply(tc.status, tc.body), grokCompactWireReply(tc.status, tc.body)}}
			rec, c, svc, account := setupGrokCompactWire(t, upstream)
			result, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(grokCompactWireRequest), "grok", false, time.Now())
			require.Error(t, err)
			require.Nil(t, result)
			require.GreaterOrEqual(t, rec.Code, 400)
			require.Len(t, upstream.requests, tc.calls)
			require.Equal(t, "old-opaque", gjson.GetBytes(upstream.bodies[0], "input.0.encrypted_content").String())
			if tc.calls == 2 {
				first, second := gjson.ParseBytes(upstream.bodies[0]), gjson.ParseBytes(upstream.bodies[1])
				require.NotContains(t, string(upstream.bodies[1]), "old-opaque")
				require.Equal(t, first.Get("metadata").Raw, second.Get("metadata").Raw)
				require.Equal(t, "9007199254740993", second.Get("metadata.large_id").Raw)
				require.Equal(t, "reasoning", second.Get("input.0.type").String())
				require.False(t, second.Get("input.0.encrypted_content").Exists())
				require.JSONEq(t, first.Get("input.1").Raw, second.Get("input.1").Raw)
				require.Equal(t, first.Get("input.2").Raw, second.Get("input.2").Raw)
				require.Equal(t, upstream.requests[0].URL, upstream.requests[1].URL)
				require.Equal(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
			}
		})
	}
}

func grokCompactWireReply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func setupGrokCompactWire(t *testing.T, upstream *httpUpstreamRecorder) (*httptest.ResponseRecorder, *gin.Context, *OpenAIGatewayService, *Account) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", strings.NewReader(grokCompactWireRequest))
	c.Set("api_key", &APIKey{ID: 4535})
	account := &Account{ID: 4535, Platform: PlatformGrok, Type: AccountTypeAPIKey, Status: StatusActive,
		Credentials: map[string]any{"api_key": "synthetic-compact-key", "base_url": "https://api.x.ai/v1"}}
	return rec, c, &OpenAIGatewayService{httpUpstream: upstream}, account
}
