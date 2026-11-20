package handler

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC135OrdinaryResponsesPromptIngress(t *testing.T) {
	const template = `{"id":"pmpt_fixture","version":"7","variables":{"topic":"fixture","sequence":9007199254740993}}`
	const prefix = `{"model":"gpt-5.4","stream":false,"metadata":{"sequence":9007199254740993,"rate":1.25e-2},`
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%t", passthrough), func(t *testing.T) {
			for _, tc := range []struct {
				name, fields, wantPrompt, wantInput string
			}{
				{"string alias", `"prompt":"fixture \"text\""`, "", `"fixture \"text\""`},
				{"alias replaces null", `"prompt":"fixture","input":null`, "", `"fixture"`},
				{"empty string alias", `"prompt":""`, "", `""`},
				{"empty native input wins", `"prompt":"unused","input":""`, "", `""`},
				{"native history wins", `"prompt":"unused","input":[{"role":"user","content":"native"}]`, "", `[{"role":"user","content":"native"}]`},
				{"template without input", `"prompt":` + template, template, ""},
				{"template with input", `"prompt":` + template + `,"input":"native"`, template, `"native"`},
				{"array left for upstream", `"prompt":["fixture"]`, `["fixture"]`, ""},
				{"number left for upstream", `"prompt":9007199254740993`, `9007199254740993`, ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					account := restrictedOpenAIAccount(9912)
					account.Extra = map[string]any{"openai_passthrough": passthrough}
					upstream := &ac112Upstream{}
					h := newOpenAINoAccountTestHandler(t, []service.Account{account}, upstream)
					c, rec := newOpenAINoAccountTestContext("/v1/responses", prefix+tc.fields+`}`)
					h.Responses(c)

					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.Len(t, upstream.bodies, 1)
					wire := gjson.ParseBytes(upstream.bodies[0])
					require.Equal(t, "9007199254740993", wire.Get("metadata.sequence").Raw)
					require.Equal(t, "1.25e-2", wire.Get("metadata.rate").Raw)
					for field, want := range map[string]string{"prompt": tc.wantPrompt, "input": tc.wantInput} {
						if want == "" {
							require.False(t, wire.Get(field).Exists(), field)
						} else {
							require.JSONEq(t, want, wire.Get(field).Raw, field)
						}
					}
					if tc.wantPrompt == template {
						require.Equal(t, "9007199254740993", wire.Get("prompt.variables.sequence").Raw)
					}
				})
			}
		})
	}

	t.Run("legacy Compact keeps existing field rules", func(t *testing.T) {
		account := restrictedOpenAIAccount(9912)
		account.Extra = map[string]any{"openai_passthrough": true, "openai_compact_supported": true}
		upstream := &ac112Upstream{}
		h := newOpenAINoAccountTestHandler(t, []service.Account{account}, upstream)
		c, rec := newOpenAINoAccountTestContext("/v1/responses/compact", `{"model":"gpt-5.4","prompt":"not treated as input on Compact","input":"original"}`)
		h.Responses(c)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, upstream.bodies, 1)
		wire := gjson.ParseBytes(upstream.bodies[0])
		require.False(t, wire.Get("prompt").Exists())
		require.Equal(t, "original", wire.Get("input").String())
	})

	t.Run("native compaction skips the alias", func(t *testing.T) {
		account := restrictedOpenAIAccount(9912)
		account.Extra = map[string]any{"openai_passthrough": true}
		upstream := &ac112Upstream{}
		h := newOpenAINoAccountTestHandler(t, []service.Account{account}, upstream)
		c, rec := newOpenAINoAccountTestContext("/v1/responses", `{"model":"gpt-5.4","stream":false,"prompt":"unchanged","input":[{"type":"compaction_trigger","trigger":"manual"}]}`)
		c.Request.Header.Set("x-codex-beta-features", "remote_compaction_v2")
		h.Responses(c)

		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, upstream.bodies, 1)
		wire := gjson.ParseBytes(upstream.bodies[0])
		require.Equal(t, "unchanged", wire.Get("prompt").String())
		require.Equal(t, "compaction_trigger", wire.Get("input.0.type").String())
	})
}

func TestV06AC135OrdinaryResponsesPromptIngressPreservesUnchangedBytes(t *testing.T) {
	for _, raw := range []string{
		` { "input" : "native" } `,
		` { "prompt" : { "id" : "pmpt_fixture" } } `,
		` { "prompt" : ["unrecognized"] } `,
		` { "prompt" : null, "input" : "native" } `,
	} {
		body := []byte(raw)
		got, err := normalizeOpenAIResponsesPromptAlias(body)
		require.NoError(t, err)
		require.Equal(t, body, got)
	}
}
