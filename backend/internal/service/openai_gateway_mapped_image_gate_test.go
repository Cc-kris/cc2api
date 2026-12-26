package service

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC147: a group that disables image generation must reject a request whose
// model only becomes an image model after account/channel mapping. The gate is
// re-evaluated with the mapped and final upstream model names before any
// upstream call or usage accounting.
func TestOpenAIMappedImageGate_DeniesAccountMappedImageAlias(t *testing.T) {
	for _, mappedModel := range []string{"gpt-image-2", "GPT-Image-1", " gpt-image-1-mini ", "grok-imagine"} {
		t.Run(strings.TrimSpace(mappedModel), func(t *testing.T) {
			c, rec := newOpenAIV06RawPatchTestContext()
			c.Set("api_key", &APIKey{Group: &Group{AllowImageGeneration: false}})
			upstream := &httpUpstreamSequenceRecorder{}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := newOpenAIV06RawPatchAccount()
			account.Credentials["model_mapping"] = map[string]any{"draw-alias": mappedModel}

			result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"draw-alias","input":"a sketch"}`))
			require.ErrorContains(t, err, "image generation disabled for group")
			require.Nil(t, result)
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Contains(t, rec.Body.String(), ImageGenerationPermissionMessage())
			require.Zero(t, upstream.callCount, "no upstream call before mapped image gate")
		})
	}
}

// AC147: channel mapping is materialised in the request body by the handler
// before Forward. The service must treat that body model as authoritative.
func TestOpenAIMappedImageGate_DeniesChannelMappedImageModel(t *testing.T) {
	c, rec := newOpenAIV06RawPatchTestContext()
	c.Set("api_key", &APIKey{Group: &Group{AllowImageGeneration: false}})
	upstream := &httpUpstreamSequenceRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	result, err := svc.Forward(c.Request.Context(), c, newOpenAIV06RawPatchAccount(), []byte(`{"model":"gpt-image-2","input":"a sketch"}`))
	require.ErrorContains(t, err, "image generation disabled for group")
	require.Nil(t, result)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Zero(t, upstream.callCount)
}

// AC147 control: a mapped non-image alias stays allowed even when the group
// disables image generation, so the gate must not reject ordinary traffic.
func TestOpenAIMappedImageGate_AllowsMappedTextAlias(t *testing.T) {
	c, _ := newOpenAIV06RawPatchTestContext()
	c.Set("api_key", &APIKey{Group: &Group{AllowImageGeneration: false}})
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"resp_local","model":"gpt-5","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := newOpenAIV06RawPatchAccount()
	account.Credentials["model_mapping"] = map[string]any{"draw-alias": "gpt-5"}

	result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"draw-alias","input":"hello"}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, upstream.callCount)
}

// AC147 control: an image alias is forwarded normally when the group allows
// image generation; the mapped gate only applies to disabled groups.
func TestOpenAIMappedImageGate_AllowsMappedImageWhenGroupEnabled(t *testing.T) {
	c, _ := newOpenAIV06RawPatchTestContext()
	c.Set("api_key", &APIKey{Group: &Group{AllowImageGeneration: true}})
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"resp_local","model":"gpt-5","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := newOpenAIV06RawPatchAccount()
	account.Credentials["model_mapping"] = map[string]any{"draw-alias": "gpt-image-2"}

	result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"draw-alias","input":"a sketch"}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, upstream.callCount)
}

func TestOpenAIMappedImageGate_MappedImageAliasFallsBackToDefaultResponsesMainModel(t *testing.T) {
	c, _ := newOpenAIV06RawPatchTestContext()
	c.Set("api_key", &APIKey{Group: &Group{AllowImageGeneration: true}})
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"resp_local","model":"gpt-5.6-luna","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := newOpenAIV06RawPatchAccount()
	account.Credentials["model_mapping"] = map[string]any{"draw-alias": "gpt-image-2"}

	result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"draw-alias","input":"a sketch"}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, upstream.callCount)
	require.Len(t, upstream.bodies, 1)
	require.Equal(t, openAIImagesResponsesMainModel, gjson.GetBytes(upstream.bodies[0], "model").String())
	require.Equal(t, "gpt-image-2", gjson.GetBytes(upstream.bodies[0], `tools.#(type=="image_generation").model`).String())
	require.Equal(t, "image_generation", gjson.GetBytes(upstream.bodies[0], "tool_choice.type").String())
	require.Equal(t, openAIImagesResponsesMainModel, result.UpstreamModel)
}
