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
// and a terminal event may normalize the status of an image with a result.
func TestProxyOpenAIWSHTTPBridgeTurn_ImagePartialAndTerminalNormalization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, terminalType := range []string{"response.completed", "response.done"} {
		t.Run(terminalType, func(t *testing.T) {
			verifyWSHTTPBridgeImageTerminal(t, terminalType)
		})
	}
}

func verifyWSHTTPBridgeImageTerminal(t *testing.T, terminalType string) {
	t.Helper()

	partial := `{"type":"response.image_generation_call.partial_image","sequence_number":1,"partial_image_b64":"inert-partial","partial_image_index":0,"output_format":"png"}`
	const terminalTemplate = `{"type":"TERMINAL_TYPE","sequence_number":2,"response":{"id":"resp_bridge_img","object":"response","status":"completed","output":[{"id":"ig_bridge_1","type":"image_generation_call","status":"in_progress","result":"inert-final"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	terminal := strings.Replace(terminalTemplate, "TERMINAL_TYPE", terminalType, 1)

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
	require.Equal(t, terminalType, gjson.GetBytes(got[1], "type").String())
	require.Equal(t, 1, result.Usage.InputTokens)
	require.Equal(t, 1, result.Usage.OutputTokens)
	require.Equal(t, "completed", gjson.GetBytes(got[1], "response.output.0.status").String(), "terminal nested status normalized")
	require.Equal(t, "inert-final", gjson.GetBytes(got[1], "response.output.0.result").String(), "terminal result retained")
	require.Equal(t, "resp_bridge_img", gjson.GetBytes(got[1], "response.id").String())
}
