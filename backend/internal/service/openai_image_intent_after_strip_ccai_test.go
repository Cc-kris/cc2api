package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIImageIntentAfterStripMatchesWire(t *testing.T) {
	t.Skip("V07-T04/05/06")
	for _, tc := range []struct {
		name, fields string
		want         bool
	}{
		{name: "plain text", fields: `"model":"gpt-5.4","tool_choice":"auto"`},
		{name: "image model", fields: `"model":" GPT-IMAGE-2 "`, want: true},
		{name: "last model wins after rewrite", fields: `"model":"gpt-5.4","model":"gpt-image-2"`, want: true},
		{name: "last choice wins after rewrite", fields: `"tool_choice":"auto","tool_choice":{"type":"namespace","name":"image_gen"}`, want: true},
		{name: "decoded spelling", fields: `"tool_choice":{"type":"namespace","name":"image_gen"}`, want: true},
		{name: "namespace field", fields: `"tool_choice":{"type":" namespace ","namespace":" image_gen "}`, want: true},
		{name: "deep choice", fields: `"tool_choice":{"tool":{"tool":{"type":"image_generation"}}}`, want: true},
		{name: "function choice removed", fields: `"tool_choice":{"function":{"name":"image_generation"}}`},
		{name: "deep function choice retained", fields: `"tool_choice":{"tool":{"function":{"name":"image_generation"}}}`, want: true},
		{name: "wrong choice types", fields: `"model":true,"tool_choice":{"tool":"image_generation","function":[{"name":"image_generation"}]}`},
		{name: "passive declarations in history", fields: `"input":[{"type":" additional_tools ","tools":[{"type":"image_generation"},{"type":"function","name":"keep"}]},{"type":"message","content":"keep"}]`},
		{name: "wrong declaration shape", fields: `"input":[{"type":"additional_tools","tools":{"type":"image_generation"}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"tools":[{"type":"image_generation"},{"type":"function","name":"keep"}],` + tc.fields + `}`)
			wire, stripped, err := stripOpenAIImageGenerationToolDeclarationsWithMap(body)
			require.NoError(t, err)
			require.NotNil(t, stripped)
			var decodedWire map[string]any
			require.NoError(t, json.Unmarshal(wire, &decodedWire))
			require.Equal(t, decodedWire, stripped)
			require.Equal(t, []any{map[string]any{"type": "function", "name": "keep"}}, stripped["tools"])
			for _, model := range []string{"gpt-5.4", "gpt-image-2"} {
				permission, billing := openAIPassthroughImageIntent(model, wire, true)
				require.Equal(t, tc.want || model == "gpt-image-2", permission)
				require.Equal(t, permission, billing)
				require.Equal(t, permission, openAIImageIntentAfterStrip(model, stripped))
			}
		})
	}
}

func TestOpenAIImageIntentAfterStripLeavesUnrewrittenBodiesUntouched(t *testing.T) {
	t.Skip("V07-T04/05/06")
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{name: "no tools", body: ` { "model":"gpt-5.4", "tool_choice":"auto" } `},
		{name: "invalid JSON", body: `{"tools":[{"type":"image_generation"}]`},
		{name: "unsupported number", body: `{"tools":[{"type":"image_generation"}], "value":1e999 }`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire, stripped, err := stripOpenAIImageGenerationToolDeclarationsWithMap([]byte(tc.body))
			require.Equal(t, tc.wantErr, err != nil)
			require.Nil(t, stripped)
			require.Equal(t, tc.body, string(wire))
		})
	}
}

func BenchmarkOpenAIImageIntentAfterStrip(b *testing.B) {
	body := []byte(`{"model":"gpt-5.4","input":[{"content":"` + strings.Repeat("a", 2<<20) + `"}],"tools":[{"type":"image_generation"},{"type":"function","name":"keep"}],"tool_choice":"auto"}`)
	wire, stripped, err := stripOpenAIImageGenerationToolDeclarationsWithMap(body)
	if err != nil || stripped == nil {
		b.Fatalf("strip failed: %v", err)
	}
	// Start both variants after the same decode, strip, and encode to isolate
	// post-rewrite classification rather than full request latency.
	b.Run("wire_rescan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if permission, billing := openAIPassthroughImageIntent("gpt-5.4", wire, true); permission || billing {
				b.Fatal("unexpected image intent")
			}
		}
	})
	b.Run("decoded_fields", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if openAIImageIntentAfterStrip("gpt-5.4", stripped) {
				b.Fatal("unexpected image intent")
			}
		}
	})
}
