package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type accessStateFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
	once    sync.Once
}

func (r *accessStateFlushRecorder) Flush() {
	r.ResponseRecorder.Flush()
	r.once.Do(func() { close(r.flushed) })
}

func TestOpenAIResponsesPrecommitStructuredAccessState(t *testing.T) {
	const preamble = `data: {"type":"response.created","response":{"id":"resp_access_fixture","status":"in_progress"}}` + "\n\n"
	const marker = "fixture-workspace-observation"
	const terminal = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"workspace_suspended","message":"` + marker + `"}}}`
	const namedTerminal = "event: response.failed\n" + `data: {"response":{"status":"failed",` + "\n" +
		`data: "error":{"type":"invalid_request_error","code":"workspace_suspended","message":"` + marker + `"}}}` + "\n\n"
	const ordinary = `data: {"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"unknown_parameter","message":"Unknown parameter: workspace suspended"}}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","delta":"fixture partial output"}` + "\n\n"
	const transientTerminal = `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"workspace_suspended","message":"An error occurred while processing your request"}}}` + "\n\n"
	for _, mode := range []string{"standard", "passthrough"} {
		for _, tc := range []struct {
			name, wire   string
			state        bool
			customRule   bool
			heartbeat    bool
			continuation bool
		}{
			{name: "structured_state", wire: terminal + "\n\n", state: true},
			{name: "named_multiline_state", wire: namedTerminal, state: true},
			{name: "parser_eof_residual", wire: terminal, state: true},
			{name: "ordinary_request_error", wire: ordinary},
			{name: "existing_custom_rule", wire: terminal + "\n\n", customRule: true},
			{name: "gateway_heartbeat_committed", wire: terminal + "\n\n", heartbeat: true},
			{name: "explicit_continuation", wire: transientTerminal, continuation: true},
		} {
			if mode == "passthrough" && tc.continuation {
				continue // This is the standard Responses processor's explicit contract.
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				passthrough := mode == "passthrough"
				rec := &accessStateFlushRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
				cfg := &config.Config{}
				prefix := preamble
				if tc.heartbeat {
					cfg.Gateway.StreamKeepaliveInterval = 1
				}
				if tc.continuation {
					prefix += delta
				}
				terminalReader := strings.NewReader(tc.wire)
				var terminalBody io.Reader = terminalReader
				if tc.heartbeat || tc.continuation {
					// No terminal is available until the actual gateway flushes a ping or text.
					terminalBody = openAIStreamAccessStateReaderFunc(func(b []byte) (int, error) {
						select {
						case <-rec.flushed:
							return terminalReader.Read(b)
						case <-time.After(5 * time.Second):
							t.Error("terminal released before a gateway flush was observed")
							return 0, io.ErrUnexpectedEOF
						}
					})
				}
				upstream := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"fixture-access-id"}},
					Body: io.NopCloser(io.MultiReader(strings.NewReader(prefix), terminalBody)),
				}}
				repo := &openAIHTTPAccessStateRepo{}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, rateLimitService: &RateLimitService{accountRepo: repo}}
				svc.rateLimitService.SetAccountRuntimeBlocker(svc)
				account := &Account{ID: 941, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
					Credentials: map[string]any{"access_token": "synthetic-token"}, Extra: map[string]any{"openai_passthrough": passthrough}}
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				const mapped = "fixture custom access-state mapping"
				if tc.customRule {
					msg := mapped
					rules := &ErrorPassthroughService{}
					rules.setLocalCache([]*model.ErrorPassthroughRule{{Enabled: true, Platforms: []string{PlatformOpenAI}, ErrorCodes: []int{http.StatusBadGateway},
						Keywords: []string{"workspace_suspended"}, MatchMode: model.MatchModeAll, CustomMessage: &msg, PassthroughCode: true}})
					BindErrorPassthroughService(c, rules)
				}
				var continuation *StreamContinuation
				if tc.continuation {
					continuation = AttachStreamContinuation(c)
				}

				result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"gpt-5","input":"hi","stream":true}`))
				require.Len(t, upstream.requests, 1)
				require.Error(t, err)
				var failover *UpstreamFailoverError
				if !tc.state {
					require.Empty(t, repo.ids)
					require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
					if tc.continuation {
						require.ErrorAs(t, err, &failover)
						require.Equal(t, GatewayFailureReasonStreamInterrupted, failover.Reason)
						require.True(t, failover.SafeToFailoverAfterWrite)
						require.False(t, failover.RetryableOnSameAccount)
						require.Equal(t, "fixture partial output", continuation.EmittedText())
						require.True(t, rec.Flushed)
						require.Equal(t, 1, strings.Count(rec.Body.String(), "fixture partial output"))
						require.NotContains(t, rec.Body.String(), `"type":"response.failed"`)
						require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
						return
					}
					require.NotErrorAs(t, err, &failover)
					switch {
					case tc.customRule:
						require.Equal(t, http.StatusBadGateway, rec.Code)
						require.Contains(t, rec.Body.String(), mapped)
						require.NotContains(t, rec.Body.String(), marker)
					case tc.heartbeat:
						require.True(t, rec.Flushed)
						require.True(t, strings.HasPrefix(rec.Body.String(), ":\n\n"))
						require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
					default:
						require.Contains(t, rec.Body.String(), `"code":"unknown_parameter"`)
					}
					require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
					return
				}
				require.ErrorAs(t, err, &failover)
				require.Nil(t, result)
				require.False(t, c.Writer.Written())
				require.False(t, rec.Flushed)
				require.Empty(t, rec.Body.String())
				require.Equal(t, http.StatusForbidden, failover.StatusCode)
				require.Equal(t, GatewayFailureScopeAccount, failover.Scope)
				require.Equal(t, openAIHTTPAccessStateReason, failover.Reason)
				require.False(t, failover.RetryableOnSameAccount)
				require.False(t, failover.SafeToFailoverAfterWrite)
				require.NotContains(t, string(failover.ResponseBody), marker)
				require.Equal(t, []int64{account.ID}, repo.ids)
				require.Equal(t, []string{openAIHTTPAccessStateMessage}, repo.messages)
				require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
				raw, _ := c.Get(OpsUpstreamErrorsKey)
				events, _ := raw.([]*OpsUpstreamErrorEvent)
				require.Len(t, events, 1)
				require.Equal(t, openAIHTTPAccessStateMessage, events[0].Message)
				require.Equal(t, "fixture-access-id", events[0].UpstreamRequestID)
				require.Equal(t, passthrough, events[0].Passthrough)
				require.Empty(t, events[0].Detail)
			})
		}
	}
}
