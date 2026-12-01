package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestApplyCodexOAuthTransform_AllowedToolsReservedNameReferences(t *testing.T) {
	for _, placement := range []string{"top_level", "additional_tools"} {
		for _, mode := range []string{"auto", "required"} {
			t.Run(placement+"/"+mode, func(t *testing.T) {
				declaration := map[string]any{"type": "function", "name": "python", "description": "fixture"}
				reqBody := map[string]any{
					"model": "gpt-6-astra",
					"tools": []any{
						map[string]any{"type": "function", "name": "lookup"},
						map[string]any{"type": "web_search"},
					},
					"tool_choice": map[string]any{
						"type": "allowed_tools", "mode": mode,
						"tools": []any{
							map[string]any{"type": "function", "name": "python"},
							map[string]any{"type": "function", "name": "lookup"},
							map[string]any{"type": "web_search"},
						},
					},
				}
				if placement == "top_level" {
					reqBody["tools"] = append(reqBody["tools"].([]any), declaration)
				} else {
					reqBody["input"] = []any{
						map[string]any{"type": "additional_tools", "role": "developer", "tools": []any{declaration}},
					}
				}

				result := applyCodexOAuthTransform(reqBody, true, false)
				require.NoError(t, result.Error)
				require.Equal(t, map[string]string{"python__sub2api": "python"}, result.ToolNameReverse)
				wantDeclaration := map[string]any{"type": "function", "name": "python__sub2api", "description": "fixture"}
				if placement == "top_level" {
					require.Equal(t, wantDeclaration, reqBody["tools"].([]any)[2])
				} else {
					item := reqBody["input"].([]any)[0].(map[string]any)
					require.Equal(t, "additional_tools", item["type"])
					require.Equal(t, []any{wantDeclaration}, item["tools"])
				}
				require.Equal(t, map[string]any{
					"type": "allowed_tools", "mode": mode,
					"tools": []any{
						map[string]any{"type": "function", "name": "python__sub2api"},
						map[string]any{"type": "function", "name": "lookup"},
						map[string]any{"type": "web_search"},
					},
				}, reqBody["tool_choice"])

				restored := restoreCodexToolNamesInJSON([]byte(`{"type":"function_call","name":"python__sub2api"}`), result.ToolNameReverse)
				require.JSONEq(t, `{"type":"function_call","name":"python"}`, string(restored))
			})
		}
	}
}

func TestApplyCodexOAuthTransform_AllowedToolsMalformedChoiceUntouched(t *testing.T) {
	const pythonSelector = `{"type":"function","name":"python"}`
	for _, tc := range []struct{ name, choice string }{
		{"missing mode", `{"type":"allowed_tools","tools":[` + pythonSelector + `]}`},
		{"invalid mode", `{"type":"allowed_tools","mode":"invalid","tools":[` + pythonSelector + `]}`},
		{"non-array tools", `{"type":"allowed_tools","mode":"required","tools":` + pythonSelector + `}`},
		{"non-object selector", `{"type":"allowed_tools","mode":"required","tools":[` + pythonSelector + `,null]}`},
		{"missing name", `{"type":"allowed_tools","mode":"required","tools":[` + pythonSelector + `,{"type":"function"}]}`},
		{"undeclared function", `{"type":"allowed_tools","mode":"required","tools":[` + pythonSelector + `,{"type":"function","name":"missing"}]}`},
		{"case mismatch", `{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"Python"}]}`},
		{"unexpected direct names", `{"type":"allowed_tools","mode":"auto","name":"python","function":{"name":"python"},"tools":[` + pythonSelector + `]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqBody map[string]any
			require.NoError(t, json.Unmarshal([]byte(`{"model":"gpt-6-astra","tools":[`+pythonSelector+`],"tool_choice":`+tc.choice+`}`), &reqBody))
			result := applyCodexOAuthTransform(reqBody, true, false)
			require.NoError(t, result.Error)
			require.Equal(t, map[string]string{"python__sub2api": "python"}, result.ToolNameReverse)
			require.Equal(t, "python__sub2api", reqBody["tools"].([]any)[0].(map[string]any)["name"])
			choice, err := json.Marshal(reqBody["tool_choice"])
			require.NoError(t, err)
			require.JSONEq(t, tc.choice, string(choice))
		})
	}
}

func TestAliasOpenAIOAuthReservedToolNames_AllowedToolsDoesNotBindDanglingAlias(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","name":"python"}],"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"python__sub2api"}]}}`)
	got, reverse, changed, err := aliasOpenAIOAuthReservedToolNamesBody(body)
	require.NoError(t, err)
	require.False(t, changed)
	require.Nil(t, reverse)
	require.Equal(t, body, got)
}

func TestAliasOpenAIOAuthReservedToolNames_AllowedToolsCollisionIsAtomic(t *testing.T) {
	const original = `{
		"tools":[{"type":"function","name":"python"}],
		"input":[{"type":"additional_tools","tools":[{"type":"function","name":"python__sub2api"}]}],
		"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"python"}]}
	}`
	var reqBody map[string]any
	require.NoError(t, json.Unmarshal([]byte(original), &reqBody))
	reverse, changed, err := aliasOpenAIOAuthReservedToolNames(reqBody)
	require.ErrorContains(t, err, `both normalize to "python__sub2api"`)
	require.False(t, changed)
	require.Nil(t, reverse)
	got, err := json.Marshal(reqBody)
	require.NoError(t, err)
	require.JSONEq(t, original, string(got))

	body, reverse, changed, err := aliasOpenAIOAuthReservedToolNamesBody([]byte(original))
	require.Error(t, err)
	require.False(t, changed)
	require.Nil(t, reverse)
	require.Equal(t, original, string(body))
}

func TestOpenAIGatewayService_ForwardRejectsReservedAliasCollision(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const body = `{
		"model":"gpt-5.5","instructions":"Local test","input":"Hello",
		"tools":[
			{"type":"function","name":"python","parameters":{"type":"object"}},
			{"type":"function","name":"python__sub2api","parameters":{"type":"object"}}
		],
		"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"python"}]}
	}`
	for _, tc := range []struct {
		name        string
		passthrough bool
	}{
		{"transform", false},
		{"passthrough", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream dispatch")}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"access_token": "synthetic-test-token"},
				Extra:       map[string]any{"openai_passthrough": tc.passthrough},
			}

			result, err := svc.Forward(context.Background(), c, account, []byte(body))
			require.Empty(t, upstream.requests)
			require.Nil(t, result)
			require.ErrorContains(t, err, `both normalize to "python__sub2api"`)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.JSONEq(t, `{"error":{"type":"invalid_request_error","param":"tools","message":"tool names \"python\" and \"python__sub2api\" both normalize to \"python__sub2api\""}}`, rec.Body.String())
		})
	}
}

func TestAliasOpenAIOAuthReservedToolNamesIsAtomic(t *testing.T) {
	body := map[string]any{"tools": []any{
		map[string]any{"type": "function", "name": "python"},
		map[string]any{"type": "function", "name": "python__sub2api"},
	}}
	_, changed, err := aliasOpenAIOAuthReservedToolNames(body)
	require.Error(t, err)
	require.False(t, changed)
	require.Equal(t, "python", body["tools"].([]any)[0].(map[string]any)["name"])
}

func TestAliasOpenAIOAuthReservedToolNamesBody_PreservesExactSchemaInteger(t *testing.T) {
	const original = `{"tools":[{"type":"function","name":"python","parameters":{"type":"object","properties":{"sequence":{"type":"integer","const":9007199254740993}}}}]} `
	input := []byte(original)
	body, reverse, changed, err := aliasOpenAIOAuthReservedToolNamesBody(input)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, map[string]string{"python__sub2api": "python"}, reverse)
	require.Equal(t, "python__sub2api", gjson.GetBytes(body, "tools.0.name").String())
	require.Equal(t, "9007199254740993", gjson.GetBytes(body, "tools.0.parameters.properties.sequence.const").Raw)
	require.Equal(t, original, string(input))
}

func TestAliasOpenAIOAuthReservedToolNamesBody_NoRewriteOnNoopOrInvalidJSON(t *testing.T) {
	const valid = `{"tools":[{"type":"function","name":"python"}]}`
	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"no alias needed", ` { "input": "About python" } `, false},
		{"malformed object", `{"tools":[{"type":"function","name":"python"}`, true},
		{"trailing garbage", valid + ` garbage`, true},
		{"second JSON value", valid + ` {}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, reverse, changed, err := aliasOpenAIOAuthReservedToolNamesBody([]byte(tc.body))
			if tc.wantErr {
				require.ErrorContains(t, err, "decode OAuth reserved tool names")
			} else {
				require.NoError(t, err)
			}
			require.False(t, changed)
			require.Nil(t, reverse)
			require.Equal(t, tc.body, string(body))
		})
	}
}

func TestAliasOpenAIOAuthReservedToolNamesRestoresResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	body, reverse, changed, err := aliasOpenAIOAuthReservedToolNamesBody([]byte(`{"tools":[{"type":"function","name":"python"}]}`))
	require.NoError(t, err)
	require.True(t, changed)
	setCodexToolNameReverse(ctx, reverse)
	require.Contains(t, string(body), "python__sub2api")
	restored := restoreCodexToolNamesFromContext(ctx, []byte(`{"type":"response.completed","output":[{"type":"function_call","name":"python__sub2api"}]}`))
	require.Contains(t, string(restored), `"name":"python"`)
}
