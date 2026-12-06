package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-AC136 / V06-R58 ordinary Responses input compatibility, uncovered slices:
//
//   - explicit `instructions` is preserved verbatim; a system-role message in
//     `input` is promoted in input order ahead of the explicit instructions and
//     removed from `input`; developer-role messages are left in place.
//   - empty/whitespace `instructions` gets the OAuth default (the real Codex
//     base prompt for the model); promoted system text precedes that default
//     when both apply.
//   - big integers and high-precision decimals inside function tool `parameters`
//     survive the schema repair/sanitize pass byte-for-byte.
//
// Everything runs against the real handler/service with an in-process synthetic
// upstream; no network, no login, no real credential.

// ac136DefaultInstructions mirrors the synthesized default for gpt-5.4: the
// real Codex base prompt selected by model, not the legacy placeholder.
var ac136DefaultInstructions = strings.TrimSpace(openai.CodexBaseInstructionsForModel("gpt-5.4"))

func ac136InputSchemaOAuthAccount(id int64) service.Account {
	return service.Account{
		ID: id, Name: "oauth-input-schema", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "token-fixture", "chatgpt_account_id": "acct-fixture"},
	}
}

func TestV06AC136OAuthResponsesInstructionsAndSystemInputOrder(t *testing.T) {
	const escaped = `explicit "quote" \ tab	end`
	const unicode = `héllo 🌍 中文`
	const userOnly = `[{"type":"message","role":"user","content":"u"}]`

	for _, tc := range []struct {
		name, fields, wantInstructions, wantInput string
	}{
		{
			name:   "explicit instructions preserved verbatim",
			fields: `"instructions":"` + `explicit \"quote\" \\ tab\tend` + `","input":"u"`,
			// decoded form: explicit "quote" \ tab<TAB>end
			wantInstructions: escaped,
			wantInput:        userOnly,
		},
		{
			name:             "unicode instructions preserved",
			fields:           `"instructions":"héllo 🌍 中文","input":"u"`,
			wantInstructions: unicode,
			wantInput:        userOnly,
		},
		{
			name:             "system input promoted before explicit instructions",
			fields:           `"instructions":"explicit","input":[{"type":"message","role":"system","content":"sys"},{"type":"message","role":"user","content":"u"}]`,
			wantInstructions: "sys\n\nexplicit",
			wantInput:        userOnly,
		},
		{
			name:             "multiple system messages keep input order",
			fields:           `"instructions":"explicit","input":[{"type":"message","role":"system","content":"first"},{"type":"message","role":"user","content":"u"},{"type":"message","role":"system","content":"second"}]`,
			wantInstructions: "first\n\nsecond\n\nexplicit",
			wantInput:        userOnly,
		},
		{
			name:             "system text parts joined",
			fields:           `"instructions":"explicit","input":[{"type":"message","role":"system","content":[{"type":"input_text","text":"part-one "},{"type":"input_text","text":"part-two"}]},{"type":"message","role":"user","content":"u"}]`,
			wantInstructions: "part-one part-two\n\nexplicit",
			wantInput:        userOnly,
		},
		{
			name:             "developer role stays in input",
			fields:           `"instructions":"explicit","input":[{"type":"message","role":"developer","content":"dev"},{"type":"message","role":"user","content":"u"}]`,
			wantInstructions: "explicit",
			wantInput:        `[{"type":"message","role":"developer","content":"dev"},{"type":"message","role":"user","content":"u"}]`,
		},
		{
			name:             "system promoted while developer stays",
			fields:           `"instructions":"explicit","input":[{"type":"message","role":"system","content":"sys"},{"type":"message","role":"developer","content":"dev"},{"type":"message","role":"user","content":"u"}]`,
			wantInstructions: "sys\n\nexplicit",
			wantInput:        `[{"type":"message","role":"developer","content":"dev"},{"type":"message","role":"user","content":"u"}]`,
		},
		{
			// With no client instructions the OAuth default is synthesized first,
			// then the promoted system text is prepended ahead of it.
			name:             "system text prepended to synthesized default",
			fields:           `"input":[{"type":"message","role":"system","content":"sys"},{"type":"message","role":"user","content":"u"}]`,
			wantInstructions: "sys\n\n" + ac136DefaultInstructions,
			wantInput:        userOnly,
		},
		{
			name:             "empty explicit instructions uses default",
			fields:           `"instructions":"","input":"u"`,
			wantInstructions: ac136DefaultInstructions,
			wantInput:        userOnly,
		},
		{
			name:             "whitespace explicit instructions uses default",
			fields:           `"instructions":" \t ","input":"u"`,
			wantInstructions: ac136DefaultInstructions,
			wantInput:        userOnly,
		},
		{
			name:             "prompt alias migrates while instructions stay",
			fields:           `"instructions":"explicit","prompt":"alias"`,
			wantInstructions: "explicit",
			wantInput:        `[{"type":"message","role":"user","content":"alias"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &ac112Upstream{}
			h := newOpenAINoAccountTestHandler(t, []service.Account{ac136InputSchemaOAuthAccount(9961)}, upstream)
			c, rec := newOpenAINoAccountTestContext("/v1/responses", `{"model":"gpt-5.4","stream":false,`+tc.fields+`}`)
			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, upstream.bodies, 1)
			wire := gjson.ParseBytes(upstream.bodies[0])

			require.Equal(t, tc.wantInstructions, wire.Get("instructions").String(), "instructions")
			require.JSONEq(t, tc.wantInput, wire.Get("input").Raw, "input")
			require.False(t, wire.Get("prompt").Exists(), "prompt must be migrated away")
		})
	}
}

func TestV06AC136OAuthResponsesToolSchemaBigIntegerFidelity(t *testing.T) {
	// The OAuth Responses forward path repairs a null tool-parameter root type and
	// drops a null required list, then strips lookaround patterns. All of those
	// passes are byte-level edits, so numeric spellings must not be re-encoded
	// through float64.
	const schema = `{"model":"gpt-5.4","stream":false,"input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":null,"properties":{` +
		`"n":{"type":"integer","default":9007199254740993,"minimum":-9007199254740993,"maximum":9007199254740995,"const":123456789012345678901234567890,"enum":[9007199254740993,9007199254740995]},` +
		`"e":{"type":"number","multipleOf":1.25e-2,"default":1.25e-2},` +
		`"p":{"type":"string","pattern":"^(?=.*x).+$","default":9007199254740993}` +
		`},"required":null}}]}`

	upstream := &ac112Upstream{}
	h := newOpenAINoAccountTestHandler(t, []service.Account{ac136InputSchemaOAuthAccount(9962)}, upstream)
	c, rec := newOpenAINoAccountTestContext("/v1/responses", schema)
	h.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, upstream.bodies, 1)
	wire := gjson.ParseBytes(upstream.bodies[0])
	params := wire.Get("tools.0.parameters")

	// Repair/sanitize acted: root type concretized, null required removed, the
	// lookaround pattern stripped from its property.
	require.Equal(t, "object", params.Get("type").String())
	require.False(t, params.Get("required").Exists(), "null required dropped")
	require.False(t, params.Get("properties.p.pattern").Exists(), "lookaround pattern stripped")
	require.Equal(t, "string", params.Get("properties.p.type").String())

	// Numeric spellings survive exactly.
	for path, want := range map[string]string{
		"properties.n.default":    "9007199254740993",
		"properties.n.minimum":    "-9007199254740993",
		"properties.n.maximum":    "9007199254740995",
		"properties.n.const":      "123456789012345678901234567890",
		"properties.n.enum.0":     "9007199254740993",
		"properties.n.enum.1":     "9007199254740995",
		"properties.e.multipleOf": "1.25e-2",
		"properties.e.default":    "1.25e-2",
		"properties.p.default":    "9007199254740993",
	} {
		require.Equal(t, want, params.Get(path).Raw, path)
	}
}

// TestV06AC136OAuthResponsesToolSchemaNumericEdges pushes the same byte-level
// schema pass with values a float64 round-trip would destroy: huge exponents,
// negative zero, subnormals, a negative 30-digit integer and nested subschemas.
func TestV06AC136OAuthResponsesToolSchemaNumericEdges(t *testing.T) {
	const schema = `{"model":"gpt-5.4","stream":false,"input":"hi","tools":[{"type":"function","name":"x","parameters":{"type":null,"properties":{` +
		`"a":{"type":"integer","const":-123456789012345678901234567890},` +
		`"b":{"type":"number","default":1e400,"minimum":-1e-400,"maximum":-0},` +
		`"c":{"type":"array","items":{"type":"integer","default":9007199254740993},"anyOf":[{"const":1e400}]}` +
		`},"required":null}}]}`

	upstream := &ac112Upstream{}
	h := newOpenAINoAccountTestHandler(t, []service.Account{ac136InputSchemaOAuthAccount(9963)}, upstream)
	c, rec := newOpenAINoAccountTestContext("/v1/responses", schema)
	h.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, upstream.bodies, 1)
	params := gjson.ParseBytes(upstream.bodies[0]).Get("tools.0.parameters")
	require.Equal(t, "object", params.Get("type").String())
	require.False(t, params.Get("required").Exists())

	for path, want := range map[string]string{
		"properties.a.const":         "-123456789012345678901234567890",
		"properties.b.default":       "1e400",
		"properties.b.minimum":       "-1e-400",
		"properties.b.maximum":       "-0",
		"properties.c.items.default": "9007199254740993",
		"properties.c.anyOf.0.const": "1e400",
	} {
		require.Equal(t, want, params.Get(path).Raw, path)
	}
}
