package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise both text forwarding paths up to the injected downstream transport.
// The recorder has no network fallback and the OAuth fixture never refreshes.
func TestGrokTextForwardScopesAutomaticCLIIdentityToExactHost(t *testing.T) {
	const (
		model        = "grok-4.5"
		accessToken  = "fixture-text-scope-access"
		clientUA     = "fixture-chat-client/3.0"
		customUA     = "fixture-relay-client/2.0"
		responseBody = `{"id":"resp_scope","object":"response","model":"grok-4.5","status":"completed","output":[{"id":"msg_scope","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`
		rawChatBody  = `{"id":"chatcmpl_scope","object":"chat.completion","model":"grok-4.5","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`
		responsesIn  = `{"model":"grok-4.5","input":"fixture"}`
		chatIn       = `{"model":"grok-4.5","messages":[{"role":"user","content":"fixture"}]}`
	)
	t.Setenv(xai.CLIVersionEnv, "")
	for _, endpoint := range []struct{ path, input, output string }{
		{"responses", responsesIn, responseBody},
		{"chat/completions", chatIn, rawChatBody},
	} {
		t.Run(strings.ReplaceAll(endpoint.path, "/", "_"), func(t *testing.T) {
			for _, tc := range []struct {
				name, baseURL string
				cli, override bool
			}{
				{name: "exact_cli", baseURL: xai.DefaultCLIBaseURL, cli: true},
				{name: "official_api", baseURL: xai.DefaultBaseURL},
				{name: "lookalike", baseURL: "https://" + xai.CLIProxyHost + ".fixture.invalid/v1"},
				{name: "custom_relay_override", baseURL: "https://relay.fixture.invalid/compat/v1", override: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					account := &Account{
						ID: 6415, Platform: PlatformGrok, Type: AccountTypeOAuth,
						Status: StatusActive, Schedulable: true, Concurrency: 1,
						Credentials: map[string]any{
							"base_url": tc.baseURL, "access_token": accessToken,
							"refresh_token": "fixture-text-scope-refresh",
							"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
						},
					}
					if tc.override {
						account.Credentials[credKeyHeaderOverrideEnabled] = true
						account.Credentials[credKeyHeaderOverrides] = map[string]any{"User-Agent": customUA, "X-Fixture-Relay": "allowed"}
					}
					upstream := &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(endpoint.output)),
					}}
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(nil, nil)}
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/"+endpoint.path, strings.NewReader(endpoint.input))
					c.Request.Header.Set("User-Agent", clientUA)
					var result *OpenAIForwardResult
					var err error
					wantUA := ""
					if endpoint.path == "responses" {
						result, err = svc.forwardGrokResponses(t.Context(), c, account, []byte(endpoint.input), model, false, time.Now())
					} else {
						result, err = svc.forwardAsRawChatCompletions(t.Context(), c, account, []byte(endpoint.input), "")
						wantUA = clientUA
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, http.StatusOK, recorder.Code)
					require.Equal(t, 2, result.Usage.InputTokens)
					require.Equal(t, 1, result.Usage.OutputTokens)
					require.Len(t, upstream.requests, 1)
					req := upstream.requests[0]
					require.Equal(t, tc.baseURL+"/"+endpoint.path, req.URL.String())
					require.Equal(t, http.MethodPost, req.Method)
					require.Equal(t, HTTPUpstreamProfileGrok, HTTPUpstreamProfileFromContext(req.Context()))
					require.Equal(t, "Bearer "+accessToken, req.Header.Get("Authorization"))
					require.Equal(t, model, gjson.GetBytes(upstream.lastBody, "model").String())
					for _, h := range []struct{ name, cliValue string }{
						{"X-Grok-Client-Version", xai.CLIClientVersion},
						{"X-Grok-Client-Identifier", xai.CLIClientIdentifier},
						{"X-Grok-Client-Mode", xai.CLIClientMode},
					} {
						if tc.cli {
							assert.Equal(t, []string{h.cliValue}, req.Header.Values(h.name), h.name)
						} else {
							assert.Empty(t, req.Header.Values(h.name), h.name)
						}
					}
					if tc.cli {
						wantUA = xai.CLIUserAgent(xai.CLIClientVersion)
					} else {
						assert.Empty(t, req.Header.Values("X-XAI-Token-Auth"))
					}
					if tc.override {
						wantUA = customUA
						// Account overrides can use noncanonical wire casing.
						var relayValues []string
						for key, values := range req.Header {
							if strings.EqualFold(key, "X-Fixture-Relay") {
								relayValues = append(relayValues, values...)
							}
						}
						assert.Equal(t, []string{"allowed"}, relayValues)
					}
					assert.Equal(t, wantUA, req.UserAgent())
				})
			}
		})
	}
}
