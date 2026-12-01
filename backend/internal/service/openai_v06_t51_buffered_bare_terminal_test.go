package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T51 / AC135 — buffered (stream=false) Responses path.
//
// A non-streaming downstream request can still get an SSE answer from the
// upstream. These tests drive the in-process buffered adapters
// handleSSEToJSON and handlePassthroughSSEToJSON directly and never call the
// streaming writers (handleStreamingResponse / handleStreamingResponsePassthrough).
// Each case asserts the client-visible body carries exactly one terminal so a
// pending bare error can never survive alongside a later authoritative terminal.

func t51BufFrame(payload string) string { return "data: " + payload + "\n\n" }

const (
	t51BufBareError = `{"type":"error","sequence_number":1,"error":{"code":"content_policy","message":"synthetic request blocked"}}`
	t51BufCompleted = `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_t51_buffered","object":"response","created_at":1700000100,"status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}}`
	t51BufDone      = `[DONE]`
)

type t51BufOutcome struct {
	body      string
	usage     *OpenAIUsage
	hasResult bool
	err       error
	status    int
	ctype     string
}

// t51BufRun calls the buffered SSE-to-JSON adapters for a stream=false request.
func t51BufRun(t *testing.T, passthrough bool, upstream string, account *Account) t51BufOutcome {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
	}

	out := t51BufOutcome{}
	if passthrough {
		result, err := svc.handlePassthroughSSEToJSON(resp, c, []byte(upstream), "fixture-model", "fixture-model", account)
		out.err = err
		out.hasResult = result != nil
		if result != nil {
			out.usage = result.usage
		}
	} else {
		result, err := svc.handleSSEToJSON(resp, c, []byte(upstream), "fixture-model", "fixture-model", account)
		out.err = err
		out.hasResult = result != nil
		if result != nil {
			out.usage = result.usage
		}
	}
	out.body = rec.Body.String()
	out.status = rec.Code
	out.ctype = rec.Header().Get("Content-Type")
	return out
}

func t51BufModes() []struct {
	name        string
	passthrough bool
} {
	return []struct {
		name        string
		passthrough bool
	}{
		{name: "standard", passthrough: false},
		{name: "passthrough", passthrough: true},
	}
}

// t51BufAssertSingleJSONObject proves the buffered reply is one JSON document,
// not a replayed SSE stream and not two concatenated envelopes.
func t51BufAssertSingleJSONObject(t *testing.T, body string) gjson.Result {
	t.Helper()
	require.NotEmpty(t, body, "buffered reply must not be empty")
	require.NotContains(t, body, "data:", "buffered reply must not replay SSE frames")
	require.NotContains(t, body, "event:", "buffered reply must not replay SSE frames")
	require.True(t, gjson.Valid(body), "buffered reply must be valid JSON: %s", body)

	dec := json.NewDecoder(strings.NewReader(body))
	var first any
	require.NoError(t, dec.Decode(&first), "first JSON document must decode")
	require.False(t, dec.More(), "buffered reply must contain exactly one JSON document: %s", body)
	require.IsType(t, map[string]any{}, first, "buffered reply must be a JSON object: %s", body)
	return gjson.Parse(body)
}

// A pending bare error is cleaned by a later response.completed: the client
// sees exactly that completed terminal and its usage, and the bare error text
// never leaks.
func TestOpenAIResponsesT51BufferedBareErrorThenCompletedIsOneTerminal(t *testing.T) {
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5111, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(t51BufBareError)+t51BufFrame(t51BufCompleted)+t51BufFrame(t51BufDone),
				account)

			require.NoError(t, out.err)
			require.True(t, out.hasResult)
			require.Equal(t, http.StatusOK, out.status)
			require.Contains(t, out.ctype, "application/json")

			response := t51BufAssertSingleJSONObject(t, out.body)
			require.Equal(t, "response", response.Get("object").String())
			require.Equal(t, "resp_t51_buffered", response.Get("id").String())
			require.Equal(t, "completed", response.Get("status").String())
			require.False(t, response.Get("error").Exists(), "bare error must not become the terminal")
			require.NotContains(t, out.body, `"type":"error"`, "bare error must not leak")
			require.NotContains(t, out.body, "synthetic request blocked", "bare error text must not leak")

			require.NotNil(t, out.usage)
			require.Equal(t, 7, out.usage.InputTokens)
			require.Equal(t, 3, out.usage.OutputTokens)
		})
	}
}

// A response.done terminal is equally authoritative after a bare error.
func TestOpenAIResponsesT51BufferedBareErrorThenDoneIsOneTerminal(t *testing.T) {
	done := `{"type":"response.done","sequence_number":2,"response":{"id":"resp_t51_buffered_done","object":"response","created_at":1700000101,"status":"completed","output":[],"usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16}}}`
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5112, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(t51BufBareError)+t51BufFrame(done)+t51BufFrame(t51BufDone),
				account)

			require.NoError(t, out.err)
			require.True(t, out.hasResult)

			response := t51BufAssertSingleJSONObject(t, out.body)
			require.Equal(t, "resp_t51_buffered_done", response.Get("id").String())
			require.False(t, response.Get("error").Exists())
			require.NotContains(t, out.body, `"type":"error"`)

			require.NotNil(t, out.usage)
			require.Equal(t, 11, out.usage.InputTokens)
			require.Equal(t, 5, out.usage.OutputTokens)
		})
	}
}

// A bare error that remains the only error at end of body is not authoritative.
// The buffered path must emit exactly one structured protocol error (502 JSON),
// with no SSE error frame and no synthesized success.
func TestOpenAIResponsesT51BufferedBareErrorOnlyIsOneProtocolError(t *testing.T) {
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5113, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(t51BufBareError)+t51BufFrame(t51BufDone),
				account)

			require.Error(t, out.err)
			require.False(t, out.hasResult)
			require.Nil(t, out.usage)
			require.Equal(t, http.StatusBadGateway, out.status)
			require.Contains(t, out.ctype, "application/json")

			envelope := t51BufAssertSingleJSONObject(t, out.body)
			require.Equal(t, "upstream_error", envelope.Get("error.type").String())
			require.Equal(t, "synthetic request blocked", envelope.Get("error.message").String())
			require.False(t, envelope.Get("response").Exists(), "must not synthesize a response terminal")
			require.NotContains(t, out.body, `"type":"response.failed"`)
			require.NotContains(t, out.body, `"type":"error"`)
			require.Equal(t, 1, strings.Count(out.body, `"upstream_error"`), "exactly one error envelope")
		})
	}
}

// With explicit transient evidence the conservative bare-error classifier is
// allowed to rotate accounts; no client terminal is written.
func TestOpenAIResponsesT51BufferedExplicitTransientBareErrorFailsOver(t *testing.T) {
	transient := `{"type":"error","sequence_number":1,"error":{"code":"server_error","message":"temporary upstream outage, please retry your request"}}`
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5114, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(transient)+t51BufFrame(t51BufDone),
				account)

			var failover *UpstreamFailoverError
			require.True(t, errors.As(out.err, &failover), "want failover error, got %v", out.err)
			require.False(t, out.hasResult)
			require.Nil(t, out.usage)
			require.Empty(t, out.body, "failover must not write a client terminal")
		})
	}
}

// A late bare error after an authoritative terminal must not reopen the
// response or add a second terminal.
func TestOpenAIResponsesT51BufferedCompletedThenLateBareErrorStaysAuthoritative(t *testing.T) {
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5115, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(t51BufCompleted)+t51BufFrame(t51BufBareError)+t51BufFrame(t51BufDone),
				account)

			require.NoError(t, out.err)
			require.True(t, out.hasResult)

			response := t51BufAssertSingleJSONObject(t, out.body)
			require.Equal(t, "resp_t51_buffered", response.Get("id").String())
			require.False(t, response.Get("error").Exists())
			require.NotContains(t, out.body, `"type":"error"`)
			require.NotContains(t, out.body, "synthetic request blocked")

			require.NotNil(t, out.usage)
			require.Equal(t, 7, out.usage.InputTokens)
			require.Equal(t, 3, out.usage.OutputTokens)
		})
	}
}

// Ordinary buffered success without any bare error is unchanged: one JSON
// response and the terminal usage.
func TestOpenAIResponsesT51BufferedOrdinarySuccessIsOneTerminal(t *testing.T) {
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5116, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(t51BufCompleted)+t51BufFrame(t51BufDone),
				account)

			require.NoError(t, out.err)
			require.True(t, out.hasResult)
			require.Equal(t, http.StatusOK, out.status)
			response := t51BufAssertSingleJSONObject(t, out.body)
			require.Equal(t, "resp_t51_buffered", response.Get("id").String())
			require.NotNil(t, out.usage)
			require.Equal(t, 7, out.usage.InputTokens)
			require.Equal(t, 3, out.usage.OutputTokens)
		})
	}
}

// An explicit response.failed is the terminal; it must produce one error reply
// with the upstream message, not a second synthesized frame.
func TestOpenAIResponsesT51BufferedResponseFailedIsOneProtocolError(t *testing.T) {
	failed := `{"type":"response.failed","sequence_number":1,"response":{"id":"resp_t51_failed","object":"response","created_at":1700000102,"status":"failed","output":[],"error":{"type":"invalid_request_error","message":"bad synthetic input"}}}`
	for _, mode := range t51BufModes() {
		t.Run(mode.name, func(t *testing.T) {
			account := &Account{ID: 5117, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			out := t51BufRun(t, mode.passthrough,
				t51BufFrame(failed)+t51BufFrame(t51BufDone),
				account)

			require.Error(t, out.err)
			require.False(t, out.hasResult)
			require.Equal(t, http.StatusBadGateway, out.status)

			envelope := t51BufAssertSingleJSONObject(t, out.body)
			require.Equal(t, "bad synthetic input", envelope.Get("error.message").String())
			require.NotContains(t, out.body, `"type":"response.failed"`)
			require.NotContains(t, out.body, `"type":"error"`)
		})
	}
}

// Repeated completed terminals collapse to the last authoritative one, and
// usage comes from that same terminal.
func TestOpenAIResponsesT51BufferedMultipleCompletedKeepsLast(t *testing.T) {
	first := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_t51_first","object":"response","created_at":1700000103,"status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`
	last := `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_t51_last","object":"response","created_at":1700000104,"status":"completed","output":[],"usage":{"input_tokens":9,"output_tokens":4,"total_tokens":13}}}`
	account := &Account{ID: 5118, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	out := t51BufRun(t, false,
		t51BufFrame(first)+t51BufFrame(last)+t51BufFrame(t51BufDone), account)

	require.NoError(t, out.err)
	require.True(t, out.hasResult)
	response := t51BufAssertSingleJSONObject(t, out.body)
	require.Equal(t, "resp_t51_last", response.Get("id").String())
	require.NotNil(t, out.usage)
	require.Equal(t, 9, out.usage.InputTokens)
	require.Equal(t, 4, out.usage.OutputTokens)
}
