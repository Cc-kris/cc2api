package service

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Each case drives the real AntigravityGatewayService compat handlers in process.
// The fake upstream records the outgoing Gemini body; no socket or provider is used.
type antigravityBuiltinToolCase struct {
	name              string
	responses         bool
	model             string
	body              string
	wantFunctions     []string
	wantGoogleSearch  bool
	wantCodeExecution bool
	wantServerSide    bool
}

func antigravityBuiltinToolCases() []antigravityBuiltinToolCase {
	const fn = `{"type":"function","function":{"name":"fixture_function","parameters":{"type":"object","properties":{}}}}`
	const responsesFn = `{"type":"function","name":"fixture_function","parameters":{"type":"object","properties":{}}}`
	const namedCodeFn = `{"type":"function","function":{"name":"code_execution","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}`
	const responsesNamedCodeFn = `{"type":"function","name":"code_execution","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}`
	return []antigravityBuiltinToolCase{
		{
			name: "chat gemini function plus web_search and code_execution", model: "gemini-3.1-pro-high",
			body:          `{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hi"}],"tools":[` + fn + `,{"type":"web_search"},{"type":"code_execution"}]}`,
			wantFunctions: []string{"fixture_function"}, wantGoogleSearch: true, wantCodeExecution: true, wantServerSide: true,
		},
		{
			name: "responses gemini function plus web_search and code_execution", responses: true, model: "gemini-3.1-pro-high",
			body:          `{"model":"gemini-3.1-pro-high","input":"hi","tools":[` + responsesFn + `,{"type":"web_search"},{"type":"code_execution"}]}`,
			wantFunctions: []string{"fixture_function"}, wantGoogleSearch: true, wantCodeExecution: true, wantServerSide: true,
		},
		{
			name: "chat gemini named function code_execution stays a function", model: "gemini-3.1-pro-high",
			body:          `{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hi"}],"tools":[` + namedCodeFn + `]}`,
			wantFunctions: []string{"code_execution"},
		},
		{
			name: "responses gemini named function code_execution stays a function", responses: true, model: "gemini-3.1-pro-high",
			body:          `{"model":"gemini-3.1-pro-high","input":"hi","tools":[` + responsesNamedCodeFn + `]}`,
			wantFunctions: []string{"code_execution"},
		},
		{
			name: "chat named function code_execution beside built-in web_search", model: "gemini-3.1-pro-high",
			body:          `{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hi"}],"tools":[` + namedCodeFn + `,{"type":"web_search"}]}`,
			wantFunctions: []string{"code_execution"}, wantGoogleSearch: true, wantServerSide: true,
		},
		{
			name: "chat unknown built-in is dropped", model: "gemini-3.1-pro-high",
			body:          `{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hi"}],"tools":[` + fn + `,{"type":"file_search"}]}`,
			wantFunctions: []string{"fixture_function"},
		},
		{
			name: "chat claude mapped model function plus built-ins", model: "claude-sonnet-4-5",
			body:          `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}],"tools":[` + fn + `,{"type":"web_search"},{"type":"code_execution"}]}`,
			wantFunctions: []string{"fixture_function"}, wantGoogleSearch: true, wantCodeExecution: true, wantServerSide: true,
		},
		{
			name: "chat claude mapped model named function code_execution stays a function", model: "claude-sonnet-4-5",
			body:          `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}],"tools":[` + namedCodeFn + `]}`,
			wantFunctions: []string{"code_execution"},
		},
	}
}

func antigravityToolFunctionNames(tools []gjson.Result) []string {
	var names []string
	for _, tool := range tools {
		for _, decl := range tool.Get("functionDeclarations").Array() {
			names = append(names, decl.Get("name").String())
		}
	}
	return names
}

func antigravityToolsHaveKey(tools []gjson.Result, key string) bool {
	for _, tool := range tools {
		if tool.Get(key).Exists() {
			return true
		}
	}
	return false
}

func TestAntigravityCompatBuiltinToolDeclarationsInProcess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range antigravityBuiltinToolCases() {
		t.Run(tc.name, func(t *testing.T) {
			var captured []byte
			var calls int
			upstream := &queuedHTTPUpstreamStub{
				responses: []*http.Response{antigravityCompatSuccessResponse()},
				onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
					calls++
					captured, _ = io.ReadAll(req.Body)
				},
			}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			path := "/v1/chat/completions"
			if tc.responses {
				path = "/v1/responses"
			}
			c, _ := newAntigravityGatewayCompatContext(http.MethodPost, path, []byte(tc.body))
			account := newAntigravityCompatAccount(AccountTypeOAuth)

			var err error
			if tc.responses {
				_, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(tc.body), nil)
			} else {
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(tc.body), nil)
			}
			require.NoError(t, err)
			require.Equal(t, 1, calls)

			tools := gjson.GetBytes(captured, "request.tools").Array()
			require.Equal(t, tc.wantFunctions, antigravityToolFunctionNames(tools))
			require.Equal(t, tc.wantGoogleSearch, antigravityToolsHaveKey(tools, "googleSearch"))
			require.Equal(t, tc.wantCodeExecution, antigravityToolsHaveKey(tools, "codeExecution"))
			require.Equal(t, tc.wantServerSide, gjson.GetBytes(captured, "request.toolConfig.includeServerSideToolInvocations").Bool())
		})
	}
}

func TestAntigravityCompatBuiltinToolsRequireOAuthAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"code_execution"}]}`
	var calls int
	upstream := &queuedHTTPUpstreamStub{
		responses: []*http.Response{antigravityCompatSuccessResponse()},
		onCall:    func(*http.Request, *queuedHTTPUpstreamStub) { calls++ },
	}
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1/chat/completions", []byte(body))

	_, err := svc.ForwardAsChatCompletions(context.Background(), c, newAntigravityCompatAccount(AccountTypeAPIKey), []byte(body), nil)
	require.Error(t, err)
	require.Equal(t, 0, calls)
}

func TestAntigravitySharedConvertersStillDropBuiltinDeclarations(t *testing.T) {
	// Control: the shared Chat converter must not forward built-ins for other callers.
	resp, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{
		Model:    "gemini-3.1-pro-high",
		Messages: []apicompat.ChatMessage{{Role: "user", Content: []byte(`"hi"`)}},
		Tools:    []apicompat.ChatTool{{Type: "web_search"}, {Type: "code_execution"}},
	})
	require.NoError(t, err)
	require.Empty(t, resp.Tools)

	// Control: the shared Gemini Messages tool converter drops the nameless built-in
	// but keeps a function named code_execution as a declaration.
	out := convertClaudeToolsToGeminiTools([]any{
		map[string]any{"type": "code_execution", "name": ""},
		map[string]any{"name": "code_execution", "input_schema": map[string]any{"type": "object"}},
	})
	require.Len(t, out, 1)
	decls := out[0].(map[string]any)["functionDeclarations"].([]any)
	require.Len(t, decls, 1)
	require.Equal(t, "code_execution", decls[0].(map[string]any)["name"])
}
