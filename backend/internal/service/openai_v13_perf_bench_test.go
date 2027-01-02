package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var (
	v13BenchBoolSink   bool
	v13BenchIntSink    int
	v13BenchStringSink string
)

func v13BenchmarkBodySizes() []struct {
	name  string
	bytes int
} {
	return []struct {
		name  string
		bytes int
	}{
		{name: "256KB", bytes: 256 << 10},
		{name: "2MB", bytes: 2 << 20},
	}
}

func v13BuildLargeOpenAIResponsesBody(targetBytes int) []byte {
	var builder strings.Builder
	builder.Grow(targetBytes + 1024)
	_, _ = builder.WriteString(`{"model":"gpt-5.4","stream":true,"prompt_cache_key":"session-benchmark","input":[`)
	for i := 0; builder.Len() < targetBytes; i++ {
		if i > 0 {
			_ = builder.WriteByte(',')
		}
		_, _ = builder.WriteString(`{"type":"message","role":"user","content":[{"type":"input_text","text":"`)
		_, _ = builder.WriteString(strings.Repeat("openai responses payload ", 48))
		_, _ = builder.WriteString(strconv.Itoa(i))
		_, _ = builder.WriteString(`"}]}`)
	}
	_, _ = builder.WriteString(`],"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}]}`)
	return []byte(builder.String())
}

func v13BuildLargeOpenAIResponsesImageToolBody(targetBytes int) []byte {
	var builder strings.Builder
	builder.Grow(targetBytes + 1024)
	_, _ = builder.WriteString(`{"model":"gpt-5.4","stream":false,"tools":[{"type":"image_generation","model":"gpt-image-2","size":"2048x1152"}],"input":[`)
	for i := 0; builder.Len() < targetBytes; i++ {
		if i > 0 {
			_ = builder.WriteByte(',')
		}
		_, _ = builder.WriteString(`{"type":"message","role":"user","content":[{"type":"input_text","text":"`)
		_, _ = builder.WriteString(strings.Repeat("openai image billing payload ", 48))
		_, _ = builder.WriteString(strconv.Itoa(i))
		_, _ = builder.WriteString(`"}]}`)
	}
	_, _ = builder.WriteString(`]}`)
	return []byte(builder.String())
}

func v13LargeNativeResponsesBody(imageBytes int) []byte {
	prefix := []byte(`{"model":"gpt-6-astra","store":false,"stream":true,"input":[{"type":"custom_tool_call_output","id":"fc_valid","call_id":"call_valid","output":[{"type":"input_image","image_url":"data:image/png;base64,`)
	suffix := []byte(`"}]}]}`)
	body := make([]byte, 0, len(prefix)+imageBytes+len(suffix))
	body = append(body, prefix...)
	body = append(body, bytes.Repeat([]byte{'A'}, imageBytes)...)
	return append(body, suffix...)
}

// ============================================================================
// V13-R06 (upstream 92edda2f6e): passthrough image intent single-scan reuse
// ============================================================================

func TestV13R06_APIKeyPassthrough_ImageIntentPreservesGateAndBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.4","stream":false,"tools":[{"type":"image_generation","model":"gpt-image-2","size":"2048x1152"}],"input":"draw"}`)

	t.Run("disabled group rejects before upstream", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, recorder := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
		account := newOpenAIImageGenerationControlTestAccount()
		account.Extra = map[string]any{"openai_passthrough": true}

		result, err := svc.Forward(context.Background(), c, account, body)

		require.Error(t, err)
		require.Nil(t, result)
		require.Equal(t, http.StatusForbidden, recorder.Code)
		require.Equal(t, "permission_error", gjson.GetBytes(recorder.Body.Bytes(), "error.type").String())
		require.Nil(t, upstream.lastReq)
	})

	t.Run("allowed group keeps image billing", func(t *testing.T) {
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"output":[{"id":"ig_1","type":"image_generation_call","result":"final-image","size":"2048x1152"}],"usage":{"input_tokens":1,"output_tokens":2}}`,
			)),
		}}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
		account := newOpenAIImageGenerationControlTestAccount()
		account.Extra = map[string]any{"openai_passthrough": true}

		result, err := svc.Forward(context.Background(), c, account, body)

		require.NoError(t, err)
		require.NotNil(t, result)
		require.NotNil(t, upstream.lastReq)
		require.Equal(t, body, upstream.lastBody)
		require.Equal(t, 1, result.ImageCount)
		require.Equal(t, "gpt-image-2", result.BillingModel)
		require.Equal(t, "2K", result.ImageSize)
		require.Equal(t, "2048x1152", result.ImageInputSize)
	})
}

func BenchmarkOpenAIPassthroughImageIntentReuse_LargeBody(b *testing.B) {
	body := v13BuildLargeOpenAIResponsesImageToolBody(8 << 20)

	b.Run("Once", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			permission, billing := openAIPassthroughImageIntent("gpt-5.4", body, true)
			v13BenchBoolSink = permission && billing
		}
	})

	b.Run("Twice", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			permission := IsImageGenerationPermissionIntent(openAIResponsesEndpoint, "gpt-5.4", body)
			billing := IsImageGenerationIntent(openAIResponsesEndpoint, "gpt-5.4", body)
			v13BenchBoolSink = permission && billing
		}
	})
}

// ============================================================================
// V13-R08 (upstream 8d5bc448b5): six-field request view oracle & benchmark
// ============================================================================

func TestV13R08_OpenAIRequestView_MatchesLegacyOracle(t *testing.T) {
	fixtures := []struct {
		name string
		body []byte
	}{
		{
			name: "fields_after_large_input",
			body: []byte(`{"model":"gpt-5","input":[{"content":"` + strings.Repeat("payload", 1024) + `"}],"stream":true,"prompt_cache_key":"session-1","previous_response_id":"resp-1","service_tier":"flex","reasoning":{"effort":"high"}}`),
		},
		{
			name: "first_duplicate_key_wins",
			body: []byte(`{"model":"gpt-5","model":"gpt-5.1","reasoning":{"effort":"low"},"reasoning":{"effort":"high"}}`),
		},
		{
			name: "lenient_prefix_extraction",
			body: []byte(`{"model":"gpt-5","stream":true,"input":[`),
		},
		{
			name: "escaped_keys_and_values",
			body: []byte(`{"mod\u0065l":"gpt-5.4","reasoning":{"effort":"medium"},"service_tier":"priority"}`),
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			fast := newOpenAIRequestView(tc.body)
			legacy := readLegacyOpenAIRequestView(tc.body)
			require.Equal(t, legacy.Model, fast.Model)
			require.Equal(t, legacy.Stream, fast.Stream)
			require.Equal(t, legacy.PromptCacheKey, fast.PromptCacheKey)
			require.Equal(t, legacy.PreviousResponseID, fast.PreviousResponseID)
			require.Equal(t, legacy.ServiceTier, fast.ServiceTier)
			require.Equal(t, legacy.ReasoningEffort, fast.ReasoningEffort)
		})
	}

	// Explicit field assertions matching upstream 8d5bc448b5.
	large := newOpenAIRequestView(fixtures[0].body)
	require.Equal(t, "gpt-5", large.Model)
	require.True(t, large.Stream)
	require.Equal(t, "session-1", large.PromptCacheKey)
	require.Equal(t, "resp-1", large.PreviousResponseID)
	require.Equal(t, "flex", large.ServiceTier)
	require.Equal(t, "high", large.ReasoningEffort)

	dup := newOpenAIRequestView(fixtures[1].body)
	require.Equal(t, "gpt-5", dup.Model)
	require.Equal(t, "low", dup.ReasoningEffort)

	prefix := newOpenAIRequestView(fixtures[2].body)
	require.Equal(t, "gpt-5", prefix.Model)
	require.True(t, prefix.Stream)
}

func BenchmarkOpenAIRequestView_V13LargeInput(b *testing.B) {
	body := []byte(`{"model":"gpt-5.4","input":[{"content":"` + strings.Repeat("payload", 64*1024) + `"}],"stream":true,"prompt_cache_key":"session-1","previous_response_id":"resp-1","service_tier":"flex","reasoning":{"effort":"high"}}`)

	b.Run("SingleScan", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			v := newOpenAIRequestView(body)
			v13BenchStringSink = v.Model + v.ReasoningEffort
		}
	})

	b.Run("LegacyOracle", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			v := readLegacyOpenAIRequestView(body)
			v13BenchStringSink = v.Model + v.ReasoningEffort
		}
	})
}

// ============================================================================
// V13-R23 (upstream 7e62731863): 2MiB byte-identical & replaceOpenAIRawInput
// ============================================================================

func TestV13R23_LargeNativeResponsesRemainsByteIdentical(t *testing.T) {
	body := v13LargeNativeResponsesBody(2 << 20)
	for _, tc := range []struct {
		name string
		fn   func([]byte) ([]byte, bool, error)
	}{
		{"legacy_ingress", normalizeOpenAIResponsesLegacyIngress},
		{"input_ids", sanitizeOpenAIResponsesInputItemIDs},
		{"api_key_store_false", func(b []byte) ([]byte, bool, error) {
			return normalizeOpenAIAPIKeyStoreFalseReasoningReplay(b, false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, changed, err := tc.fn(body)
			require.NoError(t, err)
			require.False(t, changed)
			require.True(t, bytes.Equal(body, out))
		})
	}
}

func TestV13R23_RawInputRewritePreservesImagesAndSurroundingFields(t *testing.T) {
	body := []byte(" \n\t" + string(v13LargeNativeResponsesBody(2<<20)))
	body = bytes.Replace(body, []byte(`"id":"fc_valid"`), []byte(`"id":"bad"`), 1)
	body = append(body[:len(body)-1], []byte(`,"opaque":9007199254740993}`)...)
	image := gjson.GetBytes(body, "input.0.output.0.image_url").String()

	out, changed, err := sanitizeOpenAIResponsesInputItemIDs(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, gjson.ValidBytes(out))
	require.False(t, gjson.GetBytes(out, "input.0.id").Exists())
	require.Equal(t, image, gjson.GetBytes(out, "input.0.output.0.image_url").String())
	require.Equal(t, "9007199254740993", gjson.GetBytes(out, "opaque").Raw)
	require.Equal(t, "call_valid", gjson.GetBytes(out, "input.0.call_id").String())
}

func BenchmarkOpenAIRawInputReplace_V13LargeBody(b *testing.B) {
	body := v13LargeNativeResponsesBody(4 << 20)
	body = bytes.Replace(body, []byte(`"id":"fc_valid"`), []byte(`"id":"bad"`), 1)

	b.Run("SanitizeItemIDs_SingleRebuild", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, changed, err := sanitizeOpenAIResponsesInputItemIDs(body)
			if err != nil || !changed || len(out) < 4<<20 {
				b.Fatalf("raw input rewrite failed: changed=%v err=%v", changed, err)
			}
			runtime.KeepAlive(out)
		}
	})

	b.Run("ReplaceOpenAIRawInput_Direct", func(b *testing.B) {
		input := gjson.GetBytes(body, "input")
		var items []string
		input.ForEach(func(_, item gjson.Result) bool {
			items = append(items, item.Raw)
			return true
		})
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out := replaceOpenAIRawInput(body, input, items)
			if len(out) != len(body) {
				b.Fatalf("unexpected rebuilt length: got=%d want=%d", len(out), len(body))
			}
			runtime.KeepAlive(out)
		}
	})
}

// ============================================================================
// V13-R32 (upstream 8ac2e23fb3 / 1afae0a4cd): deferred decode, raw patch,
// image billing raw, empty base64 guard
// ============================================================================

func TestV13R32_RawPatchEscapedPathAndImageBillingFromBody(t *testing.T) {
	t.Run("rejects escaped patch path", func(t *testing.T) {
		view := newOpenAIRequestView([]byte(`{"metadata":{"user.id":"old"}}`))
		view.MarkPatchSet(`metadata.user\.id`, "new")
		require.False(t, view.HasPatches())
		_, err := view.ApplyPatches(context.Background())
		require.Error(t, err)
	})

	t.Run("image billing ignores unrelated large input precision", func(t *testing.T) {
		cfg, err := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(
			[]byte(`{"model":"mapped-text-model","tools":[{"type":"image_generation","model":"gpt-image-2","size":"2048x1152"}],"input":[{"type":"message","content":[{"type":"input_text","text":"hi","nonce":1e1000000}]}]}`),
			"requested-model",
		)
		require.NoError(t, err)
		require.Equal(t, "gpt-image-2", cfg.Model)
		require.Equal(t, "2K", cfg.SizeTier)
		require.Equal(t, "2048x1152", cfg.InputSize)
	})

	t.Run("empty base64 guard sees escaped json", func(t *testing.T) {
		require.True(t, openAIRequestBodyMayContainEmptyBase64InputImage([]byte(`{"input":[{"type":"message","content":[{"type":"input_image","image_`+`\u0075`+`rl":"data:image/png;base64`+`\u002c`+`   "}]}]}`)))
		require.True(t, openAIRequestBodyMayContainEmptyBase64InputImage([]byte(`{"input":[{"type":"message","content":[{"type":"input_`+`\u0069`+`mage","image_url":"data:image/png;base64,   "}]}]}`)))
		require.True(t, openAIRequestBodyMayContainEmptyBase64InputImage([]byte(`{"input":[{"type":"message","content":[{"type":"inp`+`\u0075`+`t_image","image_url":"data:image/png;base64,   "}]}]}`)))
	})
}

func BenchmarkOpenAIResponses_LargeInputRawPatch(b *testing.B) {
	for _, size := range v13BenchmarkBodySizes() {
		b.Run(size.name, func(b *testing.B) {
			body := v13BuildLargeOpenAIResponsesBody(size.bytes)

			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				view := newOpenAIRequestView(body)
				view.MarkPatchSet("instructions", "You are a helpful coding assistant.")
				view.MarkPatchSet("reasoning.effort", "none")
				patched, err := view.ApplyPatches(context.Background())
				if err != nil {
					b.Fatalf("apply OpenAI raw patch failed: %v", err)
				}
				v13BenchIntSink = len(patched)
			}
		})
	}
}

func BenchmarkOpenAIResponses_LargeInputImageBillingRaw(b *testing.B) {
	for _, size := range v13BenchmarkBodySizes() {
		b.Run(size.name, func(b *testing.B) {
			body := v13BuildLargeOpenAIResponsesImageToolBody(size.bytes)

			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cfg, err := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, "gpt-5.4")
				if err != nil {
					b.Fatalf("resolve OpenAI image billing config failed: %v", err)
				}
				v13BenchStringSink = cfg.Model + cfg.SizeTier + cfg.InputSize
			}
		})
	}
}

func BenchmarkOpenAIResponses_LargeInputEmptyBase64Guard(b *testing.B) {
	for _, size := range v13BenchmarkBodySizes() {
		b.Run(size.name, func(b *testing.B) {
			body := v13BuildLargeOpenAIResponsesBody(size.bytes)

			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if openAIRequestBodyMayContainEmptyBase64InputImage(body) {
					v13BenchIntSink++
				}
			}
		})
	}
}
