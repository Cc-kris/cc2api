package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/MoeForge/moego/ojson"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// openAIRequestView keeps the original Responses request bytes while queuing
// simple field edits. Complex transformations can still request the decoded
// map, but independent scalar edits are applied to the raw body in one pass.
type openAIRequestView struct {
	body               []byte
	Model              string
	Stream             bool
	PromptCacheKey     string
	PreviousResponseID string
	ServiceTier        string
	ReasoningEffort    string
	patches            []openAIRequestPatch
	patchesDisabled    bool
}

type openAIRequestPatch struct {
	path   string
	delete bool
	value  any
}

func newOpenAIRequestView(body []byte) openAIRequestView {
	if len(body) == 0 {
		return openAIRequestView{}
	}
	view := openAIRequestView{body: body}
	object := bytes.TrimLeft(body, " \n\r\t")
	if len(object) == 0 {
		return view
	}
	if object[0] != '{' {
		return readLegacyOpenAIRequestView(body)
	}

	const (
		modelField uint8 = 1 << iota
		streamField
		promptCacheKeyField
		previousResponseIDField
		serviceTierField
		reasoningField
		allFields = modelField | streamField | promptCacheKeyField | previousResponseIDField | serviceTierField | reasoningField
	)
	// Borrow the immutable request buffer only for this iteration. The result
	// retains no string aliases to it, so later in-place patches are safe.
	raw := unsafe.String(unsafe.SliceData(object), len(object))
	root := gjson.Result{Type: gjson.JSON, Raw: raw}
	var seen uint8
	cursor := 1
	first := true
	irregular := false
	root.ForEach(func(key, value gjson.Result) bool {
		// ForEach is lenient. On irregular syntax, preserve the old field
		// lookup behavior instead of relying on a different recovery algorithm.
		keyEnd := key.Index + len(key.Raw)
		valueEnd := value.Index + len(value.Raw)
		if key.Index < cursor || keyEnd > value.Index || valueEnd > len(raw) {
			irregular = true
			return false
		}
		separator := strings.TrimSpace(raw[cursor:key.Index])
		if (first && separator != "") || (!first && separator != ",") ||
			strings.TrimSpace(raw[keyEnd:value.Index]) != ":" {
			irregular = true
			return false
		}
		first = false
		cursor = valueEnd
		var field uint8
		switch key.Str {
		case "model":
			field = modelField
		case "stream":
			field = streamField
		case "prompt_cache_key":
			field = promptCacheKeyField
		case "previous_response_id":
			field = previousResponseIDField
		case "service_tier":
			field = serviceTierField
		case "reasoning":
			field = reasoningField
		}
		if field == 0 || seen&field != 0 {
			return true
		}
		switch field {
		case modelField:
			view.Model = strings.Clone(strings.TrimSpace(value.String()))
		case streamField:
			view.Stream = value.Bool()
		case promptCacheKeyField:
			view.PromptCacheKey = strings.Clone(strings.TrimSpace(value.String()))
		case previousResponseIDField:
			view.PreviousResponseID = strings.Clone(strings.TrimSpace(value.String()))
		case serviceTierField:
			view.ServiceTier = strings.Clone(strings.TrimSpace(value.String()))
		case reasoningField:
			effort := value.Get("effort")
			if !effort.Exists() {
				// A duplicate parent can provide the first matching nested path.
				return true
			}
			view.ReasoningEffort = strings.Clone(strings.TrimSpace(effort.String()))
		}
		seen |= field
		return seen != allFields
	})
	if irregular || (seen != allFields && !strings.HasPrefix(strings.TrimLeft(raw[cursor:], " \n\r\t"), "}")) {
		return readLegacyOpenAIRequestView(body)
	}
	return view
}

// parseOpenAIRequestJSON returns a zero-copy gjson view over the immutable
// request bytes. gjson.ParseBytes copies the whole payload; this view only
// borrows it for the duration of the call tree.
func parseOpenAIRequestJSON(body []byte) gjson.Result {
	object := bytes.TrimLeft(body, " \n\r\t")
	if len(object) == 0 {
		return gjson.Result{}
	}
	return gjson.Parse(openAIWSPayloadStringView(object))
}

func readLegacyOpenAIRequestView(body []byte) openAIRequestView {
	return openAIRequestView{
		body:               body,
		Model:              strings.TrimSpace(gjson.GetBytes(body, "model").String()),
		Stream:             gjson.GetBytes(body, "stream").Bool(),
		PromptCacheKey:     strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String()),
		PreviousResponseID: strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()),
		ServiceTier:        strings.TrimSpace(gjson.GetBytes(body, "service_tier").String()),
		ReasoningEffort:    strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String()),
	}
}

func (v openAIRequestView) Decode(c *gin.Context) (map[string]any, error) {
	var reqBody map[string]any
	decoder := json.NewDecoder(bytes.NewReader(v.body))
	decoder.UseNumber()
	if err := decoder.Decode(&reqBody); err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return nil, fmt.Errorf("parse request trailing data: %w", err)
	}
	if c != nil {
		c.Set(OpenAIParsedRequestBodyKey, reqBody)
	}
	return reqBody, nil
}

// decodeWithDeferredTextInput is only for native HTTP API-key forwarding. It
// decodes the bounded remainder with the same UseNumber and duplicate-key rules
// as Decode, leaving ordinary text input in the immutable body. The null slot
// preserves the distinction between a present input and an omitted one.
// Never publish this incomplete map to the request context.
func (v openAIRequestView) decodeWithDeferredTextInput() (map[string]any, []byte) {
	const maxMetadataBytes = 16 << 10
	object := bytes.TrimLeft(v.body, " \n\r\t")
	if len(object) == 0 || object[0] != '{' {
		return nil, nil
	}
	root := gjson.Result{Type: gjson.JSON, Raw: openAIWSPayloadStringView(object)}
	var input gjson.Result
	eligible := true
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "input":
			if input.Exists() {
				eligible = false
				return false
			}
			input = value
		case "messages", "tools", "tool_choice", "previous_response_id":
			eligible = false
			return false
		}
		return true
	})
	if !eligible || !input.Exists() || len(object)-len(input.Raw) > maxMetadataBytes ||
		!isOpenAIPlainTextInput(input) || !json.Valid(v.body) {
		return nil, nil
	}
	end := input.Index + len(input.Raw)
	if input.Index <= 0 || end >= len(object) {
		return nil, nil
	}
	metadata := make([]byte, 0, len(object)-len(input.Raw)+len("null"))
	metadata = append(metadata, object[:input.Index]...)
	metadata = append(metadata, "null"...)
	metadata = append(metadata, object[end:]...)
	fields, err := (openAIRequestView{body: metadata}).Decode(nil)
	if err != nil {
		return nil, nil
	}
	return fields, object[input.Index:end]
}

// Structured input stays deferred only for arrays of unambiguous text messages
// below the truncation threshold. Unknown fields, images, and history items use
// the full transform path. This scan does not retain text strings.
func isOpenAIPlainTextInput(input gjson.Result) bool {
	if input.Type == gjson.String {
		return true
	}
	if !input.IsArray() || len(input.Raw) > openAIResponsesInputTextMaxChars {
		return false
	}
	plain := true
	input.ForEach(func(_, item gjson.Result) bool {
		plain = isOpenAIPlainTextMessage(item)
		return plain
	})
	return plain
}

func isOpenAIPlainTextMessage(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	const (
		typeField = 1 << iota
		roleField
		contentField
	)
	var seen int
	valid := true
	item.ForEach(func(key, value gjson.Result) bool {
		var field int
		switch key.Str {
		case "type":
			field, valid = typeField, value.Type == gjson.String && value.Str == "message"
		case "role":
			field, valid = roleField, value.Type == gjson.String
		case "content":
			field, valid = contentField, value.Type == gjson.String || isOpenAIPlainTextParts(value)
		default:
			valid = false
		}
		valid = valid && seen&field == 0
		seen |= field
		return valid
	})
	return valid && seen&(roleField|contentField) == roleField|contentField
}

func isOpenAIPlainTextParts(content gjson.Result) bool {
	if !content.IsArray() {
		return false
	}
	plain := true
	content.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() {
			plain = false
			return false
		}
		var seenType, seenText bool
		part.ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "type":
				plain = !seenType && value.Type == gjson.String && (value.Str == "input_text" || value.Str == "output_text")
				seenType = true
			case "text":
				plain = !seenText && value.Type == gjson.String
				seenText = true
			default:
				plain = false
			}
			return plain
		})
		plain = plain && seenType && seenText
		return plain
	})
	return plain
}

func (v *openAIRequestView) MarkPatchSet(path string, value any) {
	if v == nil || v.patchesDisabled {
		return
	}
	path = strings.TrimSpace(path)
	if !isSimpleOpenAIRequestPatchPath(path) {
		v.DisablePatches()
		return
	}
	v.patches = append(v.patches, openAIRequestPatch{path: path, value: value})
}

func (v *openAIRequestView) MarkPatchDelete(path string) {
	if v == nil || v.patchesDisabled {
		return
	}
	path = strings.TrimSpace(path)
	if !isSimpleOpenAIRequestPatchPath(path) {
		v.DisablePatches()
		return
	}
	v.patches = append(v.patches, openAIRequestPatch{path: path, delete: true})
}

func isSimpleOpenAIRequestPatchPath(path string) bool {
	for path != "" {
		part, rest, nested := strings.Cut(path, ".")
		if part == "" || nested && rest == "" {
			return false
		}
		for i := range len(part) {
			b := part[i]
			if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || i > 0 && (b >= '0' && b <= '9' || b == '-')) {
				return false
			}
		}
		if !nested {
			return true
		}
		path = rest
	}
	return false
}

// SJSON patches the first matching key, while Decode reads the last. Reject
// ambiguous matches (including alternate key spellings) on the edited path;
// unrelated raw fields remain byte-identical when a patch can proceed.
func canPatchOpenAIRequestPath(object gjson.Result, path string) bool {
	for {
		if !object.IsObject() {
			return false
		}
		part, rest, nested := strings.Cut(path, ".")
		var value gjson.Result
		found, ambiguous := false, false
		object.ForEach(func(key, candidate gjson.Result) bool {
			if key.Str != part {
				return true
			}
			if found || len(key.Raw) != len(part)+2 {
				ambiguous = true
				return false
			}
			found, value = true, candidate
			return true
		})
		if ambiguous {
			return false
		}
		if !nested || !found {
			return true
		}
		object, path = value, rest
	}
}

func (v *openAIRequestView) DisablePatches() {
	if v == nil {
		return
	}
	v.patchesDisabled = true
	v.patches = nil
}

// MovePatchesTo replays pending raw patches onto reqBody, decoded from the same
// unpatched body, when they cannot be applied as raw edits. Later edits must go
// to reqBody directly, so patching is disabled afterwards.
func (v *openAIRequestView) MovePatchesTo(reqBody map[string]any) {
	if v == nil {
		return
	}
	for _, patch := range v.patches {
		if patch.delete {
			deleteOpenAIRequestMapPath(reqBody, patch.path)
		} else {
			setOpenAIRequestMapPath(reqBody, patch.path, patch.value)
		}
	}
	v.DisablePatches()
}

func (v openAIRequestView) HasPatches() bool {
	return !v.patchesDisabled && len(v.patches) > 0
}

func (v openAIRequestView) ApplyPatches(ctx context.Context) ([]byte, error) {
	if v.patchesDisabled || len(v.patches) == 0 {
		return nil, errors.New("openai request patches disabled")
	}
	// Reserve the input size upfront before inspecting or encoding any patch
	// values so an already-exhausted or closed budget rejects immediately.
	reserved := int64(len(v.body))
	if err := httputil.ReserveRequestBodyMemory(ctx, reserved); err != nil {
		return nil, err
	}
	extraEstimate, rawValues, releasePreencoded, err := v.preparePatchesWithBudget(ctx)
	if err != nil {
		httputil.ReleaseRequestBodyMemory(ctx, reserved)
		return nil, err
	}
	defer releasePreencoded()

	if extraEstimate > 0 {
		if err := httputil.ReserveRequestBodyMemory(ctx, extraEstimate); err != nil {
			httputil.ReleaseRequestBodyMemory(ctx, reserved)
			return nil, err
		}
		reserved += extraEstimate
	}

	out, err := v.materializePatches(rawValues)
	if err != nil {
		httputil.ReleaseRequestBodyMemory(ctx, reserved)
		return nil, err
	}
	// Release temporary pre-encoded patch buffers once out is materialized.
	releasePreencoded()

	actualCharged := int64(cap(out))
	if diff := actualCharged - reserved; diff > 0 {
		if err := httputil.ReserveRequestBodyMemory(ctx, diff); err != nil {
			httputil.ReleaseRequestBodyMemory(ctx, reserved)
			return nil, err
		}
	} else if diff < 0 {
		httputil.ReleaseRequestBodyMemory(ctx, -diff)
	}
	return out, nil
}

type openAIPatchBoundKind uint8

const (
	openAIPatchBoundExact openAIPatchBoundKind = iota
	openAIPatchBoundNeedsEncode
	openAIPatchBoundOverflow
)

// preparePatchesWithBudget computes a provable upper bound on the additional
// bytes all queued set patches can add beyond len(v.body). Common Go types are
// bounded with zero allocations; arbitrary structs, pointers, named types,
// custom json.Marshaler values, or deeply nested graphs are pre-encoded through
// a budget-gated writer into compact JSON so expansion cannot bypass the budget
// before out is materialized and custom marshalers are never invoked twice.
func (v openAIRequestView) preparePatchesWithBudget(ctx context.Context) (int64, [][]byte, func(), error) {
	extraTotal := int64(0)
	var rawValues [][]byte
	var preScope context.Context
	releasePre := func() {}
	ensurePreScope := func() context.Context {
		if preScope == nil {
			preScope, releasePre = httputil.WithRequestBodyMemoryScope(ctx)
		}
		return preScope
	}
	fail := func(err error) (int64, [][]byte, func(), error) {
		releasePre()
		return 0, nil, func() {}, err
	}

	for i, patch := range v.patches {
		if patch.delete {
			continue
		}
		pathBound, ok := openAIPatchPathUpperBound(patch.path)
		if !ok {
			return fail(httputil.ErrRequestBodyMemoryBudget)
		}
		valBound, kind := estimateOpenAIPatchValueUpperBound(patch.value, 0)
		switch kind {
		case openAIPatchBoundOverflow:
			return fail(httputil.ErrRequestBodyMemoryBudget)
		case openAIPatchBoundNeedsEncode:
			encoded, encErr := encodeOpenAIPatchValueWithBudget(ensurePreScope(), patch.value)
			if encErr != nil {
				return fail(encErr)
			}
			if rawValues == nil {
				rawValues = make([][]byte, len(v.patches))
			}
			rawValues[i] = encoded
			valBound = int64(len(encoded))
		}
		patchBound, ok := addInt64Checked(pathBound, valBound)
		if !ok {
			return fail(httputil.ErrRequestBodyMemoryBudget)
		}
		extraTotal, ok = addInt64Checked(extraTotal, patchBound)
		if !ok {
			return fail(httputil.ErrRequestBodyMemoryBudget)
		}
	}
	if _, ok := addInt64Checked(int64(len(v.body)), extraTotal); !ok {
		return fail(httputil.ErrRequestBodyMemoryBudget)
	}
	return extraTotal, rawValues, releasePre, nil
}

// estimatePatchReservation returns the total provable output upper bound for
// exact-bound patches (used by tests to verify pre-materialization boundaries).
func (v openAIRequestView) estimatePatchReservation() (int64, error) {
	extra, _, releasePre, err := v.preparePatchesWithBudget(context.Background())
	defer releasePre()
	if err != nil {
		return 0, err
	}
	total, ok := addInt64Checked(int64(len(v.body)), extra)
	if !ok {
		return 0, httputil.ErrRequestBodyMemoryBudget
	}
	return total, nil
}

func openAIPatchPathUpperBound(path string) (int64, bool) {
	pathBound := int64(0)
	rest := path
	for {
		seg, next, nested := strings.Cut(rest, ".")
		segLen, ok := jsonStringEncodedLen(seg)
		if !ok {
			return 0, false
		}
		// Worst case inserts a new nested member: ,"seg":{...} (+4 punctuation bytes).
		segBound, ok := addInt64Checked(segLen, 4)
		if !ok {
			return 0, false
		}
		pathBound, ok = addInt64Checked(pathBound, segBound)
		if !ok {
			return 0, false
		}
		if !nested {
			return pathBound, true
		}
		rest = next
	}
}

func estimateOpenAIPatchValueUpperBound(value any, depth int) (int64, openAIPatchBoundKind) {
	const maxDepth = 32
	switch v := value.(type) {
	case nil:
		return 4, openAIPatchBoundExact
	case bool:
		return 5, openAIPatchBoundExact
	case string:
		n, ok := jsonStringEncodedLen(v)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		return n, openAIPatchBoundExact
	case json.Number:
		if len(v) == 0 {
			return 1, openAIPatchBoundExact
		}
		return int64(len(v)), openAIPatchBoundExact
	case json.RawMessage:
		if len(v) < 4 {
			return 4, openAIPatchBoundExact
		}
		return int64(len(v)), openAIPatchBoundExact
	case []byte:
		return estimateBase64JSONStringLen(int64(len(v)))
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return 20, openAIPatchBoundExact
	case float32, float64:
		return 24, openAIPatchBoundExact
	case []string:
		if len(v) == 0 {
			return 4, openAIPatchBoundExact // "null" or "[]"
		}
		total := int64(2) // "[]"
		for i, s := range v {
			sLen, ok := jsonStringEncodedLen(s)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			if i > 0 {
				total, ok = addInt64Checked(total, 1)
				if !ok {
					return 0, openAIPatchBoundOverflow
				}
			}
			total, ok = addInt64Checked(total, sLen)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
		}
		return total, openAIPatchBoundExact
	case map[string]string:
		if len(v) == 0 {
			return 4, openAIPatchBoundExact // "null" or "{}"
		}
		total := int64(2) // "{}"
		first := true
		for k, elem := range v {
			keyBound, ok := jsonStringEncodedLen(k)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			elemBound, ok := jsonStringEncodedLen(elem)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			overhead := int64(1)
			if !first {
				overhead = 2
			}
			first = false
			entry, ok := addInt64Checked(keyBound, overhead)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			entry, ok = addInt64Checked(entry, elemBound)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			total, ok = addInt64Checked(total, entry)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
		}
		return total, openAIPatchBoundExact
	case []any:
		if depth >= maxDepth {
			return 0, openAIPatchBoundNeedsEncode
		}
		if len(v) == 0 {
			return 4, openAIPatchBoundExact // "null" or "[]"
		}
		total := int64(2) // "[]"
		for i, elem := range v {
			elemBound, kind := estimateOpenAIPatchValueUpperBound(elem, depth+1)
			if kind != openAIPatchBoundExact {
				return 0, kind
			}
			if i > 0 {
				var ok bool
				total, ok = addInt64Checked(total, 1)
				if !ok {
					return 0, openAIPatchBoundOverflow
				}
			}
			var ok bool
			total, ok = addInt64Checked(total, elemBound)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
		}
		return total, openAIPatchBoundExact
	case map[string]any:
		if depth >= maxDepth {
			return 0, openAIPatchBoundNeedsEncode
		}
		if len(v) == 0 {
			return 4, openAIPatchBoundExact // "null" or "{}"
		}
		total := int64(2) // "{}"
		first := true
		for k, elem := range v {
			keyBound, ok := jsonStringEncodedLen(k)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			elemBound, kind := estimateOpenAIPatchValueUpperBound(elem, depth+1)
			if kind != openAIPatchBoundExact {
				return 0, kind
			}
			// ":" plus optional ","
			overhead := int64(1)
			if !first {
				overhead = 2
			}
			first = false
			entry, ok := addInt64Checked(keyBound, overhead)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			entry, ok = addInt64Checked(entry, elemBound)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			total, ok = addInt64Checked(total, entry)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
		}
		return total, openAIPatchBoundExact
	default:
		// Arbitrary structs, pointers, named types, or custom json.Marshaler
		// values cannot be bounded without encoding; pre-encode under budget.
		return 0, openAIPatchBoundNeedsEncode
	}
}

// estimateBase64JSONStringLen computes the exact JSON-encoded byte length of a
// []byte value (4 bytes for nil "null", or 2 + ceil(n/3)*4 for Base64) without
// risking int64 overflow before the bounds check.
func estimateBase64JSONStringLen(n int64) (int64, openAIPatchBoundKind) {
	if n < 0 {
		return 0, openAIPatchBoundOverflow
	}
	if n == 0 {
		return 4, openAIPatchBoundExact // "null" (4) or "" (2)
	}
	groups := n / 3
	if n%3 != 0 {
		groups++
	}
	if groups > (math.MaxInt64-2)/4 {
		return 0, openAIPatchBoundOverflow
	}
	return groups*4 + 2, openAIPatchBoundExact
}

// budgetedJSONBuffer backs json.NewEncoder while charging every backing-slice
// capacity allocation against ctx before calling make([]byte, ...).
type budgetedJSONBuffer struct {
	ctx      context.Context
	buf      []byte
	reserved int64
}

func (b *budgetedJSONBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	needed, ok := addInt64Checked(int64(len(b.buf)), int64(len(p)))
	if !ok || needed > int64(math.MaxInt) {
		return 0, httputil.ErrRequestBodyMemoryBudget
	}
	if needed > int64(cap(b.buf)) {
		newCap := int64(128)
		if curCap := int64(cap(b.buf)); curCap > 0 {
			if curCap > math.MaxInt64/2 {
				newCap = needed
			} else if curCap*2 > newCap {
				newCap = curCap * 2
			}
		}
		if newCap < needed {
			newCap = needed
		}
		if newCap > int64(math.MaxInt) {
			return 0, httputil.ErrRequestBodyMemoryBudget
		}
		if err := httputil.ReserveRequestBodyMemory(b.ctx, newCap); err != nil {
			return 0, err
		}
		next := make([]byte, len(b.buf), int(newCap))
		copy(next, b.buf)
		oldReserved := b.reserved
		b.buf = next
		b.reserved = int64(cap(next))
		if oldReserved > 0 {
			httputil.ReleaseRequestBodyMemory(b.ctx, oldReserved)
		}
		if diff := b.reserved - newCap; diff > 0 {
			if err := httputil.ReserveRequestBodyMemory(b.ctx, diff); err != nil {
				b.release()
				return 0, err
			}
		} else if diff < 0 {
			httputil.ReleaseRequestBodyMemory(b.ctx, -diff)
		}
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *budgetedJSONBuffer) release() {
	if b.reserved > 0 {
		httputil.ReleaseRequestBodyMemory(b.ctx, b.reserved)
		b.reserved = 0
	}
	b.buf = nil
}

func encodeOpenAIPatchValueWithBudget(ctx context.Context, value any) ([]byte, error) {
	var buf budgetedJSONBuffer
	buf.ctx = ctx
	enc := json.NewEncoder(&buf)
	if err := enc.Encode(value); err != nil {
		buf.release()
		return nil, err
	}
	raw := buf.buf
	if n := len(raw); n > 0 && raw[n-1] == '\n' {
		raw = raw[:n-1]
	}
	return raw, nil
}

// jsonStringEncodedLen computes an upper bound (exact for valid UTF-8) on the
// byte length of encoding/json.Marshal(s) without allocating.
func jsonStringEncodedLen(s string) (int64, bool) {
	total := int64(2) // surrounding quotes
	for i := 0; i < len(s); {
		b := s[i]
		var add int64
		if b < utf8.RuneSelf {
			switch b {
			case '"', '\\', '\b', '\f', '\n', '\r', '\t':
				add = 2
			case '<', '>', '&':
				add = 6 // \u003c etc.
			default:
				if b < 0x20 {
					add = 6 // \u00XX
				} else {
					add = 1
				}
			}
			i++
		} else {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				// Invalid UTF-8 byte becomes \ufffd (or UTF-8 U+FFFD, <= 6 bytes).
				add = 6
			} else if r == '\u2028' || r == '\u2029' {
				add = 6
			} else {
				add = int64(size)
			}
			i += size
		}
		var ok bool
		total, ok = addInt64Checked(total, add)
		if !ok {
			return 0, false
		}
	}
	return total, true
}

func addInt64Checked(a, b int64) (int64, bool) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, false
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, false
	}
	return a + b, true
}

func (v openAIRequestView) materializePatches(rawValues [][]byte) ([]byte, error) {
	// A single edit already needs only one output buffer. Keep sjson's exact
	// behavior for it and for inputs outside ojson's compatibility contract.
	if len(v.patches) == 1 || len(rawValues) > 0 || !v.canBatchPatches() {
		return v.applyPatchesSequential(rawValues)
	}

	// Doc borrows the immutable request body only within this call. Materialize
	// once into owned storage; neither Doc nor its borrowed results escape.
	doc := ojson.NewDoc(v.body)
	for _, patch := range v.patches {
		var err error
		if patch.delete {
			err = doc.Delete(patch.path)
		} else {
			err = doc.Set(patch.path, patch.value)
		}
		if err != nil {
			// Doc rejects some edits sjson accepts (e.g. a key under an array).
			// Only scalar values reach here, so retrying runs no marshaler twice.
			return v.applyPatchesSequential(rawValues)
		}
	}
	return doc.Bytes(), nil
}

func (v openAIRequestView) canBatchPatches() bool {
	// Doc indexes members of containers traversed by edits. Bound that scratch
	// metadata independently of body size; a large opaque input is fine, but a
	// dense object must not amplify memory before the output reservation.
	const maxBatchPatches = 16
	if len(v.patches) > maxBatchPatches {
		return false
	}
	for _, patch := range v.patches {
		if !patch.delete {
			switch patch.value.(type) {
			case nil, bool, string, json.Number, int, int8, int16, int32, int64,
				uint, uint8, uint16, uint32, uint64, float32, float64:
			default:
				// Container/custom values could introduce an unbounded object
				// for a later child edit, or run a marshaler twice on fallback.
				return false
			}
		}
		if !isOpenAIBatchPatchPath(patch.path) {
			return false
		}
	}
	for _, ancestor := range v.patches {
		for _, patch := range v.patches {
			// An ancestor edit can replace the checked object or expose a second
			// duplicate key. Keep those batches on the existing path.
			if len(patch.path) > len(ancestor.path) && patch.path[len(ancestor.path)] == '.' &&
				strings.HasPrefix(patch.path, ancestor.path) {
				return false
			}
		}
	}
	body := bytes.TrimSpace(v.body)
	if len(body) == 0 || body[0] != '{' {
		return false
	}
	// Borrow the body rather than copying it into a string. The scans below do
	// not retain results or materialize member maps. Combine root member-count
	// bounding, V06 duplicate/escaped key ambiguity detection, and parent lookup
	// into a single pass over the root object so large opaque fields (e.g. 8 MiB
	// input) are scanned only once.
	view := openAIWSPayloadStringView(body)
	root := ojson.Parse(view)
	if !root.IsObject() {
		return false
	}
	var topKeys [maxBatchPatches]string
	var topVals [maxBatchPatches]ojson.Result
	topCount := 0
	var patchTopIdx [maxBatchPatches]int
	for pi, patch := range v.patches {
		topKey := patch.path
		if dot := strings.IndexByte(topKey, '.'); dot >= 0 {
			topKey = topKey[:dot]
		}
		idx := -1
		for j := 0; j < topCount; j++ {
			if topKeys[j] == topKey {
				idx = j
				break
			}
		}
		if idx < 0 {
			idx = topCount
			topKeys[idx] = topKey
			topCount++
		}
		patchTopIdx[pi] = idx
	}
	const maxMembers = 64
	var seenMask uint16
	members := 0
	rootOK := true
	root.ForEach(func(key, value ojson.Result) bool {
		members++
		if members > maxMembers {
			rootOK = false
			return false
		}
		for j := 0; j < topCount; j++ {
			if key.Str != topKeys[j] {
				continue
			}
			bit := uint16(1) << uint(j)
			if seenMask&bit != 0 || len(key.Raw) != len(topKeys[j])+2 {
				rootOK = false
				return false
			}
			seenMask |= bit
			topVals[j] = value
		}
		return true
	})
	if !rootOK {
		return false
	}
	for pi, patch := range v.patches {
		dot := strings.IndexByte(patch.path, '.')
		if dot < 0 {
			continue
		}
		idx := patchTopIdx[pi]
		if seenMask&(uint16(1)<<uint(idx)) == 0 {
			continue
		}
		cur := topVals[idx]
		rest := patch.path[dot+1:]
		for {
			// sjson/ojson disagree on string/non-object parents, and local V06
			// ambiguity rules require parent containers along edited paths to be
			// small, unambiguous JSON objects.
			if !cur.IsObject() {
				return false
			}
			part, nextRest, nested := strings.Cut(rest, ".")
			var child ojson.Result
			childFound := false
			childMembers := 0
			parentOK := true
			cur.ForEach(func(key, candidate ojson.Result) bool {
				childMembers++
				if childMembers > maxMembers {
					parentOK = false
					return false
				}
				if key.Str != part {
					return true
				}
				if childFound || len(key.Raw) != len(part)+2 {
					parentOK = false
					return false
				}
				childFound = true
				child = candidate
				return true
			})
			if !parentOK {
				return false
			}
			if !nested || !childFound {
				break
			}
			cur, rest = child, nextRest
		}
	}
	// Reject unsuitable shapes before paying for full validation. Only a valid
	// document reaches Doc; both borrowed readers tolerate malformed input.
	return ojson.ValidBytes(body)
}

// isOpenAIBatchPatchPath narrows isSimpleOpenAIRequestPatchPath to what ojson
// and sjson address identically. Production paths are host-owned identifiers;
// queries, array indices, modifiers and non-ASCII keys retain sjson semantics.
func isOpenAIBatchPatchPath(path string) bool {
	start := true
	depth := 1
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c == '.' && !start {
			depth++
			if depth > 4 {
				return false
			}
			start = true
			continue
		}
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(start || c < '0' || c > '9') {
			return false
		}
		start = false
	}
	return !start
}

func (v openAIRequestView) applyPatchesSequential(rawValues [][]byte) ([]byte, error) {
	body := v.body
	for i, patch := range v.patches {
		object := gjson.Parse(openAIWSPayloadStringView(body))
		if !isSimpleOpenAIRequestPatchPath(patch.path) || !canPatchOpenAIRequestPath(object, patch.path) {
			return nil, errors.New("request field requires decoded serialization")
		}
		var err error
		if patch.delete {
			body, err = sjson.DeleteBytes(body, patch.path)
		} else if i < len(rawValues) && rawValues[i] != nil {
			body, err = sjson.SetRawBytes(body, patch.path, rawValues[i])
		} else {
			body, err = sjson.SetBytes(body, patch.path, patch.value)
		}
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// setOpenAIRequestMapPath mirrors the simple dotted-path patches on a decoded
// map. It is only used for fields the raw patcher owns, so a missing parent is
// created as a map just like sjson would.
func setOpenAIRequestMapPath(reqBody map[string]any, path string, value any) {
	path = strings.TrimSpace(path)
	if reqBody == nil || path == "" {
		return
	}
	parts := strings.Split(path, ".")
	current := reqBody
	for _, part := range parts[:len(parts)-1] {
		part = strings.TrimSpace(part)
		if part == "" {
			return
		}
		next, _ := current[part].(map[string]any)
		if next == nil {
			next = map[string]any{}
			current[part] = next
		}
		current = next
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if last != "" {
		current[last] = value
	}
}

func deleteOpenAIRequestMapPath(reqBody map[string]any, path string) {
	path = strings.TrimSpace(path)
	if reqBody == nil || path == "" {
		return
	}
	parts := strings.Split(path, ".")
	current := reqBody
	for _, part := range parts[:len(parts)-1] {
		part = strings.TrimSpace(part)
		if part == "" {
			return
		}
		next, _ := current[part].(map[string]any)
		if next == nil {
			return
		}
		current = next
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if last != "" {
		delete(current, last)
	}
}
