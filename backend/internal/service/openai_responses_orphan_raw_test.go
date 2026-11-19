package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSanitizeOpenAIResponsesOrphanToolOutputsBody_PreservesNamedStandalone(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","input":[ {"type":"function_call_output","name":"send_message_to_thread","namespace":"codex_app","output":"<codex_delegation/>"}, {"type":"function_call_output","call_id":"orphan","output":"drop"}, {"type":"function_call","call_id":"paired","name":"work","arguments":"{}"}, {"type":"function_call_output","call_id":"paired","output":"keep"} ]}`)
	got, changed, err := sanitizeOpenAIResponsesOrphanToolOutputsBody(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, int64(3), gjson.GetBytes(got, "input.#").Int())
	require.Equal(t, "send_message_to_thread", gjson.GetBytes(got, "input.0.name").String())
	require.Equal(t, "paired", gjson.GetBytes(got, "input.2.call_id").String())
}

func TestSanitizeOpenAIResponsesOrphanToolOutputsBody_NoOutputIsByteIdentical(t *testing.T) {
	body := []byte(" { \"input\" : [ {\"type\":\"message\",\"role\":\"user\",\"content\":\"x\"} ], \"n\":12345678901234567890 } ")
	got, changed, err := sanitizeOpenAIResponsesOrphanToolOutputsBody(body)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, body, got)
}
