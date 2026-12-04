package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unsafe"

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

func (v openAIRequestView) HasPatches() bool {
	return !v.patchesDisabled && len(v.patches) > 0
}

func (v openAIRequestView) ApplyPatches() ([]byte, error) {
	if v.patchesDisabled || len(v.patches) == 0 {
		return nil, errors.New("openai request patches disabled")
	}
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
