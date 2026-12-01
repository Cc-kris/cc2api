package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponsesBufferedStructuredAccessState(t *testing.T) {
	const marker = "fixture upstream workspace observation"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_abandoned","status":"failed","error":{"type":"invalid_request_error","code":"workspace_suspended","message":"` + marker + `"}}}` + "\n\n"
	const namedFailed = "event: response.failed\r\n" + `data: {"response":{"status":"failed",` + "\r\n" +
		`data: "error":{"code":"organization_disabled","message":"` + marker + `"}}}`
	const completed = `data: {"type":"response.completed","response":{"id":"resp_authoritative","object":"response","status":"completed","model":"gpt-5","output":[],"usage":{"input_tokens":13,"output_tokens":7}}}` + "\n\n"
	const done = "data: [DONE]\n\n"
	const abandoned = `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"msg_abandoned","type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture abandoned output"}]}}` + "\n\n"
	const ordinary = `data: {"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"unknown_parameter","message":"Unknown parameter: workspace suspended"}},"echo":{"code":"workspace_suspended"}}` + "\n\n"
	const contextWindow = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"input exceeds the context window"}},"detail":{"code":"workspace_suspended"}}` + "\n\n"
	const bare = `data: {"type":"error","error":{"code":"workspace_suspended","message":"fixture bare error"}}` + "\n\n"
	const rateLimited = `data: {"type":"response.failed","response":{"status":"failed","error":{"type":"rate_limit_error","code":"workspace_suspended","status":429,"message":"fixture rate limit"}}}` + "\n\n"
	const mapped = "fixture custom workspace error response"
	const requestID = "fixture-buffered-access-id"
	for _, mode := range []struct {
		name        string
		passthrough bool
	}{{"standard", false}, {"passthrough", true}} {
		for _, tc := range []struct {
			name, wire, outcome string
		}{
			{"structured", failed, "account"},
			{"named_multiline_at_eof", namedFailed, "account"},
			{"typed_failure_supersedes_completion", completed + failed + done, "account"},
			{"later_completion_supersedes_failure", abandoned + failed + completed + done, "completed"},
			{"done_cuts_off_failure", completed + done + failed, "completed"},
			{"bare_cannot_override_completion", completed + bare + done, "completed"},
			{"bare_is_not_account_evidence", bare + done, "ordinary"},
			{"ordinary_with_code_only_in_echo", ordinary + done, "ordinary"},
			{"context_window_wins", contextWindow + done, "ordinary"},
			{"existing_custom_rule", failed + done, "custom"},
			{"committed_preserves_output", failed + done, "committed"},
			{"explicit_429_is_not_account_state", rateLimited + done, "rate_limit"},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {requestID}},
					Body:       io.NopCloser(strings.NewReader(tc.wire)),
				}}
				repo := &openAIHTTPAccessStateRepo{}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{accountRepo: repo}}
				svc.rateLimitService.SetAccountRuntimeBlocker(svc)
				account := &Account{ID: 942, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
					Credentials: map[string]any{"api_key": "synthetic-key", "base_url": "https://buffered-access.invalid", "pool_mode": true},
					Extra:       map[string]any{"openai_passthrough": mode.passthrough}}
				require.Equal(t, mode.passthrough, account.IsOpenAIPassthroughEnabled())
				require.True(t, account.IsPoolMode())
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				if tc.outcome == "committed" {
					c.Data(http.StatusAccepted, "text/plain", []byte("already delivered"))
					require.True(t, c.Writer.Written())
				}
				if tc.outcome == "custom" {
					msg := mapped
					rules := &ErrorPassthroughService{}
					rules.setLocalCache([]*model.ErrorPassthroughRule{{Enabled: true, Platforms: []string{PlatformOpenAI}, ErrorCodes: []int{http.StatusBadRequest},
						Keywords: []string{"workspace_suspended"}, MatchMode: model.MatchModeAll, CustomMessage: &msg, PassthroughCode: true}})
					BindErrorPassthroughService(c, rules)
				}

				result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"gpt-5","input":"hello","stream":false}`))
				require.Len(t, upstream.requests, 1)
				require.Equal(t, http.MethodPost, upstream.lastReq.Method)
				require.Equal(t, "https://buffered-access.invalid/v1/responses", upstream.lastReq.URL.String())
				require.False(t, gjson.GetBytes(upstream.lastBody, "stream").Bool())
				if tc.outcome != "account" {
					require.Empty(t, repo.ids)
					require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
				}
				raw, _ := c.Get(OpsUpstreamErrorsKey)
				events, _ := raw.([]*OpsUpstreamErrorEvent)
				var failover *UpstreamFailoverError
				switch tc.outcome {
				case "account":
					require.ErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusForbidden, failover.StatusCode)
					require.Equal(t, GatewayFailureScopeAccount, failover.Scope)
					require.Equal(t, openAIHTTPAccessStateReason, failover.Reason)
					require.False(t, failover.RetryableOnSameAccount)
					require.False(t, failover.SafeToFailoverAfterWrite)
					require.NotContains(t, string(failover.ResponseBody), marker)
					require.False(t, c.Writer.Written())
					require.Empty(t, rec.Body.String())
					require.Equal(t, []int64{account.ID}, repo.ids)
					require.Equal(t, []string{openAIHTTPAccessStateMessage}, repo.messages)
					require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
					require.Len(t, events, 1)
					require.Equal(t, account.ID, events[0].AccountID)
					require.Equal(t, requestID, events[0].UpstreamRequestID)
					require.Equal(t, http.StatusForbidden, events[0].UpstreamStatusCode)
					require.Equal(t, mode.passthrough, events[0].Passthrough)
					require.Equal(t, openAIHTTPAccessStateMessage, events[0].Message)
					require.Empty(t, events[0].Detail)
				case "completed":
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, 13, result.Usage.InputTokens)
					require.Equal(t, 7, result.Usage.OutputTokens)
					require.Equal(t, http.StatusOK, rec.Code)
					require.Equal(t, "resp_authoritative", gjson.Get(rec.Body.String(), "id").String())
					require.Empty(t, gjson.Get(rec.Body.String(), "output").Array())
					require.Empty(t, events)
				case "committed":
					require.Error(t, err)
					require.NotErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusAccepted, rec.Code)
					require.Equal(t, "already delivered", rec.Body.String())
					require.Empty(t, events)
				case "custom":
					require.Error(t, err)
					require.NotErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Equal(t, mapped, gjson.Get(rec.Body.String(), "error.message").String())
					require.NotContains(t, rec.Body.String(), marker)
				case "rate_limit":
					require.ErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
					require.NotEqual(t, openAIHTTPAccessStateReason, failover.Reason)
					require.False(t, c.Writer.Written())
				case "ordinary":
					require.Error(t, err)
					require.NotErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusBadGateway, rec.Code)
					require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
				default:
					t.Fatalf("unknown outcome %q", tc.outcome)
				}
			})
		}
	}
}
