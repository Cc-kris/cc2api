package service

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestGatewayRequestReuse_RestoresDerivedStateAndIsolatesAttempts(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","model":"ignored","stream":true,"metadata":{"user_id":"session"},"system":null,"messages":[{"role":"user","content":"first"}],"messages":[],"thinking":{"type":"enabled"},"output_config":{"effort":"high"},"speed":"fast","max_tokens":123,"unknown":{"number":1.00}}`)
	parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
	require.NoError(t, err)
	want := *parsed.bodyRef.parsed
	groupID := int64(17)
	parsed.GroupID = &groupID
	parsed.SessionContext = &SessionContext{APIKeyID: 9}
	callbackCalled := false
	parsed.OnUpstreamAccepted = func() { callbackCalled = true }

	// Exported fields are mutable routing inputs, not the authoritative parse.
	clearGatewayRequestDerivedState(parsed)
	parsed.Model = "temporary-routing-override"
	first, err := parsed.CloneForBody(body)
	require.NoError(t, err)
	require.NotSame(t, parsed.bodyRef, first.bodyRef)
	require.Nil(t, first.OnUpstreamAccepted)
	require.Same(t, parsed.SessionContext, first.SessionContext)
	require.Same(t, parsed.GroupID, first.GroupID)
	require.Equal(t, "claude-sonnet-4-5", first.Model)
	require.Equal(t, `[{"role":"user","content":"first"}]`, string(first.MessagesRaw()))
	require.Equal(t, body, first.Body)
	first.saveBodyState()
	require.Equal(t, want, *first.bodyRef.parsed)

	require.NoError(t, parsed.ReplaceBody(body))
	parsed.saveBodyState()
	require.Equal(t, want, *parsed.bodyRef.parsed)
	parsed.OnUpstreamAccepted()
	require.True(t, callbackCalled)
	second, err := parsed.CloneForBody(body)
	require.NoError(t, err)
	require.NoError(t, first.ReplaceBody([]byte(`{"model":"other","messages":[{"content":"replacement"}]}`)))
	require.Equal(t, "other", first.Model)
	require.Equal(t, "claude-sonnet-4-5", parsed.Model)
	require.Equal(t, body, parsed.Body)
	require.Equal(t, body, second.Body)
	require.Equal(t, string(parsed.MessagesRaw()), string(second.MessagesRaw()))
}

func TestGatewayRequestReuse_InvalidatesReplacedAndUnparsedBodies(t *testing.T) {
	for _, mode := range []string{"manual", "replace-ref", "replace-storage", "mutate-in-place", "protocol"} {
		t.Run(mode, func(t *testing.T) {
			body := []byte(`{"model":"old","system":"system","messages":[1],"contents":[2]}`)
			parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
			require.NoError(t, err)
			switch mode {
			case "manual":
				parsed = &ParsedRequest{Body: body, bodyRef: NewRequestBodyRef(body), Model: "unparsed", protocol: domain.PlatformAnthropic}
			case "replace-ref":
				parsed.bodyRef = NewRequestBodyRef(body)
			case "replace-storage":
				// Release the previous immutable view before reusing its storage.
				parsed.bodyRef.Replace(nil)
				copy(body, bytes.Replace(body, []byte(`"old"`), []byte(`"new"`), 1))
				parsed.bodyRef.Replace(body)
			case "mutate-in-place":
				// Violates the borrowing contract; the fingerprint still forces a reparse.
				copy(body, bytes.Replace(body, []byte(`"old"`), []byte(`"new"`), 1))
			case "protocol":
				parsed.protocol = domain.PlatformGemini
			}
			clone, err := parsed.CloneForBody(body)
			require.NoError(t, err)
			require.NoError(t, parsed.ReplaceBody(body))
			for _, actual := range []*ParsedRequest{parsed, clone} {
				if mode == "replace-storage" || mode == "mutate-in-place" {
					require.Equal(t, "new", actual.Model)
				} else {
					require.Equal(t, "old", actual.Model)
				}
				if mode == "protocol" {
					require.Equal(t, "[2]", string(actual.MessagesRaw()))
					require.Nil(t, actual.SystemRaw())
				} else {
					require.Equal(t, "[1]", string(actual.MessagesRaw()))
				}
			}
		})
	}
}

func TestGatewayRequestReuse_ExplicitReplaceSameSliceInvalidates(t *testing.T) {
	body := []byte(`{"model":"old"}`)
	parsed, err := ParseGatewayRequest(body, "")
	require.NoError(t, err)
	parsed.bodyRef.Replace(body)
	require.Nil(t, parsed.bodyRef.parsed)
	require.NoError(t, parsed.ReplaceBody(body))
	require.NotNil(t, parsed.bodyRef.parsed)
}

func TestGatewayRequestReuse_FailedParseCannotBeReused(t *testing.T) {
	for _, invalid := range []string{`{"messages":`, `{"model":123}`, `{"stream":"true"}`, `{"model":"claude-sonnet-4[1m]","stream":0}`} {
		t.Run(invalid, func(t *testing.T) {
			parsed, err := ParseGatewayRequest([]byte(`{"model":"valid","system":"old","messages":[1]}`), domain.PlatformAnthropic)
			require.NoError(t, err)
			require.Error(t, parsed.ReplaceBody([]byte(invalid)))
			require.Nil(t, parsed.bodyRef.parsed)
			require.Nil(t, parsed.SystemRaw())
			require.Nil(t, parsed.MessagesRaw())
			_, err = parsed.CloneForBody(parsed.Body)
			require.Error(t, err)
			require.Error(t, parsed.ReplaceBody(parsed.Body))
			require.Nil(t, parsed.bodyRef.parsed)
			require.NoError(t, parsed.ReplaceBody([]byte(`{"model":"recovered","messages":[2]}`)))
			require.Equal(t, "recovered", parsed.Model)
			require.Equal(t, "[2]", string(parsed.MessagesRaw()))
		})
	}
}

func TestGatewayRequestReuse_NormalizedBodyAndProtocolRanges(t *testing.T) {
	for _, tt := range []struct{ protocol, body string }{
		{domain.PlatformAnthropic, `{"model":"claude-sonnet-4[1m]","system":"sys","messages":[{"content":"hello"}]}`},
		{domain.PlatformGemini, `{"model":"gemini","systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"parts":[{"text":"hi"}]}]}`},
		{"responses", `{"model":"gpt-5.4","input":[{"type":"message","content":"hi"}]}`},
	} {
		t.Run(tt.protocol, func(t *testing.T) {
			original := []byte(tt.body)
			parsed, err := ParseGatewayRequest(original, tt.protocol)
			require.NoError(t, err)
			for _, body := range [][]byte{original, parsed.Body, bytes.Clone(parsed.Body)} {
				clone, err := parsed.CloneForBody(body)
				require.NoError(t, err)
				require.NoError(t, clone.ReplaceBody(clone.Body))
				require.Equal(t, parsed.Model, clone.Model)
				require.Equal(t, parsed.Body, clone.Body)
				require.Equal(t, parsed.SystemRaw(), clone.SystemRaw())
				require.Equal(t, parsed.MessagesRaw(), clone.MessagesRaw())
				require.Equal(t, parsed.InputRaw, clone.InputRaw)
			}
		})
	}
}

func TestGatewayRequestReuse_ConcurrentIndependentAttempts(t *testing.T) {
	body := []byte(`{"model":"original","messages":[{"content":"hello"}]}`)
	parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			clone, err := parsed.CloneForBody(body)
			if err != nil {
				t.Error(err)
				return
			}
			if err := clone.ReplaceBody([]byte(`{"model":"attempt","messages":[]}`)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	require.Equal(t, "original", parsed.Model)
	require.Equal(t, body, parsed.Body)
}

func TestGatewayRequestReuse_CloneRestoresMutatedAndClearedSystemAndMessages(t *testing.T) {
	t.Run("array system and messages survive source mutation and clearing", func(t *testing.T) {
		body := []byte(`{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"sys-1"}],"messages":[{"role":"user","content":"msg-1"}]}`)
		parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
		require.NoError(t, err)

		// Mutate source decoded containers in place.
		parsed.System.([]any)[0].(map[string]any)["text"] = "corrupted-sys"
		parsed.Messages[0].(map[string]any)["content"] = "corrupted-msg"

		clone1, err := parsed.CloneForBody(body)
		require.NoError(t, err)
		require.Equal(t, []any{map[string]any{"type": "text", "text": "sys-1"}}, clone1.System)
		require.Equal(t, []any{map[string]any{"role": "user", "content": "msg-1"}}, clone1.Messages)

		// Clear source System & Messages directly, then verify CloneForBody restores clean copies.
		parsed.System = nil
		parsed.Messages = nil
		clone2, err := parsed.CloneForBody(body)
		require.NoError(t, err)
		require.Equal(t, []any{map[string]any{"type": "text", "text": "sys-1"}}, clone2.System)
		require.Equal(t, []any{map[string]any{"role": "user", "content": "msg-1"}}, clone2.Messages)

		// Mutating clone1 must not affect clone2.
		clone1.System.([]any)[0].(map[string]any)["text"] = "mutated-clone1"
		clone1.Messages[0].(map[string]any)["content"] = "mutated-clone1"
		require.Equal(t, "sys-1", clone2.System.([]any)[0].(map[string]any)["text"])
		require.Equal(t, "msg-1", clone2.Messages[0].(map[string]any)["content"])

		// ReleaseParsedObjectGraph drops graph + snapshot; subsequent CloneForBody reparses cleanly.
		parsed.ReleaseParsedObjectGraph()
		require.Nil(t, parsed.System)
		require.Nil(t, parsed.Messages)
		clone3, err := parsed.CloneForBody(body)
		require.NoError(t, err)
		require.Equal(t, []any{map[string]any{"type": "text", "text": "sys-1"}}, clone3.System)
		require.Equal(t, []any{map[string]any{"role": "user", "content": "msg-1"}}, clone3.Messages)
	})

	t.Run("string system is restored and never aliases body bytes", func(t *testing.T) {
		body := []byte(`{"model":"claude-sonnet-4-5","system":"plain-sys","messages":[{"role":"user","content":"` + strings.Repeat("x", 16<<10) + `"}]}`)
		parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
		require.NoError(t, err)

		sysStr, ok := parsed.System.(string)
		require.True(t, ok)
		require.Equal(t, "plain-sys", sysStr)
		sAddr := uintptr(unsafe.Pointer(unsafe.StringData(sysStr)))
		bStart := uintptr(unsafe.Pointer(unsafe.SliceData(body)))
		bEnd := bStart + uintptr(cap(body))
		require.False(t, sAddr >= bStart && sAddr < bEnd, "string system must not alias request body backing storage")

		parsed.System = "mutated-sys"
		clone, err := parsed.CloneForBody(body)
		require.NoError(t, err)
		require.Equal(t, "plain-sys", clone.System)
	})
}

func TestGatewayRequestReuse_ReplaceAndSyncBodyAlignRangesAndDropOldBody(t *testing.T) {
	oldBody := []byte(`{"model":"claude-sonnet-4-5","system":"old-sys","messages":[{"role":"user","content":"old-msg"}]}`)
	parsed, err := ParseGatewayRequest(oldBody, domain.PlatformAnthropic)
	require.NoError(t, err)

	newBody := []byte(`{"extra_prefix":"padding-shifts-all-offsets","model":"claude-sonnet-4-5","system":"new-sys","messages":[{"role":"user","content":"new-msg"}]}`)
	require.NoError(t, parsed.ReplaceBody(newBody))

	// Corrupt oldBody completely; new raw views and bodyRef must never reference it.
	for i := range oldBody {
		oldBody[i] = '!'
	}
	require.Equal(t, newBody, parsed.Body)
	require.Equal(t, newBody, parsed.bodyRef.Bytes())
	require.Equal(t, `"new-sys"`, string(parsed.SystemRaw()))
	require.Equal(t, `[{"role":"user","content":"new-msg"}]`, string(parsed.MessagesRaw()))

	wireBody := []byte(`{"model":"mapped-wire-model","system":"wire-sys","messages":[{"role":"user","content":"wire-msg"}]}`)
	parsed.SyncRawBody(wireBody)
	for i := range newBody {
		newBody[i] = '?'
	}
	require.Equal(t, wireBody, parsed.Body)
	require.Equal(t, wireBody, parsed.bodyRef.Bytes())
	require.Equal(t, `"wire-sys"`, string(parsed.SystemRaw()))
	require.Equal(t, `[{"role":"user","content":"wire-msg"}]`, string(parsed.MessagesRaw()))
}

var benchmarkGatewayRequestReuseIntSink int

func buildLargeAnthropicMessagesBodyForReuse(payloadBytes int) []byte {
	return []byte(`{"model":"claude-sonnet-4-5","stream":true,"system":"You are helpful.","messages":[{"role":"user","content":"` + strings.Repeat("a", payloadBytes) + `"}]}`)
}

func BenchmarkGatewayRequestBodyReuse(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"4KiB", 4 << 10}, {"1MiB", 1 << 20}, {"8MiB", 8 << 20}} {
		body := buildLargeAnthropicMessagesBodyForReuse(size.bytes)
		parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
		if err != nil {
			b.Fatal(err)
		}
		for _, reuse := range []bool{false, true} {
			name := "Reparse"
			if reuse {
				name = "Reuse"
			}
			b.Run(size.name+"/"+name, func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for i := 0; i < b.N; i++ {
					if !reuse {
						parsed.bodyRef.Replace(body)
					}
					attempt, err := parsed.CloneForBody(body)
					if err != nil {
						b.Fatal(err)
					}
					// Unchanged compatibility and cache-control phases.
					for range 2 {
						if !reuse {
							attempt.bodyRef.Replace(body)
						}
						if err := attempt.ReplaceBody(body); err != nil {
							b.Fatal(err)
						}
					}
					benchmarkGatewayRequestReuseIntSink = len(attempt.MessagesRaw())
				}
			})
			// Reparse deliberately invalidates the source snapshot.
			if err := parsed.ReplaceBody(body); err != nil {
				b.Fatal(err)
			}
		}
	}
}
