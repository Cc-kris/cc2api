//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// AC52: a missing or non-array Responses input is never rewritten, even when
// the body mentions additional_tools elsewhere, so tools and input stay as sent.
func TestSanitizeGrokResponsesInputLeavesNonArrayInputUntouched(t *testing.T) {
	cases := map[string][]byte{
		"missing input": []byte(`{"model":"grok","tools":[{"type":"function","name":"additional_tools"}]}`),
		"string input":  []byte(`{"model":"grok","tools":[{"type":"web_search"}],"input":"additional_tools"}`),
		"object input":  []byte(`{"model":"grok","input":{"type":"additional_tools","tools":[{"type":"web_search"}]}}`),
		"null input":    []byte(`{"model":"grok","tools":[],"input":null,"note":"additional_tools"}`),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := sanitizeGrokResponsesInput(body)
			require.NoError(t, err)
			require.Equal(t, string(body), string(got))
		})
	}
}
