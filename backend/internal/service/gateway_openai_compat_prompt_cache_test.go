package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// #93：OpenAI 协议 → Claude 转换层不写 cache_control，上游 prompt cache 恒为 0。
func TestOpenAICompatPromptCacheBreakpoints_ChatCompletionsToAnthropic(t *testing.T) {
	body := []byte(`{
		"model":"claude-opus-5-6",
		"messages":[
			{"role":"system","content":"You are helpful."},
			{"role":"user","content":"u1"},
			{"role":"assistant","content":"a1"},
			{"role":"user","content":"u2"},
			{"role":"assistant","content":"a2"},
			{"role":"user","content":"u3"}
		],
		"tools":[{"type":"function","function":{"name":"get_weather","description":"w","parameters":{"type":"object"}}},{"type":"function","function":{"name":"search","description":"s","parameters":{"type":"object"}}}]
	}`)

	var cc apicompat.ChatCompletionsRequest
	require.NoError(t, json.Unmarshal(body, &cc))
	responsesReq, err := chatCompletionsToResponses(nil, &cc)
	require.NoError(t, err)
	anthReq, err := apicompat.ResponsesToAnthropicRequest(responsesReq)
	require.NoError(t, err)
	anthBody, err := json.Marshal(anthReq)
	require.NoError(t, err)

	require.Zero(t, countCacheControlSubstrings(anthBody), "转换层本身不写断点（前提假设）")

	out := applyOpenAICompatPromptCacheBreakpoints(anthBody)
	out = enforceCacheControlLimit(out)

	require.True(t, gjson.GetBytes(out, "system.0.cache_control").Exists(), "system 末块应有断点")
	require.True(t, gjson.GetBytes(out, "tools.1.cache_control").Exists(), "tools[-1] 应有断点")
	require.True(t, gjson.GetBytes(out, "messages.4.content.0.cache_control").Exists(), "最后一条 message 应有断点")

	_, messagePaths, toolPaths, systemPaths := collectCacheControlPaths(out)
	require.Equal(t, 1, len(systemPaths))
	require.Equal(t, 1, len(toolPaths))
	require.GreaterOrEqual(t, len(messagePaths), 1)
	require.LessOrEqual(t, len(messagePaths)+len(toolPaths)+len(systemPaths), maxCacheControlBlocks, "总块数不超过 4")
}

func TestInjectCacheControlOnLastSystemBlock_StringUpgraded(t *testing.T) {
	body := []byte(`{"system":"hello","messages":[{"role":"user","content":"x"}]}`)
	out := applyOpenAICompatPromptCacheBreakpoints(body)
	require.True(t, gjson.GetBytes(out, "system").IsArray())
	require.Equal(t, "hello", gjson.GetBytes(out, "system.0.text").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "system.0.cache_control.type").String())
	// 幂等
	again := applyOpenAICompatPromptCacheBreakpoints(out)
	require.Equal(t, string(out), string(again))
}

func TestOpenAICompatPromptCacheBreakpoints_NoSystemNoTools(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-6","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	out := applyOpenAICompatPromptCacheBreakpoints(body)
	require.True(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "system").Exists())
}

func countCacheControlSubstrings(b []byte) int {
	n, i := 0, 0
	for {
		j := strings.Index(string(b[i:]), `"cache_control"`)
		if j < 0 {
			return n
		}
		n++
		i += j + len(`"cache_control"`)
	}
}
