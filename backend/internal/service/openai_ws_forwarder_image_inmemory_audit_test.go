package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Buffered WSv2 returns the normalized final image and does not include the
// earlier partial image or text delta. The capture dialer opens no sockets.
func TestOpenAIGatewayService_Forward_WSv2_ImageTerminalAndPartialInMemory(t *testing.T) {
	for _, terminalType := range []string{"response.completed", "response.done"} {
		t.Run(terminalType, func(t *testing.T) {
			verifyWSv2ImageTerminalAndPartial(t, terminalType)
		})
	}
}

func verifyWSv2ImageTerminalAndPartial(t *testing.T, terminalType string) {
	t.Helper()
	const (
		created  = `{"type":"response.created","response":{"id":"resp_mem_img","model":"gpt-5.4"}}`
		partial  = `{"type":"response.image_generation_call.partial_image","partial_image_b64":"inert-partial","partial_image_index":0,"output_format":"png"}`
		delta    = `{"type":"response.output_text.delta","delta":"inert-text"}`
		terminal = `{"type":"TERMINAL_TYPE","response":{"id":"resp_mem_img","model":"gpt-5.4","output":[{"id":"ig_mem_1","type":"image_generation_call","status":"in_progress","result":"inert-final"}],"usage":{"input_tokens":9,"output_tokens":4}}}`
	)
	done := strings.Replace(terminal, "TERMINAL_TYPE", terminalType, 1)

	svc, account, c, rec := newOpenAIWSFirstTokenTestService(t, [][]byte{
		[]byte(created), []byte(partial), []byte(delta), []byte(done),
	})
	groupID := int64(1011)
	c.Set("api_key", &APIKey{GroupID: &groupID, Group: &Group{ID: groupID, AllowImageGeneration: true}})

	body := []byte(`{"model":"gpt-5.4","stream":false,"input":"draw","tools":[{"type":"image_generation","size":"1024x1024","format":"png"}],"tool_choice":{"type":"image_generation"}}`)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, "resp_mem_img", result.RequestID)
	require.Equal(t, 1, result.ImageCount)

	out := rec.Body.Bytes()
	require.Equal(t, "resp_mem_img", gjson.GetBytes(out, "id").String())
	require.Equal(t, "completed", gjson.GetBytes(out, "output.0.status").String(), "terminal nested status normalized")
	require.Equal(t, "inert-final", gjson.GetBytes(out, "output.0.result").String(), "terminal result retained")
	require.NotContains(t, string(out), "inert-partial", "partial image is not part of the non-streaming body")
	require.NotContains(t, string(out), "inert-text", "text control is not part of the non-streaming body")
}
