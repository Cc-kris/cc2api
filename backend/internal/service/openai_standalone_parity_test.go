package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV06AC126StandaloneDelegationRawDecodedParity(t *testing.T) {
	const delegation = `{"type":"function_call_output","name":"delegate","namespace":"workspace","output":{"task":"list files","sequence":9007199254740993}}`
	const pair = `{"type":"function_call","name":"list","call_id":"call_list"},{"type":"function_call_output","call_id":"call_list","output":"complete"}`
	const orphan = `,{"type":"function_call_output","output":"unnamed"},{"type":"function_call_output","name":"delegate","call_id":"call_missing","output":"orphan"}`
	for _, tc := range []struct {
		name, tail string
		changed    bool
	}{
		{"standalone and pair preserved", "", false},
		{"drop unnamed and missing-call outputs only", orphan, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := `{"input":[` + delegation + `,` + pair + `]}`
			in := []byte(`{"input":[` + delegation + `,` + pair + tc.tail + `]}`)
			out, changed, err := sanitizeOpenAIResponsesOrphanToolOutputsBody(in)
			require.NoError(t, err)
			require.Equal(t, tc.changed, changed)
			require.Equal(t, want, string(out))

			var decoded map[string]any
			require.NoError(t, decodeOpenAIJSONUseNumber(in, &decoded))
			require.Equal(t, tc.changed, sanitizeOpenAIResponsesOrphanToolOutputs(decoded, decoded["input"].([]any), false))
			got, err := json.Marshal(decoded)
			require.NoError(t, err)
			var expected map[string]any
			require.NoError(t, decodeOpenAIJSONUseNumber([]byte(want), &expected))
			expectedJSON, err := json.Marshal(expected)
			require.NoError(t, err)
			require.Equal(t, expectedJSON, got)
		})
	}
}
