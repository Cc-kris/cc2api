package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// normalizeGrokAgentMessages converts Codex delegation history into user messages
// that xAI's Responses decoder accepts. Other history items keep their order.
func normalizeGrokAgentMessages(body []byte) ([]byte, error) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() || (!strings.Contains(input.Raw, `agent_message`) && !strings.Contains(input.Raw, `\u`)) {
		return body, nil
	}

	items := input.Array()
	filtered := make([]json.RawMessage, 0, len(items))
	changed := false
	for _, item := range items {
		if item.Get("type").String() != "agent_message" {
			filtered = append(filtered, json.RawMessage(item.Raw))
			continue
		}
		changed = true
		text := apicompat.AgentMessageText(json.RawMessage(item.Get("content").Raw))
		if text == "" {
			continue
		}
		message, err := json.Marshal(map[string]string{"type": "message", "role": "user", "content": text})
		if err != nil {
			return nil, err
		}
		filtered = append(filtered, message)
	}
	if !changed {
		return body, nil
	}
	encoded, err := json.Marshal(filtered)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "input", encoded)
}

// normalizeGrokReplayCallIDs repairs missing call_id fields before the client
// tool adapter can rewrite item IDs. Explicit outputs reserve their matches
// before anonymous outputs consume the remaining calls in history order.
func normalizeGrokReplayCallIDs(body []byte) ([]byte, error) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() || (!strings.Contains(input.Raw, "_call") && !strings.Contains(input.Raw, "_output") && !strings.Contains(input.Raw, `\u`)) {
		return body, nil
	}
	items := input.Array()
	type replayItem struct {
		index int
		kind  string
	}
	var calls, outputs []replayItem
	used := make(map[string]struct{})
	needsRepair := false
	for i, item := range items {
		kind := item.Get("type").String()
		if isLegacyGrokToolReply(item) {
			kind = "function_call_output"
		}
		if kind == "function_call_output" && strings.TrimSpace(item.Get("name").String()) != "" &&
			strings.TrimSpace(item.Get("call_id").String()) == "" &&
			strings.TrimSpace(item.Get("tool_call_id").String()) == "" &&
			strings.TrimSpace(item.Get("id").String()) == "" {
			// A named standalone input is not a reply to an earlier call.
			continue
		}
		family := strings.TrimSuffix(strings.TrimSuffix(kind, "_output"), "_call")
		entry := replayItem{index: i, kind: family}
		switch kind {
		case "function_call", "custom_tool_call", "tool_search_call":
			calls = append(calls, entry)
			needsRepair = needsRepair || strings.TrimSpace(item.Get("id").String()) != ""
		case "function_call_output", "custom_tool_call_output", "tool_search_output":
			outputs = append(outputs, entry)
		default:
			continue
		}
		needsRepair = needsRepair || strings.TrimSpace(item.Get("call_id").String()) == ""
		for _, field := range []string{"call_id", "tool_call_id", "id"} {
			if id := strings.TrimSpace(item.Get(field).String()); id != "" {
				used[id] = struct{}{}
			}
		}
	}
	if !needsRepair {
		return body, nil
	}
	var nextID int
	freshID := func() string {
		for {
			nextID++
			id := fmt.Sprintf("grok_replay_call_%d", nextID)
			if _, exists := used[id]; !exists {
				used[id] = struct{}{}
				return id
			}
		}
	}
	explicitID := func(item gjson.Result) string {
		return firstNonEmpty(strings.TrimSpace(item.Get("call_id").String()), strings.TrimSpace(item.Get("tool_call_id").String()))
	}
	type replayKey struct {
		kind string
		id   string
	}
	resolved := make(map[int]string)
	canonical := make(map[replayKey]bool)
	aliases := make(map[replayKey]string)
	for _, call := range calls {
		item := items[call.index]
		id := explicitID(item)
		if id == "" {
			id = freshID()
		}
		resolved[call.index] = id
		canonical[replayKey{call.kind, id}] = true
		if alias := strings.TrimSpace(item.Get("id").String()); alias != "" {
			key := replayKey{call.kind, alias}
			if prior, ok := aliases[key]; ok && prior != id {
				aliases[key] = "" // ambiguous item ID
			} else {
				aliases[key] = id
			}
		}
	}
	consumed := make(map[replayKey]bool)
	var anonymous []replayItem
	for _, output := range outputs {
		item := items[output.index]
		id := explicitID(item)
		if id == "" {
			alias := strings.TrimSpace(item.Get("id").String())
			if alias == "" {
				anonymous = append(anonymous, output)
				continue
			}
			id = aliases[replayKey{output.kind, alias}]
			if id == "" {
				id = freshID() // unknown or ambiguous alias remains unpaired
			}
		} else if key := (replayKey{output.kind, id}); !canonical[key] {
			if alias, known := aliases[key]; known {
				id = alias
				if id == "" {
					id = freshID()
				}
			}
		}
		resolved[output.index] = id
		consumed[replayKey{output.kind, id}] = true
	}
	remaining := make(map[string][]string)
	for _, call := range calls {
		id := resolved[call.index]
		if key := (replayKey{call.kind, id}); !consumed[key] {
			remaining[call.kind] = append(remaining[call.kind], id)
			consumed[key] = true
		}
	}
	for _, output := range anonymous {
		ids := remaining[output.kind]
		if len(ids) == 0 {
			resolved[output.index] = freshID()
			continue
		}
		resolved[output.index] = ids[0]
		remaining[output.kind] = ids[1:]
	}

	patched := make([]json.RawMessage, len(items))
	changed := false
	for i, item := range items {
		patched[i] = json.RawMessage(item.Raw)
		if id, ok := resolved[i]; ok && strings.TrimSpace(item.Get("call_id").String()) != id {
			updated, err := sjson.SetBytes(patched[i], "call_id", id)
			if err != nil {
				return nil, err
			}
			for _, alias := range []string{"id", "tool_call_id"} {
				updated, err = sjson.DeleteBytes(updated, alias)
				if err != nil {
					return nil, err
				}
			}
			patched[i] = updated
			changed = true
		}
	}
	if !changed {
		return body, nil
	}
	encoded, err := json.Marshal(patched)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "input", encoded)
}

func isLegacyGrokToolReply(item gjson.Result) bool {
	kind := item.Get("type").String()
	return (kind == "" || kind == "message") && item.Get("role").String() == "tool" &&
		(strings.TrimSpace(item.Get("call_id").String()) != "" || strings.TrimSpace(item.Get("tool_call_id").String()) != "")
}

// normalizeGrokModelInputReplay runs after tool images are lifted. Grok's
// ModelInput accepts function arguments and results as strings. Wrap raw JSON
// directly so large numbers and nulls inside those values are preserved.
// Message normalization is specific to native history. Chat and Messages
// adapters already emit their own message shapes, including reasoning text.
func normalizeGrokModelInputReplay(body []byte, nativeHistory bool) ([]byte, error) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() || (!nativeHistory && !strings.Contains(input.Raw, "function_call") &&
		!strings.Contains(input.Raw, "call_id") && !strings.Contains(input.Raw, `\u`)) {
		return body, nil
	}
	var items []json.RawMessage
	rawItems := input.Array()
	appendItem := func(index int, updated string) {
		if items == nil && updated != rawItems[index].Raw {
			items = make([]json.RawMessage, 0, len(rawItems))
			for _, prior := range rawItems[:index] {
				items = append(items, json.RawMessage(prior.Raw))
			}
		}
		if items != nil && updated != "" {
			items = append(items, json.RawMessage(updated))
		}
	}
	for i, item := range rawItems {
		kind := item.Get("type").String()
		role := item.Get("role").String()
		if nativeHistory && (!item.IsObject() || kind == "text" || kind == "input_text" || kind == "output_text") {
			text := ""
			if item.Type == gjson.String {
				text = item.String()
			} else if item.IsObject() && item.Get("text").Type == gjson.String {
				text = strings.TrimSpace(item.Get("text").String())
			}
			if strings.TrimSpace(text) == "" {
				appendItem(i, "")
				continue
			}
			message, err := json.Marshal(map[string]string{"type": "message", "role": firstNonEmpty(role, "user"), "content": text})
			if err != nil {
				return nil, err
			}
			appendItem(i, string(message))
			continue
		}
		updated := item.Raw
		var rewriteErr error
		set := func(key, value string) {
			if rewriteErr == nil {
				updated, rewriteErr = sjson.Set(updated, key, value)
			}
		}
		remove := func(key string) {
			if rewriteErr == nil && item.Get(key).Exists() {
				updated, rewriteErr = sjson.Delete(updated, key)
			}
		}
		legacy := isLegacyGrokToolReply(item)
		if nativeHistory && !legacy {
			if kind == "" && (role == "system" || role == "developer" || role == "user" || role == "assistant") {
				kind = "message"
				set("type", kind)
			}
			if kind == "message" && role == "" {
				set("role", "user")
			}
			if shouldStripOpenAIResponsesNonPairCallID(kind) {
				remove("call_id")
			}
		}
		switch {
		case nativeHistory && kind == "message" && !legacy:
			content := item.Get("content")
			filtered, keep := filterGrokReplayMessageContent(content)
			if !keep {
				appendItem(i, "")
				continue
			}
			if filtered != content.Raw && rewriteErr == nil {
				updated, rewriteErr = sjson.SetRaw(updated, "content", filtered)
				content = gjson.Parse(filtered)
			}
			id := strings.TrimSpace(item.Get("id").String())
			status := strings.TrimSpace(item.Get("status").String())
			if role == "assistant" && (id == "" || status == "") {
				if text, ok := grokReplayAssistantPlainText(content); ok {
					set("content", text)
				}
				remove("id")
				remove("status")
			}
		case nativeHistory && kind == "reasoning":
			remove("status")
		case kind == "function_call":
			args := item.Get("arguments")
			if nested := item.Get("function"); nested.IsObject() {
				if name := nested.Get("name"); item.Get("name").Type == gjson.Null && name.Type == gjson.String {
					set("name", name.String())
				}
				if args.Type == gjson.Null {
					args = nested.Get("arguments")
				}
				remove("function")
			}
			if args.Type != gjson.Null && (args.Type != gjson.String || item.Get("arguments").Type == gjson.Null) {
				set("arguments", args.String())
			}
		case kind == "function_call_output" || legacy:
			value := item.Get("output")
			if value.Type == gjson.Null {
				value = item.Get("content")
			}
			if value.Type != gjson.Null && (value.Type != gjson.String || item.Get("output").Type == gjson.Null) {
				set("output", value.String())
			}
			if legacy {
				set("type", "function_call_output")
				set("call_id", firstNonEmpty(strings.TrimSpace(item.Get("call_id").String()), strings.TrimSpace(item.Get("tool_call_id").String())))
				remove("role")
				remove("tool_call_id")
			}
			if value.Type != gjson.Null {
				remove("content")
			}
		}
		if rewriteErr != nil {
			return nil, rewriteErr
		}
		appendItem(i, updated)
	}
	if items == nil {
		return body, nil
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "input", encoded)
}

// Keep raw JSON for retained parts so filtering cannot round large numbers or
// change opaque fields supplied by the client.
func filterGrokReplayMessageContent(content gjson.Result) (string, bool) {
	if content.Type == gjson.Null {
		return "", false
	}
	if content.Type == gjson.String {
		return content.Raw, strings.TrimSpace(content.String()) != ""
	}
	if !content.IsArray() {
		return content.Raw, true
	}
	parts := content.Array()
	var kept []string
	for i, part := range parts {
		if grokReplayMessagePartUsable(part) {
			if kept != nil {
				kept = append(kept, part.Raw)
			}
			continue
		}
		if kept == nil {
			kept = make([]string, 0, len(parts)-1)
			for _, prior := range parts[:i] {
				kept = append(kept, prior.Raw)
			}
		}
	}
	if kept == nil {
		return content.Raw, len(parts) != 0
	}
	return "[" + strings.Join(kept, ",") + "]", len(kept) != 0
}

func grokReplayMessagePartUsable(part gjson.Result) bool {
	if part.Type == gjson.String {
		return strings.TrimSpace(part.String()) != ""
	}
	switch strings.ToLower(strings.TrimSpace(part.Get("type").String())) {
	case "text", "input_text", "output_text":
		text := part.Get("text")
		return text.Type == gjson.String && strings.TrimSpace(text.String()) != ""
	case "image_url", "input_image":
		for _, key := range []string{"file_id", "file_data"} {
			value := part.Get(key)
			if value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
				return true
			}
		}
		imageURL := part.Get("image_url")
		if imageURL.Type == gjson.Null {
			imageURL = part.Get("file_url")
		}
		if imageURL.IsObject() {
			imageURL = imageURL.Get("url")
		}
		if imageURL.Type != gjson.String {
			return false
		}
		url := strings.TrimSpace(imageURL.String())
		return url != "" && !isEmptyBase64DataURI(url)
	default:
		return true
	}
}

func grokReplayAssistantPlainText(content gjson.Result) (string, bool) {
	if !content.IsArray() {
		return "", false
	}
	var text strings.Builder
	for _, part := range content.Array() {
		if !strings.EqualFold(strings.TrimSpace(part.Get("type").String()), "output_text") || part.Get("text").Type != gjson.String {
			return "", false
		}
		text.WriteString(part.Get("text").String())
	}
	value := text.String()
	return value, strings.TrimSpace(value) != ""
}

// grokToolOutputImage is one media attachment lifted out of a Grok tool reply.
type grokToolOutputImage struct {
	callID string
	url    string
}

// liftGrokResponsesToolOutputImages preserves images that Grok clients attach
// to function_call_output items. xAI's ModelInput requires function_call_output
// output to be a string, so the media parts must be removed from the output and
// re-emitted in one following user message. This keeps the tool replies
// consecutive and the image visible to the model.
func liftGrokResponsesToolOutputImages(body []byte) ([]byte, error) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, nil
	}
	if !strings.Contains(input.Raw, `"images"`) && !strings.Contains(input.Raw, `"image"`) &&
		!strings.Contains(input.Raw, `"image_url"`) && !strings.Contains(input.Raw, `"input_image"`) &&
		!strings.Contains(input.Raw, `\u`) {
		return body, nil
	}

	var items []any
	decoder := json.NewDecoder(strings.NewReader(input.Raw))
	decoder.UseNumber()
	if err := decoder.Decode(&items); err != nil {
		return nil, fmt.Errorf("decode Grok Responses input for tool-output images: %w", err)
	}

	filtered := make([]any, 0, len(items))
	pending := make([]grokToolOutputImage, 0)
	flush := func() {
		filtered = appendGrokToolOutputImageMessage(filtered, pending)
		pending = pending[:0]
	}
	changed := false
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			flush()
			filtered = append(filtered, rawItem)
			continue
		}
		if !isGrokToolOutputItem(item) {
			flush()
			filtered = append(filtered, item)
			continue
		}
		callID := firstNonEmpty(
			strings.TrimSpace(grokStringValue(item["call_id"])),
			strings.TrimSpace(grokStringValue(item["tool_call_id"])),
			strings.TrimSpace(grokStringValue(item["id"])),
		)
		images := extractGrokToolOutputImages(item, callID)
		if len(images) > 0 {
			changed = true
			pending = append(pending, images...)
		}
		filtered = append(filtered, item)
	}
	flush()
	if !changed {
		return body, nil
	}

	encoded, err := json.Marshal(filtered)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "input", encoded)
}

func isGrokToolOutputItem(item map[string]any) bool {
	if grokStringValue(item["type"]) == "function_call_output" {
		return true
	}
	role := strings.ToLower(strings.TrimSpace(grokStringValue(item["role"])))
	return role == "tool" || role == "function"
}

// extractGrokToolOutputImages rewrites a reply only when it has valid media
// to lift. Read the canonical output before falling back to legacy fields.
func extractGrokToolOutputImages(item map[string]any, callID string) []grokToolOutputImage {
	output := item["output"]
	if output == nil {
		output = item["content"]
	}
	if output == nil {
		output = item["results"]
	}
	remaining, nested := stripGrokToolOutputImageParts(output, callID)
	images := append(grokToolOutputAttachments(item["images"], callID), nested...)
	if len(images) == 0 {
		return nil
	}

	item["type"] = "function_call_output"
	if callID != "" {
		item["call_id"] = callID
	}
	item["output"] = grokToolOutputText(remaining)
	for _, field := range []string{"images", "content", "results", "role", "tool_call_id"} {
		delete(item, field)
	}
	return images
}

func grokToolOutputAttachments(value any, callID string) []grokToolOutputImage {
	attachments, _ := value.([]any)
	var images []grokToolOutputImage
	for _, attachment := range attachments {
		if url := grokToolOutputImageURL(attachment); url != "" && !isEmptyBase64DataURI(url) {
			images = append(images, grokToolOutputImage{callID: callID, url: url})
		}
	}
	return images
}

// stripGrokToolOutputImageParts visits the structured output fields in wire
// order and preserves arbitrary fields in the tool's result object.
func stripGrokToolOutputImageParts(value any, callID string) (any, []grokToolOutputImage) {
	switch typed := value.(type) {
	case []any:
		filtered := make([]any, 0, len(typed))
		var images []grokToolOutputImage
		for _, part := range typed {
			stripped, nested := stripGrokToolOutputImageParts(part, callID)
			images = append(images, nested...)
			if stripped != nil {
				filtered = append(filtered, stripped)
			}
		}
		if len(filtered) == 0 && len(typed) != 0 {
			return nil, images
		}
		return filtered, images
	case map[string]any:
		switch strings.ToLower(strings.TrimSpace(grokStringValue(typed["type"]))) {
		case "image", "image_url", "input_image":
			if url := grokToolOutputImageURL(typed); url != "" && !isEmptyBase64DataURI(url) {
				return nil, []grokToolOutputImage{{callID: callID, url: url}}
			}
			return nil, nil
		}
		clean := make(map[string]any, len(typed))
		for key, child := range typed {
			clean[key] = child
		}
		var images []grokToolOutputImage
		if attachments, ok := typed["images"].([]any); ok {
			images = grokToolOutputAttachments(attachments, callID)
			delete(clean, "images")
		}
		for _, field := range []string{"content", "output", "results"} {
			child, exists := typed[field]
			if !exists || child == nil {
				continue
			}
			stripped, nested := stripGrokToolOutputImageParts(child, callID)
			images = append(images, nested...)
			if stripped == nil {
				delete(clean, field)
			} else {
				clean[field] = stripped
			}
		}
		if len(clean) == 0 && len(typed) != 0 {
			return nil, images
		}
		return clean, images
	default:
		return value, nil
	}
}

func grokToolOutputImageURL(value any) string {
	switch image := value.(type) {
	case string:
		return strings.TrimSpace(image)
	case map[string]any:
		for _, field := range []string{"url", "image_url", "file_url"} {
			switch typed := image[field].(type) {
			case string:
				if url := strings.TrimSpace(typed); url != "" {
					return url
				}
			case map[string]any:
				if url := strings.TrimSpace(grokStringValue(typed["url"])); url != "" {
					return url
				}
			}
		}
	}
	return ""
}

// grokToolOutputText emits the string required by xAI ModelInput.
func grokToolOutputText(value any) string {
	const emptyOutput = "(empty)"
	switch typed := value.(type) {
	case nil:
		return emptyOutput
	case string:
		if strings.TrimSpace(typed) == "" {
			return emptyOutput
		}
		return typed
	}
	parts, ok := value.([]any)
	if !ok || len(parts) == 0 {
		return grokJSONString(value)
	}
	texts := make([]string, 0, len(parts))
	for _, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			return grokJSONString(value)
		}
		switch strings.ToLower(strings.TrimSpace(grokStringValue(part["type"]))) {
		case "text", "input_text", "output_text":
		default:
			return grokJSONString(value)
		}
		if text := strings.TrimSpace(grokStringValue(part["text"])); text != "" {
			texts = append(texts, text)
		}
	}
	if len(texts) == 0 {
		return emptyOutput
	}
	return strings.Join(texts, "\n")
}

func grokJSONString(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func grokStringValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func appendGrokToolOutputImageMessage(items []any, images []grokToolOutputImage) []any {
	if len(images) == 0 {
		return items
	}
	content := make([]any, 0, len(images)*2)
	lastCallID := ""
	for _, image := range images {
		if image.callID != lastCallID {
			content = append(content, map[string]any{
				"type": "input_text",
				"text": fmt.Sprintf("[Tool output media for call %s]", image.callID),
			})
			lastCallID = image.callID
		}
		content = append(content, map[string]any{
			"type":      "input_image",
			"image_url": image.url,
		})
	}
	return append(items, map[string]any{
		"type":    "message",
		"role":    "user",
		"content": content,
	})
}
