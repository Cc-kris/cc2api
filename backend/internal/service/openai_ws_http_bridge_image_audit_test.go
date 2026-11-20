package service

import (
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

// In-memory: the HTTP-to-WS bridge normalizes each upstream SSE data line before
// it reaches writeClientMessage. Partial image events must pass through unchanged,
// and only a terminal completed event with a result may be rewritten to completed.
func TestProxyOpenAIWSHTTPBridgeTurn_ImagePartialAndTerminalNormalization(t *testing.T) {
	gin.SetMode(gin.TestMode)

	partial := `{"type":"response.image_generation_call.partial_image","sequence_number":1,"partial_image_b64":"inert-partial","partial_image_index":0,"output_format":"png"}`
	terminal := `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_bridge_img","object":"response","status":"completed","output":[{"id":"ig_bridge_1","type":"image_generation_call","status":"in_progress","result":"inert-final"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`

	body := "data: " + partial + "\n\n" + "data: " + terminal + "\n\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 301, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-token", "base_url": "https://bridge.fixture.invalid/v1"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
	var writes [][]byte

	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "fixture-token", payload, len(payload), "gpt-5", "", "", "", "", 1, func(message []byte) error {
		writes = append(writes, append([]byte(nil), message...))
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 1)

	// The bridge stamps response.created_at onto terminal events, so the terminal
	// frame is checked field by field rather than byte for byte.
	var got [][]byte
	for _, w := range writes {
		if seq := gjson.GetBytes(w, "sequence_number").Int(); seq == 1 || seq == 2 {
			got = append(got, w)
		}
	}
	require.Len(t, got, 2, "partial and terminal upstream events must reach the client")
	require.Equal(t, partial, string(got[0]), "partial_image event must be byte-identical")
	require.Equal(t, "completed", gjson.GetBytes(got[1], "response.output.0.status").String(), "terminal nested status normalized")
	require.Equal(t, "inert-final", gjson.GetBytes(got[1], "response.output.0.result").String(), "terminal result retained")
	require.Equal(t, "resp_bridge_img", gjson.GetBytes(got[1], "response.id").String())
}
