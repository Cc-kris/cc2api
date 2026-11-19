package handler

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC112BootstrapNormalizationPreservesNumericAndAmbiguousInput(t *testing.T) {
	const ordinary = `{"type":"function_call_output","call_id":"call_value","output":"ordinary result"}`
	for _, tc := range []struct {
		name string
		body []byte
		fn   func([]byte) ([]byte, bool)
	}{
		{"automation", codexAutomationBootstrapBody(t, codexAutomationBootstrap("test-fixture", "never", "Summarize these notes."), ""), normalizeCodexAutomationBootstrap},
		{"delegation", []byte(`{"model":"gpt-5","input":[{"type":"function_call_output","namespace":"codex_app","name":"create_thread","output":` + mustJSON(t, delegationEnvelope) + `}]}`), normalizeCodexDelegationBootstrap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valid := []byte(`{"metadata":{"total":9007199254740993,"rate":1.25e-2},` + string(tc.body[1:]))
			got, changed := tc.fn(valid)
			require.True(t, changed)
			require.Equal(t, "9007199254740993", gjson.GetBytes(got, "metadata.total").Raw)
			require.Equal(t, "1.25e-2", gjson.GetBytes(got, "metadata.rate").Raw)
			require.Equal(t, "user", gjson.GetBytes(got, "input.0.role").String())
			for _, ambiguous := range []string{
				strings.Replace(string(valid), "1.25e-2", "1.25e-", 1),
				strings.Replace(string(valid), `"input":[`, `"input":[`+ordinary+`,`, 1),
				`{"input":[` + ordinary + `]}`,
			} {
				got, changed := tc.fn([]byte(ambiguous))
				require.False(t, changed)
				require.Equal(t, ambiguous, string(got))
			}
		})
	}
}
