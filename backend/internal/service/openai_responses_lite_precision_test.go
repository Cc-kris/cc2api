package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesLitePayloadPreservesExactNumbersAndBoundaries(t *testing.T) {
	const integer = "9007199254740993123456789"
	const decimal = "0.123456789012345678901234567890"
	const exponent = "-1.234567890123456789e+401"
	body := []byte(`{
  "parallel_tool_calls":true,
  "root_number":` + integer + `,
  "tools":[{"type":"function","name":"example","parameters":{"default":[` + integer + `,` + decimal + `,` + exponent + `],"parallel_tool_calls":` + exponent + `,"tools":[{"type":"fixture_unknown"}]}},{"type":"namespace","name":"fixture","tools":[{"type":"function","name":"nested","parameters":{"default":` + decimal + `}}]}],
  "input":[{"type":"message","role":"user","content":"example","metadata":{"parallel_tool_calls":` + integer + `,"tools":[` + exponent + `]}}]
 }`)
	for _, ct := range []struct {
		name, nsPath string
		normalize    func([]byte) ([]byte, bool, error)
	}{
		{"OAuth tools", `input.#(type=="additional_tools").tools.0`, normalizeOpenAIResponsesLiteToolsPayload},
		{"API key parallel", "tools.1", normalizeOpenAIResponsesLiteParallelToolCallsPayload},
	} {
		t.Run(ct.name, func(t *testing.T) {
			updated, changed, err := ct.normalize(body)
			require.NoError(t, err)
			require.True(t, changed)
			require.True(t, json.Valid(updated))
			for path, want := range map[string]string{
				"root_number":                                           integer,
				"tools.0.parameters.default.0":                          integer,
				"tools.0.parameters.default.1":                          decimal,
				"tools.0.parameters.default.2":                          exponent,
				"tools.0.parameters.parallel_tool_calls":                exponent,
				`input.#(type=="message").metadata.parallel_tool_calls`: integer,
				`input.#(type=="message").metadata.tools.0`:             exponent,
				ct.nsPath + ".tools.0.parameters.default":               decimal,
			} {
				require.Equal(t, want, gjson.GetBytes(updated, path).Raw, path)
			}
			require.Equal(t, gjson.False, gjson.GetBytes(updated, "parallel_tool_calls").Type)
			require.Equal(t, "fixture_unknown", gjson.GetBytes(updated, "tools.0.parameters.tools.0.type").String())
			if ct.nsPath != "tools.1" {
				require.False(t, gjson.GetBytes(updated, "tools.1").Exists())
			}
			same, changed, err := ct.normalize(updated)
			require.NoError(t, err)
			require.False(t, changed)
			require.Equal(t, updated, same)
			for _, invalid := range []string{`{"parallel_tool_calls":` + exponent + `}`, `[]`, `{} {}`} {
				got, changed, err := ct.normalize([]byte(invalid))
				require.Error(t, err, invalid)
				require.False(t, changed)
				require.Equal(t, invalid, string(got))
			}
		})
	}
}
