package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIUnarySSETerminalClassification(t *testing.T) {
	gin.SetMode(gin.TestMode)
	frame := func(event, data string) string { return "event: " + event + "\r\ndata: " + data + "\r\n\r\n" }
	bare := frame("error", `{"error":{"message":"unspecified rejection"}}`)
	transient := frame("error", `{"type":"error","error":{"message":"Temporary upstream failure, please retry"}}`)
	failed := frame("response.failed", `{"type":"response.failed","response":{"status":"failed","error":{"message":"unspecified rejection"}}}`)
	completed := frame("response.completed", `{"type":"response.completed","response":{"id":"terminal","output":[],"usage":{"input_tokens":5,"output_tokens":2}}}`)
	done := "data: [DONE]\n\n"
	queued := frame("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":{"id":"queued","type":"message","role":"assistant","content":[{"type":"output_text","text":"do not relay"}]}}`)
	const contextMessage = "input exceeds the context window"
	contextFailure := frame("response.failed", `{"type":"response.failed","response":{"error":{"code":"context_length_exceeded","message":"`+contextMessage+` https://example.invalid/path?api_key=fixture-secret"}}}`)
	for _, passthrough := range []bool{false, true} {
		mode := "ordinary"
		if passthrough {
			mode = "passthrough"
		}
		t.Run(mode, func(t *testing.T) {
			for _, tt := range []struct {
				name, path, wire, want string
				commit                 bool
			}{
				{"bare generic conservative", "/v1/responses", bare, "protocol", false},
				{"bare transient", "/v1/responses", transient, "failover", false},
				{"failed uses full classifier", "/v1/responses", failed, "failover", false},
				{"later completion supersedes buffered failure without replaying abandoned output", "/v1/responses", bare + queued + failed + completed, "completed", false},
				{"last typed failure before done wins", "/v1/responses", transient + completed + queued + failed + done, "failover", false},
				{"completed supersedes bare error and stops trailers", "/v1/responses", transient + completed + done + queued + failed, "completed", false},
				{"bare error cannot override typed terminal", "/v1/responses", completed + transient, "completed", false},
				{"later completion uses fresh terminal usage", "/v1/responses", frame("response.completed", `{"type":"response.completed","response":{"id":"terminal","output":[],"usage":{"input_tokens":99,"output_tokens":77}}}`) + completed + queued, "completed", false},
				{"queued output before the last terminal is retained", "/v1/responses", completed + queued + completed + done, "completed-queued", false},
				{"different response does not inherit old output", "/v1/responses", queued + strings.ReplaceAll(completed, `"terminal"`, `"old"`) + completed, "completed", false},
				{"unseparated done still cuts off queued trailers", "/v1/responses", strings.TrimSuffix(completed, "\r\n") + strings.TrimSuffix(done, "\n") + queued + failed, "completed", false},
				{"done cuts off queued failure", "/v1/responses", done + failed, "done", false},
				{"context window no switch", "/v1/responses", contextFailure, "context", false},
				{"compact signal wins", "/v1/responses/compact", contextFailure, "compact", false},
				{"committed failure unchanged", "/v1/responses", failed, "committed", true},
				{"committed completion unchanged", "/v1/responses", completed, "committed", true},
			} {
				t.Run(tt.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, tt.path, nil)
					if tt.commit {
						c.Data(http.StatusAccepted, "text/plain", []byte("existing body"))
					}
					resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tt.wire)), Header: http.Header{"Content-Type": {"text/event-stream"}, "Retry-After": {"30"}, "X-Upstream-Private": {"fixture-header"}}}
					svc := &OpenAIGatewayService{cfg: &config.Config{}}
					account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
					var usage *OpenAIUsage
					var err error
					if passthrough {
						var result *openaiNonStreamingResultPassthrough
						result, err = svc.handleNonStreamingResponsePassthrough(c.Request.Context(), resp, c, "model", "model", account)
						if result != nil {
							usage = result.usage
						}
					} else {
						var result *openaiNonStreamingResult
						result, err = svc.handleNonStreamingResponse(c.Request.Context(), resp, c, account, "model", "model")
						if result != nil {
							usage = result.usage
						}
					}
					switch tt.want {
					case "failover":
						var failover *UpstreamFailoverError
						require.ErrorAs(t, err, &failover)
						require.False(t, c.Writer.Written())
					case "protocol", "context":
						var failover *UpstreamFailoverError
						require.Error(t, err)
						require.NotErrorAs(t, err, &failover)
						require.Equal(t, http.StatusBadGateway, rec.Code)
						require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
						if tt.want == "context" {
							require.Contains(t, rec.Body.String(), contextMessage)
							require.NotContains(t, rec.Body.String(), "fixture-secret")
							if passthrough {
								require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
								require.Equal(t, "30", rec.Header().Get("Retry-After"))
								require.Empty(t, rec.Header().Get("X-Upstream-Private"))
							}
						}
					case "compact":
						var signal *openAICompactFallbackSignal
						require.ErrorAs(t, err, &signal)
						require.False(t, c.Writer.Written())
					case "committed":
						require.Error(t, err)
						require.Equal(t, http.StatusAccepted, rec.Code)
						require.Equal(t, "existing body", rec.Body.String())
					case "completed", "completed-queued":
						require.NoError(t, err)
						require.Equal(t, "terminal", gjson.Get(rec.Body.String(), "id").String())
						if tt.want == "completed-queued" {
							require.Equal(t, "queued", gjson.Get(rec.Body.String(), "output.0.id").String())
						} else {
							require.Empty(t, gjson.Get(rec.Body.String(), "output").Array())
						}
						require.Equal(t, 5, usage.InputTokens)
						require.Equal(t, 2, usage.OutputTokens)
					case "done":
						require.NoError(t, err)
						require.Equal(t, done, rec.Body.String())
					default:
						t.Fatalf("unspecified expectation %q", tt.want)
					}
				})
			}
		})
	}
}
