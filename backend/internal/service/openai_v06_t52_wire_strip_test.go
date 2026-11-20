package service

import (
	"bytes"
	"context"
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

// Synthetic declarative items only. No tool is executed.
// Malformed type-constrained id is stripped on the wire, typed call and
// reference pair up, and an unknown-type real item keeps its colliding id.
func TestForward_OAuthStripsMalformedConstrainedIDAndPreservesRealCollisionOnWire(t *testing.T) {
	body := `{"model":"gpt-5.1-codex","stream":true,"store":true,"instructions":"x","input":[` +
		`{"type":"custom_tool_call","id":"call_1","call_id":"call_1","name":"shell","input":"pwd"},` +
		`{"type":"custom_tool_call_output","call_id":"call_1","output":"ok"},` +
		`{"type":"future_item","id":"call_2","payload":"keep"},` +
		`{"type":"item_reference","id":"call_1"},` +
		`{"type":"item_reference","id":"call_2"}]}`

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
				"data: [DONE]\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 604, Name: "t52-wire", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Concurrency: 1, Status: StatusActive, Schedulable: true, RateMultiplier: f64p(1),
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"},
		Extra:       map[string]any{"openai_passthrough": false},
	}

	_, err := svc.Forward(context.Background(), c, account, []byte(body))
	require.NoError(t, err)
	require.NotNil(t, upstream.lastBody)
	input := gjson.GetBytes(upstream.lastBody, "input").Array()
	require.Len(t, input, 5)
	require.False(t, input[0].Get("id").Exists(), "malformed type-constrained id must not reach the wire")
	require.Equal(t, "ctc_1", input[0].Get("call_id").String())
	require.Equal(t, "ctc_1", input[1].Get("call_id").String())
	require.Equal(t, "future_item", input[2].Get("type").String())
	require.Equal(t, "call_2", input[2].Get("id").String(), "unknown-type real item id must survive")
	require.Equal(t, "ctc_1", input[3].Get("id").String())
	require.Equal(t, "call_2", input[4].Get("id").String(), "reference to a real item id must not be rewritten")
}
