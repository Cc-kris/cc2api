//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC152 evidence: ParseGatewayRequest strips the repeated "[1m]" suffix only for
// Anthropic. For Grok and OpenAI the literal suffix reaches account model
// mapping, so an exact or wildcard mapping written against the suffixed name
// matches, and an unmapped suffixed name is sent upstream unchanged. These cases
// run the real OpenAIGatewayService.Forward against the in-process recorder; no
// socket is opened and the base URLs are synthetic .invalid hosts.
func TestAC152LongContextSuffixVisibleToNonAnthropicForwardMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const requested = "claude-sonnet-4-6[1m]"
	const okResponse = `{"id":"resp_ac152","object":"response","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`

	for _, tc := range []struct {
		name        string
		platform    string
		accountType string
		baseURL     string
		mapping     map[string]any
		wantWire    string
	}{
		{name: "grok_exact_suffixed_mapping", platform: PlatformGrok, accountType: AccountTypeAPIKey,
			baseURL: "https://grok.fixture.invalid/v1", mapping: map[string]any{requested: "grok-4.5"}, wantWire: "grok-4.5"},
		{name: "grok_wildcard_mapping_matches_suffix", platform: PlatformGrok, accountType: AccountTypeAPIKey,
			baseURL: "https://grok.fixture.invalid/v1", mapping: map[string]any{"claude-*": "grok-4.5"}, wantWire: "grok-4.5"},
		{name: "grok_base_name_mapping_does_not_match_suffix", platform: PlatformGrok, accountType: AccountTypeAPIKey,
			baseURL: "https://grok.fixture.invalid/v1", mapping: map[string]any{"claude-sonnet-4-6": "grok-4.5"}, wantWire: requested},
		{name: "grok_unmapped_keeps_suffix", platform: PlatformGrok, accountType: AccountTypeAPIKey,
			baseURL: "https://grok.fixture.invalid/v1", wantWire: requested},
		{name: "openai_exact_suffixed_mapping", platform: PlatformOpenAI, accountType: AccountTypeAPIKey,
			baseURL: "https://openai.fixture.invalid/v1", mapping: map[string]any{requested: "gpt-5"}, wantWire: "gpt-5"},
		{name: "openai_base_name_mapping_does_not_match_suffix", platform: PlatformOpenAI, accountType: AccountTypeAPIKey,
			baseURL: "https://openai.fixture.invalid/v1", mapping: map[string]any{"claude-sonnet-4-6": "gpt-5"}, wantWire: requested},
		{name: "openai_unmapped_keeps_suffix", platform: PlatformOpenAI, accountType: AccountTypeAPIKey,
			baseURL: "https://openai.fixture.invalid/v1", wantWire: requested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID: 152, Name: "ac152-fixture", Type: tc.accountType, Platform: tc.platform,
				Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-not-a-real-key", "base_url": tc.baseURL},
			}
			if tc.mapping != nil {
				account.Credentials["model_mapping"] = tc.mapping
			}
			account.PrepareSharedSnapshot()

			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(okResponse)),
			}}
			repo := &mockAccountRepoForPlatform{
				accounts:     []Account{*account},
				accountsByID: map[int64]*Account{account.ID: account},
			}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.UpstreamHosts = []string{"grok.fixture.invalid", "openai.fixture.invalid"}
			gateway := &OpenAIGatewayService{cfg: cfg, accountRepo: repo, httpUpstream: upstream}

			body := []byte(`{"model":"` + requested + `","input":"fixture","stream":false}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))

			result, err := gateway.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.bodies, 1, "exactly one upstream dispatch")
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, tc.wantWire, gjson.GetBytes(upstream.lastBody, "model").String())
		})
	}
}
