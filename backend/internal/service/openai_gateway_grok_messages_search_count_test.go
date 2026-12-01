//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// AC95 T23: /v1/messages reaches Grok through the Responses upstream, so the
// native search surcharge must be counted on both the buffered and streaming
// conversions and carried on the forward result for billing.
func TestForwardAsAnthropicGrokCountsNativeSearchBuffered(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"grok","max_tokens":64,"messages":[{"role":"user","content":"latest news?"}]}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Set("api_key", &APIKey{ID: 5403})

	account, svc, upstream := grokMessagesSearchTestService()
	upstream.resp = grokMessagesSearchBufferedResponse()

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.GrokNativeSearchCount)
	require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
}

func TestForwardAsAnthropicGrokCountsNativeSearchStreamingOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"grok","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"latest news?"}]}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Set("api_key", &APIKey{ID: 5404})

	account, svc, upstream := grokMessagesSearchTestService()
	// The same search call is reported as a completed output item and again in
	// the terminal response; the counter must treat it as one call.
	upstream.resp = grokMessagesSearchStreamingResponse()

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.GrokNativeSearchCount)
	require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
}

// A plain assistant turn carries no native search and must not trigger the
// downstream search surcharge.
func TestForwardAsAnthropicGrokNoNativeSearchLeavesCountZero(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{"model":"grok","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	c.Set("api_key", &APIKey{ID: 5405})

	account, svc, upstream := grokMessagesSearchTestService()
	upstream.resp = grokMessagesSSECompletedResponse("resp_no_search", 0)

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Zero(t, result.GrokNativeSearchCount)
}

func grokMessagesSearchTestService() (*Account, *OpenAIGatewayService, *httpUpstreamRecorder) {
	account := healthyGrokOAuthGatewayTestAccount(58, "access-token")
	repo := &grokQuotaAccountRepo{
		mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
			accountsByID: map[int64]*Account{account.ID: account},
		},
	}
	upstream := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}
	return account, svc, upstream
}

func grokMessagesSearchBufferedResponse() *http.Response {
	body := strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_search_buffered","object":"response","model":"grok-4.5","status":"completed","output":[{"type":"web_search_call","id":"ws_1","status":"completed"},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"news"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func grokMessagesSearchStreamingResponse() *http.Response {
	body := strings.Join([]string{
		fmt.Sprintf(`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"ws_1","status":"completed"}}`),
		"",
		`data: {"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"news"}`,
		"",
		`data: {"type":"response.completed","response":{"id":"resp_search_streaming","object":"response","model":"grok-4.5","status":"completed","output":[{"type":"web_search_call","id":"ws_1","status":"completed"},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"news"}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
