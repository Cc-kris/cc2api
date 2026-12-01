//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Two independent /v1/messages requests on the same Grok account and session
// must share cache routing and must never replay foreign or placeholder
// thinking signatures in either upstream body.
func TestGrokMessagesIndependentRequestsKeepIdentityAndDropForeignThinking(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := healthyGrokOAuthGatewayTestAccount(81, "synthetic-token")
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		grokMessagesSSECompletedResponse("resp_independent_one", 0),
		grokMessagesSSECompletedResponse("resp_independent_two", 0),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream, accountRepo: repo, grokTokenProvider: NewGrokTokenProvider(repo, nil)}

	turns := []string{"first request fixture", "second request fixture"}
	for _, turn := range turns {
		body := strings.Replace(grokMessagesThinkingWireBody, `"text":"continue"`, `"text":"`+turn+`"`, 1)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(body))
		c.Set("api_key", &APIKey{ID: 81})
		result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, []byte(body), "fixture-cache", "")
		require.NoError(t, err)
		require.NotNil(t, result)
	}

	require.Len(t, upstream.bodies, len(turns))
	require.Len(t, upstream.requests, len(turns))
	first := gjson.GetBytes(upstream.bodies[0], "prompt_cache_key").String()
	require.NotEmpty(t, first)
	for i, sent := range upstream.bodies {
		require.Contains(t, string(sent), turns[i])
		require.Contains(t, string(sent), `"encrypted_content":"fixture-reasoning"`)
		require.Contains(t, string(sent), "retained result")
		require.Contains(t, string(sent), "9007199254740993")
		require.NotContains(t, string(sent), "gAAAA-foreign")
		require.NotContains(t, string(sent), "ccswitch-openai-reasoning-v1:")
		require.NotContains(t, string(sent), "fixture-redacted")
		require.NotContains(t, string(sent), "placeholder")
		require.Equal(t, first, gjson.GetBytes(sent, "prompt_cache_key").String())
		require.Equal(t, first, upstream.requests[i].Header.Get(grokConversationIDHeader))
		require.Equal(t, "Bearer synthetic-token", upstream.requests[i].Header.Get("Authorization"))
	}
}
