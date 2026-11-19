package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Synthetic offline regression: a mapped request must see its public model name
// even when upstream returns an alias. Only protocol model fields are rewritten.
func TestMappedResponseModelPreservesOtherData(t *testing.T) {
	svc := &OpenAIGatewayService{}
	body := `{"model":"alias","text":"mapped alias","tool":{"model":"mapped","arguments":"{\"model\":\"alias\"}"}}`
	want := `{"model":"public","text":"mapped alias","tool":{"model":"mapped","arguments":"{\"model\":\"alias\"}"}}`
	require.Equal(t, want, string(svc.replaceModelInResponseBody([]byte(body), "mapped", "public")))
	require.Equal(t, "data: "+want, svc.replaceModelInSSELine("data: "+body, "mapped", "public"))
	for _, body := range []string{
		`{"model":"alias",`, `{"model":"alias"} trailing`, `{"model":null}`, `{"model":42}`, `{"model":{}}`, `{"model":[]}`, `{"model":true}`,
		`{"text":"alias","tool":{"model":"alias"}}`,
	} {
		require.Equal(t, body, string(svc.replaceModelInResponseBody([]byte(body), "mapped", "public")))
		require.Equal(t, "data: "+body, svc.replaceModelInSSELine("data: "+body, "mapped", "public"))
	}
	for _, models := range [][2]string{{"same", "same"}, {"", "public"}, {"mapped", ""}} {
		body := `{"model":"alias","response":{"model":"alias"}}`
		require.Equal(t, body, string(svc.replaceModelInResponseBody([]byte(body), models[0], models[1])))
		require.Equal(t, "data: "+body, svc.replaceModelInSSELine("data: "+body, models[0], models[1]))
	}
	require.Equal(t, `data: {"response":{"model":42}}`, svc.replaceModelInSSELine(`data: {"response":{"model":42}}`, "mapped", "public"))
	require.Equal(t, `{"model":"public"}`, string(svc.replaceModelInResponseBody([]byte(`{"model":""}`), "mapped", "public")))
	// Text delta frames without a model key pass through unchanged.
	delta := `data: {"type":"response.output_text.delta","delta":"model text"}`
	require.Equal(t, delta, svc.replaceModelInSSELine(delta, "mapped", "public"))
}

// In-memory Forward regression: the client receives the public model name, while
// the existing observer still records the upstream alias and headers are unchanged.
func TestMappedResponseModelForwarding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const returned = "glm-5.3-alias"
	const mapped = "ZHIPU/GLM-5.3"
	const publicName = "public-model"
	for _, passthrough := range []bool{false, true} {
		for _, kind := range []string{"json", "stream"} {
			name := kind
			if passthrough {
				name += "/passthrough"
			}
			t.Run(name, func(t *testing.T) {
				payload := `{"model":"` + returned + `","choices":[{"delta":{"content":"keep alias","tool_calls":[{"function":{"arguments":"{\"model\":\"alias\"}"}}]}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
				contentType := "application/json"
				body := payload
				if kind == "stream" {
					contentType = "text/event-stream"
					body = "data: " + payload + "\n\ndata: [DONE]\n\n"
				}
				want := strings.Replace(payload, `"model":"`+returned+`"`, `"model":"`+publicName+`"`, 1)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}
				svc := &OpenAIGatewayService{}
				account := &Account{ID: 1}
				var err error
				switch {
				case kind == "json" && passthrough:
					_, err = svc.handleNonStreamingResponsePassthrough(context.Background(), resp, c, publicName, mapped, account)
				case kind == "json":
					_, err = svc.handleNonStreamingResponse(context.Background(), resp, c, account, publicName, mapped)
				case passthrough:
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), publicName, mapped)
				default:
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), publicName, mapped)
				}
				require.NoError(t, err)
				require.Contains(t, rec.Body.String(), want)
				require.Equal(t, contentType, rec.Header().Get("Content-Type"))
				require.Equal(t, returned, ObservedUpstreamResponseModel(c))
				require.NotContains(t, rec.Body.String(), returned)
			})
		}
	}
}
