package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// V07-AC58: 无 compaction 信号的请求体在预检处直接短路，不做整体解码。
func TestAC58CompactionSignalPrecheckSkipsDecode(t *testing.T) {
	body := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}],"stream":true}`)
	require.False(t, compactionSignalMayBeInBody(body, "compaction_trigger"))
	require.Equal(t, "", compactionTriggerFromBody(body))
	require.False(t, remoteCompactionV2FromBody(body))

	allocs := testing.AllocsPerRun(100, func() {
		_ = compactionTriggerFromBody(body)
		_ = remoteCompactionV2FromBody(body)
	})
	require.Zero(t, allocs)
}

// V07-AC58: 用 \u 转义拼写（_ 即下划线）的 compaction_trigger 仍须被识别。
func TestAC58CompactionTriggerEscapedStillDetected(t *testing.T) {
	body := []byte(`{"input":[{"type":"compaction\u005ftrigger"}]}`)
	require.False(t, containsASCIIFold(body, []byte("compaction_trigger")))
	require.True(t, compactionSignalMayBeInBody(body, "compaction_trigger"))
	require.Equal(t, "compaction_trigger", compactionTriggerFromBody(body))
}

// V07-AC58: encoding/json 对结构体字段大小写不敏感，预检不得漏掉大写拼写。
func TestAC58RemoteCompactionV2UpperKeyStillDetected(t *testing.T) {
	body := []byte(`{"REMOTE_COMPACTION_V2":true}`)
	require.True(t, remoteCompactionV2FromBody(body))
}

// V07-AC58: 非法 JSON 仍走原有校验路径报错，不被预检吞掉。
func TestAC58InvalidJSONStillErrors(t *testing.T) {
	body := []byte(`{"input":[{"type":"compaction_trigger"}`)
	_, err := NormalizeOpenAICompactionTriggerOrder(body)
	require.Error(t, err)
}
