//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardGrokChatVisionImageFirstOrderAndDetailPreserved(t *testing.T) {
	const body = `{"model":"grok-4.5","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ==","detail":"low"}},{"type":"text","text":"Between the images"},{"type":"input_image","image_url":"https://images.example.invalid/second.png","detail":"high"}]}]}`
	rec, c, svc, account, upstream := setupGrokChatVisionWire(body, grokChatBridgeCompletedResponse("resp_order", 20))
	require.Empty(t, resolveGrokCacheIdentity(c, []byte(body), "", "grok-4.5"))
	result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
	require.NoError(t, err)
	require.Equal(t, grokChatResponsesEndpoint, result.UpstreamEndpoint)
	require.Equal(t, xai.DefaultCLIBaseURL+"/responses", upstream.lastReq.URL.String())
	wire := gjson.ParseBytes(upstream.lastBody)
	require.False(t, wire.Get("prompt_cache_key").Exists())
	require.JSONEq(t, `[{"type":"input_image","image_url":"data:image/png;base64,QQ==","detail":"low"},{"type":"input_text","text":"Between the images"},{"type":"input_image","image_url":"https://images.example.invalid/second.png","detail":"high"}]`, wire.Get("input.0.content").Raw)
	require.Contains(t, rec.Body.String(), "cached ok")
}

func TestForwardGrokChatInvalidImageDetailFallsBackRaw(t *testing.T) {
	const body = `{"model":"grok-4.5","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ==","detail":"ultra"}},{"type":"text","text":"after"}]}]}`
	resp := grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"raw reply"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	rec, c, svc, account, upstream := setupGrokChatVisionWire(body, resp)
	result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "explicit-cache-key", "")
	require.NoError(t, err)
	require.Equal(t, grokChatRawEndpoint, result.UpstreamEndpoint)
	require.Equal(t, xai.DefaultCLIBaseURL+"/chat/completions", upstream.lastReq.URL.String())
	original, wire := gjson.Parse(body), gjson.ParseBytes(upstream.lastBody)
	require.JSONEq(t, original.Get("messages").Raw, wire.Get("messages").Raw)
	require.Contains(t, rec.Body.String(), "raw reply")
}
