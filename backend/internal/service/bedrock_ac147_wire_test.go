package service

import (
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

func TestBedrockAC147_CCCompatHeaderMatchesInvokeBody(t *testing.T) {
	const (
		model             = "claude-opus-4-6"
		contextManagement = `{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`
		body              = `{"model":"` + model + `","max_tokens":32,"provider":"fixture","metadata":{"user_id":"fixture"},` +
			`"anthropic_beta":["body-only-unsupported"],"context_management":` + contextManagement + `,"messages":[{"role":"user","content":"fixture"}]}`
	)
	for _, beta := range []struct {
		name, clientHeader string
		want               []string
	}{
		{"supported_pair", "unsupported-fixture, context-management-2025-06-27, fine-grained-tool-streaming-2025-05-14, context-management-2025-06-27", []string{"context-management-2025-06-27", "fine-grained-tool-streaming-2025-05-14"}},
		{"all_filtered", "unsupported-fixture", nil},
	} {
		for _, path := range []struct {
			name   string
			stream bool
			suffix string
		}{
			{"unary", false, "/invoke"},
			{"streaming", true, "/invoke-with-response-stream"},
		} {
			for _, mode := range []string{"apikey", "sigv4"} {
				t.Run(beta.name+"/"+path.name+"/"+mode, func(t *testing.T) {
					groupID := int64(17)
					channels := &ChannelService{}
					channels.cache.Store(&channelCache{
						loadedAt: time.Now(),
						channelByGroupID: map[int64]*Channel{groupID: {
							Status:         StatusActive,
							FeaturesConfig: map[string]any{featureKeyBedrockCCCompat: true},
						}},
					})
					// Both builders use static fixtures and the same in-memory recorder.
					account := &Account{Platform: PlatformAnthropic, Type: AccountTypeBedrock, Credentials: map[string]any{
						"auth_mode": mode, "api_key": "fixture-only", "aws_access_key_id": "fixture-id", "aws_secret_access_key": "fixture-only",
					}}
					reply := `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`
					if path.stream {
						// No response frames are needed for a request-construction test.
						reply = ""
					}
					upstream := &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)),
					}}
					svc := &GatewayService{channelService: channels, httpUpstream: upstream}
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
					c.Request.Header.Set("Anthropic-Beta", beta.clientHeader)
					parsed := &ParsedRequest{
						Model: model, Stream: path.stream,
						Body: svc.ApplyBedrockCCCompat(c, []byte(body), model, account, &groupID),
					}
					if len(beta.want) == 0 {
						require.Empty(t, c.Request.Header.Values("Anthropic-Beta"))
					} else {
						require.Equal(t, []string{strings.Join(beta.want, ", ")}, c.Request.Header.Values("Anthropic-Beta"))
					}

					_, err := svc.forwardBedrock(c.Request.Context(), c, account, parsed, time.Now())
					require.NoError(t, err)
					require.Len(t, upstream.requests, 1)
					require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, path.suffix))
					// The filtered gateway header supplies the token set. Bedrock Invoke
					// carries it in JSON, never as a separate outbound HTTP header.
					require.Empty(t, upstream.lastReq.Header.Values("Anthropic-Beta"))
					require.True(t, gjson.ValidBytes(upstream.lastBody))
					for _, field := range []string{"provider", "metadata"} {
						require.False(t, gjson.GetBytes(upstream.lastBody, field).Exists(), field)
					}
					if len(beta.want) == 0 {
						require.False(t, gjson.GetBytes(upstream.lastBody, "anthropic_beta").Exists())
						require.False(t, gjson.GetBytes(upstream.lastBody, "context_management").Exists())
					} else {
						require.Equal(t, beta.want, bedrockAnthropicBetaNames(upstream.lastBody))
						require.JSONEq(t, contextManagement, gjson.GetBytes(upstream.lastBody, "context_management").Raw)
					}
				})
			}
		}
	}
}
