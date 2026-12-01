package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-AC115 reverse direction: Responses input_file parts must survive
// conversion to Chat user content in order, with the empty part skipped.
func TestV06AC115ResponsesInputFilePartsReachChatInOrder(t *testing.T) {
	t.Parallel()

	req := &ResponsesRequest{
		Model: "grok-4.5",
		Input: json.RawMessage(`[{"type":"message","role":"user","content":[
			{"type":"input_text","text":"read these"},
			{"type":"input_file","filename":"first.pdf","file_data":"data:application/pdf;base64,QQ=="},
			{"type":"input_file","filename":"empty.pdf"},
			{"type":"input_file","file_id":"file-second"}
		]}]`),
	}

	chat, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	require.Len(t, chat.Messages, 1)
	require.Equal(t, "user", chat.Messages[0].Role)

	var parts []ChatContentPart
	require.NoError(t, json.Unmarshal(chat.Messages[0].Content, &parts))
	require.Len(t, parts, 3)

	require.Equal(t, "text", parts[0].Type)
	require.Equal(t, "read these", parts[0].Text)

	require.Equal(t, "file", parts[1].Type)
	require.NotNil(t, parts[1].File)
	require.Equal(t, "first.pdf", parts[1].File.Filename)
	require.Equal(t, "data:application/pdf;base64,QQ==", parts[1].File.FileData)
	require.Empty(t, parts[1].File.FileID)

	require.Equal(t, "file", parts[2].Type)
	require.NotNil(t, parts[2].File)
	require.Equal(t, "file-second", parts[2].File.FileID)
	require.Empty(t, parts[2].File.FileData)
}

func TestV06AC115ResponsesSingleFilePartReachesChat(t *testing.T) {
	t.Parallel()

	chat, err := ResponsesToChatCompletionsRequest(&ResponsesRequest{
		Model: "grok-4.5",
		Input: json.RawMessage(`[{"type":"message","role":"user","content":{"type":"input_file","file_id":"file-single"}}]`),
	})
	require.NoError(t, err)
	require.Len(t, chat.Messages, 1)
	require.JSONEq(t, `[{"type":"file","file":{"file_id":"file-single"}}]`, string(chat.Messages[0].Content))
}
