//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIPassthroughImageIntentMatchesSeparateChecks(t *testing.T) {
	t.Skip("V07-T04/05/06")
	for _, tt := range []struct{ model, body string }{
		{"gpt-image-2", `invalid`},
		{"gpt-5", `{"model":"gpt-image-2"}`},
		{"gpt-5", `{"tools":[{"type":"image_generation"}]}`},
		{"gpt-5", `{"tools":[{"type":"namespace","name":"image_gen"},{"type":"image_generation","model":"gpt-image-2"}]}`},
		{"gpt-5", `{"tool_choice":{"tool":{"type":"namespace","name":"image_gen"}}}`},
		{"gpt-5", `{"input":[{"type":"additional_tools","tools":[{"type":"image_generation"}]}]}`},
		{"gpt-5", `{"model":"gpt-5","model":"gpt-image-2","tools":[],"tools":[{"type":"image_generation"}]}`},
		{"gpt-5", `{"tool_choice":"image_generation",`},
		{"gpt-5", `{"input":[{"content":"` + strings.Repeat("a", 2<<20) + `"}],"tools":[{"type":"image_generation","model":"gpt-image-2"}]}`},
	} {
		body := []byte(tt.body)
		permission := IsImageGenerationPermissionIntent(openAIResponsesEndpoint, tt.model, body)
		billing := IsImageGenerationIntent(openAIResponsesEndpoint, tt.model, body)
		for _, checkPermission := range []bool{false, true} {
			gotPermission, gotBilling := openAIPassthroughImageIntent(tt.model, body, checkPermission)
			require.Equal(t, permission && checkPermission, gotPermission)
			require.Equal(t, billing, gotBilling)
		}
	}
}

func TestOpenAIPassthroughImageIntentPreservesGateAndBilling(t *testing.T) {
	t.Skip("V07-T04/05/06")
	body := []byte(`{"model":"gpt-5.4","stream":false,"tools":[{"type":"image_generation","model":"gpt-image-2","size":"2048x1152"}],"input":"draw"}`)
	newAccount := func() *Account {
		account := newOpenAIImageGenerationControlTestAccount()
		account.Extra = map[string]any{"openai_passthrough": true}
		return account
	}
	t.Run("disabled group rejects explicit image before egress", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, rec := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
		result, err := svc.Forward(context.Background(), c, newAccount(), body)
		require.Error(t, err)
		require.Nil(t, result)
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Equal(t, "permission_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
		require.Nil(t, upstream.lastReq)
	})
	t.Run("disabled group strips passive declaration without image billing", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":2}}`)),
		}}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, _ := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
		result, err := svc.Forward(context.Background(), c, newAccount(), []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}],"input":"hello"}`))
		require.NoError(t, err)
		require.NotNil(t, result)
		require.NotNil(t, upstream.lastReq)
		require.False(t, gjson.GetBytes(upstream.lastBody, "tools.0").Exists())
		require.Zero(t, result.ImageCount)
		require.Empty(t, result.ImageInputSize)
	})
	t.Run("allowed group preserves billing fields and the wire body", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"output":[{"id":"ig_1","type":"image_generation_call","result":"final-image","size":"2048x1152"}],"usage":{"input_tokens":1,"output_tokens":2}}`)),
		}}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
		result, err := svc.Forward(context.Background(), c, newAccount(), body)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, body, upstream.lastBody)
		require.Equal(t, 1, result.ImageCount)
		require.Equal(t, "gpt-image-2", result.BillingModel)
		require.Equal(t, "2K", result.ImageSize)
		require.Equal(t, "2048x1152", result.ImageInputSize)
	})
}

// TestOpenAIPassthroughImageIntentUsesFinalRewrite exercises decisions based
// on the same decoded object used to serialize the upstream request.
func TestOpenAIPassthroughImageIntentUsesFinalRewrite(t *testing.T) {
	t.Skip("V07-T04/05/06")
	for _, tc := range []struct {
		name   string
		fields string
		status int
	}{
		{name: "passive declaration is removed", fields: `"tool_choice":"auto"`, status: http.StatusOK},
		{name: "rewritten image choice is rejected", fields: `"tool_choice":"auto","tool_choice":{"type":"namespace","name":"image_gen"}`, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","stream":false,` + tc.fields +
				`,"input":"` + strings.Repeat("a", 2<<20) + `","tools":[{"type":"image_generation","size":"fixture-invalid-size"},{"type":"function","name":"keep"}]}`)
			permission, billing := openAIPassthroughImageIntent("gpt-5.4", body, true)
			require.False(t, permission)
			require.True(t, billing)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ac108_final_rewrite","output":[],"usage":{"input_tokens":1,"output_tokens":2}}`)),
			}}
			svc := newOpenAIImageGenerationControlTestService(upstream)
			c, rec := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
			account := newOpenAIImageGenerationControlTestAccount()
			account.Extra = map[string]any{"openai_passthrough": true}
			result, err := svc.Forward(t.Context(), c, account, body)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.status == http.StatusForbidden {
				require.Error(t, err)
				require.Nil(t, result)
				require.Nil(t, upstream.lastReq)
				require.Equal(t, "permission_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "gpt-5.4", gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, "auto", gjson.GetBytes(upstream.lastBody, "tool_choice").String())
			require.Equal(t, "keep", gjson.GetBytes(upstream.lastBody, "tools.0.name").String())
			require.EqualValues(t, 1, gjson.GetBytes(upstream.lastBody, "tools.#").Int())
			require.Equal(t, gjson.GetBytes(body, "input").String(), gjson.GetBytes(upstream.lastBody, "input").String())
			require.NotNil(t, result)
			require.Zero(t, result.ImageCount)
			require.Empty(t, result.ImageSize)
			require.Empty(t, result.ImageInputSize)
			require.Equal(t, 1, result.Usage.InputTokens)
			require.Equal(t, 2, result.Usage.OutputTokens)
		})
	}
}

// TestOpenAIPassthroughImageIntentUsesFinalDecodedModel pins the second phase
// of the rewrite path: the raw wire scan keeps the first duplicate "model",
// while the decoded map used to serialize the outgoing body keeps the last one.
// A disabled image group must decide on the final body, not the pre-rewrite one.
func TestOpenAIPassthroughImageIntentUsesFinalDecodedModel(t *testing.T) {
	t.Skip("V07-T04/05/06")
	body := []byte(`{"model":"gpt-5.4","stream":false,"model":"gpt-image-2","input":"` +
		strings.Repeat("a", 2<<20) + `","tools":[{"type":"image_generation"},{"type":"function","name":"keep"}]}`)

	permission, billing := openAIPassthroughImageIntent("gpt-5.4", body, true)
	require.False(t, permission)
	require.True(t, billing)

	strippedBody, stripped, err := stripOpenAIImageGenerationToolDeclarationsWithMap(body)
	require.NoError(t, err)
	require.NotNil(t, stripped)
	require.Equal(t, "gpt-image-2", gjson.GetBytes(strippedBody, "model").String())
	require.EqualValues(t, 1, gjson.GetBytes(strippedBody, "tools.#").Int())
	require.True(t, openAIImageIntentAfterStrip("gpt-5.4", stripped))

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ac108_decoded_model","output":[],"usage":{"input_tokens":1,"output_tokens":2}}`)),
	}}
	svc := newOpenAIImageGenerationControlTestService(upstream)
	c, rec := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
	account := newOpenAIImageGenerationControlTestAccount()
	account.Extra = map[string]any{"openai_passthrough": true}
	result, err := svc.Forward(t.Context(), c, account, body)

	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Equal(t, "permission_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
	require.Nil(t, upstream.lastReq)
}

// TestOpenAIPassthroughStripUniqueKeyClassification pins the post-strip billing
// classification for bodies with unique keys.
func TestOpenAIPassthroughStripUniqueKeyClassification(t *testing.T) {
	t.Skip("V07-T04/05/06")
	for _, tt := range []struct{ name, body string }{
		{"top-level image tool", `{"tools":[{"type":"image_generation"}],"input":"hello"}`},
		{"image namespace with function tool", `{"tools":[{"type":"namespace","name":"image_gen"},{"type":"function","name":"f"}]}`},
		{"additional_tools image only", `{"input":[{"type":"additional_tools","tools":[{"type":"image_generation"}]}]}`},
		{"additional_tools mixed with top-level image", `{"input":[{"type":"additional_tools","tools":[{"type":"image_generation"},{"type":"function","name":"f"}]}],"tools":[{"type":"image_generation"}]}`},
		{"non-image tool_choice with passive tool", `{"tool_choice":"auto","tools":[{"type":"image_generation"}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			permission, billing := openAIPassthroughImageIntent("gpt-5", body, true)
			require.False(t, permission)
			require.True(t, billing)

			stripped, removed, err := stripOpenAIImageGenerationToolDeclarationsFromBody(body)
			require.NoError(t, err)
			require.True(t, removed)

			postStripPermission, postStripBilling := openAIPassthroughImageIntent("gpt-5", stripped, true)
			require.False(t, postStripPermission)
			require.False(t, postStripBilling)
		})
	}
}

func BenchmarkOpenAIPassthroughImageIntent(b *testing.B) {
	body := []byte(`{"input":[{"content":"` + strings.Repeat("a", 2<<20) + `"}],"model":"gpt-5","tools":[{"type":"image_generation"}]}`)
	b.Run("separate", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if IsImageGenerationPermissionIntent(openAIResponsesEndpoint, "gpt-5", body) || !IsImageGenerationIntent(openAIResponsesEndpoint, "gpt-5", body) {
				b.Fatal("unexpected intent")
			}
		}
	})
	b.Run("shared", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if permission, billing := openAIPassthroughImageIntent("gpt-5", body, true); permission || !billing {
				b.Fatal("unexpected intent")
			}
		}
	})
}
