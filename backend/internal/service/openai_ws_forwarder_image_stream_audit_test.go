package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// In-memory streaming sibling of the buffered image test. The partial image frame
// and a text delta control must reach the client byte-identical. The terminal
// response.completed or response.done must reach the client with its nested
// image call completed, the result intact, and the expected response model.
func TestOpenAIGatewayService_Forward_WSv2_ImageTerminalAndPartialStreamInMemory(t *testing.T) {
	for _, terminalType := range []string{"response.completed", "response.done"} {
		t.Run(terminalType, func(t *testing.T) {
			verifyWSv2ImageTerminalAndPartialStream(t, terminalType)
		})
	}
}

func verifyWSv2ImageTerminalAndPartialStream(t *testing.T, terminalType string) {
	t.Helper()
	const (
		created  = `{"type":"response.created","response":{"id":"resp_mem_stream_img","model":"gpt-5.4"}}`
		partial  = `{"type":"response.image_generation_call.partial_image","partial_image_b64":"inert-partial","partial_image_index":0,"output_format":"png"}`
		delta    = `{"type":"response.output_text.delta","delta":"inert-text"}`
		terminal = `{"type":"TERMINAL_TYPE","response":{"id":"resp_mem_stream_img","model":"gpt-5.4","output":[{"id":"ig_mem_s1","type":"image_generation_call","status":"in_progress","result":"inert-final"}],"usage":{"input_tokens":9,"output_tokens":4}}}`
	)
	done := strings.Replace(terminal, "TERMINAL_TYPE", terminalType, 1)

	svc, account, c, rec := newOpenAIWSFirstTokenTestService(t, [][]byte{
		[]byte(created), []byte(partial), []byte(delta), []byte(done),
	})

	body := []byte(`{"model":"gpt-5.4","stream":true,"input":[{"type":"input_text","text":"draw"}]}`)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, "resp_mem_stream_img", result.RequestID)
	require.Equal(t, 9, result.Usage.InputTokens, "usage must be retained")
	require.Equal(t, 4, result.Usage.OutputTokens, "usage must be retained")

	out := rec.Body.String()
	terminalCount := strings.Count(out, `"type":"response.completed"`) + strings.Count(out, `"type":"response.done"`)
	require.Equal(t, 1, terminalCount, "exactly one successful terminal event")
	require.Contains(t, out, partial, "partial image frame must reach the client byte-identical")
	require.Contains(t, out, delta, "text delta control must reach the client byte-identical")

	// Pull the terminal data line and check its fields.
	var clientTerminal string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "data: ") && gjson.Get(strings.TrimPrefix(line, "data: "), "type").String() == terminalType {
			clientTerminal = strings.TrimPrefix(line, "data: ")
		}
	}
	require.NotEmpty(t, clientTerminal, "terminal data line must be present")
	require.Equal(t, "gpt-5.4", gjson.Get(clientTerminal, "response.model").String(), "response model must remain the expected model")
	require.Equal(t, "completed", gjson.Get(clientTerminal, "response.output.0.status").String(), "terminal nested status normalized")
	require.Equal(t, "inert-final", gjson.Get(clientTerminal, "response.output.0.result").String(), "terminal result retained")
}
