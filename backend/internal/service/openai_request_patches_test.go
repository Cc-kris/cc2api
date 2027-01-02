package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"
)

// Keep the previous sequential implementation as a wire-compatibility oracle.
// JSONEq would miss changes to duplicate keys, number spelling and unknown fields.
func applyOpenAIRequestPatchesSequential(body []byte, patches []openAIRequestPatch) ([]byte, error) {
	for _, patch := range patches {
		var err error
		if patch.delete {
			body, err = sjson.DeleteBytes(body, patch.path)
		} else {
			body, err = sjson.SetBytes(body, patch.path, patch.value)
		}
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func requestViewWithPatches(body []byte, patches []openAIRequestPatch) openAIRequestView {
	view := newOpenAIRequestView(body)
	for _, patch := range patches {
		if patch.delete {
			view.MarkPatchDelete(patch.path)
		} else {
			view.MarkPatchSet(patch.path, patch.value)
		}
	}
	return view
}

func denseOpenAIRequestPatchFixture(fields int, nested bool) ([]byte, []openAIRequestPatch) {
	var body strings.Builder
	body.Grow(fields*16 + 64)
	prefix := ""
	if nested {
		_, _ = body.WriteString(`{"model":"old","reasoning":`)
		prefix = "reasoning."
	}
	_ = body.WriteByte('{')
	for i := 0; i < fields; i++ {
		if i > 0 {
			_ = body.WriteByte(',')
		}
		fmt.Fprintf(&body, `"f%d":0`, i)
	}
	_ = body.WriteByte('}')
	if nested {
		_ = body.WriteByte('}')
	}
	return []byte(body.String()), []openAIRequestPatch{
		{path: fmt.Sprintf("%sf%d", prefix, fields-2), value: 1},
		{path: fmt.Sprintf("%sf%d", prefix, fields-1), value: 2},
	}
}

func TestOpenAIRequestPatches_BoundIndexedObjectMembers(t *testing.T) {
	for _, nested := range []bool{false, true} {
		for _, fields := range []int{64, 65, 4096} {
			t.Run(fmt.Sprintf("nested_%t_%d_fields", nested, fields), func(t *testing.T) {
				body, patches := denseOpenAIRequestPatchFixture(fields, nested)
				original := bytes.Clone(body)
				view := requestViewWithPatches(body, patches)
				require.Equal(t, fields <= 64, view.canBatchPatches(), "dense edited objects must not amplify Doc scratch memory")
				want, err := applyOpenAIRequestPatchesSequential(body, patches)
				require.NoError(t, err)
				got, err := view.ApplyPatches(context.Background())
				require.NoError(t, err)
				require.Equal(t, want, got)
				require.Equal(t, original, body)
			})
		}
	}
}

func TestOpenAIRequestPatches_LargeUntouchedInputStillBatches(t *testing.T) {
	dense, _ := denseOpenAIRequestPatchFixture(4096, false)
	body := []byte(`{"model":"old","input":[{"content":"` + strings.Repeat("a", 1<<20) + `","opaque":` + string(dense) + `}],"reasoning":{"effort":"low"}}`)
	patches := []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}}
	view := requestViewWithPatches(body, patches)
	require.True(t, view.canBatchPatches(), "unvisited input objects must remain opaque regardless of their size or member count")
	want, err := applyOpenAIRequestPatchesSequential(body, patches)
	require.NoError(t, err)
	got, err := view.ApplyPatches(context.Background())
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestOpenAIRequestPatches_DeletingParentCannotExposeUncheckedDuplicate(t *testing.T) {
	dense, _ := denseOpenAIRequestPatchFixture(4096, false)
	body := []byte(`{"model":"old","reasoning":{"effort":"low"},"reasoning":` + string(dense) + `}`)
	patches := []openAIRequestPatch{{path: "reasoning", delete: true}, {path: "reasoning.effort", value: "none"}}
	view := requestViewWithPatches(body, patches)
	require.False(t, view.canBatchPatches(), "deleting the first parent exposes a dense duplicate that the original lookup did not inspect")
	// Local V06 ambiguity guard rejects raw edits on duplicate edited keys so Forward falls back to Decode last-key semantics.
	_, err := view.ApplyPatches(context.Background())
	require.Error(t, err)
}

func repeatedNestedOpenAIRequestPatchFixture() ([]byte, []openAIRequestPatch) {
	body := []byte(`{"model":"old","reasoning":{"effort":"low","opaque":"` + strings.Repeat("a", 1<<20) + `"},"input":[]}`)
	return body, []openAIRequestPatch{
		{path: "reasoning.effort", value: "medium"},
		{path: "reasoning.effort", value: "high"},
		{path: "reasoning.effort", value: "none"},
	}
}

func TestOpenAIRequestPatches_RepeatedNestedLeafKeepsOpaqueSiblingBorrowed(t *testing.T) {
	body, patches := repeatedNestedOpenAIRequestPatchFixture()
	view := requestViewWithPatches(body, patches)
	require.True(t, view.canBatchPatches(), "repeated leaf edits do not replace their parent and must remain eligible")
	want, err := applyOpenAIRequestPatchesSequential(body, patches)
	require.NoError(t, err)
	got, err := view.ApplyPatches(context.Background())
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestOpenAIRequestPatches_PreserveSequentialWireBehavior(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		patches []openAIRequestPatch
	}{
		{
			name: "single edit preserves opaque wire fields",
			body: " \n{\"model\":\"old\", \"opaque\": {\"integer\":9007199254740993,\"decimal\":1.2300e+04,\"zero\":-0,\"text\":\"\\u4f60\\u597d\"}, \"input\":[]}\t ",
			patches: []openAIRequestPatch{
				{path: "model", value: "new"},
			},
		},
		{
			name: "multiple edits preserve opaque wire fields and untouched duplicates",
			body: " \n{\"model\":\"old\", \"opaque\": {\"integer\":9007199254740993,\"decimal\":1.2300e+04,\"zero\":-0,\"text\":\"\\u4f60\\u597d\"}, \"dup\":1,\"dup\":2,\"input\":[],\"reasoning\":{\"effort\":\"low\",\"future\":true}}\t ",
			patches: []openAIRequestPatch{
				{path: "model", value: "new"},
				{path: "reasoning.effort", value: "none"},
				{path: "instructions", value: "quoted \"text\"\n你好 <tag>"},
			},
		},
		{
			name: "forward token normalization followed by clamp",
			body: `{"model":"old","max_tokens":65536,"max_completion_tokens":1000,"prompt_cache_options":{"future":true},"input":[],"previous_response_id":"resp_1","service_tier":"flex"}`,
			patches: []openAIRequestPatch{
				{path: "model", value: "mapped"},
				{path: "max_output_tokens", value: float64(65536)},
				{path: "max_tokens", delete: true},
				{path: "max_completion_tokens", delete: true},
				{path: "prompt_cache_options", delete: true},
				{path: "max_output_tokens", value: 8192},
				{path: "previous_response_id", delete: true},
				{path: "service_tier", value: "priority"},
			},
		},
		{
			name: "replace parent after child then edit new child",
			body: `{"model":"gpt-5","reasoning":{"effort":"low","opaque":123},"input":[]}`,
			patches: []openAIRequestPatch{
				{path: "reasoning.effort", value: "high"},
				{path: "reasoning", value: map[string]any{"effort": "medium", "future": true}},
				{path: "reasoning.effort", value: "none"},
			},
		},
		{
			name: "delete parent and recreate child",
			body: `{"model":"gpt-5","reasoning":{"effort":"low","opaque":123},"input":[]}`,
			patches: []openAIRequestPatch{
				{path: "reasoning.effort", value: "high"},
				{path: "reasoning", delete: true},
				{path: "reasoning.effort", value: "none"},
			},
		},
		{
			name: "create replace delete and recreate same field",
			body: `{"model":"gpt-5","input":[]}`,
			patches: []openAIRequestPatch{
				{path: "instructions", value: "first"},
				{path: "instructions", value: "second"},
				{path: "instructions", delete: true},
				{path: "instructions", value: "third"},
			},
		},
		{
			name: "missing deletes around effective edits",
			body: `{"model":"old","reasoning":{"effort":"low"},"input":[]}`,
			patches: []openAIRequestPatch{
				{path: "previous_response_id", delete: true},
				{path: "model", value: "mapped"},
				{path: "text.verbosity", delete: true},
				{path: "reasoning.effort", value: "none"},
				{path: "previous_response_id", delete: true},
			},
		},
		{
			name: "deleting first middle and last members",
			body: `{"previous_response_id":"resp_1", "model":"old", "text":{"verbosity":"high","format":{"type":"text"}}, "max_tokens":100}`,
			patches: []openAIRequestPatch{
				{path: "previous_response_id", delete: true},
				{path: "text.verbosity", delete: true},
				{path: "max_tokens", delete: true},
			},
		},
		{
			name: "only missing deletes",
			body: ` {"model":"old", "input":[]} `,
			patches: []openAIRequestPatch{
				{path: "previous_response_id", delete: true},
				{path: "text.verbosity", delete: true},
			},
		},
		{
			name: "scalar types and exact json number",
			body: `{"model":"gpt-5","input":[]}`,
			patches: []openAIRequestPatch{
				{path: "store", value: false},
				{path: "stream", value: true},
				{path: "max_output_tokens", value: json.Number("9007199254740993")},
				{path: "instructions", value: nil},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			want, wantErr := applyOpenAIRequestPatchesSequential(body, tt.patches)
			view := requestViewWithPatches(body, tt.patches)
			require.True(t, view.HasPatches())

			got, err := view.ApplyPatches(context.Background())
			if wantErr != nil {
				require.EqualError(t, err, wantErr.Error())
				require.Equal(t, want, got)
				require.Equal(t, tt.body, string(body))
				return
			}
			require.NoError(t, err)
			require.Equal(t, string(want), string(got))
			require.True(t, json.Valid(got))
			require.Equal(t, tt.body, string(body), "patching must not mutate the source body")
		})
	}
}

func TestOpenAIRequestPatches_PreserveCallerCancellationPolicy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, edits := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d_edits", edits), func(t *testing.T) {
			body := []byte(`{"model":"old","input":[]}`)
			view := newOpenAIRequestView(body)
			for i := 0; i < edits; i++ {
				view.MarkPatchSet("model", "mapped")
			}
			got, err := view.ApplyPatches(ctx)
			// Forward owns cancellation/drain policy; editing must not change
			// the existing OAuth path's detached upstream-request behavior.
			require.NoError(t, err)
			require.Equal(t, `{"model":"mapped","input":[]}`, string(got))
			require.Equal(t, `{"model":"old","input":[]}`, string(body))
		})
	}
}

func TestOpenAIRequestPatches_CompatibilityFallback(t *testing.T) {
	t.Run("malformed object after a valid prefix", func(t *testing.T) {
		body := []byte(`{"model":"a","input":[`)
		patches := []openAIRequestPatch{
			{path: "model", value: "b"},
			{path: "reasoning.effort", value: "none"},
		}
		want, wantErr := applyOpenAIRequestPatchesSequential(body, patches)
		view := requestViewWithPatches(body, patches)
		require.True(t, view.HasPatches())
		require.False(t, view.canBatchPatches())
		got, gotErr := view.ApplyPatches(context.Background())
		if wantErr != nil {
			require.EqualError(t, gotErr, wantErr.Error())
		} else {
			require.NoError(t, gotErr)
		}
		require.Equal(t, want, got)
	})

	t.Run("non-object parent or duplicate key falls back to decoded map", func(t *testing.T) {
		for _, tt := range []struct {
			name    string
			body    string
			patches []openAIRequestPatch
		}{
			{
				name:    "key under array parent",
				body:    `{"model":"old","reasoning":[1]}`,
				patches: []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}},
			},
			{
				name:    "key under string parent",
				body:    `{"model":"old","reasoning":"{\"effort\":\"low\"}"}`,
				patches: []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}},
			},
			{
				name:    "key under null parent",
				body:    `{"model":"old","reasoning":null}`,
				patches: []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}},
			},
			{
				name:    "duplicate top-level edited key",
				body:    `{"model":"first","model":"second","reasoning":{"effort":"low"}}`,
				patches: []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				body := []byte(tt.body)
				view := requestViewWithPatches(body, tt.patches)
				require.False(t, view.canBatchPatches())
				got, err := view.ApplyPatches(context.Background())
				require.Error(t, err)
				require.Nil(t, got)
				require.Equal(t, tt.body, string(body))
			})
		}
	})

	t.Run("non-identifier paths disable raw patches", func(t *testing.T) {
		for _, path := range []string{`input.#(role=="user").content`, "metadata.user*", "metadata.\xff"} {
			view := requestViewWithPatches([]byte(`{"model":"old","metadata":{}}`), []openAIRequestPatch{
				{path: "model", value: "mapped"},
				{path: path, value: "new"},
			})
			require.False(t, view.HasPatches(), path)
		}
	})
}

func TestOpenAIRequestPatches_ReserveOutputUntilRequestRelease(t *testing.T) {
	body := []byte(`{"model":"old","reasoning":{"effort":"low"},"input":[]}`)
	patches := []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}}
	want, err := applyOpenAIRequestPatchesSequential(body, patches)
	require.NoError(t, err)
	view := requestViewWithPatches(body, patches)
	estimate, err := view.estimatePatchReservation()
	require.NoError(t, err)
	limit := int64(len(body)) + estimate
	budget := httputil.NewBodyMemoryBudget(limit)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(release)
	require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, int64(len(body))))

	got, err := view.ApplyPatches(ctx)
	require.NoError(t, err, "pre-materialization upper bound budget must suffice")
	require.Equal(t, want, got)
	// After settling to cap(got), exactly len(body)+cap(got) bytes remain reserved.
	remaining := limit - int64(len(body)) - int64(cap(got))
	probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(releaseProbe)
	require.NoError(t, httputil.ReserveRequestBodyMemory(probe, remaining))
	require.ErrorIs(t, httputil.ReserveRequestBodyMemory(probe, 1), httputil.ErrRequestBodyMemoryBudget)
	releaseProbe()
	release()
	probe2, releaseProbe2 := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(releaseProbe2)
	require.NoError(t, httputil.ReserveRequestBodyMemory(probe2, limit))
	// A second release must not refund another request's reservation.
	release()
	require.ErrorIs(t, httputil.ReserveRequestBodyMemory(probe2, 1), httputil.ErrRequestBodyMemoryBudget)
}

func TestOpenAIRequestPatches_RejectUnavailableOutputBudget(t *testing.T) {
	body := []byte(`{"model":"old","reasoning":{"effort":"low"},"input":[]}`)
	for _, tt := range []struct {
		name    string
		patches []openAIRequestPatch
	}{
		{name: "batched", patches: []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}}},
		{name: "single", patches: []openAIRequestPatch{{path: "model", value: "mapped"}}},
		{name: "sequential", patches: []openAIRequestPatch{{path: "model", value: "mapped"}, {path: "metadata", value: map[string]any{"k": "v"}}}},
	} {
		want, err := applyOpenAIRequestPatchesSequential(body, tt.patches)
		require.NoError(t, err)
		viewForEstimate := requestViewWithPatches(body, tt.patches)
		estimate, err := viewForEstimate.estimatePatchReservation()
		require.NoError(t, err)
		for _, scenario := range []string{"exhausted", "below input", "closed", "canceled and closed"} {
			t.Run(tt.name+"/"+scenario, func(t *testing.T) {
				limit := estimate
				switch scenario {
				case "exhausted":
					limit--
				case "below input":
					// Rejected by the up-front reservation, before editing.
					limit = int64(len(body)) - 1
				}
				budget := httputil.NewBodyMemoryBudget(limit)
				parent, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				ctx, release := httputil.WithRequestBodyMemoryBudget(parent, budget)
				t.Cleanup(release)
				switch scenario {
				case "closed":
					release()
				case "canceled and closed":
					cancel()
					release()
				}
				view := requestViewWithPatches(body, tt.patches)
				got, err := view.ApplyPatches(ctx)
				require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
				require.Nil(t, got)
				probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
				t.Cleanup(releaseProbe)
				require.NoError(t, httputil.ReserveRequestBodyMemory(probe, limit), "failed materialization must not consume the shared budget")
			})
		}
		t.Run(tt.name+"/exact_cap_settlement", func(t *testing.T) {
			const limit = 1 << 20
			budget := httputil.NewBodyMemoryBudget(limit)
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			t.Cleanup(release)
			scope, releaseScope := httputil.WithRequestBodyMemoryScope(ctx)
			t.Cleanup(releaseScope)
			got, err := requestViewWithPatches(body, tt.patches).ApplyPatches(scope)
			require.NoError(t, err)
			require.Equal(t, want, got)
			// Scope must retain exactly int64(cap(got)) bytes after settlement.
			probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			t.Cleanup(releaseProbe)
			require.NoError(t, httputil.ReserveRequestBodyMemory(probe, limit-int64(cap(got))))
			require.ErrorIs(t, httputil.ReserveRequestBodyMemory(probe, 1), httputil.ErrRequestBodyMemoryBudget, "the reservation must settle to the exact cap(out)")
			releaseProbe()
			releaseScope()
			probe2, releaseProbe2 := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			t.Cleanup(releaseProbe2)
			require.NoError(t, httputil.ReserveRequestBodyMemory(probe2, limit), "scope release must refund exact cap(out)")
		})
	}
}

type countingOpenAIRequestPatchMarshaler struct {
	payload string
	calls   *atomic.Int32
}

func (m countingOpenAIRequestPatchMarshaler) MarshalJSON() ([]byte, error) {
	if m.calls != nil {
		m.calls.Add(1)
	}
	return json.Marshal(map[string]string{"blob": m.payload})
}

type ptrRecvOpenAIRequestPatchMarshaler struct {
	Blob  string `json:"blob"`
	calls *atomic.Int32
}

func (m *ptrRecvOpenAIRequestPatchMarshaler) MarshalJSON() ([]byte, error) {
	if m != nil && m.calls != nil {
		m.calls.Add(1)
	}
	return []byte(`{"custom":true}`), nil
}

func TestOpenAIRequestPatches_ExpandingPatchRejectedBeforeMaterialization(t *testing.T) {
	body := []byte(`{"model":"old","input":[]}`)
	bigPayload := strings.Repeat("x", 64<<10)
	type namedString string
	type embeddedPatchBase struct {
		Embedded string `json:"embedded"`
	}
	type taggedEmbedded struct {
		Blob string `json:"blob"`
	}
	type largeStructPatch struct {
		embeddedPatchBase
		Blob   string `json:"blob,string"`
		Hidden string `json:"-"`
	}
	type taggedEmbeddedPatch struct {
		taggedEmbedded `json:"payload"`
	}
	// Build a deeply nested map exceeding 32 levels with a 64 KiB leaf.
	deepNested := any(bigPayload)
	for range 40 {
		deepNested = map[string]any{"next": deepNested}
	}
	// RawMessage of 12,290 B ("<tag>&" * 2048 + quotes) expands to 43,010 bytes (~42 KiB) after HTML escaping.
	htmlHeavyRaw := json.RawMessage(`"` + strings.Repeat("<tag>&", 2048) + `"`)
	// Budget (32 KiB) is far larger than len(body) (26 B) and len(htmlHeavyRaw) (~12 KiB)
	// yet smaller than the expanded output (~42 KiB / >64 KiB).
	const budgetLimit = 32 << 10
	for _, tt := range []struct {
		name    string
		patches []openAIRequestPatch
	}{
		{
			name: "batched expanding string",
			patches: []openAIRequestPatch{
				{path: "model", value: "mapped"},
				{path: "instructions", value: bigPayload},
			},
		},
		{
			name: "single expanding string",
			patches: []openAIRequestPatch{
				{path: "instructions", value: bigPayload},
			},
		},
		{
			name: "sequential expanding map",
			patches: []openAIRequestPatch{
				{path: "model", value: "mapped"},
				{path: "metadata", value: map[string]any{"blob": bigPayload}},
			},
		},
		{
			name: "expanding struct with embedded field and ,string tag",
			patches: []openAIRequestPatch{
				{path: "metadata", value: largeStructPatch{
					embeddedPatchBase: embeddedPatchBase{Embedded: bigPayload[:16<<10]},
					Blob:              bigPayload[:32<<10],
					Hidden:            bigPayload,
				}},
			},
		},
		{
			name: "expanding unexported anonymous struct with explicit json tag",
			patches: []openAIRequestPatch{
				{path: "metadata", value: taggedEmbeddedPatch{
					taggedEmbedded: taggedEmbedded{Blob: bigPayload},
				}},
			},
		},
		{
			name: "expanding named string",
			patches: []openAIRequestPatch{
				{path: "instructions", value: namedString(bigPayload)},
			},
		},
		{
			name: "expanding string slice",
			patches: []openAIRequestPatch{
				{path: "metadata", value: []string{bigPayload[:32<<10], bigPayload[32<<10:]}},
			},
		},
		{
			name: "expanding string map",
			patches: []openAIRequestPatch{
				{path: "metadata", value: map[string]string{"blob": bigPayload}},
			},
		},
		{
			name: "expanding deep nested 40 levels",
			patches: []openAIRequestPatch{
				{path: "metadata", value: deepNested},
			},
		},
		{
			name: "expanding RawMessage via HTML escaping",
			patches: []openAIRequestPatch{
				{path: "metadata", value: htmlHeavyRaw},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			budget := httputil.NewBodyMemoryBudget(budgetLimit)
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			t.Cleanup(release)
			view := requestViewWithPatches(body, tt.patches)
			got, err := view.ApplyPatches(ctx)
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Nil(t, got)
			// Rejected before materialization; full budget remains available.
			probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			t.Cleanup(releaseProbe)
			require.NoError(t, httputil.ReserveRequestBodyMemory(probe, budgetLimit), "rejected expanding patch must leave budget at zero")
		})
	}

	t.Run("omitempty nil func field cannot bypass budget for subsequent large fields or marshalers", func(t *testing.T) {
		type mixedUnsupportedPatch struct {
			Skip func()                              `json:"skip,omitempty"`
			Blob string                              `json:"blob"`
			M    countingOpenAIRequestPatchMarshaler `json:"m"`
		}
		budget := httputil.NewBodyMemoryBudget(budgetLimit)
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(release)

		var calls atomic.Int32
		val := mixedUnsupportedPatch{
			Skip: nil,
			Blob: bigPayload,
			M:    countingOpenAIRequestPatchMarshaler{payload: bigPayload, calls: &calls},
		}
		got, err := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: val}}).ApplyPatches(ctx)
		require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
		require.Nil(t, got)
		require.Zero(t, calls.Load(), "unsupported field must fail closed under active budget without invoking later marshalers")

		probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(releaseProbe)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe, budgetLimit))
	})

	t.Run("RawMessage HTML escape estimate strictly bounds actual output", func(t *testing.T) {
		raw := json.RawMessage(`"` + strings.Repeat("<tag>&\u2028\u2029", 1024) + `"`)
		view := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: raw}})
		estimate, err := view.estimatePatchReservation()
		require.NoError(t, err)

		const limit = 1 << 20
		budget := httputil.NewBodyMemoryBudget(limit)
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(release)
		got, err := view.ApplyPatches(ctx)
		require.NoError(t, err)
		require.GreaterOrEqual(t, estimate, int64(len(got)), "HTML-escaped RawMessage upper bound must never underestimate")
	})

	t.Run("opaque custom marshaler rejected before invocation under active budget", func(t *testing.T) {
		const limit = 1 << 20
		budget := httputil.NewBodyMemoryBudget(limit)
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(release)

		var calls atomic.Int32
		val := countingOpenAIRequestPatchMarshaler{payload: "small", calls: &calls}
		got, err := requestViewWithPatches(body, []openAIRequestPatch{
			{path: "model", value: "mapped"},
			{path: "metadata", value: val},
		}).ApplyPatches(ctx)
		require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
		require.Nil(t, got)
		require.Zero(t, calls.Load(), "opaque unbounded Marshaler must be rejected before MarshalJSON is invoked")

		probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(releaseProbe)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe, limit), "rejected opaque marshaler must leave budget at zero")
	})

	t.Run("pointer-receiver marshaler matches encoding/json addressability dispatch", func(t *testing.T) {
		// Non-nil pointer *T dispatches MarshalJSON -> rejected upfront under active budget.
		{
			const limit = 1 << 20
			budget := httputil.NewBodyMemoryBudget(limit)
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			t.Cleanup(release)

			var calls atomic.Int32
			val := &ptrRecvOpenAIRequestPatchMarshaler{Blob: "small", calls: &calls}
			got, err := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: val}}).ApplyPatches(ctx)
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Nil(t, got)
			require.Zero(t, calls.Load())
		}

		// Non-addressable top-level T and map[string]T values do NOT dispatch (*T).MarshalJSON;
		// encoding/json encodes their struct fields, so 64 KiB Blob is rejected under 32 KiB budget
		// and succeeds as a plain struct under a sufficient budget with calls == 0.
		for _, tc := range []struct {
			name   string
			val    any
			small  any
			expect string
		}{
			{
				name:   "top-level value",
				val:    ptrRecvOpenAIRequestPatchMarshaler{Blob: bigPayload},
				small:  ptrRecvOpenAIRequestPatchMarshaler{Blob: "ok"},
				expect: `{"model":"old","input":[],"metadata":{"blob":"ok"}}`,
			},
			{
				name:   "map value",
				val:    map[string]ptrRecvOpenAIRequestPatchMarshaler{"x": {Blob: bigPayload}},
				small:  map[string]ptrRecvOpenAIRequestPatchMarshaler{"x": {Blob: "ok"}},
				expect: `{"model":"old","input":[],"metadata":{"x":{"blob":"ok"}}}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tightBudget := httputil.NewBodyMemoryBudget(budgetLimit)
				tightCtx, releaseTight := httputil.WithRequestBodyMemoryBudget(context.Background(), tightBudget)
				t.Cleanup(releaseTight)
				got, err := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: tc.val}}).ApplyPatches(tightCtx)
				require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
				require.Nil(t, got)

				var calls atomic.Int32
				var smallVal any
				switch v := tc.small.(type) {
				case ptrRecvOpenAIRequestPatchMarshaler:
					v.calls = &calls
					smallVal = v
				case map[string]ptrRecvOpenAIRequestPatchMarshaler:
					elem := v["x"]
					elem.calls = &calls
					smallVal = map[string]ptrRecvOpenAIRequestPatchMarshaler{"x": elem}
				}
				const ampleLimit = 1 << 20
				ampleBudget := httputil.NewBodyMemoryBudget(ampleLimit)
				ampleCtx, releaseAmple := httputil.WithRequestBodyMemoryBudget(context.Background(), ampleBudget)
				t.Cleanup(releaseAmple)
				got, err = requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: smallVal}}).ApplyPatches(ampleCtx)
				require.NoError(t, err)
				require.JSONEq(t, tc.expect, string(got))
				require.Zero(t, calls.Load(), "non-addressable value must encode as struct without calling pointer-receiver MarshalJSON")
			})
		}
	})

	t.Run("typed-nil custom marshaler pointer encodes as null safely under active budget", func(t *testing.T) {
		const limit = 1 << 20
		budget := httputil.NewBodyMemoryBudget(limit)
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(release)
		scope, releaseScope := httputil.WithRequestBodyMemoryScope(ctx)
		t.Cleanup(releaseScope)

		var typedNil *countingOpenAIRequestPatchMarshaler
		got, err := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: typedNil}}).ApplyPatches(scope)
		require.NoError(t, err)
		require.JSONEq(t, `{"model":"old","input":[],"metadata":null}`, string(got))

		probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(releaseProbe)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe, limit-int64(cap(got))))
		require.ErrorIs(t, httputil.ReserveRequestBodyMemory(probe, 1), httputil.ErrRequestBodyMemoryBudget)
		releaseProbe()
		releaseScope()

		probe2, releaseProbe2 := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		t.Cleanup(releaseProbe2)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe2, limit))
	})

	t.Run("invalid short struct json tag falls back to Go field name without underestimating", func(t *testing.T) {
		type invalidTagEmbedded struct {
			VeryLongEmbeddedExportedFieldNameWithInvalidTag string `json:"\"w"`
		}
		type invalidTagStructPatch struct {
			invalidTagEmbedded                      `json:"\"t"`
			VeryLongExportedFieldNameWithInvalidTag string `json:"\"y"`
			BackslashTagFieldNameFallbackToGoField  string `json:"\\b"`
			SpaceQuoteTagFieldNameFallbackToGoField string `json:" !\"#"`
		}

		val := invalidTagStructPatch{
			invalidTagEmbedded: invalidTagEmbedded{
				VeryLongEmbeddedExportedFieldNameWithInvalidTag: "ok",
			},
			VeryLongExportedFieldNameWithInvalidTag: "ok",
			BackslashTagFieldNameFallbackToGoField:  "ok",
			SpaceQuoteTagFieldNameFallbackToGoField: "ok",
		}
		view := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: val}})
		estimate, err := view.estimatePatchReservation()
		require.NoError(t, err)

		const ampleLimit = 1 << 20
		ampleBudget := httputil.NewBodyMemoryBudget(ampleLimit)
		ampleCtx, releaseAmple := httputil.WithRequestBodyMemoryBudget(context.Background(), ampleBudget)
		t.Cleanup(releaseAmple)
		got, err := view.ApplyPatches(ampleCtx)
		require.NoError(t, err)
		require.JSONEq(
			t,
			`{"model":"old","input":[],"metadata":{"VeryLongEmbeddedExportedFieldNameWithInvalidTag":"ok","VeryLongExportedFieldNameWithInvalidTag":"ok","BackslashTagFieldNameFallbackToGoField":"ok","SpaceQuoteTagFieldNameFallbackToGoField":"ok"}}`,
			string(got),
		)
		require.GreaterOrEqual(t, estimate, int64(len(got)), "invalid short json tags must fall back to full Go field names in upper-bound estimate")

		// Exact boundary: a budget one byte below len(got) must reject upfront and leave budget clean.
		tightLimit := int64(len(got)) - 1
		tightBudget := httputil.NewBodyMemoryBudget(tightLimit)
		tightCtx, releaseTight := httputil.WithRequestBodyMemoryBudget(context.Background(), tightBudget)
		t.Cleanup(releaseTight)
		rejected, err := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: val}}).ApplyPatches(tightCtx)
		require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
		require.Nil(t, rejected)

		probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), tightBudget)
		t.Cleanup(releaseProbe)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe, tightLimit))
	})

	t.Run("malformed struct json tags diverging between json v1 and v2 never underestimate", func(t *testing.T) {
		type divergingEmbedded struct {
			VeryLongEmbeddedFieldWithLetterQuoteTag string `json:"z\"w"`
		}
		type divergingLongPrefixEmbedded struct {
			Short string
		}
		type divergingTagStructPatch struct {
			divergingEmbedded                       `json:"e\"t"`
			divergingLongPrefixEmbedded             `json:"VeryLongEmbeddedPrefixBeforeQuote\"t"`
			VeryLongExportedFieldNameWithInvalidTag string `json:"x\"y"`
			BackslashTagFieldNameFallbackToGoField  string `json:"a\\b"`
			A                                       string `json:"\x00\x00\x00\x00\x00"`
			B                                       string `json:"VeryLongFieldPrefixBeforeQuote\"y"`
			S                                       string `json:"s,string\"tail"`
		}

		val := divergingTagStructPatch{
			divergingEmbedded: divergingEmbedded{
				VeryLongEmbeddedFieldWithLetterQuoteTag: "ok",
			},
			divergingLongPrefixEmbedded: divergingLongPrefixEmbedded{
				Short: "ok",
			},
			VeryLongExportedFieldNameWithInvalidTag: "ok",
			BackslashTagFieldNameFallbackToGoField:  "ok",
			A:                                       "ok",
			B:                                       "ok",
			S:                                       strings.Repeat(`"a\b"`, 64),
		}
		view := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: val}})
		estimate, err := view.estimatePatchReservation()
		require.NoError(t, err)

		const ampleLimit = 1 << 20
		ampleBudget := httputil.NewBodyMemoryBudget(ampleLimit)
		ampleCtx, releaseAmple := httputil.WithRequestBodyMemoryBudget(context.Background(), ampleBudget)
		t.Cleanup(releaseAmple)
		got, err := view.ApplyPatches(ampleCtx)
		require.NoError(t, err)
		expectedMeta, err := json.Marshal(val)
		require.NoError(t, err)
		require.JSONEq(t, `{"model":"old","input":[],"metadata":`+string(expectedMeta)+`}`, string(got))
		require.GreaterOrEqual(t, estimate, int64(len(got)), "estimate must bound actual encoding under both encoding/json v1 and v2")

		tightLimit := int64(len(got)) - 1
		tightBudget := httputil.NewBodyMemoryBudget(tightLimit)
		tightCtx, releaseTight := httputil.WithRequestBodyMemoryBudget(context.Background(), tightBudget)
		t.Cleanup(releaseTight)
		rejected, err := requestViewWithPatches(body, []openAIRequestPatch{{path: "metadata", value: val}}).ApplyPatches(tightCtx)
		require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
		require.Nil(t, rejected)

		probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), tightBudget)
		t.Cleanup(releaseProbe)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe, tightLimit))
	})

	t.Run("base64 length upper bound rejects overflow safely", func(t *testing.T) {
		got, kind := estimateBase64JSONStringLen(0)
		require.Equal(t, openAIPatchBoundExact, kind)
		require.Equal(t, int64(4), got)

		got, kind = estimateBase64JSONStringLen(1)
		require.Equal(t, openAIPatchBoundExact, kind)
		require.Equal(t, int64(6), got) // 4 base64 chars + 2 quotes

		got, kind = estimateBase64JSONStringLen(3)
		require.Equal(t, openAIPatchBoundExact, kind)
		require.Equal(t, int64(6), got)

		_, kind = estimateBase64JSONStringLen(math.MaxInt64)
		require.Equal(t, openAIPatchBoundOverflow, kind)

		_, kind = estimateBase64JSONStringLen(math.MaxInt64 - 1)
		require.Equal(t, openAIPatchBoundOverflow, kind)
	})
}

func TestOpenAIRequestPatches_MovePatchesToDecodedBody(t *testing.T) {
	body := []byte(`{"model":"old","reasoning":[1],"previous_response_id":"resp_1"}`)
	view := requestViewWithPatches(body, []openAIRequestPatch{
		{path: "model", value: "mapped"},
		{path: "reasoning.effort", value: "none"},
		{path: "previous_response_id", delete: true},
	})
	_, err := view.ApplyPatches(context.Background())
	require.Error(t, err, "raw edits cannot set a key under an array")
	decoded, err := view.Decode(nil)
	require.NoError(t, err)
	view.MovePatchesTo(decoded)
	require.False(t, view.HasPatches())
	out, err := json.Marshal(decoded)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"mapped","reasoning":{"effort":"none"}}`, string(out))
	require.Equal(t, `{"model":"old","reasoning":[1],"previous_response_id":"resp_1"}`, string(body))
}

func TestOpenAIRequestPatches_ForwardReleasesPatchedBodyWhenAttemptEnds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5","stream":false,"reasoning":{"effort":"minimal"},"max_tokens":1024,"input":[{"type":"message","content":"hi"}]}`)
	const limit = 1 << 20
	budget := httputil.NewBodyMemoryBudget(limit)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(release)
	for attempt := range 3 {
		upstream := &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`)),
			},
		}
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		account := &Account{
			ID:          int64(attempt + 1),
			Name:        "openai-apikey",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com"},
			Extra:       map[string]any{"use_responses_api": true},
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil).WithContext(ctx)
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

		_, err := svc.Forward(ctx, c, account, body)
		require.NoError(t, err)
		require.NotNil(t, upstream.lastReq)
		// Failover attempts must not accumulate rewritten bodies until the handler returns.
		probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		require.NoError(t, httputil.ReserveRequestBodyMemory(probe, limit), "attempt %d retained its patched body", attempt)
		releaseProbe()
	}
}

func TestOpenAIRequestPatches_ForwardMapFallbackReachableAndAccounted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Duplicate edited key forces raw ApplyPatches to decline and replay onto decoded map.
	body := []byte(`{"model":"gpt-5","stream":false,"reasoning":{"effort":"low","effort":"minimal"},"input":[{"type":"message","content":"hi"}]}`)
	const limit = 1 << 20
	budget := httputil.NewBodyMemoryBudget(limit)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(release)

	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`)),
		},
	}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID:          1,
		Name:        "openai-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true},
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil).WithContext(ctx)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	result, err := svc.Forward(ctx, c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, upstream.lastReq)
	require.JSONEq(t, `{"model":"gpt-5","stream":false,"reasoning":{"effort":"none"},"input":[{"type":"message","content":"hi"}]}`, string(upstream.lastBody))

	// Attempt scope must release the marshaled fallback body once Forward returns.
	probe, releaseProbe := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	t.Cleanup(releaseProbe)
	require.NoError(t, httputil.ReserveRequestBodyMemory(probe, limit), "map fallback leaked its attempt budget")
}

func TestOpenAIRequestPatches_ForwardStopsBeforeUpstreamOnOverload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name string
		body string
	}{
		{
			name: "final raw patch flush",
			body: `{"model":"gpt-5","stream":false,"reasoning":{"effort":"minimal"},"max_tokens":1024,"input":[{"type":"message","content":"hi"}]}`,
		},
		{
			name: "flush before schema decode",
			body: `{"model":"client-alias","stream":false,"reasoning":{"effort":"minimal"},"text":{"format":{"type":"json_schema","name":"test","schema":{"type":"object","properties":{}}}},"input":[{"type":"message","content":"hi"}]}`,
		},
		{
			name: "decoded map fallback marshal",
			body: `{"model":"gpt-5","stream":false,"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,"},{"type":"input_text","text":"hi"}]}]}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{
				resp: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`)),
				},
			}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
			account := &Account{
				ID:          1,
				Name:        "openai-apikey",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key":       "sk-test",
					"base_url":      "https://example.com",
					"model_mapping": map[string]any{"client-alias": "gpt-5"},
				},
				Extra: map[string]any{"use_responses_api": true},
			}
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), httputil.NewBodyMemoryBudget(1))
			t.Cleanup(release)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil).WithContext(ctx)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

			result, err := svc.Forward(ctx, c, account, []byte(tt.body))
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Nil(t, result)
			require.Nil(t, upstream.lastReq, "overload must not fall back to unbudgeted serialization or forwarding")
		})
	}
}

func TestOpenAIRequestPatches_EffectiveEditsOwnOutput(t *testing.T) {
	for _, patches := range [][]openAIRequestPatch{
		{{path: "model", value: "mapped"}},
		{{path: "previous_response_id", delete: true}},
		{{path: "model", value: "mapped"}, {path: "reasoning.effort", value: "none"}, {path: "previous_response_id", delete: true}},
	} {
		t.Run(fmt.Sprintf("%d_edits_%s", len(patches), patches[0].path), func(t *testing.T) {
			body := []byte(`{"model":"old","reasoning":{"effort":"low"},"previous_response_id":"resp_1","opaque":"` + strings.Repeat("payload", 4096) + `"}`)
			view := requestViewWithPatches(body, patches)
			got, err := view.ApplyPatches(context.Background())
			require.NoError(t, err)
			snapshot := bytes.Clone(got)

			// The borrowed source may be released or reused after ApplyPatches returns.
			for i := range body {
				body[i] = 'x'
			}
			require.Equal(t, snapshot, got)
			got[0] = '!'
			require.Equal(t, bytes.Repeat([]byte{'x'}, len(body)), body)
		})
	}
}

type failingOpenAIRequestPatchValue struct {
	err error
}

func (v failingOpenAIRequestPatchValue) MarshalJSON() ([]byte, error) {
	return nil, v.err
}

func TestOpenAIRequestPatches_PropagateValueErrorWithoutPartialOutput(t *testing.T) {
	valueErr := errors.New("request patch encoding failed")
	for _, priorEdits := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("after_%d_edits", priorEdits), func(t *testing.T) {
			body := []byte(`{"model":"old","instructions":"original","input":[]}`)
			original := bytes.Clone(body)
			view := newOpenAIRequestView(body)
			for i := 0; i < priorEdits; i++ {
				view.MarkPatchSet("model", fmt.Sprintf("mapped-%d", i))
			}
			view.MarkPatchSet("instructions", failingOpenAIRequestPatchValue{err: valueErr})

			got, err := view.ApplyPatches(context.Background())
			require.ErrorIs(t, err, valueErr)
			require.Nil(t, got)
			require.Equal(t, original, body)
		})
	}
}

func TestOpenAIRequestPatches_ConcurrentImmutableInput(t *testing.T) {
	body := []byte(`{"model":"old","reasoning":{"effort":"low"},"previous_response_id":"resp_1","opaque":"` + strings.Repeat("payload", 4096) + `"}`)
	original := bytes.Clone(body)
	t.Cleanup(func() {
		require.Equal(t, original, body)
	})
	for worker := 0; worker < 8; worker++ {
		t.Run(fmt.Sprintf("worker_%d", worker), func(t *testing.T) {
			t.Parallel()
			patches := []openAIRequestPatch{
				{path: "model", value: fmt.Sprintf("model-%d", worker)},
				{path: "reasoning.effort", value: "none"},
				{path: "previous_response_id", delete: true},
			}
			want, err := applyOpenAIRequestPatchesSequential(body, patches)
			require.NoError(t, err)
			for i := 0; i < 16; i++ {
				view := requestViewWithPatches(body, patches)
				got, err := view.ApplyPatches(context.Background())
				require.NoError(t, err)
				require.Equal(t, want, got)
				got[0] = '!'
			}
		})
	}
}
