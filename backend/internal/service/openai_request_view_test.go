package service

import (
	"reflect"
	"strings"
	"testing"
)

func TestOpenAIRequestViewMatchesLegacyScalarLookups(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"empty", ""},
		{"ordinary", `{"model":" model ","stream":true,"prompt_cache_key":" cache ","previous_response_id":" response ","service_tier":" flex ","reasoning":{"effort":" high "}}`},
		{"escaped", `{"model":"gpt-5","model":"later","stream":"true","reasoning":{"effort":"low"}}`},
		{"duplicate scalars", `{"model":null,"model":"ignored","stream":false,"stream":true,"reasoning":{"effort":null},"reasoning":{"effort":"ignored"}}`},
		{"duplicate parent", `{"reasoning":{"other":"low"},"reasoning":false,"reasoning":{"effort":"high"}}`},
		{"non-string values", `{"model":1e+9,"stream":1,"prompt_cache_key":true,"previous_response_id":["id"],"service_tier":{"name":"tier"}}`},
		{"irrelevant nested fields", ` {"input":[{"model":"ignored","stream":true}],"model":"gpt-5"}`},
		{"truncated prefix", `{"model":"gpt-5","stream":true,"reasoning":{"effort":"low","next":[`},
		{"leading non-object prefix", `prefix {"model":"gpt-5","stream":true}`},
		{"trailing value", `{"model":"gpt-5"} {"stream":true,"reasoning":{"effort":"high"}}`},
		{"irregular separators", `{"model":"gpt-5" "stream":true}`},
		{"large input before fields", `{"input":[{"content":"` + strings.Repeat("a", 2<<20) + `"}],"model":"gpt-5","stream":true,"prompt_cache_key":"key","previous_response_id":"prior","service_tier":"flex","reasoning":{"effort":"high"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			got, want := newOpenAIRequestView(body), readLegacyOpenAIRequestView(body)
			got.body, want.body = nil, nil
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("single scan %+v; legacy %+v", got, want)
			}
		})
	}
}

func TestOpenAIRequestViewScalarsDoNotAliasPatchedBody(t *testing.T) {
	body := []byte(`{"model":"gpt-5","reasoning":{"effort":"low"}}`)
	view := newOpenAIRequestView(body)
	for i := range body {
		body[i] = 'x'
	}
	if view.Model != "gpt-5" || view.ReasoningEffort != "low" {
		t.Fatalf("view retained aliases: model=%q effort=%q", view.Model, view.ReasoningEffort)
	}
}

func BenchmarkOpenAIRequestViewScalars(b *testing.B) {
	body := []byte(`{"input":[{"content":"` + strings.Repeat("a", 2<<20) + `"}],"model":"gpt-5","stream":true,"prompt_cache_key":"key","previous_response_id":"prior","service_tier":"flex","reasoning":{"effort":"high"}}`)
	for _, parser := range []struct {
		name string
		read func([]byte) openAIRequestView
	}{
		{"single_scan", newOpenAIRequestView},
		{"legacy_lookups", readLegacyOpenAIRequestView},
	} {
		b.Run(parser.name, func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if view := parser.read(body); view.PreviousResponseID != "prior" {
					b.Fatal("did not extract field after large input")
				}
			}
		})
	}
}
