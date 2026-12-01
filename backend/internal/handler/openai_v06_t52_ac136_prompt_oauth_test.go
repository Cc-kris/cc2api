package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-AC136 / V06-R58 prompt scope: the legacy prompt alias is migrated only
// when prompt is a JSON string, on the real OAuth Responses forward path.
// Object/array/number prompts go to upstream unchanged.
func TestV06AC136OAuthResponsesPromptStringOnly(t *testing.T) {
	const template = `{"id":"pmpt_fixture","version":"3","variables":{"sequence":9007199254740993}}`
	const prefix = `{"model":"gpt-5.4","stream":false,"metadata":{"sequence":9007199254740993},`
	unicode := `"héllo 🌍 中文   \"q\" \\ end"`
	for _, tc := range []struct {
		name, fields, wantPrompt, wantInput string
	}{
		{"unicode string alias", `"prompt":` + unicode, "", `[{"type":"message","role":"user","content":` + unicode + `}]`},
		{"empty string alias", `"prompt":""`, "", `[]`},
		{"whitespace-only alias", `"prompt":" \t "`, "", `[]`},
		{"whitespace string alias keeps bytes", `"prompt":"  padded  "`, "", `[{"type":"message","role":"user","content":"  padded  "}]`},
		{"string alias replaces null input", `"prompt":"fixture","input":null`, "", `[{"type":"message","role":"user","content":"fixture"}]`},
		{"existing string input wins", `"prompt":"unused","input":"native"`, "", `[{"type":"message","role":"user","content":"native"}]`},
		{"existing array input wins", `"prompt":"unused","input":[{"role":"user","content":"native"}]`, "", `[{"role":"user","content":"native"}]`},
		{"object template left for upstream", `"prompt":` + template, template, ""},
		{"array left for upstream", `"prompt":["fixture"]`, `["fixture"]`, ""},
		{"number left for upstream", `"prompt":9007199254740993`, `9007199254740993`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := service.Account{
				ID: 9952, Name: "oauth-prompt", Platform: service.PlatformOpenAI,
				Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true,
				Credentials: map[string]any{"access_token": "token-fixture", "chatgpt_account_id": "acct-fixture"},
			}
			upstream := &ac112Upstream{}
			h := newOpenAINoAccountTestHandler(t, []service.Account{account}, upstream)
			c, rec := newOpenAINoAccountTestContext("/v1/responses", prefix+tc.fields+`}`)
			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, upstream.bodies, 1)
			wire := gjson.ParseBytes(upstream.bodies[0])
			if tc.wantPrompt == "" {
				require.False(t, wire.Get("prompt").Exists(), "prompt must be migrated away")
			} else {
				require.JSONEq(t, tc.wantPrompt, wire.Get("prompt").Raw)
			}
			if tc.wantInput == "" {
				require.False(t, wire.Get("input").Exists(), "input must stay absent")
			} else {
				require.JSONEq(t, tc.wantInput, wire.Get("input").Raw)
			}
			if tc.wantPrompt == template {
				require.Equal(t, "9007199254740993", wire.Get("prompt.variables.sequence").Raw)
			}
		})
	}
}
