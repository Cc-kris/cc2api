package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T51 / AC135: bare error followed by an authoritative terminal, driven
// through the real Responses handlers with synthetic in-process SSE only.

func t51BareErrorFrame(code string) string {
	return "data: {\"type\":\"error\",\"sequence_number\":1,\"error\":{\"code\":\"" + code + "\",\"message\":\"synthetic\"}}\n\n"
}

const t51CompletedFrame = "data: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_t51\",\"object\":\"response\",\"created_at\":1700000100,\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":7,\"output_tokens\":3,\"total_tokens\":10}}}\n\n"

// t51RunStreaming returns usage, whether the handler returned a result, the
// handler error, and the client-visible body.
func t51RunStreaming(t *testing.T, passthrough bool, body string, account *Account) (*OpenAIUsage, bool, error, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	if passthrough {
		result, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.5", "gpt-5.5")
		if result == nil {
			return nil, false, err, recorder.Body.String()
		}
		return result.usage, true, err, recorder.Body.String()
	}
	result, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.5", "gpt-5.5")
	if result == nil {
		return nil, false, err, recorder.Body.String()
	}
	return result.usage, true, err, recorder.Body.String()
}

func t51TerminalTypes(body string) []string {
	var types []string
	for _, payload := range sseDataPayloads(body) {
		switch typ := gjson.Get(payload, "type").String(); typ {
		case "response.completed", "response.failed", "response.done", "response.incomplete", "error":
			types = append(types, typ)
		}
	}
	return types
}

// A non-retryable bare error is held back. A later completed event supersedes
// it, so the client gets one completed terminal and usage is counted once.
func TestOpenAIResponsesT51NonRetryableBareErrorThenCompletedIsAuthoritative(t *testing.T) {
	oauth := &Account{ID: 5101, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	for _, passthrough := range []bool{false, true} {
		body := t51BareErrorFrame("content_policy") + t51CompletedFrame + "data: [DONE]\n\n"
		usage, hasResult, err, out := t51RunStreaming(t, passthrough, body, oauth)
		require.NoError(t, err, "passthrough=%v", passthrough)
		require.True(t, hasResult, "passthrough=%v", passthrough)
		require.NotNil(t, usage)
		require.Equal(t, 7, usage.InputTokens)
		require.Equal(t, 3, usage.OutputTokens)
		require.Equal(t, []string{"response.completed"}, t51TerminalTypes(out), "passthrough=%v body: %s", passthrough, out)
		require.NotContains(t, out, `"type":"error"`)
	}
}

// A transient bare error before any client output is failover-eligible. The
// handler returns a failover error and writes no client terminal.
func TestOpenAIResponsesT51TransientBareErrorBeforeOutputFailsOver(t *testing.T) {
	oauth := &Account{ID: 5102, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := t51BareErrorFrame("transient") + t51CompletedFrame + "data: [DONE]\n\n"
	_, _, err, out := t51RunStreaming(t, false, body, oauth)
	var failover *UpstreamFailoverError
	require.True(t, errors.As(err, &failover), "want failover error, got %v", err)
	require.Empty(t, t51TerminalTypes(out), "body: %s", out)
	require.NotContains(t, out, `"type":"error"`)
}

// A non-retryable bare error followed by [DONE] with no authoritative terminal
// synthesizes exactly one response.failed carrying the upstream response id.
func TestOpenAIResponsesT51NonRetryableBareErrorThenDoneFailsOnce(t *testing.T) {
	oauth := &Account{ID: 5103, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	for _, passthrough := range []bool{false, true} {
		body := "data: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_t51_fail\",\"object\":\"response\",\"created_at\":1700000200,\"status\":\"in_progress\",\"output\":[]}}\n\n" +
			t51BareErrorFrame("content_policy") + "data: [DONE]\n\n"
		_, _, err, out := t51RunStreaming(t, passthrough, body, oauth)
		require.Error(t, err, "passthrough=%v", passthrough)
		types := t51TerminalTypes(out)
		require.Equal(t, []string{"response.failed"}, types, "passthrough=%v body: %s", passthrough, out)
		require.NotContains(t, out, `"type":"error"`)
		var failed string
		for _, payload := range sseDataPayloads(out) {
			if gjson.Get(payload, "type").String() == "response.failed" {
				failed = payload
			}
		}
		require.Equal(t, "resp_t51_fail", gjson.Get(failed, "response.id").String())
	}
}

func TestOpenAIResponsesT51CompletedWithoutBareErrorStillSingleTerminal(t *testing.T) {
	oauth := &Account{ID: 5104, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := t51CompletedFrame + "data: [DONE]\n\n"
	usage, hasResult, err, out := t51RunStreaming(t, false, body, oauth)
	require.NoError(t, err)
	require.True(t, hasResult)
	require.NotNil(t, usage)
	require.Equal(t, 7, usage.InputTokens)
	require.Equal(t, []string{"response.completed"}, t51TerminalTypes(out), "body: %s", out)
}
