package service

import (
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

// Drives OAuth passthrough Forward with each client input form and asserts the
// body that reaches the upstream port. Only the upstream HTTP port is synthetic.
func TestOpenAIGatewayService_OAuthPassthroughInputForms(t *testing.T) {
	const completedSSE = `data: {"type":"response.completed","response":{"id":"resp_forms","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\ndata: [DONE]\n\n"

	cases := []struct {
		name      string
		input     string
		wantCount int
		wantType  string
		wantRole  string
		wantText  string
		// unchangedRaw is set when the array form must pass through byte-for-byte.
		unchangedRaw string
	}{
		{
			name:      "string wrapped as one user message",
			input:     `"hello world"`,
			wantCount: 1,
			wantType:  "message",
			wantRole:  "user",
			wantText:  "hello world",
		},
		{
			name:      "object wrapped as one element",
			input:     `{"type":"message","role":"user","content":"hi"}`,
			wantCount: 1,
			wantType:  "message",
			wantRole:  "user",
			wantText:  "hi",
		},
		{
			name:         "array unchanged",
			input:        `[{"type":"message","role":"user","content":"hi"}]`,
			wantCount:    1,
			wantType:     "message",
			wantRole:     "user",
			wantText:     "hi",
			unchangedRaw: `[{"type":"message","role":"user","content":"hi"}]`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(""))
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")

			body := []byte(`{"model":"gpt-5.2","stream":true,"store":true,"instructions":"local-test-instructions","input":` + tc.input + `}`)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid_forms"}},
				Body:       io.NopCloser(strings.NewReader(completedSSE)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 124, Name: "acc", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
				Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"},
				Extra:       map[string]any{"openai_passthrough": true},
				Status:      StatusActive, Schedulable: true, RateMultiplier: f64p(1),
			}

			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, upstream.requests, 1, "exactly one upstream request")
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, http.MethodPost, upstream.lastReq.Method)
			require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/responses"), "route: %s", upstream.lastReq.URL.Path)

			out := upstream.lastBody
			input := gjson.GetBytes(out, "input")
			require.True(t, input.IsArray(), "input must be an array upstream")
			require.Equal(t, tc.wantCount, len(input.Array()))
			require.Equal(t, tc.wantType, input.Array()[0].Get("type").String())
			require.Equal(t, tc.wantRole, input.Array()[0].Get("role").String())
			require.Equal(t, tc.wantText, input.Array()[0].Get("content").String())
			require.True(t, gjson.GetBytes(out, "stream").Bool())
			require.False(t, gjson.GetBytes(out, "store").Bool())
			if tc.unchangedRaw != "" {
				require.Equal(t, tc.unchangedRaw, input.Raw)
			}
		})
	}
}
