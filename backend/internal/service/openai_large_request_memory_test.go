package service

import (
	"bytes"
	"testing"
)

// The deterministic image string is a local payload fixture, not a decoded
// image or a request to a server. Put the rewritten item next to it so the
// test also checks that unrelated large input items never get reserialized.
func largeResponsesInputFixture(imageBytes int, itemID string) []byte {
	prefix := " \n\t" + `{"model":"gpt-5.4","input":[{"type":"message","id":"` + itemID + `","content":"keep"},{"type":"custom_tool_call_output", "id":"fc_large","call_id":"call_large","output":[{"type":"input_image","image_url":"data:image/png;base64,`
	suffix := `"}]}], "opaque":9007199254740993,"extension":"<"}` + "\n "
	body := make([]byte, len(prefix)+imageBytes+len(suffix))
	copy(body, prefix)
	for i := range imageBytes {
		body[len(prefix)+i] = "ABcd1234"[i%8]
	}
	copy(body[len(prefix)+imageBytes:], suffix)
	return body
}

func TestLargeNativeResponsesRemainsByteIdentical(t *testing.T) {
	body := largeResponsesInputFixture(2<<20, "msg_keep")
	before := bytes.Clone(body)
	out, changed, err := sanitizeOpenAIResponsesInputItemIDs(body)
	if err != nil || changed || !bytes.Equal(before, out) || !bytes.Equal(before, body) {
		t.Fatalf("no-op input changed: changed=%v, err=%v", changed, err)
	}
}

func TestLargeRawInputRewritePreservesImageAndSurroundingFields(t *testing.T) {
	body := largeResponsesInputFixture(2<<20, "bad-id")
	before := bytes.Clone(body)
	want := bytes.Replace(before, []byte(`"id":"bad-id",`), nil, 1)
	out, changed, err := sanitizeOpenAIResponsesInputItemIDs(body)
	if err != nil || !changed || !bytes.Equal(want, out) || !bytes.Equal(before, body) {
		t.Fatalf("expected only the incompatible ID to be removed: changed=%v, got %d bytes (want %d), err=%v", changed, len(out), len(want), err)
	}
}

func TestRawInputRewriteUsesFirstDuplicateField(t *testing.T) {
	for _, tc := range []struct {
		name, input, expected string
		changed               bool
	}{
		{"first input is valid", `{"input":[{"type":"message","id":"msg_keep"}], "input":[{"type":"message","id":"bad"}]}`, `{"input":[{"type":"message","id":"msg_keep"}], "input":[{"type":"message","id":"bad"}]}`, false},
		{"only first input is rebuilt", `{"input":[{"type":"message","id":"bad"}], "input":[{"type":"message","id":"bad"}]}`, `{"input":[{"type":"message"}], "input":[{"type":"message","id":"bad"}]}`, true},
		{"first item ID is valid", `{"input":[{"type":"message","id":"msg_keep","id":"bad"}]}`, `{"input":[{"type":"message","id":"msg_keep","id":"bad"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(tc.input)
			out, changed, err := sanitizeOpenAIResponsesInputItemIDs(body)
			if err != nil || changed != tc.changed || string(out) != tc.expected || string(body) != tc.input {
				t.Fatalf("unexpected duplicate-field handling: changed=%v, out=%s, err=%v", changed, out, err)
			}
		})
	}
}

func BenchmarkOpenAILargeRawInput(b *testing.B) {
	for _, tc := range []struct {
		name, itemID string
		changed      bool
	}{
		{"unchanged", "msg_keep", false},
		{"remove_item_id", "bad-id", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			body := largeResponsesInputFixture(69<<20, tc.itemID)
			want := body
			if tc.changed {
				want = bytes.Replace(body, []byte(`"id":"bad-id",`), nil, 1)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				out, changed, err := sanitizeOpenAIResponsesInputItemIDs(body)
				if err != nil || changed != tc.changed || !bytes.Equal(want, out) {
					b.Fatalf("unexpected rewrite: changed=%v, got %d bytes (want %d), err=%v", changed, len(out), len(want), err)
				}
			}
		})
	}
}
