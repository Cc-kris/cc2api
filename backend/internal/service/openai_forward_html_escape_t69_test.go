package service

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V06-T69 / AC153 (b1c4be4ac): when Forward re-serializes a modified native
// Responses body without raw patches, HTML characters in untouched strings must
// reach upstream unescaped, matching the patched path.
func TestOpenAIForward_ReserializedBodyKeepsHTMLChars(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const input = `<b>a & b</b>`
	body := []byte(`{"model":"gpt-5.1","stream":false,"instructions":"fixture","input":"` + input + `","store":false}`)

	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"fixture-request"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"resp_fixture","object":"response","status":"completed","model":"gpt-5.1","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Concurrency: 1, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "fixture-access-token", "chatgpt_account_id": "fixture-account"}}

	_, _ = svc.Forward(c.Request.Context(), c, account, body)

	require.Len(t, upstream.bodies, 1)
	require.True(t, strings.Contains(string(upstream.bodies[0]), input),
		"upstream body escaped HTML characters: %s", upstream.bodies[0])
}
