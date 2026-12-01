package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayService_AC152ThinkingHistoryFollowsMappedProtocol(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		clientModel = "fixture-messages-model"
		original    = `{"model": "fixture-messages-model", "max_tokens":2048, "thinking":{"type":"enabled","budget_tokens":1024}, "messages":[` +
			`{"role":"user","content":"prompt"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"fixture reasoning \/ 保留"},{"type":"text","text":"prior answer"}]},` +
			`{"role":"user","content":"next question"}]}`
		response = `{"id":"msg_ac152","type":"message","role":"assistant","content":[{"type":"text","text":"fixture reply"}],"usage":{"input_tokens":7,"output_tokens":3}}`
	)
	for _, tc := range []struct {
		name, wireModel string
		keepThinking    bool
	}{
		{name: "passback required", wireModel: "deepseek-v4-pro", keepThinking: true},
		{name: "unknown", wireModel: "yi-large", keepThinking: true},
		{name: "Anthropic strict", wireModel: "claude-sonnet-4-5-20250929"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["base_url"] = "https://thinking-fixture.invalid"
			account.Credentials["api_key"] = "fixture-messages-key"
			account.Credentials["model_mapping"] = map[string]any{clientModel: tc.wireModel}
			account.Extra["anthropic_passthrough"] = false
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(response)),
			}}
			cfg := &config.Config{}
			svc := &GatewayService{cfg: cfg, httpUpstream: upstream, rateLimitService: &RateLimitService{cfg: cfg}}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			parsed, err := ParseGatewayRequest([]byte(original), PlatformAnthropic)
			require.NoError(t, err)

			result, err := svc.Forward(c.Request.Context(), c, account, parsed)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, "/v1/messages", upstream.lastReq.URL.Path)
			require.Equal(t, tc.wireModel, gjson.GetBytes(upstream.lastBody, "model").String())
			if tc.keepThinking {
				require.Equal(t, strings.Replace(original, clientModel, tc.wireModel, 1), string(upstream.lastBody))
			} else {
				content := gjson.GetBytes(upstream.lastBody, "messages.1.content")
				require.JSONEq(t, `[{"type":"text","text":"prior answer"}]`, content.Raw)
			}
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, 7, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
		})
	}
}

// The script sees the actual outbound request and account metadata; it has no dial path.
type ac152ThinkingSignatureUpstream func(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error)

func (u ac152ThinkingSignatureUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	return u(req, proxy, accountID, concurrency)
}

func (u ac152ThinkingSignatureUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u(req, proxy, accountID, concurrency)
}

func TestGatewayService_AC152SignatureRetryFollowsMappedProtocol(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		clientModel = "fixture-messages-model"
		strictModel = "claude-sonnet-4-5-20250929"
		strictError = "Invalid signature in thinking block"
		fixtureKey  = "fixture-not-a-real-key"
		upstreamURL = "https://thinking-signature-fixture.invalid"
		reasoning   = "fixture reasoning / 保留"
		redacted    = `{"type":"redacted_thinking","data":"fixture-redacted-history"},`
		reply       = `{"id":"msg_ac152_retry","type":"message","role":"assistant","content":[{"type":"text","text":"fixture reply"}],"usage":{"input_tokens":7,"output_tokens":3}}`
		original    = `{"model": "` + clientModel + `", "max_tokens":2048, "thinking":{"type":"enabled","budget_tokens":1024}, "messages":[` +
			`{"role":"user","content":"prompt"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"fixture reasoning \/ 保留","signature":"fixture-provider-signature"},` +
			redacted + `{"type":"text","text":"prior answer"},` +
			`{"type":"tool_use","id":"toolu_fixture","name":"fixture_tool","input":{"q":"fixture"}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"fixture output"}]}]}`
	)
	for _, tc := range []struct {
		name, mappedModel      string
		responses              []string // Empty entry means success; otherwise an upstream 400 message.
		disableAPIKeyRectifier bool
		passthrough            bool
	}{
		{name: "strict retries thinking once", mappedModel: strictModel, responses: []string{strictError, ""}},
		{name: "strict repeated thinking error stops", mappedModel: strictModel, responses: []string{strictError, "Still invalid thinking signature"}},
		{name: "strict tool error allows tool downgrade", mappedModel: strictModel, responses: []string{strictError, "Invalid signature in tool_use block", ""}},
		{name: "strict unrelated error does not retry", mappedModel: strictModel, responses: []string{"Invalid temperature"}},
		{name: "strict API key rectifier off", mappedModel: strictModel, responses: []string{strictError}, disableAPIKeyRectifier: true},
		{name: "passback required does not rectify", mappedModel: "deepseek-v4-pro", responses: []string{strictError}},
		{name: "unknown does not rectify", mappedModel: "yi-large", responses: []string{strictError}},
		{name: "strict passthrough preserves history on success", mappedModel: strictModel, responses: []string{""}, passthrough: true},
		{name: "strict passthrough does not rectify", mappedModel: strictModel, responses: []string{strictError}, passthrough: true},
		{name: "passback required passthrough does not rectify", mappedModel: "deepseek-v4-pro", responses: []string{strictError}, passthrough: true},
		{name: "unknown passthrough does not rectify", mappedModel: "yi-large", responses: []string{strictError}, passthrough: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["base_url"] = upstreamURL
			account.Credentials["api_key"] = fixtureKey
			account.Credentials["model_mapping"] = map[string]any{clientModel: tc.mappedModel}
			account.Extra["anthropic_passthrough"] = tc.passthrough
			mappedRequest := strings.Replace(original, clientModel, tc.mappedModel, 1)
			var bodies [][]byte
			upstream := ac152ThinkingSignatureUpstream(func(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, upstreamURL+"/v1/messages?beta=true", req.URL.String())
				require.Equal(t, account.ID, accountID)
				require.Equal(t, account.Concurrency, concurrency)
				require.Empty(t, proxy)
				require.Equal(t, fixtureKey, getHeaderRaw(req.Header, "x-api-key"))
				require.Less(t, len(bodies), len(tc.responses), "unexpected extra upstream attempt")
				defer func() { _ = req.Body.Close() }()
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				message := tc.responses[len(bodies)]
				bodies = append(bodies, body)
				status, response := http.StatusOK, reply
				if message != "" {
					status = http.StatusBadRequest
					response = fmt.Sprintf(`{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, message)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
			})
			cfg := &config.Config{}
			settings := &gatewayTTLSettingRepo{data: map[string]string{
				SettingKeyRectifierSettings: fmt.Sprintf(`{"enabled":true,"apikey_signature_enabled":%t}`, !tc.disableAPIKeyRectifier),
			}}
			svc := &GatewayService{cfg: cfg, httpUpstream: upstream, rateLimitService: &RateLimitService{cfg: cfg}, settingService: NewSettingService(settings, cfg)}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			parsed, err := ParseGatewayRequest([]byte(original), PlatformAnthropic)
			require.NoError(t, err)

			result, err := svc.Forward(c.Request.Context(), c, account, parsed)

			require.Len(t, bodies, len(tc.responses))
			if tc.mappedModel == strictModel && !tc.passthrough {
				require.JSONEq(t, strings.Replace(mappedRequest, redacted, "", 1), string(bodies[0]), "strict prefilter removes the unsigned redacted block, but retains signed thinking")
			} else {
				require.Equal(t, mappedRequest, string(bodies[0]), "preserve the full history byte-for-byte after model mapping")
			}
			for i, body := range bodies[1:] {
				require.Equal(t, tc.mappedModel, gjson.GetBytes(body, "model").String())
				require.False(t, gjson.GetBytes(body, "thinking").Exists())
				assistant := gjson.GetBytes(body, "messages.1.content").Array()
				require.Len(t, assistant, 3)
				require.Equal(t, "text", assistant[0].Get("type").String())
				require.Equal(t, reasoning, assistant[0].Get("text").String())
				require.False(t, assistant[0].Get("signature").Exists())
				require.Equal(t, "prior answer", assistant[1].Get("text").String())
				toolResult := gjson.GetBytes(body, "messages.2.content.0")
				if i == 0 { // Only the thinking retry: keep call and result linked and structured.
					require.Equal(t, "tool_use", assistant[2].Get("type").String())
					require.Equal(t, "toolu_fixture", assistant[2].Get("id").String())
					require.Equal(t, "fixture", assistant[2].Get("input.q").String())
					require.Equal(t, "tool_result", toolResult.Get("type").String())
					require.Equal(t, "toolu_fixture", toolResult.Get("tool_use_id").String())
					require.Equal(t, "fixture output", toolResult.Get("content").String())
				} else {
					require.Equal(t, "text", assistant[2].Get("type").String())
					require.Contains(t, assistant[2].Get("text").String(), "toolu_fixture")
					require.Equal(t, "text", toolResult.Get("type").String())
					require.Contains(t, toolResult.Get("text").String(), "fixture output")
				}
			}
			if terminal := tc.responses[len(tc.responses)-1]; terminal != "" {
				// Forward leaves account switching to its caller without committing
				// the failure or requesting another same-account retry.
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Nil(t, result)
				require.Equal(t, http.StatusBadRequest, failover.StatusCode)
				require.False(t, failover.RetryableOnSameAccount)
				require.Equal(t, terminal, gjson.GetBytes(failover.ResponseBody, "error.message").String())
				require.False(t, c.Writer.Written())
				require.Empty(t, recorder.Body.String())
				require.Equal(t, original, string(parsed.Body), "failed attempts must not commit their body")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, "msg_ac152_retry", gjson.GetBytes(recorder.Body.Bytes(), "id").String())
			require.NotContains(t, recorder.Body.String(), strictError)
			require.Equal(t, 7, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
			if len(bodies) > 1 {
				require.Equal(t, bodies[len(bodies)-1], parsed.Body, "successful retry must commit the exact sent body")
			}
		})
	}
}
