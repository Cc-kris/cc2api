package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAINonStreamResponsesClassifyBodyBeforeHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const usageJSON = `,"usage":{"input_tokens":8,"output_tokens":3,"total_tokens":11,"input_tokens_details":{"cached_tokens":2}}`
	const responsePrefix = `{"id":"resp_test","object":"response","created_at":123,"model":"gpt-test","output":[{"type":"message","content":[{"type":"output_text","text":"event: text\ndata: text"}]}],"metadata":{"fixture":"kept"},"status":`
	const applicationJSON = "application/json"
	const eventStream = "text/event-stream"
	withUsage := responsePrefix + `"completed"` + usageJSON + `}`
	withoutUsage := responsePrefix + `"completed"}`
	wantUsage := OpenAIUsage{InputTokens: 8, OutputTokens: 3, CacheReadInputTokens: 2}

	type fixture struct {
		name, header, wire, wantBody, wantType string
		wantUsage                              OpenAIUsage
	}
	cases := []fixture{
		{"normal JSON", applicationJSON, withUsage, withUsage, applicationJSON, wantUsage},
		{"JSON without header", "", withUsage, withUsage, applicationJSON, wantUsage},
		{"JSON with vendor media type", "application/vnd.responses+json", withUsage, withUsage, "application/vnd.responses+json", wantUsage},
		{"JSON with SSE header", eventStream, withUsage, withUsage, applicationJSON, wantUsage},
		{"JSON without usage", applicationJSON, withoutUsage, withoutUsage, applicationJSON, OpenAIUsage{}},
		{"JSON without usage with SSE header", eventStream, withoutUsage, withoutUsage, applicationJSON, OpenAIUsage{}},
		{"framed stream without terminal with JSON header", applicationJSON, "data: {\"type\":\"response.created\"}\n\n", "", eventStream, OpenAIUsage{}},
	}
	for _, terminal := range []string{"completed", "incomplete", "cancelled", "canceled"} {
		want := responsePrefix + fmt.Sprintf(`%q`, terminal) + usageJSON
		if terminal != "completed" {
			want += `,"incomplete_details":{"reason":"fixture"}`
		}
		want += `}`
		event := "response." + terminal
		wire := fmt.Sprintf("event: %s\r\ndata: {\"type\":%q,\"response\":%s}\r\n\r\n", event, event, want)
		for _, header := range []string{eventStream, applicationJSON, ""} {
			cases = append(cases, fixture{event + " header=" + header, header, wire, want, "application/json; charset=utf-8", wantUsage})
		}
	}

	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, auth := range []string{AccountTypeAPIKey, AccountTypeOAuth} {
		for _, passthrough := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/passthrough=%v", auth, passthrough), func(t *testing.T) {
				for _, tt := range cases {
					t.Run(tt.name, func(t *testing.T) {
						recorder := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(recorder)
						c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
						// Simulate a relayed Content-Type to verify the writer replaces it.
						c.Header("Content-Type", tt.header)
						resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tt.wire))}
						if tt.header != "" {
							resp.Header.Set("Content-Type", tt.header)
						}
						account := &Account{Platform: PlatformOpenAI, Type: auth}
						var usage *OpenAIUsage
						var responseID string
						var billingPayload []byte
						if passthrough {
							result, err := svc.handleNonStreamingResponsePassthrough(c.Request.Context(), resp, c, "gpt-test", "gpt-test", account)
							require.NoError(t, err)
							usage, responseID, billingPayload = result.usage, result.responseID, result.billingPayload
						} else {
							result, err := svc.handleNonStreamingResponse(c.Request.Context(), resp, c, account, "gpt-test", "gpt-test")
							require.NoError(t, err)
							usage, responseID, billingPayload = result.usage, result.responseID, result.billingPayload
						}
						require.Equal(t, http.StatusOK, recorder.Code)
						require.Equal(t, tt.wantType, recorder.Header().Get("Content-Type"))
						require.Equal(t, tt.wantUsage, *usage)
						if tt.wantBody == "" {
							require.Equal(t, tt.wire, recorder.Body.String())
							return
						}
						require.JSONEq(t, tt.wantBody, recorder.Body.String())
						require.JSONEq(t, tt.wantBody, string(billingPayload))
						require.Equal(t, "resp_test", responseID)
					})
				}
			})
		}
	}
}
