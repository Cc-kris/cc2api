package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// These tests deliberately stop at serialized request data. No token provider,
// account, HTTP client, or forwarding method is involved.
func TestAntigravityCompatTransformer_ChatTokenLimit(t *testing.T) {
	for _, tc := range []struct {
		name, limits string
		want         int64
	}{
		{"legacy limit below bridge floor", `,"max_tokens":8`, 8},
		{"completion limit beats larger legacy limit", `,"max_tokens":65000,"max_completion_tokens":13`, 13},
		{"at ceiling", `,"max_completion_tokens":64000`, 64000},
		{"legacy limit above ceiling", `,"max_tokens":64001`, 64000},
		{"completion limit above ceiling takes precedence", `,"max_tokens":8,"max_completion_tokens":64001`, 64000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chat apicompat.ChatCompletionsRequest
			require.NoError(t, json.Unmarshal([]byte(`{"model":"fixture-alias","messages":[{"role":"user","content":"hello"}]`+tc.limits+`}`), &chat))
			responses, err := apicompat.ChatCompletionsToResponses(&chat)
			require.NoError(t, err)
			claude, err := apicompat.ResponsesToAnthropicRequest(responses)
			require.NoError(t, err)
			preserveChatCompletionTokenLimit(&chat, claude)
			require.EqualValues(t, tc.want, claude.MaxTokens)

			body, err := json.Marshal(claude)
			require.NoError(t, err)
			var request antigravity.ClaudeRequest
			require.NoError(t, json.Unmarshal(body, &request))
			svc := &AntigravityGatewayService{}
			for _, model := range []string{"gemini-3.1-pro-high", "claude-sonnet-4-5"} {
				t.Run(model, func(t *testing.T) {
					wire, err := svc.buildAntigravityCompatGeminiBody(context.Background(), body, &request, "fixture-project", model)
					require.NoError(t, err)
					require.Equal(t, model, gjson.GetBytes(wire, "model").String())
					require.Equal(t, tc.want, gjson.GetBytes(wire, "request.generationConfig.maxOutputTokens").Int())
				})
			}
		})
	}
}

func TestAntigravityCompatTransformer_MixedGeminiToolFlag(t *testing.T) {
	const function = `{"functionDeclarations":[{"name":"fixture_function"}]}`
	const search = `{"googleSearch":{}}`
	const code = `{"codeExecution":{}}`
	const existingConfig = `"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}},`
	for _, tc := range []struct {
		name, tools     string
		wantServerCalls bool
	}{
		{"all three declarations", function + "," + search + "," + code, true},
		{"function plus code without search", function + "," + code, true},
		{"function plus search without code", function + "," + search, true},
		{"functions only", function, false},
		{"builtins only", search + "," + code, false},
		{"empty function declarations", `{"functionDeclarations":[]},` + search, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{` + existingConfig + `"tools":[` + tc.tools + `]}`)
			got, err := enableMixedGeminiToolInvocations(body)
			require.NoError(t, err)
			wantConfig := `"toolConfig":{"functionCallingConfig":{"mode":"AUTO"},"includeServerSideToolInvocations":true},`
			if !tc.wantServerCalls {
				wantConfig = existingConfig
			}
			require.JSONEq(t, `{`+wantConfig+`"tools":[`+tc.tools+`]}`, string(got))
		})
	}
}

func TestAntigravityCompatTransformer_MultiTurnToolHistory(t *testing.T) {
	// A prior tool_use and its tool_result must reach the Gemini body as a matching
	// functionCall/functionResponse pair, with the name recovered from the tool_use id.
	body := []byte(`{
		"model":"fixture-alias",
		"messages":[
			{"role":"user","content":"look it up"},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_fixture","name":"fixture_lookup","input":{"q":"fixture-query"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"fixture-result"}]}
		],
		"max_tokens":256
	}`)
	var request antigravity.ClaudeRequest
	require.NoError(t, json.Unmarshal(body, &request))
	svc := &AntigravityGatewayService{}
	wire, err := svc.buildAntigravityCompatGeminiBody(context.Background(), body, &request, "fixture-project", "gemini-3.1-pro-high")
	require.NoError(t, err)

	contents := gjson.GetBytes(wire, "request.contents")
	require.Equal(t, int64(3), contents.Get("#").Int())
	require.Equal(t, "user", contents.Get("0.role").String())
	require.Equal(t, "model", contents.Get("1.role").String())
	require.Equal(t, "fixture_lookup", contents.Get("1.parts.0.functionCall.name").String())
	require.Equal(t, "fixture-query", contents.Get("1.parts.0.functionCall.args.q").String())
	require.Equal(t, "user", contents.Get("2.role").String())
	require.Equal(t, "fixture_lookup", contents.Get("2.parts.0.functionResponse.name").String())
	require.Contains(t, contents.Get("2.parts.0.functionResponse").Raw, "fixture-result")
	require.False(t, contents.Get("1.parts.0.functionCall.id").Exists())
	require.False(t, contents.Get("2.parts.0.functionResponse.id").Exists())
}

func TestAntigravityCompatTransformer_MappedGeminiGenerationConfig(t *testing.T) {
	// The compatibility body builder receives the mapped model separately from the client model.
	body := []byte(`{
		"model":"fixture-alias","messages":[{"role":"user","content":"hello"}],
		"max_tokens":512,"temperature":0,"top_p":0.75,"stop_sequences":["fixture-stop","end"]
	}`)
	var request antigravity.ClaudeRequest
	require.NoError(t, json.Unmarshal(body, &request))
	const ordinaryConfig = `{"maxOutputTokens":512,"temperature":0,"topP":0.75,"stopSequences":["fixture-stop","end"]}`
	generic, err := convertClaudeMessagesToGeminiGenerateContent(body)
	require.NoError(t, err)
	require.JSONEq(t, ordinaryConfig, gjson.GetBytes(generic, "generationConfig").Raw)
	for _, tc := range []struct{ model, wantConfig string }{
		{"gemini-2.5-flash-thinking", `{"maxOutputTokens":512}`},
		{"gemini-3-pro-high", `{"maxOutputTokens":512}`},
		{"GeMiNi-3.1-Pro-High", `{"maxOutputTokens":512}`},
		{"gemini-3-pro-preview", `{"maxOutputTokens":512}`},
		{"gemini-3.1-pro", ordinaryConfig},
		{"gemini-2.5-flash", ordinaryConfig},
	} {
		t.Run(tc.model, func(t *testing.T) {
			wire, err := (&AntigravityGatewayService{}).buildAntigravityCompatGeminiBody(context.Background(), body, &request, "fixture-project", tc.model)
			require.NoError(t, err)
			require.Equal(t, tc.model, gjson.GetBytes(wire, "model").String())
			require.JSONEq(t, tc.wantConfig, gjson.GetBytes(wire, "request.generationConfig").Raw)
			require.False(t, gjson.GetBytes(wire, "request.toolConfig").Exists())
		})
	}
	t.Run("no empty config after filtering", func(t *testing.T) {
		body := []byte(`{"model":"fixture-alias","messages":[{"role":"user","content":"hello"}],"stop_sequences":["end"]}`)
		var request antigravity.ClaudeRequest
		require.NoError(t, json.Unmarshal(body, &request))
		wire, err := (&AntigravityGatewayService{}).buildAntigravityCompatGeminiBody(context.Background(), body, &request, "fixture-project", "gemini-3.1-pro-high")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(wire, "request.generationConfig").Exists())
	})
}

func TestAntigravityCompatTransformer_ResponsesTools(t *testing.T) {
	var responses apicompat.ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(`{
		"model":"gemini-3.1-pro-high","input":"hello",
		"max_output_tokens":512,"temperature":0.25,"top_p":0.75,
		"tools":[
			{"type":"function","name":"fixture_function","parameters":{
				"type":"object","additionalProperties":false,"required":["filters"],
				"properties":{"filters":{
					"type":"object","required":["mode","count"],
					"properties":{
						"mode":{"type":"string","const":"brief","enum":["brief","detailed"],"examples":["brief"]},
						"count":{"type":"integer","exclusiveMinimum":0}
					}
				}}
			}},
			{"type":"web_search"},
			{"type":"x_search"},
			{"type":"fixture_unsupported_builtin"}
		]
	}`), &responses))
	claude, err := apicompat.ResponsesToAnthropicRequest(&responses)
	require.NoError(t, err)
	body, err := json.Marshal(claude)
	require.NoError(t, err)
	var request antigravity.ClaudeRequest
	require.NoError(t, json.Unmarshal(body, &request))
	wire, err := (&AntigravityGatewayService{}).buildAntigravityCompatGeminiBody(context.Background(), body, &request, "fixture-project", responses.Model)
	require.NoError(t, err)
	require.JSONEq(t, `{"maxOutputTokens":512}`, gjson.GetBytes(wire, "request.generationConfig").Raw)
	tools := gjson.GetBytes(wire, "request.tools").Array()
	require.Len(t, tools, 2)
	require.Len(t, tools[0].Get("functionDeclarations").Array(), 1)
	require.Equal(t, "fixture_function", tools[0].Get("functionDeclarations.0.name").String())
	parameters := tools[0].Get("functionDeclarations.0.parameters")
	require.JSONEq(t, `["filters"]`, parameters.Get("required").Raw)
	require.JSONEq(t, `["mode","count"]`, parameters.Get("properties.filters.required").Raw)
	require.False(t, parameters.Get("additionalProperties").Exists())
	mode := parameters.Get("properties.filters.properties.mode")
	require.JSONEq(t, `["brief"]`, mode.Get("enum").Raw)
	require.False(t, mode.Get("const").Exists())
	require.False(t, mode.Get("examples").Exists())
	count := parameters.Get("properties.filters.properties.count")
	require.False(t, count.Get("exclusiveMinimum").Exists())
	require.False(t, count.Get("minimum").Exists())
	require.Contains(t, count.Get("description").String(), "[Constraint: min: 1]")
	require.JSONEq(t, `{}`, tools[1].Get("googleSearch").Raw)
	require.Equal(t, "true", gjson.GetBytes(wire, "request.toolConfig.includeServerSideToolInvocations").Raw)
}
