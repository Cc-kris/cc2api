package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIV06AC134ImageTransformsPreserveNumberSpellings(t *testing.T) {
	const numbers = `"integers":[9007199254740993],"decimal":0.123456789012345678901,"exponent":1e9999`
	for _, tt := range []struct {
		name, body, expected string
		transform            func([]byte) ([]byte, bool, error)
	}{
		{
			"remove empty attachment",
			`{"model":"test-text","input":[{"type":"input_image","image_url":"data:image/png;base64,"},{"type":"input_text","text":"keep"}],"metadata":{` + numbers + `}}`,
			`"text":"keep"`, sanitizeEmptyBase64InputImagesInOpenAIBody,
		},
		{
			"normalize image tool",
			`{"model":"test-text","tools":[{"type":"image_generation","format":"png"}],"metadata":{` + numbers + `}}`,
			`"output_format":"png"`, func(body []byte) ([]byte, bool, error) {
				return normalizeOpenAIResponsesImageGenerationToolsInBody(body, "gpt-image-2")
			},
		},
		{
			"normalize mapped image tool",
			`{"model":"test-text","input":"draw","metadata":{` + numbers + `}}`,
			`"tool_choice":{"type":"image_generation"}`, func(body []byte) ([]byte, bool, error) {
				return NormalizeOpenAIWSImageGenerationChannelMapping(body, "test-text", "gpt-image-2")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, changed, err := tt.transform([]byte(tt.body))
			require.NoError(t, err)
			require.True(t, changed)
			require.Contains(t, string(got), tt.expected)
			var payload struct{ Metadata map[string]json.RawMessage }
			require.NoError(t, json.Unmarshal(got, &payload))
			require.Equal(t, `[9007199254740993]`, string(payload.Metadata["integers"]))
			require.Equal(t, `0.123456789012345678901`, string(payload.Metadata["decimal"]))
			require.Equal(t, `1e9999`, string(payload.Metadata["exponent"]))
		})
	}
}

func TestOpenAIV06AC134EmptyAttachmentPrecheck(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		changed     bool
	}{
		{"populated attachment", `[{"content":[{"type":"input_image","image_url":"data:image/png;base64,YQ=="}]}]`, false},
		{"empty attachment", `[{"content":[{"type":"input_image","image_url":"data:image/png;base64,\n"}]}]`, true},
		{"ordinary text", `[{"content":[{"type":"input_text","text":"input_image data:image/png;base64,"}]}]`, false},
		{"escaped JSON spelling", `[{"type":"input_` + string(byte(92)) + `u0069mage","image_url":"data:image/png;base64,"}]`, true},
		{"escaped key spelling", `[{"` + string(byte(92)) + `u0074ype":"input_image","image_url":"data:image/png;base64,"}]`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{ "model":"test-text", "input":` + tt.input + ` }`)
			got, changed, err := sanitizeEmptyBase64InputImagesInOpenAIBody(body)
			require.NoError(t, err)
			require.Equal(t, tt.changed, changed)
			if tt.changed {
				require.Contains(t, string(got), `"input":[]`)
			} else {
				require.Equal(t, body, got)
			}
		})
	}
}

func TestOpenAIV06AC134LegacyImagePrecheckUsesLastMessage(t *testing.T) {
	image := map[string]any{"content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,YQ=="}}}}
	text := map[string]any{"content": "describe the prior conversation"}
	const spark = "gpt-5.3-codex-spark"
	require.NoError(t, validateCodexSparkInput(map[string]any{"messages": []any{image, text}}, spark))
	require.ErrorContains(t, validateCodexSparkInput(map[string]any{"messages": []any{text, image}}, spark), "does not support image input")
	require.ErrorContains(t, validateCodexSparkInput(map[string]any{"input": []any{image, text}}, spark), "does not support image input")
}

func BenchmarkOpenAIV06AC134ImageRawRead2MiB(b *testing.B) {
	body := []byte(`{"model":"test-text","input":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("YWFh", (2<<20)/4) + `"}],"tools":[{"type":"image_generation","model":"gpt-image-2","size":"1024x1024"}]}`)
	b.Run("NoOpAttachmentSanitizer", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			if _, changed, err := sanitizeEmptyBase64InputImagesInOpenAIBody(body); changed || err != nil {
				b.Fatalf("valid attachment changed=%v err=%v", changed, err)
			}
		}
	})
	b.Run("RawImageBilling", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for b.Loop() {
			if cfg, err := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, "test-text"); err != nil || cfg.Model != "gpt-image-2" || cfg.InputSize != "1024x1024" {
				b.Fatalf("unexpected billing config: %+v %v", cfg, err)
			}
		}
	})
}
