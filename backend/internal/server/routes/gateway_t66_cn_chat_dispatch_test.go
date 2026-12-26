package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestT66ChatCompletionsCNGroupsForwardNativeChat(t *testing.T) {
	const accountID = int64(9771)
	for _, provider := range []struct{ platform, model string }{
		{service.PlatformKimi, "kimi-k2"},
		{service.PlatformZhipu, "glm-5.3"},
		{service.PlatformDeepSeek, "deepseek-v4-flash"},
	} {
		for _, path := range []string{"/v1/chat/completions", "/chat/completions"} {
			t.Run(provider.platform+path, func(t *testing.T) {
				account := ac150ChatAccount(accountID, 0)
				account.Platform = provider.platform
				account.Credentials["api_protocol"] = "chat_completions"
				account.Credentials["api_base_urls"] = map[string]any{"chat_completions": "https://native-chat.invalid/v1"}
				model := provider.model
				success := ac150ChatFrame(`{"id":"t66-chat","object":"chat.completion.chunk","model":"`+model+`","choices":[{"index":0,"delta":{"role":"assistant","content":"fixture native chat"},"finish_reason":null}]}`) +
					ac150ChatFrame(`{"id":"t66-chat","object":"chat.completion.chunk","model":"`+model+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`) + ac150ChatFrame("[DONE]")
				upstream := &ac150ChatScriptedUpstream{scripts: map[int64][]string{accountID: {success}}}
				router := newAC150ChatRouterWithAccounts(t, provider.platform, []service.Account{account}, upstream)
				body := `{"model":"` + model + `","stream":true,"messages":[{"role":"user","content":"fixture"}]}`
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				ids, paths := upstream.dispatches()
				require.Equal(t, []int64{accountID}, ids, rec.Body.String())
				require.Equal(t, []string{"/v1/chat/completions"}, paths)
				require.Equal(t, http.StatusOK, rec.Code)
				payloads, errors, finishes, content := ac150ChatStreamFrames(t, rec.Body.String())
				require.Zero(t, errors)
				require.Equal(t, 1, finishes)
				require.Equal(t, "fixture native chat", content)
				require.Equal(t, "[DONE]", payloads[len(payloads)-1])
				require.Equal(t, model, gjson.Get(payloads[0], "model").String())
			})
		}
	}
}
