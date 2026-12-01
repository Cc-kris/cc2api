//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokChatUsageIntegrity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, platform, model, wireModel                 string
		bridge, stream, billable, content, trailingEmpty bool
	}{
		{name: "native raw buffered detail only", platform: PlatformGrok},
		{name: "native raw buffered aggregate", platform: PlatformGrok, billable: true},
		{name: "native raw stream detail only", platform: PlatformGrok, stream: true},
		{name: "native raw stream aggregate survives trailing empty", platform: PlatformGrok, stream: true, billable: true, trailingEmpty: true},
		{name: "native raw stream content before missing usage", platform: PlatformGrok, stream: true, content: true},
		{name: "native bridge buffered detail only", platform: PlatformGrok, bridge: true},
		{name: "native bridge buffered aggregate", platform: PlatformGrok, bridge: true, billable: true},
		{name: "native bridge stream detail only", platform: PlatformGrok, bridge: true, stream: true},
		{name: "native bridge stream aggregate", platform: PlatformGrok, bridge: true, stream: true, billable: true},
		{name: "native bridge stream content before missing usage", platform: PlatformGrok, bridge: true, stream: true, content: true},
		{name: "compatible raw mapped alias buffered", model: "vendor/grok-4.5", wireModel: "private-alias"},
		{name: "compatible raw mapped alias stream", model: "vendor/grok-4.5", wireModel: "private-alias", stream: true},
		{name: "compatible bridge mapped alias buffered", model: "vendor/grok-4.5", wireModel: "private-alias", bridge: true},
		{name: "compatible bridge mapped alias stream", model: "vendor/grok-4.5", wireModel: "private-alias", bridge: true, stream: true},
		{name: "compatible raw response alias", model: "vendor-model", wireModel: "vendor/grok-4.5", stream: true},
		{name: "compatible bridge response alias", model: "vendor-model", wireModel: "vendor/grok-4.5", bridge: true, stream: true},
		{name: "non Grok raw detail only", model: "vendor/gpt-5.4", stream: true},
		{name: "non Grok buffered detail only", model: "vendor/gpt-5.4"},
		{name: "non Grok bridge detail only", model: "vendor/gpt-5.4", bridge: true, stream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := tc.platform == PlatformGrok
			model := tc.model
			if native {
				model = "grok-4.5"
			}
			wireModel := firstNonEmpty(tc.wireModel, model)
			var extra string
			if native && !tc.bridge {
				extra = `,"stop":"stop here"`
			}
			body := fmt.Sprintf(`{"model":"%s","stream":%t,"messages":[{"role":"user","content":"hi"}]%s}`, model, tc.stream, extra)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, grokChatRawEndpoint, strings.NewReader(body))
			c.Set("api_key", &APIKey{ID: 7111})
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
			account := rawChatCompletionsTestAccount()
			if native {
				account = grokChatBridgeTestAccount(711)
				repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{account.ID: account}}}
				svc.accountRepo = repo
				svc.grokTokenProvider = NewGrokTokenProvider(repo, nil)
			} else if tc.wireModel == "private-alias" {
				account.Credentials["model_mapping"] = map[string]any{model: wireModel}
			}
			contentType, responseBody := grokChatUsageFixture(wireModel, tc.bridge, tc.stream, tc.billable, tc.content, tc.trailingEmpty)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {contentType}, "X-Request-Id": {"usage-fixture"}},
				Body:       io.NopCloser(strings.NewReader(responseBody)),
			}}
			svc.httpUpstream = upstream
			forward := svc.ForwardAsChatCompletions
			if !native && !tc.bridge {
				result, err := svc.forwardAsRawChatCompletions(c.Request.Context(), c, account, []byte(body), "")
				assertGrokChatUsage(t, c, rec, result, err, tc.wireModel != "" && !tc.billable, tc.stream, tc.content, tc.billable)
			} else {
				result, err := forward(c.Request.Context(), c, account, []byte(body), "usage-fixture", "")
				assertGrokChatUsage(t, c, rec, result, err, (native || tc.wireModel != "") && !tc.billable, tc.stream, tc.content, tc.billable)
			}
			require.NotNil(t, upstream.lastReq)
			if tc.wireModel == "private-alias" {
				require.Equal(t, wireModel, gjson.GetBytes(upstream.lastBody, "model").String())
			}
			if tc.bridge {
				require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/responses"), upstream.lastReq.URL.Path)
			} else {
				require.Equal(t, grokChatRawEndpoint, upstream.lastReq.URL.Path)
				if tc.stream {
					require.True(t, gjson.GetBytes(upstream.lastBody, "stream_options.include_usage").Bool())
				}
			}
		})
	}
}

func assertGrokChatUsage(t *testing.T, c *gin.Context, rec *httptest.ResponseRecorder, result *OpenAIForwardResult, err error, missing, stream, committed, billable bool) {
	t.Helper()
	if missing {
		var failure *UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, GrokMissingUsageReason, failure.Reason)
		require.Equal(t, http.StatusBadGateway, failure.StatusCode)
		require.True(t, failure.SameAccountRetryBudgetExhausted)
		require.Empty(t, failure.ResponseBody)
		require.Nil(t, result)
		require.Equal(t, committed, c.Writer.Written())
		require.NotContains(t, rec.Body.String(), "[DONE]")
		if committed {
			require.Contains(t, rec.Body.String(), "live content")
		} else {
			require.Empty(t, rec.Body.String())
		}
		return
	}
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, c.Writer.Written())
	if billable {
		require.Equal(t, 12, result.Usage.InputTokens)
		require.Equal(t, 3, result.Usage.OutputTokens)
	}
	if stream {
		require.Contains(t, rec.Body.String(), "[DONE]")
	}
}

func grokChatUsageFixture(model string, bridge, stream, billable, content, trailingEmpty bool) (string, string) {
	if bridge {
		usage := `"input_tokens_details":{"image_tokens":11}`
		if billable {
			usage += `,"input_tokens":12,"output_tokens":3`
		}
		start := fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_fixture\",\"model\":%q,\"usage\":{\"input_tokens_details\":{\"image_tokens\":11}}}}\n\n", model)
		if content {
			start += "data: {\"type\":\"response.output_text.delta\",\"delta\":\"live content\"}\n\n"
		}
		frame := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_fixture","model":%q,"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"complete"}]}],"usage":{%s}}}`, model, usage)
		return "text/event-stream", start + "data: " + frame + "\n\n"
	}
	usage := `"prompt_tokens_details":{"image_tokens":11},"completion_tokens_details":{"reasoning_tokens":4}`
	if billable {
		usage += `,"prompt_tokens":12,"completion_tokens":3`
	}
	if !stream {
		return "application/json", fmt.Sprintf(`{"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"complete"},"finish_reason":"stop"}],"usage":{%s}}`, model, usage)
	}
	start := fmt.Sprintf("data: {\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}],\"usage\":{\"prompt_tokens_details\":{\"image_tokens\":11}}}\n\n", model)
	if content {
		start += "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"live content\"}}]}\n\n"
	}
	start += fmt.Sprintf("data: {\"choices\":[],\"usage\":{%s}}\n\n", usage)
	if trailingEmpty {
		start += "data: {\"choices\":[],\"usage\":{}}\n\n"
	}
	return "text/event-stream", start + "data: [DONE]\n\n"
}
