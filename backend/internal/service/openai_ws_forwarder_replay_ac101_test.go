package service

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

// V04-T56 / AC101: WS replay bodies are shared under an immutable ownership invariant,
// and replay headers are never appended in place across holders.

func buildAC101ReplayTurnPayload(turn, itemBytes int) []byte {
	var b strings.Builder
	_, _ = b.WriteString(`{"type":"response.create","model":"gpt-5.5","stream":true,"input":[`)
	filler := strings.Repeat("x", itemBytes)
	for i := 1; i <= turn; i++ {
		if i > 1 {
			_, _ = b.WriteString(",")
		}
		_, _ = fmt.Fprintf(&b, `{"type":"input_text","text":"turn-%d-%s"}`, i, filler)
	}
	_, _ = b.WriteString(`]}`)
	return []byte(b.String())
}

// ac101BodyBacksWithin reports whether body is a subslice of payload's backing array.
func ac101BodyBacksWithin(payload []byte, body json.RawMessage) bool {
	if len(body) == 0 || len(payload) == 0 {
		return false
	}
	start := unsafe.SliceData(body)
	base := unsafe.SliceData(payload)
	offset := uintptr(unsafe.Pointer(start)) - uintptr(unsafe.Pointer(base))
	return uintptr(unsafe.Pointer(start)) >= uintptr(unsafe.Pointer(base)) &&
		offset+uintptr(len(body)) <= uintptr(len(payload))
}

func TestV04AC101ExtractSharesPayloadBodies(t *testing.T) {
	payload := []byte(`{"model":"gpt-5.5","input":[{"type":"input_text","text":"alpha"},{"type":"function_call","call_id":"c1","name":"exec","arguments":"{}"}]}`)

	items, exists, err := openAIWSExtractNormalizedInputSequence(payload)
	require.NoError(t, err)
	require.True(t, exists)
	require.Len(t, items, 2)
	for idx, item := range items {
		require.Truef(t, ac101BodyBacksWithin(payload, item), "item %d must share payload memory", idx)
	}
	require.Equal(t, `{"type":"input_text","text":"alpha"}`, string(items[0]))
	require.Equal(t, `{"type":"function_call","call_id":"c1","name":"exec","arguments":"{}"}`, string(items[1]))
}

func TestV04AC101ReplaySequenceSharesCurrentBodies(t *testing.T) {
	history := []json.RawMessage{json.RawMessage(`{"type":"input_text","text":"prev"}`)}
	payload := []byte(`{"input":[{"type":"input_text","text":"prev"},{"type":"input_text","text":"next"}]}`)

	items, exists, err := buildOpenAIWSReplayInputSequence(history, true, payload, true)
	require.NoError(t, err)
	require.True(t, exists)
	require.Len(t, items, 2)
	// The resent prefix is already in history, so the second element is the new body
	// that came from payload and must share its memory.
	require.Truef(t, ac101BodyBacksWithin(payload, items[1]), "new body must share payload memory")
	require.Equal(t, `{"type":"input_text","text":"prev"}`, string(items[0]))
}

func TestV04AC101CombineAllocatesNewHeaderAndSharesBodies(t *testing.T) {
	history := make([]json.RawMessage, 2, 8)
	history[0] = json.RawMessage(`{"a":1}`)
	history[1] = json.RawMessage(`{"b":2}`)
	delta1 := []json.RawMessage{json.RawMessage(`{"c":3}`)}
	delta2 := []json.RawMessage{json.RawMessage(`{"d":4}`)}

	combined1 := combineOpenAIWSReplayItems(history, delta1)
	combined2 := combineOpenAIWSReplayItems(history, delta2)

	// Header immutability: each holder gets its own array, even when capacity would allow
	// an in-place append into history's backing array.
	require.NotSame(t, unsafe.SliceData(combined1), unsafe.SliceData(history))
	require.NotSame(t, unsafe.SliceData(combined1), unsafe.SliceData(combined2))
	require.Len(t, history, 2)
	require.Equal(t, `{"c":3}`, string(combined1[2]))
	require.Equal(t, `{"d":4}`, string(combined2[2]))
	require.Equal(t, `{"b":2}`, string(history[1]))

	// Body ownership: bodies are shared, not copied.
	require.Same(t, unsafe.SliceData(history[0]), unsafe.SliceData(combined1[0]))
	require.Same(t, unsafe.SliceData(delta1[0]), unsafe.SliceData(combined1[2]))
}

func TestV04AC101SanitizeDoesNotMutateSharedHistoryHeader(t *testing.T) {
	previous := []json.RawMessage{
		json.RawMessage(`{"type":"input_text","text":"keep"}`),
		json.RawMessage(`{"type":"function_call","call_id":"orphan","name":"exec","arguments":"{}"}`),
	}
	before := append([]json.RawMessage(nil), previous...)

	sanitized := sanitizeOpenAIWSHistoricalReplayToolCalls(previous, nil)

	require.Len(t, sanitized, 1)
	require.Equal(t, `{"type":"input_text","text":"keep"}`, string(sanitized[0]))
	require.Same(t, unsafe.SliceData(previous[0]), unsafe.SliceData(sanitized[0]))
	require.Equal(t, before, previous, "sanitize must not rewrite the shared history header")
}

func TestV04AC101MalformedReplayInputReturnsError(t *testing.T) {
	cases := []string{
		`{"input":[{"type":"input_text","text":"a"}`,
		`{"input":[{"type":"input_text"},]}`,
		`{"input":[1,2`,
	}
	for _, payload := range cases {
		items, exists, err := openAIWSExtractNormalizedInputSequence([]byte(payload))
		require.Errorf(t, err, "payload %q must fail", payload)
		require.True(t, exists)
		require.Nil(t, items)

		_, _, buildErr := buildOpenAIWSReplayInputSequence(nil, false, []byte(payload), false)
		require.Errorf(t, buildErr, "build must propagate error for %q", payload)
	}
}

func TestV04AC101ReplayStateBuildAllocationBounded(t *testing.T) {
	const (
		turns     = 128
		itemBytes = 10 * 1024
	)

	payloads := make([][]byte, 0, turns)
	for turn := 1; turn <= turns; turn++ {
		payloads = append(payloads, buildAC101ReplayTurnPayload(turn, itemBytes))
	}

	var history []json.RawMessage
	historyExists := false
	delta := []json.RawMessage{json.RawMessage(`{"type":"function_call","id":"item_1","call_id":"call_1","name":"exec","arguments":"{}"}`)}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for turn := 1; turn <= turns; turn++ {
		items, exists, err := buildOpenAIWSReplayInputSequence(history, historyExists, payloads[turn-1], turn > 1)
		require.NoError(t, err)
		require.True(t, exists)
		require.Len(t, items, turn)
		// Save point: combine history with the collector delta, as the ingress and bridge do.
		history = combineOpenAIWSReplayItems(items, delta)
		historyExists = true
		// The next payload resends every user item but not the collector item, which
		// exercises the prefix branch of the merge.
		history = history[:len(history)-1]
	}

	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc

	// Shared-body build measured about 2.5MB. Any per-turn body copy (extract, clone,
	// save point) adds sum(t x 10KiB) of roughly 84MB and exceeds this bound.
	// The unmodified code measured 715MB for the same loop.
	const maxAllocatedBytes = 32 * 1024 * 1024
	require.Lessf(
		t,
		allocated,
		uint64(maxAllocatedBytes),
		"replay state build allocated %d bytes, above the bound; per-turn body copying may have regressed",
		allocated,
	)
	t.Logf("replay build allocated_bytes=%d", allocated)
}
