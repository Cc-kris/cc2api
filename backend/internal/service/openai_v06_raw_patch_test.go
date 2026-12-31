package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIV06DeferredTextInput(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       string
	}{
		{"text", ` { "input": "a\nb", "metadata": {"count":9007199254740993}, "model":"one", "model":"two" } `, `"a\nb"`},
		{"messages", `{"input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]}`, `[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]`},
		{"image", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,"}]}]}`, ""},
		{"call", `{"input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`, ""},
		{"continuation", `{"input":"hello","previous_response_id":"resp_old"}`, ""},
		{"duplicate input", `{"input":"hello","input":"again"}`, ""},
		{"duplicate type", `{"input":[{"role":"user","content":[{"type":"input_text","type":"input_text","text":"hello"}]}]}`, ""},
		{"trailing value", `{"input":"hello"} {}`, ""},
		{"missing comma", `{"input":"hello" "model":"two"}`, ""},
		{"oversized metadata", `{"input":"hello","instructions":"` + strings.Repeat("x", 16<<10) + `"}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			view := openAIRequestView{body: []byte(tt.body)}
			fields, deferred := view.decodeWithDeferredTextInput()
			if tt.want == "" {
				require.Nil(t, fields)
				require.Nil(t, deferred)
				return
			}
			require.Equal(t, tt.want, string(deferred))
			require.Contains(t, fields, "input")
			require.Nil(t, fields["input"])
			if tt.name == "text" {
				require.Equal(t, "one", newOpenAIRequestView(view.body).Model)
				require.Equal(t, "two", fields["model"])
				require.Equal(t, json.Number("9007199254740993"), fields["metadata"].(map[string]any)["count"])
			}
		})
	}
}

func TestOpenAIV06RequestPatchDeclinesAmbiguousEdits(t *testing.T) {
	for _, tt := range []struct{ body, path string }{
		{`{"reasoning":{"effort":"low","effort":"minimal"}}`, "reasoning.effort"},
		{`{"reasoning":{"effort":"low"},"reasoning":{"effort":"minimal"}}`, "reasoning.effort"},
		{`{"reasoning":{"` + string(byte(92)) + `u0065ffort":"minimal"}}`, "reasoning.effort"}, // JSON escape for the e in effort.
		{`{"reasoning":[]}`, "reasoning.effort"},
	} {
		view := openAIRequestView{body: []byte(tt.body)}
		view.MarkPatchSet(tt.path, "none")
		_, err := view.ApplyPatches(context.Background())
		require.Error(t, err, tt.body)
	}
	for _, path := range []string{"", ".model", "reasoning.", "reasoning..effort", `reasoning\.effort`, "input.0.text"} {
		view := openAIRequestView{body: []byte(`{"model":"text"}`)}
		view.MarkPatchDelete(path)
		require.False(t, view.HasPatches(), path)
	}
}

func TestOpenAIV06ForwardRawPatchParity(t *testing.T) {
	const number = `"n":9007199254740993`
	for _, tt := range []struct {
		name, body, forwarded string
		cache                 bool
	}{
		{"no-op", `{ "model":"test-text", "input":"hello", "metadata":{` + number + `}}`, `{ "model":"test-text", "input":"hello", "metadata":{` + number + `}}`, false},
		{"unsupported verbosity", `{"model":"gpt-5.1","input":"hello","text":{"verbosity":"high","format":{"type":"text"}},"metadata":{` + number + `}}`, `{"model":"gpt-5.1","input":"hello","text":{"format":{"type":"text"}},"metadata":{` + number + `}}`, false},
		{"supported verbosity", `{"model":"gpt-5.4","input":"hello","text":{"verbosity":"high"}}`, `{"model":"gpt-5.4","input":"hello","text":{"verbosity":"high"}}`, false},
		{"set and delete", `{"model":"test-text","input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}],"reasoning":{"effort":"minimal"},"metadata":{` + number + `},"safety_identifier":"example"}`, `{"model":"test-text","input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}],"reasoning":{"effort":"none"},"metadata":{` + number + `}}`, false},
		{"decoded fallback", `{"model":"test-text","input":"hello","metadata":{` + number + `},"reasoning":{"effort":"low","effort":"minimal"}}`, `{"input":"hello","metadata":{` + number + `},"model":"test-text","reasoning":{"effort":"none"}}`, true},
		{"complex input fallback", `{"model":"test-text","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,"},{"type":"input_text","text":"hello"}]}],"metadata":{` + number + `}}`, `{"input":[{"content":[{"text":"hello","type":"input_text"}],"role":"user"}],"metadata":{` + number + `},"model":"test-text"}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newOpenAIV06RawPatchTestContext()
			upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"resp_local","model":"test-text","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openAIV06InspectUpstream{
				httpUpstreamSequenceRecorder: upstream,
				inspect: func() {
					_, cached := c.Get(OpenAIParsedRequestBodyKey)
					require.Equal(t, tt.cache, cached)
				},
			}}
			_, err := svc.Forward(c.Request.Context(), c, newOpenAIV06RawPatchAccount(), []byte(tt.body))
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 1)
			require.Equal(t, tt.forwarded, string(upstream.bodies[0]))
		})
	}
}

func TestOpenAIV06ForwardRawPatchMappedImageGate(t *testing.T) {
	c, rec := newOpenAIV06RawPatchTestContext()
	c.Set("api_key", &APIKey{Group: &Group{AllowImageGeneration: false}})
	upstream := &httpUpstreamSequenceRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := newOpenAIV06RawPatchAccount()
	account.Credentials["model_mapping"] = map[string]any{"test-text": "gpt-image-2"}
	_, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"test-text","input":"a sketch"}`))
	require.ErrorContains(t, err, "image generation disabled for group")
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), ImageGenerationPermissionMessage())
	require.Zero(t, upstream.callCount)
}

func TestOpenAIV06ForwardRawPatchRejectedFieldRetry(t *testing.T) {
	c, _ := newOpenAIV06RawPatchTestContext()
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		newOpenAIV06RawPatchTestResponse(http.StatusBadRequest, `{"error":{"code":"unknown_parameter","param":"max_output_tokens","message":"Unknown parameter: max_output_tokens"}}`),
		newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"resp_local","model":"test-text","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openAIV06InspectUpstream{
		httpUpstreamSequenceRecorder: upstream,
		inspect: func() {
			cached, ok := c.Get(OpenAIParsedRequestBodyKey)
			if upstream.callCount == 0 {
				require.False(t, ok)
				return
			}
			require.True(t, ok)
			fields := cached.(map[string]any)
			require.NotContains(t, fields, "max_output_tokens")
			require.Equal(t, "hello", fields["input"])
			require.Equal(t, json.Number("9007199254740993"), fields["metadata"].(map[string]any)["n"])
		},
	}}
	_, err := svc.Forward(c.Request.Context(), c, newOpenAIV06RawPatchAccount(), []byte(`{"model":"test-text","input":"hello","max_output_tokens":10,"metadata":{"n":9007199254740993}}`))
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, `{"model":"test-text","input":"hello","metadata":{"n":9007199254740993}}`, string(upstream.bodies[1]))
}

func TestOpenAIV06ForwardRawPatchStreaming(t *testing.T) {
	c, rec := newOpenAIV06RawPatchTestContext()
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n" +
				"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_local\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n" +
				"data: [DONE]\n\n",
		)),
	}}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openAIV06InspectUpstream{
		httpUpstreamSequenceRecorder: upstream,
		inspect: func() {
			_, cached := c.Get(OpenAIParsedRequestBodyKey)
			require.False(t, cached)
		},
	}}
	body := []byte(`{"model":"test-text","input":"hello","stream":true}`)
	result, err := svc.Forward(c.Request.Context(), c, newOpenAIV06RawPatchAccount(), body)
	require.NoError(t, err)
	require.True(t, result.Stream)
	require.Equal(t, 2, result.Usage.InputTokens)
	require.Equal(t, [][]byte{body}, upstream.bodies)
	require.Contains(t, rec.Body.String(), "response.completed")
}

type openAIV06InspectUpstream struct {
	*httpUpstreamSequenceRecorder
	inspect func()
}

func (u openAIV06InspectUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	u.inspect()
	return u.httpUpstreamSequenceRecorder.Do(req, proxy, id, concurrency)
}

func (u openAIV06InspectUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func newOpenAIV06RawPatchTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	return c, rec
}

func newOpenAIV06RawPatchAccount() *Account {
	return &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
}

func newOpenAIV06RawPatchTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}
