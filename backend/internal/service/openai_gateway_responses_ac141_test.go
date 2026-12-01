package service

import (
	"bytes"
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

func TestOpenAIForwardResponses_AC141ReasoningEffort(t *testing.T) {
	const (
		noneFields    = `"reasoning":{"effort":"none","summary":"auto"},"reasoning_effort":" NoNe "`
		nonNoneFields = `"reasoning":{"effort":"high","summary":"auto"},"reasoning_effort":"low"`
		customBase    = "https://192.0.2.1"
	)
	for _, tc := range []struct {
		name        string
		accountType string
		baseURL     string
		passthrough bool
		fields      string
		wantNested  string
		wantFlat    string
	}{
		{"automatic passthrough preserves none verbatim", AccountTypeAPIKey, customBase, true, noneFields, "none", " NoNe "},
		{"automatic passthrough preserves other efforts", AccountTypeAPIKey, customBase, true, nonNoneFields, "high", "low"},
		{"custom non-passthrough strips only none", AccountTypeAPIKey, customBase, false, noneFields, "", ""},
		{"custom non-passthrough preserves other efforts", AccountTypeAPIKey, customBase, false, nonNoneFields, "high", "low"},
		{"official API key preserves none", AccountTypeAPIKey, "", false, noneFields, "none", " NoNe "},
		{"OAuth preserves none", AccountTypeOAuth, "", false, noneFields, "none", " NoNe "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{ "model": "gpt-5.4", "input": "hi", "instructions": "fixture", "presence_penalty": 1.5, ` + tc.fields + ` }`)
			account := &Account{
				ID: 1, Platform: PlatformOpenAI, Type: tc.accountType, Concurrency: 1,
				Extra: map[string]any{"openai_passthrough": tc.passthrough},
				Credentials: map[string]any{
					"api_key": "fixture-api-key", "access_token": "fixture-oauth-token",
				},
			}
			if tc.baseURL != "" {
				account.Credentials["base_url"] = tc.baseURL
			}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"resp_fixture","object":"response","status":"completed","model":"gpt-5.4","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
			}}
			// No token provider, real transport, or DNS-based URL validation.
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			result, err := svc.Forward(c.Request.Context(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, upstream.requests, 1)
			require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/responses"), "outbound path: %s", upstream.lastReq.URL.Path)
			if tc.passthrough {
				require.Equal(t, body, upstream.lastBody, "automatic passthrough must preserve the whole wire body")
			}

			out := gjson.ParseBytes(upstream.lastBody)
			for _, field := range []struct{ path, want string }{
				{"reasoning.effort", tc.wantNested},
				{"reasoning_effort", tc.wantFlat},
			} {
				got := out.Get(field.path)
				if field.want == "" {
					require.False(t, got.Exists(), "custom non-passthrough must omit %s, got %s", field.path, got.Raw)
				} else {
					require.Equal(t, field.want, got.String(), field.path)
				}
			}
			require.Equal(t, "auto", out.Get("reasoning.summary").String())
			if tc.accountType == AccountTypeAPIKey {
				require.Equal(t, 1.5, out.Get("presence_penalty").Float())
			}
		})
	}
}
