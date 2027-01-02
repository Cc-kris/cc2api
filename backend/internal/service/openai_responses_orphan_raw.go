package service

import (
	"strings"

	"github.com/tidwall/gjson"
)

// sanitizeOpenAIResponsesOrphanToolOutputsBody keeps unchanged items as raw
// spans and rebuilds input once only when an orphan output is present.
func sanitizeOpenAIResponsesOrphanToolOutputsBody(body []byte) ([]byte, bool, error) {
	if !openAIResponsesInputMayNeedOrphanCleanupWithOptions(body, false) {
		return body, false, nil
	}
	root := parseRawJSONView(body)
	input := root.Get("input")
	if !input.IsArray() {
		return body, false, nil
	}
	if !root.IsObject() || !gjson.ValidBytes(body) || hasDuplicateJSONObjectKeys(root) {
		return body, false, nil // Preserve the existing decoder's behavior on ambiguous objects.
	}
	type parsedItem struct {
		raw                   string
		typ, callID, id, name string
		object                bool
	}
	items := make([]parsedItem, 0, len(input.Array()))
	outputIDs, references := make(map[string]struct{}), make(map[string]struct{})
	needsCleanup := false
	input.ForEach(func(_, item gjson.Result) bool {
		p := parsedItem{raw: item.Raw, object: item.IsObject()}
		if p.object {
			if hasDuplicateJSONObjectKeys(item) {
				return false
			}
			p.typ = strings.TrimSpace(item.Get("type").String())
			p.callID = strings.TrimSpace(item.Get("call_id").String())
			p.id = strings.TrimSpace(item.Get("id").String())
			p.name = strings.TrimSpace(item.Get("name").String())
			if isCodexToolCallContextItemType(p.typ) && p.callID == "" {
				p.callID = p.id
			}
			if isCodexToolCallContextItemType(p.typ) && p.callID != "" {
				outputIDs[p.callID] = struct{}{}
			}
			if p.typ == "item_reference" && p.id != "" {
				references[p.id] = struct{}{}
			}
			if isCodexToolCallOutputItemType(p.typ) {
				needsCleanup = true
			}
		}
		items = append(items, p)
		return true
	})
	if len(items) != len(input.Array()) || !needsCleanup {
		return body, false, nil
	}
	filtered := make([]string, 0, len(items))
	changed := false
	for _, item := range items {
		if !item.object || !isCodexToolCallOutputItemType(item.typ) {
			filtered = append(filtered, item.raw)
			continue
		}
		// Named function_call_output is an externally supplied standalone input, not a result.
		if item.typ == "function_call_output" && item.callID == "" && item.name != "" {
			filtered = append(filtered, item.raw)
			continue
		}
		_, hasCall := outputIDs[item.callID]
		_, hasReference := references[item.callID]
		if item.callID != "" && (hasCall || hasReference) {
			filtered = append(filtered, item.raw)
			continue
		}
		changed = true
	}
	if !changed {
		return body, false, nil
	}
	// Keep each item's original number spelling and whitespace; only delimiters are normalized.
	return replaceOpenAIRawInput(body, input, filtered), true, nil
}
