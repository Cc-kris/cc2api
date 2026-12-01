package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newV043RejectedFieldUpstream(t *testing.T, handler http.Handler) *v043LoopbackUpstream {
	t.Helper()
	target := &url.URL{Scheme: "http", Host: "v043-rejected-field-fixture.invalid"}
	upstream := httptest.NewTestServer(t, handler)
	client := upstream.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &v043LoopbackUpstream{target: target, client: client}
}

func TestV043RejectedFieldNativeAndPassthroughForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, test := range []struct{ name, request, param string }{
			{"max_output_tokens", `"max_output_tokens":100,`, "max_output_tokens"},
			// V05-T05：未声明 namespace 工具的 API Key 请求会在首发前主动剥离调用项 namespace，
			// 因此用例声明 namespace 工具使首发保留该字段，继续覆盖「上游拒绝后反应式剥离」路径。
			{"tool_namespace", `"tools":[{"type":"namespace","name":"unwanted","tools":[{"type":"function","name":"tool","parameters":{"type":"object"}}]}],`, "input[0].namespace"},
		} {
			t.Run(fmt.Sprintf("%v/%s", passthrough, test.name), func(t *testing.T) {
				var hits atomic.Int32
				upstream := newV043RejectedFieldUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					attempt := hits.Add(1)
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Equal(t, "/v1/responses", r.URL.Path)
					assert.Equal(t, "1", r.Header.Get("X-V043-Test-Account"))
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.Equal(t, "gpt-4o", gjson.GetBytes(body, "model").String())
					key := "max_output_tokens"
					if test.name == "tool_namespace" {
						key = "input.0.namespace"
						assert.Equal(t, "c1", gjson.GetBytes(body, "input.0.call_id").String())
						assert.Equal(t, "okay", gjson.GetBytes(body, "input.1.output").String())
					}
					if attempt == 1 {
						assert.True(t, gjson.GetBytes(body, key).Exists(), "first attempt must carry the rejected field")
						w.WriteHeader(400)
						fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","code":"unsupported_parameter","param":%q,"message":"Unsupported parameter"}}`, test.param)
						return
					}
					assert.False(t, gjson.GetBytes(body, key).Exists(), "retry must remove the rejected field")
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, v043SuccessSSE)
				}))
				cfg := &config.Config{}
				cfg.Gateway.FailoverOnAnyError = true
				svc := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
				account := &service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test", "pool_mode": true}, Extra: map[string]any{"openai_passthrough": passthrough, "openai_responses_mode": "force_responses"}}
				input := `"hello"`
				if test.name == "tool_namespace" {
					input = `[{"type":"function_call","name":"tool","call_id":"c1","arguments":"{}","namespace":"unwanted"},{"type":"function_call_output","call_id":"c1","output":"okay"}]`
				}
				body := []byte(`{"model":"gpt-4o","stream":true,"instructions":"fixture",` + test.request + `"input":` + input + `}`)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body))
				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.EqualValues(t, 2, hits.Load())
			})
		}
	}
}

func TestV043Deterministic400NativeAndPassthroughForward(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprint(passthrough), func(t *testing.T) {
			var hits atomic.Int32
			upstream := newV043RejectedFieldUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/v1/responses", r.URL.Path)
				w.WriteHeader(400)
				io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"invalid_value","param":"temperature","message":"Invalid temperature"}}`)
			}))
			cfg := &config.Config{}
			cfg.Gateway.FailoverOnAnyError = true
			svc := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
			account := &service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test", "pool_mode": true}, Extra: map[string]any{"openai_passthrough": passthrough, "openai_responses_mode": "force_responses"}}
			body := []byte(`{"model":"gpt-4o","stream":true,"instructions":"fixture","input":"hello"}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body))
			_, err := svc.Forward(context.Background(), c, account, body)
			require.Error(t, err)
			var failover *service.UpstreamFailoverError
			require.False(t, errors.As(err, &failover))
			require.EqualValues(t, 1, hits.Load())
			require.Equal(t, 400, rec.Code)
			if passthrough {
				// V06-AC116: passthrough 非 failover 400 一律收敛到通用 envelope，
				// 不再回传上游的 type/code/param。确定性拒绝与不换号的语义不变。
				require.JSONEq(t, `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`, rec.Body.String())
			} else {
				// 非 passthrough 的确定性 400 保持原生结构体。
				require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
				require.Equal(t, "invalid_value", gjson.Get(rec.Body.String(), "error.code").String())
				require.Equal(t, "temperature", gjson.Get(rec.Body.String(), "error.param").String())
			}
		})
	}
}
