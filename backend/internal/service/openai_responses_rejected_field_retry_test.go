package service

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// A replayed conversation may contain many items with a status rejected by the
// upstream schema. One rejection must clear the whole item type: clearing one
// index per round trip exhausts the local one-retry compatibility budget.
func TestNormalizeOpenAIResponsesRejectedFieldRetryBodyClearsStatusForWholeType(t *testing.T) {
	input := make([]string, 0, 12)
	for i := 0; i < 10; i++ {
		input = append(input, `{"type":"tool_search_output","status":"completed","call_id":"call_`+strconv.Itoa(i)+`","tools":[]}`)
	}
	input = append(input, `{"type":"message","role":"user","status":"completed","content":"hi"}`)
	body := []byte(`{"input":[` + strings.Join(input, ",") + `]}`)
	responseBody := []byte(`{"error":{"code":"unknown_parameter","message":"Unknown parameter: 'input[7].status'.","param":"input[7].status"}}`)

	retryBody, reason, changed, err := normalizeOpenAIResponsesRejectedFieldRetryBody(http.StatusBadRequest, body, responseBody)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotEmpty(t, reason)
	for i := 0; i < 10; i++ {
		require.False(t, gjson.GetBytes(retryBody, "input."+strconv.Itoa(i)+".status").Exists(), "index %d", i)
		require.Equal(t, "call_"+strconv.Itoa(i), gjson.GetBytes(retryBody, "input."+strconv.Itoa(i)+".call_id").String())
	}
	require.Equal(t, "completed", gjson.GetBytes(retryBody, "input.10.status").String(), "a different item type keeps status")
}

func TestNormalizeOpenAIResponsesRejectedFieldRetryBodyClearsUntypedStatusAtIndexOnly(t *testing.T) {
	body := []byte(`{"input":[{"status":"keep_a"},{"status":"remove"}]}`)
	responseBody := []byte(`{"error":{"code":"unknown_parameter","message":"Unknown parameter: 'input[1].status'.","param":"input[1].status"}}`)
	retryBody, _, changed, err := normalizeOpenAIResponsesRejectedFieldRetryBody(http.StatusBadRequest, body, responseBody)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "keep_a", gjson.GetBytes(retryBody, "input.0.status").String())
	require.False(t, gjson.GetBytes(retryBody, "input.1.status").Exists())
}

func TestOpenAIForwardAC136RetriesRejectedCacheHintOnce(t *testing.T) {
	const body = `{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"keep","prompt_cache_breakpoint":true}],"prompt_cache_breakpoint":true}`
	const indexedRejection = `{"error":{"code":"invalid_parameter","param":"input[0].prompt_cache_breakpoint"}}`
	const topLevelRejection = `{"error":{"code":"invalid_parameter","param":"prompt_cache_breakpoint"}}`
	const success = `{"id":"resp_fixture","output":[],"usage":{"input_tokens":13,"output_tokens":4}}`
	for _, tc := range []struct {
		name        string
		passthrough bool
	}{
		{name: "native"},
		{name: "passthrough", passthrough: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, secondRejects := range []bool{false, true} {
				name, status, responseBody := "success", http.StatusOK, success
				if secondRejects {
					name, status, responseBody = "rejection repeats", http.StatusBadRequest, topLevelRejection
				}
				t.Run(name, func(t *testing.T) {
					response := func(code int, payload string) *http.Response {
						return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}
					}
					responses := []*http.Response{
						response(http.StatusBadRequest, indexedRejection), response(status, responseBody),
					}
					if secondRejects {
						responses = append(responses, response(http.StatusBadRequest, topLevelRejection))
					} else {
						responses = append(responses, response(http.StatusOK, success))
					}
					upstream := &httpUpstreamRecorder{responses: responses}
					svc := newOpenAIImageGenerationControlTestService(upstream)
					c, rec := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
					account := newOpenAIImageGenerationControlTestAccount()
					account.Extra = map[string]any{"openai_passthrough": tc.passthrough}
					result, err := svc.Forward(t.Context(), c, account, []byte(body))
					wantBodies := 2
					if secondRejects {
						wantBodies = 3
					}
					require.Len(t, upstream.bodies, wantBodies)
					require.True(t, gjson.GetBytes(upstream.bodies[0], "input.0.prompt_cache_breakpoint").Bool())
					require.False(t, gjson.GetBytes(upstream.bodies[1], "input.0.prompt_cache_breakpoint").Exists())
					require.True(t, gjson.GetBytes(upstream.bodies[1], "prompt_cache_breakpoint").Bool())
					require.Equal(t, "keep", gjson.GetBytes(upstream.bodies[1], "input.0.content").String())
					require.Equal(t, status, rec.Code, rec.Body.String())
					if secondRejects {
						require.Error(t, err)
						require.Nil(t, result)
						return
					}
					require.NoError(t, err)
					require.Equal(t, 13, result.Usage.InputTokens)
					require.Equal(t, 4, result.Usage.OutputTokens)
				})
			}
		})
	}
}

func TestNormalizeOpenAIResponsesRejectedFieldRetryBodyAC136(t *testing.T) {
	const original = `{"prompt_cache_breakpoint":true,"input":[{"type":"message","content":null,"prompt_cache_breakpoint":true},{"type":"reasoning","content":null,"prompt_cache_breakpoint":true},{"type":"message","content":"keep"}],"sequence":9007199254740993}`
	for _, tc := range []struct {
		name, rejected, wirePath, replacement string
	}{
		{"top-level cache", `{"error":{"code":"invalid_parameter","param":"prompt_cache_breakpoint"}}`, "prompt_cache_breakpoint", ""},
		{"indexed cache", `{"error":{"message":"input[1].prompt_cache_breakpoint is not supported on this model"}}`, "input.1.prompt_cache_breakpoint", ""},
		{"message null", `{"error":{"code":"invalid_type","param":"input[0].content","message":"Invalid type for 'input[0].content': expected a string, but got null."}}`, "input.0.content", `""`},
		{"reasoning null", `{"error":{"code":"invalid_type","message":"Invalid type for input[1].content: received null"}}`, "input.1.content", ""},
		{"mismatched cache path", `{"error":{"code":"invalid_parameter","param":"prompt_cache_breakpoint","message":"input[1].prompt_cache_breakpoint is not supported on this model"}}`, "", ""},
		{"mismatched content path", `{"error":{"code":"invalid_type","param":"input[0].content","message":"Invalid type for input[1].content: got null"}}`, "", ""},
		{"non-null content", `{"error":{"code":"invalid_type","message":"Invalid type for input[2].content: got null"}}`, "", ""},
		{"request echo", `{"error":{"code":"invalid_value","message":"Invalid request"},"input":"prompt_cache_breakpoint is not supported on this model"}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(original)
			got, _, changed, err := normalizeOpenAIResponsesRejectedFieldRetryBody(http.StatusBadRequest, body, []byte(tc.rejected))
			require.NoError(t, err)
			require.Equal(t, original, string(body))
			require.Equal(t, tc.wirePath != "", changed)
			if !changed {
				require.Nil(t, got)
				return
			}
			require.Equal(t, tc.replacement, gjson.GetBytes(got, tc.wirePath).Raw)
			require.Equal(t, "9007199254740993", gjson.GetBytes(got, "sequence").Raw)
			require.Equal(t, "keep", gjson.GetBytes(got, "input.2.content").String())
			for _, sibling := range []string{"prompt_cache_breakpoint", "input.0.prompt_cache_breakpoint", "input.1.prompt_cache_breakpoint"} {
				if sibling != tc.wirePath {
					require.Equal(t, "true", gjson.GetBytes(got, sibling).Raw)
				}
			}
			budget := newOpenAIResponsesRejectedFieldRetryState(body)
			require.True(t, budget.Allow(got))
			require.False(t, budget.Allow(got), "the same repaired body must not consume a second retry")
		})
	}
}

func TestOpenAIResponsesRejectedFieldRetryStateRejectsDuplicateBodyAndCap(t *testing.T) {
	state := newOpenAIResponsesRejectedFieldRetryState([]byte(`{"initial":true}`))
	seen := map[string]struct{}{}
	for attempt := 0; attempt < maxOpenAIResponsesRejectedFieldRetries; attempt++ {
		body := []byte(`{"attempt":` + strconv.Itoa(attempt) + `}`)
		require.True(t, state.Allow(body))
		seen[string(body)] = struct{}{}
	}
	for body := range seen {
		require.False(t, state.Allow([]byte(body)), "duplicate body must not consume more budget")
	}
	require.False(t, state.Allow([]byte(`{"attempt":"overflow"}`)), "budget must cap at maxOpenAIResponsesRejectedFieldRetries")
}

func TestOpenAIResponsesRejectedFieldRetryStateForRequestSharesBoundedBudgetAcrossAccounts(t *testing.T) {
	c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	initialBody := []byte(`{"account":0}`)
	accountA := openAIResponsesRejectedFieldRetryStateForRequest(c, initialBody)
	accountB := openAIResponsesRejectedFieldRetryStateForRequest(c, initialBody)
	require.NotSame(t, accountA, accountB)

	for attempt := 1; attempt <= maxOpenAIResponsesRejectedFieldRetries; attempt++ {
		state := accountA
		if attempt%2 == 0 {
			state = accountB
		}
		require.True(t, state.Allow([]byte(`{"account":`+strconv.Itoa(attempt)+`}`)), "attempt %d", attempt)
	}
	require.False(t, openAIResponsesRejectedFieldRetryStateForRequest(c, initialBody).Allow([]byte(`{"account":"overflow"}`)))
}

func TestOpenAIResponsesRejectedFieldRetryStateForRequestAllowsSameTransformAcrossAccounts(t *testing.T) {
	c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	initialBody := []byte(`{"initial":true}`)
	accountA := openAIResponsesRejectedFieldRetryStateForRequest(c, initialBody)
	accountB := openAIResponsesRejectedFieldRetryStateForRequest(c, initialBody)
	transformed := []byte(`{"transformed":true}`)

	require.True(t, accountA.Allow(transformed))
	require.True(t, accountB.Allow(transformed), "a later account may apply the same transform")
	require.False(t, accountB.Allow(transformed), "a duplicate body is rejected per guard")
}
