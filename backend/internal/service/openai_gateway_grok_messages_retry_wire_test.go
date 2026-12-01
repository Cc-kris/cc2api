//go:build unit

package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const grokMessagesThinkingWireBody = `{"model":"grok","max_tokens":128,"metadata":{"user_id":"{\"session_id\":\"fixture-session\"}"},"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"provider summary","signature":"fixture-reasoning"},{"type":"thinking","thinking":"foreign","signature":"gAAAA-foreign"},{"type":"thinking","thinking":"foreign","signature":"ccswitch-openai-reasoning-v1:foreign"},{"type":"thinking","thinking":"placeholder","signature":" "},{"type":"redacted_thinking","data":"fixture-redacted"},{"type":"tool_use","id":"toolu_lookup","name":"lookup","input":{"large_id":9007199254740993}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_lookup","content":"retained result"},{"type":"text","text":"continue"}]}]}`

func TestGrokMessagesEncryptedRecoveryWire(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, reply   string
		status, calls int
		success       bool
	}{
		{"flat wrong ciphertext then success", `{"code":"invalid-argument","error":"Could not decrypt encrypted_content."}`, 400, 2, true},
		{"nested structured rejection twice", `{"error":{"code":"invalid_encrypted_content","message":"decryption failed"}}`, 422, 2, false},
		{"nested narrow 400 rejection twice", `{"error":{"code":"invalid_encrypted_content","message":"decryption failed"}}`, 400, 2, false},
		{"ordinary bad request", `{"error":{"code":"invalid-argument","message":"temperature out of range"}}`, 400, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(grokMessagesThinkingWireBody)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body)))
			c.Set("api_key", &APIKey{ID: 71})
			account := healthyGrokOAuthGatewayTestAccount(71, "fixture-token")
			delete(account.Credentials, "base_url")
			settings := NewSettingService(&grokMappingSettingsRepo{settingUpdateRepoStub: settingUpdateRepoStub{values: map[string]string{
				SettingKeyGrokDefaultBaseURLMode: GrokDefaultBaseURLModeEUWest1,
			}}}, &config.Config{})
			repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
			last := grokCompactWireReply(tc.status, tc.reply)
			if tc.success {
				last = grokMessagesSSECompletedResponse("resp_messages_fixture", 0)
			}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{grokCompactWireReply(tc.status, tc.reply), last}}
			svc := &OpenAIGatewayService{httpUpstream: upstream, accountRepo: repo, grokTokenProvider: NewGrokTokenProvider(repo, nil), settingService: settings}
			result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "fixture-cache", "")
			require.Len(t, upstream.bodies, tc.calls)
			for _, req := range upstream.requests {
				require.Equal(t, xai.DefaultEUWest1BaseURL+"/responses", req.URL.String())
				require.Empty(t, req.Header.Get("X-Grok-Client-Version"))
			}
			first := string(upstream.bodies[0])
			require.Contains(t, first, "fixture-reasoning")
			require.NotContains(t, first, "gAAAA-foreign")
			require.NotContains(t, first, "ccswitch-openai-reasoning-v1:")
			require.NotContains(t, first, "fixture-redacted")
			if tc.calls == 2 {
				second := string(upstream.bodies[1])
				require.NotContains(t, second, "fixture-reasoning")
				require.Contains(t, second, "retained result")
				require.Contains(t, second, "9007199254740993")
				identity := gjson.Get(first, "prompt_cache_key").String()
				require.NotEmpty(t, identity)
				require.Equal(t, identity, gjson.Get(second, "prompt_cache_key").String())
				require.Equal(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
				require.Equal(t, upstream.requests[0].Header.Get(grokConversationIDHeader), upstream.requests[1].Header.Get(grokConversationIDHeader))
			}
			if tc.success {
				require.NoError(t, err)
				require.NotNil(t, result)
			} else {
				require.Error(t, err)
				require.Nil(t, result)
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"error"`))
			}
		})
	}
}

type grokMessagesRetryTransportFixture struct{ *httpUpstreamRecorder }

func (u grokMessagesRetryTransportFixture) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	if len(u.requests) == 1 {
		u.err = errors.New("synthetic read failure")
	}
	return u.httpUpstreamRecorder.Do(req, proxyURL, accountID, concurrency)
}

func TestGrokMessagesRecoveryTransportFailureCannotRetrySameAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(grokMessagesThinkingWireBody)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body)))
	account := healthyGrokOAuthGatewayTestAccount(73, "synthetic-token")
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
	upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(400, `{"error":{"code":"invalid_encrypted_content","message":"decryption failed"}}`)}
	cfg := &config.Config{}
	cfg.Gateway.FailoverOnAnyError = true
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: grokMessagesRetryTransportFixture{upstream}, accountRepo: repo, grokTokenProvider: NewGrokTokenProvider(repo, nil)}
	result, err := svc.ForwardAsAnthropic(c.Request.Context(), c, account, body, "fixture-cache", "")
	var failure *UpstreamFailoverError
	require.ErrorAs(t, err, &failure)
	require.True(t, failure.SameAccountRetryBudgetExhausted)
	require.Nil(t, result)
	require.False(t, c.Writer.Written())
	require.Len(t, upstream.bodies, 2)
	require.NotContains(t, string(upstream.bodies[1]), "fixture-reasoning")
}

func TestGrokMessagesForwardDoesNotReplayThinkingAcrossAccounts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(grokMessagesThinkingWireBody)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(body)))
	c.Set("api_key", &APIKey{ID: 71})
	first := healthyGrokOAuthGatewayTestAccount(71, "synthetic-first-token")
	second := healthyGrokOAuthGatewayTestAccount(72, "synthetic-second-token")
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{first.ID: first, second.ID: second}}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		grokCompactWireReply(http.StatusTooManyRequests, `{"error":{"message":"fixture rate limit"}}`),
		grokMessagesSSECompletedResponse("resp_after_switch", 0),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream, accountRepo: repo, grokTokenProvider: NewGrokTokenProvider(repo, nil)}
	_, err := svc.ForwardAsAnthropic(c.Request.Context(), c, first, body, "fixture-cache", "")
	var failure *UpstreamFailoverError
	require.ErrorAs(t, err, &failure)
	require.False(t, c.Writer.Written())
	_, err = svc.ForwardAsAnthropic(c.Request.Context(), c, second, body, "fixture-cache", "")
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	require.Contains(t, string(upstream.bodies[0]), "fixture-reasoning")
	require.NotContains(t, string(upstream.bodies[1]), "fixture-reasoning")
	require.NotContains(t, string(upstream.bodies[1]), "fixture-redacted")
	require.Contains(t, string(upstream.bodies[1]), "retained result")
	require.NotEqual(t, upstream.requests[0].Header.Get("Authorization"), upstream.requests[1].Header.Get("Authorization"))
}

func TestGrokMessagesThinkingNeverFollowsRequestAccountSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	body := []byte(grokMessagesThinkingWireBody)
	first := &Account{ID: 101, Platform: PlatformGrok}
	second := &Account{ID: 102, Platform: PlatformGrok}
	for range 2 {
		prepared, err := prepareMessagesThinkingForAccount(c, first, body)
		require.NoError(t, err)
		require.Equal(t, body, prepared)
	}
	for _, account := range []*Account{second, second, first} {
		prepared, err := prepareMessagesThinkingForAccount(c, account, body)
		require.NoError(t, err)
		require.NotContains(t, string(prepared), "fixture-reasoning")
		require.NotContains(t, string(prepared), "fixture-redacted")
		require.Contains(t, string(prepared), "retained result")
		require.Equal(t, "9007199254740993", gjson.GetBytes(prepared, "messages.0.content.0.input.large_id").Raw)
	}
}
