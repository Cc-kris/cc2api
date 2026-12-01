package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// Two file parts in one user message must both forward in order, with the
// empty file part between them dropped and each file's fields kept intact.
func TestChatCompletionsToResponses_MultipleFilePartsForwardInOrder(t *testing.T) {
	content := `[{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,QQ=="}},{"type":"file","file":{"filename":"empty.pdf"}},{"type":"file","file":{"file_id":"file-b2"}}]`
	req := &ChatCompletionsRequest{
		Model: "gpt-4o",
		Messages: []ChatMessage{
			{Role: "user", Content: json.RawMessage(content)},
		},
	}
	resp, err := ChatCompletionsToResponses(req)
	require.NoError(t, err)

	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	require.Len(t, items, 1)

	var parts []ResponsesContentPart
	require.NoError(t, json.Unmarshal(items[0].Content, &parts))
	require.Len(t, parts, 2)

	require.Equal(t, "input_file", parts[0].Type)
	require.Equal(t, "a.pdf", parts[0].Filename)
	require.Equal(t, "data:application/pdf;base64,QQ==", parts[0].FileData)
	require.Empty(t, parts[0].FileID)

	require.Equal(t, "input_file", parts[1].Type)
	require.Equal(t, "file-b2", parts[1].FileID)
	require.Empty(t, parts[1].FileData)
}
