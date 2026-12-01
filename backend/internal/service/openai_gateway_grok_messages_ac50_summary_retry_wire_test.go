//go:build unit

package service

// AC50 application-protocol regression for the Grok Messages bridge.
//
// The existing wire tests cover: flat decrypt 400 -> success, nested decrypt
// 400/422 -> terminal failure after the single recovery, an ordinary nested 400
// that must not retry, and transport-failure budget accounting. This file adds
// the forwarding-path gaps:
//
//   - nested decrypt 400 and flat decrypt 422 must recover (the envelope form
//     and the 422 status must not change the recovery decision);
//   - after the recovery re-marshal, the reasoning config summary stays "auto",
//     a large ordinary JSON integer survives exactly (UseNumber), and the
//     prompt-cache / conversation identity / credential are unchanged;
//   - the recovery budget is exactly one for a repeated flat 400 as well;
//   - 400/422 bodies that merely mention encrypted_content, or merely mention
//     decrypt without encrypted_content, must stay terminal (one upstream call).

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	grokMessagesAC50SummaryRetryBody = `{"model":"grok","max_tokens":9007199254740993,"system":"ac50 stable system prompt","metadata":{"user_id":"{\"session_id\":\"ac50-summary-session\"}"},"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"provider summary text","signature":"ac50-provider-ciphertext"},{"type":"tool_use","id":"toolu_ac50_lookup","name":"lookup","input":{"page":2}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ac50_lookup","content":"ac50 retained tool result"},{"type":"text","text":"continue"}]}]}`

	grokMessagesAC50FlatDecrypt400   = `{"code":"invalid-argument","error":"Could not decrypt the provided encrypted_content."}`
	grokMessagesAC50NestedDecrypt400 = `{"error":{"code":"invalid_encrypted_content","message":"Could not decrypt the provided encrypted_content."}}`
)

func newGrokMessagesAC50Context(t *testing.T) (*httptest.ResponseRecorder, *gin.Context, []byte) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(grokMessagesAC50SummaryRetryBody)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body)))
	c.Set("api_key", &APIKey{ID: 502})
	return rec, c, body
}

func newGrokMessagesAC50Service(accountID int64, token string, responses []*http.Response) (*OpenAIGatewayService, *httpUpstreamRecorder, *Account) {
	account := healthyGrokOAuthGatewayTestAccount(accountID, token)
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
	upstream := &httpUpstreamRecorder{responses: responses}
	svc := &OpenAIGatewayService{httpUpstream: upstream, accountRepo: repo, grokTokenProvider: NewGrokTokenProvider(repo, nil)}
	return svc, upstream, account
}

func TestGrokMessagesAC50RecordsOneQuotaError(t *testing.T) {
	const id = 506
	rec, c, body := newGrokMessagesAC50Context(t)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"Retry-After":                    {"45"},
			"X-Ratelimit-Limit-Requests":     {"100"},
			"X-Ratelimit-Remaining-Requests": {"0"},
		},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Synthetic account request quota exhausted"}}`)),
	}
	svc, upstream, account := newGrokMessagesAC50Service(id, "fixture-token", []*http.Response{resp})
	result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "", "")
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
	require.Nil(t, result)
	require.Len(t, upstream.requests, 1)
	require.Empty(t, rec.Body.String())
	repo := svc.accountRepo.(*grokQuotaAccountRepo)
	require.Equal(t, 1, repo.updateCalls)
	require.Equal(t, 1, repo.rateLimitedCalls)
	require.EqualValues(t, id, repo.lastRateLimitedID)
}

func requireGrokAC50RequestInvariants(t *testing.T, first, second []byte) {
	t.Helper()
	require.Equal(t, "auto", gjson.GetBytes(first, "reasoning.summary").String())
	require.Equal(t, "auto", gjson.GetBytes(second, "reasoning.summary").String())
	effort := gjson.GetBytes(first, "reasoning.effort").String()
	require.NotEmpty(t, effort)
	require.Equal(t, effort, gjson.GetBytes(second, "reasoning.effort").String())

	// 2^53+1 must not round to 2^53 on the recovery re-marshal.
	require.Equal(t, int64(9007199254740993), gjson.GetBytes(first, "max_output_tokens").Int())
	require.Equal(t, int64(9007199254740993), gjson.GetBytes(second, "max_output_tokens").Int())
	require.Contains(t, string(second), `"max_output_tokens":9007199254740993`)
	require.NotContains(t, string(second), "9007199254740992")

	require.Contains(t, string(second), "ac50 retained tool result")
	require.Contains(t, string(second), "ac50 stable system prompt")

	identity := gjson.GetBytes(first, "prompt_cache_key").String()
	require.NotEmpty(t, identity)
	require.Equal(t, identity, gjson.GetBytes(second, "prompt_cache_key").String())
}

func TestGrokMessagesAC50DecryptRecoveryEnvelopeMatrix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reply  string
	}{
		{"flat 400 decrypt", http.StatusBadRequest, grokMessagesAC50FlatDecrypt400},
		{"nested 400 decrypt", http.StatusBadRequest, grokMessagesAC50NestedDecrypt400},
		{"flat 422 decrypt", http.StatusUnprocessableEntity, grokMessagesAC50FlatDecrypt400},
		{"nested 422 decrypt", http.StatusUnprocessableEntity, grokMessagesAC50NestedDecrypt400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, c, body := newGrokMessagesAC50Context(t)
			svc, upstream, account := newGrokMessagesAC50Service(151, "ac50-token", []*http.Response{
				grokCompactWireReply(tc.status, tc.reply),
				grokMessagesSSECompletedResponse("resp_ac50_matrix", 0),
			})

			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "fixture-cache", "")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.bodies, 2)

			first, second := string(upstream.bodies[0]), string(upstream.bodies[1])
			require.Contains(t, first, "ac50-provider-ciphertext")
			require.NotContains(t, second, "ac50-provider-ciphertext")
			require.False(t, gjson.GetBytes(upstream.bodies[1], `input.#(type=="reasoning")`).Exists(),
				"the rejected reasoning item must be dropped from the recovery body")

			requireGrokAC50RequestInvariants(t, upstream.bodies[0], upstream.bodies[1])
			require.Equal(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
			conversation := upstream.requests[0].Header.Get(grokConversationIDHeader)
			require.NotEmpty(t, conversation)
			require.Equal(t, conversation, upstream.requests[1].Header.Get(grokConversationIDHeader))

			require.NotContains(t, rec.Body.String(), `"type":"error"`)
		})
	}
}

func TestGrokMessagesAC50DecryptRecoveryBudgetIsExactlyOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reply  string
	}{
		{"flat 400 twice", http.StatusBadRequest, grokMessagesAC50FlatDecrypt400},
		{"flat 422 twice", http.StatusUnprocessableEntity, grokMessagesAC50FlatDecrypt400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, c, body := newGrokMessagesAC50Context(t)
			svc, upstream, account := newGrokMessagesAC50Service(152, "ac50-token-budget", []*http.Response{
				grokCompactWireReply(tc.status, tc.reply),
				grokCompactWireReply(tc.status, tc.reply),
			})

			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "fixture-cache", "")
			require.Error(t, err)
			require.Nil(t, result)
			require.Len(t, upstream.bodies, 2, "the recovery budget must not allow a third upstream call")
			require.Contains(t, string(upstream.bodies[0]), "ac50-provider-ciphertext")
			require.NotContains(t, string(upstream.bodies[1]), "ac50-provider-ciphertext")
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"error"`))
		})
	}
}

func TestGrokMessagesAC50NonDecrypt400IsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reply  string
	}{
		{"flat ordinary 400", http.StatusBadRequest, `{"code":"invalid-argument","error":"temperature out of range"}`},
		{"nested encrypted_content without decrypt", http.StatusBadRequest, `{"error":{"code":"invalid-argument","message":"encrypted_content is not supported for this model"}}`},
		{"decrypt word without encrypted_content", http.StatusBadRequest, `{"error":{"message":"could not decrypt the provided image"}}`},
		{"nested ordinary 422", http.StatusUnprocessableEntity, `{"error":{"code":"invalid-argument","message":"temperature out of range"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, c, body := newGrokMessagesAC50Context(t)
			svc, upstream, account := newGrokMessagesAC50Service(153, "ac50-token-terminal", []*http.Response{
				grokCompactWireReply(tc.status, tc.reply),
			})

			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "fixture-cache", "")
			require.Error(t, err)
			require.Nil(t, result)
			require.Len(t, upstream.bodies, 1, "a non-decrypt rejection must not consume the recovery budget")
			require.Contains(t, string(upstream.bodies[0]), "ac50-provider-ciphertext")
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"error"`))
		})
	}
}
