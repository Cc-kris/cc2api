package service

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"time"
	"unicode"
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
	hasBudget := httputil.HasRequestBodyMemoryBudget(ctx)
	// Compute a provable upper bound on the rewritten output without
	// pre-allocating a JSON output buffer (and before invoking any custom
	// json.Marshaler). When an active budget is present, any value without a
	// provable bound is rejected upfront.
	reserved, err := v.estimatePatchReservationForContext(hasBudget)
	if err != nil {
		return nil, err
	}
	if err := httputil.ReserveRequestBodyMemory(ctx, reserved); err != nil {
		return nil, err
	}
	out, err := v.materializePatches()
	if err != nil {
		httputil.ReleaseRequestBodyMemory(ctx, reserved)
		return nil, err
	}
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
	openAIPatchBoundUnsupported
	openAIPatchBoundOverflow
)

var (
	jsonMarshalerType  = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMarshalerType  = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
	jsonRawMessageType = reflect.TypeOf(json.RawMessage(nil))
	jsonNumberType     = reflect.TypeOf(json.Number(""))
	timeTimeType       = reflect.TypeOf(time.Time{})
)

// estimatePatchReservation returns the provable output upper bound assuming an
// active memory budget (rejecting unprovable/opaque/unsupported patch values).
func (v openAIRequestView) estimatePatchReservation() (int64, error) {
	return v.estimatePatchReservationForContext(true)
}

func (v openAIRequestView) estimatePatchReservationForContext(hasBudget bool) (int64, error) {
	total := int64(len(v.body))
	var estimator reflectPatchBoundEstimator
	for _, patch := range v.patches {
		if patch.delete {
			continue
		}
		pathBound, ok := openAIPatchPathUpperBound(patch.path)
		if !ok {
			return 0, httputil.ErrRequestBodyMemoryBudget
		}
		valBound, kind := estimator.estimateAny(patch.value)
		if kind != openAIPatchBoundExact {
			if hasBudget {
				// Never downgrade unprovable/unsupported values (including
				// omitempty func/chan fields, cycles, or opaque marshalers) to
				// 0 under an active budget: encoding/json may skip nil omitempty
				// fields and still allocate later large fields.
				return 0, httputil.ErrRequestBodyMemoryBudget
			}
			// Without an active budget, let sjson/encoding/json invoke custom
			// marshalers or return its native error unchanged.
			valBound = 0
		}
		patchBound, ok := addInt64Checked(pathBound, valBound)
		if !ok {
			return 0, httputil.ErrRequestBodyMemoryBudget
		}
		total, ok = addInt64Checked(total, patchBound)
		if !ok {
			return 0, httputil.ErrRequestBodyMemoryBudget
		}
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

// estimateRawMessageUpperBound computes a provable zero-allocation upper bound
// on encoding/json.compact(dst, v, escape=true): whitespace is stripped, empty
// RawMessage becomes "null" (4 bytes), '<'/'>'/'&' expand by +5 bytes each
// (\u00XX), and UTF-8 U+2028/U+2029 expand by +3 bytes each (\u2028/\u2029).
func estimateRawMessageUpperBound(v []byte) (int64, openAIPatchBoundKind) {
	if len(v) == 0 {
		return 4, openAIPatchBoundExact // "null"
	}
	total := int64(len(v))
	for i := 0; i < len(v); i++ {
		var add int64
		switch v[i] {
		case '<', '>', '&':
			add = 5 // 1 byte -> \u00XX (6 bytes)
		case 0xe2:
			if i+2 < len(v) && v[i+1] == 0x80 && (v[i+2] == 0xa8 || v[i+2] == 0xa9) {
				add = 3 // 3 bytes -> \u2028 / \u2029 (6 bytes)
				i += 2
			}
		}
		if add > 0 {
			var ok bool
			total, ok = addInt64Checked(total, add)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
		}
	}
	return total, openAIPatchBoundExact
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

const reflectPatchCycleDetectAfter = 1000

type reflectPatchCycleKey struct {
	ptr    uintptr
	typ    reflect.Type
	length int
}

type reflectPatchBoundEstimator struct {
	ptrLevel uint
	ptrSeen  map[reflectPatchCycleKey]struct{}
}

func (e *reflectPatchBoundEstimator) estimateAny(value any) (int64, openAIPatchBoundKind) {
	// Zero-allocation fast path for the common Go types used in request patches.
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
		return estimateRawMessageUpperBound(v)
	case time.Time:
		return 39, openAIPatchBoundExact // quoted RFC3339Nano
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
		if len(v) == 0 {
			return 4, openAIPatchBoundExact // "null" or "[]"
		}
		key := reflectPatchCycleKey{ptr: reflect.ValueOf(v).Pointer(), typ: reflect.TypeOf(v), length: len(v)}
		pop, cycle := e.enterContainer(key)
		if cycle {
			return 0, openAIPatchBoundUnsupported
		}
		defer pop()
		total := int64(2) // "[]"
		for i, elem := range v {
			elemBound, kind := e.estimateAny(elem)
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
		if len(v) == 0 {
			return 4, openAIPatchBoundExact // "null" or "{}"
		}
		key := reflectPatchCycleKey{ptr: reflect.ValueOf(v).Pointer(), typ: reflect.TypeOf(v)}
		pop, cycle := e.enterContainer(key)
		if cycle {
			return 0, openAIPatchBoundUnsupported
		}
		defer pop()
		total := int64(2) // "{}"
		first := true
		for k, elem := range v {
			keyBound, ok := jsonStringEncodedLen(k)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			elemBound, kind := e.estimateAny(elem)
			if kind != openAIPatchBoundExact {
				return 0, kind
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
	default:
		return e.estimateReflect(reflect.ValueOf(value))
	}
}

func (e *reflectPatchBoundEstimator) enterContainer(key reflectPatchCycleKey) (func(), bool) {
	e.ptrLevel++
	if e.ptrLevel > reflectPatchCycleDetectAfter {
		if e.ptrSeen == nil {
			e.ptrSeen = make(map[reflectPatchCycleKey]struct{})
		}
		if _, seen := e.ptrSeen[key]; seen {
			e.ptrLevel--
			return nil, true
		}
		e.ptrSeen[key] = struct{}{}
		return func() {
			delete(e.ptrSeen, key)
			e.ptrLevel--
		}, false
	}
	return func() {
		e.ptrLevel--
	}, false
}

func (e *reflectPatchBoundEstimator) estimateReflect(rv reflect.Value) (int64, openAIPatchBoundKind) {
	if !rv.IsValid() {
		return 4, openAIPatchBoundExact
	}
	if rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return 4, openAIPatchBoundExact
		}
		return e.estimateReflect(rv.Elem())
	}
	// A nil pointer never invokes MarshalJSON/MarshalText and encodes as "null".
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return 4, openAIPatchBoundExact
	}

	t := rv.Type()
	// Special-case known bounded standard library types first.
	if t == jsonRawMessageType {
		return estimateRawMessageUpperBound(rv.Bytes())
	}
	if t == timeTimeType {
		return 39, openAIPatchBoundExact
	}
	if t == jsonNumberType {
		s := rv.String()
		if len(s) == 0 {
			return 1, openAIPatchBoundExact
		}
		return int64(len(s)), openAIPatchBoundExact
	}
	if rv.Kind() == reflect.Pointer {
		elemType := t.Elem()
		if elemType == jsonRawMessageType {
			return estimateRawMessageUpperBound(rv.Elem().Bytes())
		}
		if elemType == timeTimeType {
			return 39, openAIPatchBoundExact
		}
	}

	// Match encoding/json's exact custom Marshaler / TextMarshaler dispatch:
	// value receivers apply to any value of type T; pointer receivers apply
	// only when rv is addressable (rv.CanAddr()) or is already a pointer *T.
	if t.Implements(jsonMarshalerType) || t.Implements(textMarshalerType) {
		return 0, openAIPatchBoundUnsupported
	}
	if rv.Kind() != reflect.Pointer && rv.CanAddr() {
		pt := reflect.PointerTo(t)
		if pt.Implements(jsonMarshalerType) || pt.Implements(textMarshalerType) {
			return 0, openAIPatchBoundUnsupported
		}
	}

	switch rv.Kind() {
	case reflect.Bool:
		return 5, openAIPatchBoundExact
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return 20, openAIPatchBoundExact
	case reflect.Float32, reflect.Float64:
		return 24, openAIPatchBoundExact
	case reflect.String:
		n, ok := jsonStringEncodedLen(rv.String())
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		return n, openAIPatchBoundExact
	case reflect.Pointer:
		key := reflectPatchCycleKey{ptr: rv.Pointer(), typ: t}
		pop, cycle := e.enterContainer(key)
		if cycle {
			return 0, openAIPatchBoundUnsupported
		}
		defer pop()
		return e.estimateReflect(rv.Elem())
	case reflect.Slice:
		if rv.IsNil() {
			return 4, openAIPatchBoundExact
		}
		elemType := t.Elem()
		if elemType.Kind() == reflect.Uint8 &&
			!elemType.Implements(jsonMarshalerType) && !elemType.Implements(textMarshalerType) &&
			!reflect.PointerTo(elemType).Implements(jsonMarshalerType) && !reflect.PointerTo(elemType).Implements(textMarshalerType) {
			return estimateBase64JSONStringLen(int64(rv.Len()))
		}
		if rv.Len() == 0 {
			return 2, openAIPatchBoundExact // "[]"
		}
		key := reflectPatchCycleKey{ptr: rv.Pointer(), typ: t, length: rv.Len()}
		pop, cycle := e.enterContainer(key)
		if cycle {
			return 0, openAIPatchBoundUnsupported
		}
		defer pop()
		return e.estimateSequence(rv)
	case reflect.Array:
		return e.estimateSequence(rv)
	case reflect.Map:
		if rv.IsNil() {
			return 4, openAIPatchBoundExact
		}
		if rv.Len() == 0 {
			return 2, openAIPatchBoundExact // "{}"
		}
		key := reflectPatchCycleKey{ptr: rv.Pointer(), typ: t}
		pop, cycle := e.enterContainer(key)
		if cycle {
			return 0, openAIPatchBoundUnsupported
		}
		defer pop()
		return e.estimateMap(rv)
	case reflect.Struct:
		total := int64(2) // "{}"
		fieldCount := 0
		fieldsBound, kind := e.estimateStructFields(rv, &fieldCount)
		if kind != openAIPatchBoundExact {
			return 0, kind
		}
		total, ok := addInt64Checked(total, fieldsBound)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		return total, openAIPatchBoundExact
	default:
		// chan, func, complex64, complex128, unsafe.Pointer
		return 0, openAIPatchBoundUnsupported
	}
}

func (e *reflectPatchBoundEstimator) estimateSequence(rv reflect.Value) (int64, openAIPatchBoundKind) {
	n := rv.Len()
	total := int64(2) // "[]"
	for i := 0; i < n; i++ {
		elemBound, kind := e.estimateReflect(rv.Index(i))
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
}

func (e *reflectPatchBoundEstimator) estimateMap(rv reflect.Value) (int64, openAIPatchBoundKind) {
	keyType := rv.Type().Key()
	keyImplementsText := keyType.Implements(textMarshalerType)
	total := int64(2) // "{}"
	first := true
	iter := rv.MapRange()
	for iter.Next() {
		k := iter.Key()
		var keyBound int64
		if keyType == timeTimeType {
			keyBound = 39
		} else if keyImplementsText {
			return 0, openAIPatchBoundUnsupported
		} else {
			switch k.Kind() {
			case reflect.String:
				var ok bool
				keyBound, ok = jsonStringEncodedLen(k.String())
				if !ok {
					return 0, openAIPatchBoundOverflow
				}
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
				keyBound = 22 // quoted 64-bit integer
			default:
				return 0, openAIPatchBoundUnsupported
			}
		}
		valBound, kind := e.estimateReflect(iter.Value())
		if kind != openAIPatchBoundExact {
			return 0, kind
		}
		overhead := int64(1) // ":"
		if !first {
			overhead = 2 // "," + ":"
		}
		first = false
		entry, ok := addInt64Checked(keyBound, overhead)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		entry, ok = addInt64Checked(entry, valBound)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		total, ok = addInt64Checked(total, entry)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
	}
	return total, openAIPatchBoundExact
}

func (e *reflectPatchBoundEstimator) estimateStructFields(rv reflect.Value, fieldCount *int) (int64, openAIPatchBoundKind) {
	t := rv.Type()
	total := int64(0)
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		isUnexported := sf.PkgPath != ""
		if sf.Anonymous {
			ft := sf.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			// Match encoding/json: ignore embedded fields of unexported non-struct types,
			// while keeping unexported embedded structs (both flattened and explicitly tagged).
			if isUnexported && ft.Kind() != reflect.Struct {
				continue
			}
		} else if isUnexported {
			continue
		}
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		rawName, opts, _ := strings.Cut(tag, ",")
		v1Name := rawName
		if !isValidJSONStructTagName(v1Name) {
			v1Name = ""
		}
		v2Name, v2HasName, v2HasString := parseJSONStructTagV2(tag)
		fv := rv.Field(i)
		if sf.Anonymous && v1Name == "" && !v2HasName {
			embedded := fv
			if embedded.Kind() == reflect.Pointer {
				if embedded.IsNil() {
					continue
				}
				if embedded.Type().Implements(jsonMarshalerType) || embedded.Type().Implements(textMarshalerType) {
					return 0, openAIPatchBoundUnsupported
				}
				key := reflectPatchCycleKey{ptr: embedded.Pointer(), typ: embedded.Type()}
				pop, cycle := e.enterContainer(key)
				if cycle {
					return 0, openAIPatchBoundUnsupported
				}
				embedded = embedded.Elem()
				if embedded.Kind() == reflect.Struct {
					subBound, kind := e.estimateStructFields(embedded, fieldCount)
					pop()
					if kind != openAIPatchBoundExact {
						return 0, kind
					}
					var ok bool
					total, ok = addInt64Checked(total, subBound)
					if !ok {
						return 0, openAIPatchBoundOverflow
					}
					continue
				}
				pop()
			} else if embedded.Kind() == reflect.Struct {
				if embedded.Type().Implements(jsonMarshalerType) || embedded.Type().Implements(textMarshalerType) ||
					(embedded.CanAddr() && (reflect.PointerTo(embedded.Type()).Implements(jsonMarshalerType) || reflect.PointerTo(embedded.Type()).Implements(textMarshalerType))) {
					return 0, openAIPatchBoundUnsupported
				}
				subBound, kind := e.estimateStructFields(embedded, fieldCount)
				if kind != openAIPatchBoundExact {
					return 0, kind
				}
				var ok bool
				total, ok = addInt64Checked(total, subBound)
				if !ok {
					return 0, openAIPatchBoundOverflow
				}
				continue
			}
		}
		name := v1Name
		if name == "" {
			name = sf.Name
		}
		keyBound, ok := jsonStringEncodedLen(name)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		if v2HasName && v2Name != name {
			v2KeyBound, ok := jsonStringEncodedLen(v2Name)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
			if v2KeyBound > keyBound {
				keyBound = v2KeyBound
			}
		}
		valBound, kind := e.estimateReflect(fv)
		if kind != openAIPatchBoundExact {
			return 0, kind
		}
		if hasJSONTagOption(opts, "string") || v2HasString {
			// ",string" wraps scalars in quotes and double-escapes string payloads.
			valBound, ok = mulAddInt64Checked(valBound, 2, 2)
			if !ok {
				return 0, openAIPatchBoundOverflow
			}
		}
		overhead := int64(1) // ":"
		if *fieldCount > 0 {
			overhead = 2 // "," + ":"
		}
		*fieldCount++
		entry, ok := addInt64Checked(keyBound, overhead)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		entry, ok = addInt64Checked(entry, valBound)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
		total, ok = addInt64Checked(total, entry)
		if !ok {
			return 0, openAIPatchBoundOverflow
		}
	}
	return total, openAIPatchBoundExact
}

func hasJSONTagOption(opts, target string) bool {
	for opts != "" {
		var opt string
		opt, opts, _ = strings.Cut(opts, ",")
		if opt == target {
			return true
		}
	}
	return false
}

// isValidJSONStructTagName matches encoding/json's isValidTag rule so invalid
// struct tag names (such as ones containing quotes or backslashes) fall back to
// Go field names or anonymous struct flattening just like encoding/json.
func isValidJSONStructTagName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c):
			// Backslash and quote chars are reserved, but
			// otherwise any punctuation chars are allowed
			// in a tag name.
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			return false
		}
	}
	return true
}

// parseJSONStructTagV2 mirrors Go 1.27+ encoding/json/v2's parseFieldOptions
// name and ,string option parsing under DefaultOptionsV1 (which ignores
// malformed-tag errors). Taking the conservative upper bound across both v1
// (isValidJSONStructTagName) and v2 ensures we never underestimate under either
// !goexperiment.jsonv2 or goexperiment.jsonv2.
func parseJSONStructTagV2(tag string) (name string, hasName bool, hasString bool) {
	if len(tag) > 0 && !strings.HasPrefix(tag, ",") {
		n := len(tag) - len(strings.TrimLeftFunc(tag, func(r rune) bool {
			return !strings.ContainsRune(",\\'\"`", r)
		}))
		parsed := tag[:n]
		ok := true
		if !strings.HasPrefix(tag[n:], ",") && len(parsed) != len(tag) {
			parsed, n, ok = consumeJSONv2TagOption(tag)
		}
		if ok {
			hasName = true
			name = parsed
		}
		tag = tag[n:]
	}

	for len(tag) > 0 {
		if tag[0] == ',' {
			tag = tag[1:]
			if len(tag) == 0 {
				break
			}
		}
		opt, n, _ := consumeJSONv2TagOption(tag)
		if n == 0 {
			if tag[0] == ',' {
				continue
			}
			break
		}
		tag = tag[n:]
		switch opt {
		case "case", "format":
			if strings.HasPrefix(tag, ":") {
				tag = tag[1:]
				if _, n, ok := consumeJSONv2TagOption(tag); ok {
					tag = tag[n:]
				}
			}
		case "string":
			hasString = true
		}
	}
	return name, hasName, hasString
}

func consumeJSONv2TagOption(in string) (string, int, bool) {
	i := strings.IndexByte(in, ',')
	if i < 0 {
		i = len(in)
	}
	r, _ := utf8.DecodeRuneInString(in)
	if r == '_' || unicode.IsLetter(r) {
		n := len(in) - len(strings.TrimLeftFunc(in, isJSONv2TagIdentRune))
		return in[:n], n, true
	}
	return in[:i], i, false
}

func isJSONv2TagIdentRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

func mulAddInt64Checked(a, mul, add int64) (int64, bool) {
	if a < 0 || mul < 0 || add < 0 {
		return 0, false
	}
	if mul > 0 && a > math.MaxInt64/mul {
		return 0, false
	}
	return addInt64Checked(a*mul, add)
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

func (v openAIRequestView) materializePatches() ([]byte, error) {
	// A single edit already needs only one output buffer. Keep sjson's exact
	// behavior for it and for inputs outside ojson's compatibility contract.
	if len(v.patches) == 1 || !v.canBatchPatches() {
		return v.applyPatchesSequential()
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
			return v.applyPatchesSequential()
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

func (v openAIRequestView) applyPatchesSequential() ([]byte, error) {
	body := v.body
	for _, patch := range v.patches {
		object := gjson.Parse(openAIWSPayloadStringView(body))
		if !isSimpleOpenAIRequestPatchPath(patch.path) || !canPatchOpenAIRequestPath(object, patch.path) {
			return nil, errors.New("request field requires decoded serialization")
		}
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
