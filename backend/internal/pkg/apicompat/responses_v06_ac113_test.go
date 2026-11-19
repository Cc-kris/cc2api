package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC113ClientToolOutputLowering(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		wantArray    bool
	}{
		{"supported multimodal", `[{"type":"input_text","text":"measurement"},{"type":"input_image","image_url":"data:image/png;base64,AA=="},{"type":"input_file","file_id":"file_fixture"}]`, true},
		{"mixed types", `[{"type":"input_text","text":"measurement"},{"type":"note","value":9007199254740993}]`, false},
		{"mixed primitives", `[{"type":"input_text","text":"measurement"},"note"]`, false},
		{"empty array", `[]`, false},
		{"plain object", `{"value":9007199254740993}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dec := json.NewDecoder(strings.NewReader(`{"tools":[{"type":"custom","name":"measure"}],"input":[{"type":"custom_tool_call_output","call_id":"call_measurement","output":` + tc.output + `}]}`))
			dec.UseNumber()
			var request map[string]any
			require.NoError(t, dec.Decode(&request))
			_, changed, err := AdaptResponsesClientTools(request)
			require.NoError(t, err)
			require.True(t, changed)
			encoded, err := json.Marshal(request)
			require.NoError(t, err)
			item := gjson.GetBytes(encoded, "input.0")
			require.Equal(t, "function_call_output", item.Get("type").String())
			require.Equal(t, "call_measurement", item.Get("call_id").String())
			out := item.Get("output")
			if tc.wantArray {
				require.True(t, out.IsArray())
				require.JSONEq(t, tc.output, out.Raw)
			} else {
				require.Equal(t, gjson.String, out.Type)
				require.JSONEq(t, tc.output, out.String())
			}
			if strings.Contains(tc.output, "9007199254740993") {
				require.Contains(t, out.String(), "9007199254740993")
			}
		})
	}
}
