//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// A user-role message whose only block is an emulation-synthesized
// web_search_tool_result must get the generic user placeholder, not the
// assistant one, and must never be left with an empty content array.
func TestFilterWebSearchHistoryBlocks_EmptiedUserMessageGetsUserPlaceholder(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-6","messages":[` +
		`{"role":"user","content":[{"type":"web_search_tool_result","tool_use_id":"srvtoolu_ws_0123456789abcdef","content":[]}]}]}`)

	out := FilterWebSearchHistoryBlocks(body, "claude-sonnet-4-6")

	require.True(t, gjson.ValidBytes(out))
	msgs := gjson.GetBytes(out, "messages").Array()
	require.Len(t, msgs, 1)
	require.Equal(t, "user", msgs[0].Get("role").String())
	content := msgs[0].Get("content").Array()
	require.Len(t, content, 1)
	require.Equal(t, "text", content[0].Get("type").String())
	require.Equal(t, "(content removed)", content[0].Get("text").String())
}
