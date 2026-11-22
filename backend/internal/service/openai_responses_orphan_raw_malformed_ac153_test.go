package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// AC153 clause: an orphan function_call_output in a malformed request context
// must leave the caller bytes untouched and report no change.
func TestSanitizeOpenAIResponsesOrphanToolOutputsBody_MalformedContextIsByteIdentical(t *testing.T) {
	const orphan = `{"type":"function_call_output","call_id":"call_missing","output":"orphan"}`
	for _, tc := range []struct{ name, body string }{
		{"invalid JSON after orphan", `{"input":[` + orphan + `,{"type":"function_call","call_id":"call_a","name":"x","arguments":"{}"}`},
		{"input is an object", `{"input":{"type":"function_call_output","call_id":"call_missing","output":"orphan"}}`},
		{"duplicate top-level key", `{"input":[` + orphan + `],"input":[]}`},
		{"duplicate key inside orphan item", `{"input":[{"type":"function_call_output","call_id":"call_missing","call_id":"call_other","output":"orphan"}]}`},
		{"duplicate key inside paired item", `{"input":[{"type":"function_call","call_id":"call_a","call_id":"call_b","name":"x","arguments":"{}"},` + orphan + `]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.body)
			out, changed, err := sanitizeOpenAIResponsesOrphanToolOutputsBody(in)
			require.NoError(t, err)
			require.False(t, changed)
			require.Equal(t, in, out)
		})
	}
}
