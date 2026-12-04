package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type ac112Upstream struct {
	service.HTTPUpstream
	bodies [][]byte
}

func (u *ac112Upstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.bodies = append(u.bodies, body)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ac112","object":"response","status":"completed","model":"gpt-5.4","output":[],"usage":{"input_tokens":4,"output_tokens":1}}`)),
	}, nil
}

func TestV06AC112ResponsesForwardsNormalizedBootstrap(t *testing.T) {
	automation := codexAutomationBootstrap("review-fixture", "never", "Summarize these notes.")
	for _, tc := range []struct {
		name, body, expectedText string
	}{
		{"automation", string(codexAutomationBootstrapBody(t, automation, "")), automation},
		{"delegation", `{"model":"gpt-5","input":[{"type":"function_call_output","namespace":"codex_app","name":"create_thread","output":` + mustJSON(t, delegationEnvelope) + `}]}`, delegationEnvelope},
		{"ordinary paired output", `{"model":"gpt-5","input":[{"type":"function_call","call_id":"call_fixture","name":"read_note","arguments":"{}"},{"type":"function_call_output","call_id":"call_fixture","output":"note text"}]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := restrictedOpenAIAccount(9912)
			account.Extra = map[string]any{"openai_passthrough": true}
			upstream := &ac112Upstream{}
			h := newOpenAINoAccountTestHandler(t, []service.Account{account}, upstream)
			body := strings.Replace(tc.body, `"gpt-5"`, `"gpt-5.4"`, 1)
			body = `{"metadata":{"sequence":9007199254740993},` + body[1:]
			c, rec := newOpenAINoAccountTestContext("/v1/responses", body)
			h.Responses(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, upstream.bodies, 1)
			wire := gjson.ParseBytes(upstream.bodies[0])
			require.Equal(t, "9007199254740993", wire.Get("metadata.sequence").Raw)
			if tc.expectedText == "" {
				require.JSONEq(t, gjson.Get(body, "input").Raw, wire.Get("input").Raw)
				return
			}
			require.Len(t, wire.Get("input").Array(), 1)
			require.Equal(t, "message", wire.Get("input.0.type").String())
			require.Equal(t, "user", wire.Get("input.0.role").String())
			require.Equal(t, tc.expectedText, wire.Get("input.0.content.0.text").String())
		})
	}
}

func TestV06AC112BootstrapNormalizationPreservesNumericAndAmbiguousInput(t *testing.T) {
	const ordinary = `{"type":"function_call_output","call_id":"call_value","output":"ordinary result"}`
	for _, tc := range []struct {
		name string
		body []byte
		fn   func([]byte) ([]byte, bool)
		// V07-T52 allows delegation to coexist with paired historical call
		// anchors; automation keeps the bootstrap-only boundary.
		allowPairedOutput bool
	}{
		{name: "automation", body: codexAutomationBootstrapBody(t, codexAutomationBootstrap("test-fixture", "never", "Summarize these notes."), ""), fn: normalizeCodexAutomationBootstrap},
		{name: "delegation", body: []byte(`{"model":"gpt-5","input":[{"type":"function_call_output","namespace":"codex_app","name":"create_thread","output":` + mustJSON(t, delegationEnvelope) + `}]}`), fn: normalizeCodexDelegationBootstrap, allowPairedOutput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valid := []byte(`{"metadata":{"total":9007199254740993,"rate":1.25e-2},` + string(tc.body[1:]))
			got, changed := tc.fn(valid)
			require.True(t, changed)
			require.Equal(t, "9007199254740993", gjson.GetBytes(got, "metadata.total").Raw)
			require.Equal(t, "1.25e-2", gjson.GetBytes(got, "metadata.rate").Raw)
			require.Equal(t, "user", gjson.GetBytes(got, "input.0.role").String())
			ambiguous := []string{
				strings.Replace(string(valid), "1.25e-2", "1.25e-", 1),
				`{"input":[` + ordinary + `]}`,
			}
			if !tc.allowPairedOutput {
				ambiguous = append(ambiguous, strings.Replace(string(valid), `"input":[`, `"input":[`+ordinary+`,`, 1))
			}
			for _, ambiguous := range ambiguous {
				got, changed := tc.fn([]byte(ambiguous))
				require.False(t, changed)
				require.Equal(t, ambiguous, string(got))
			}
		})
	}
}
