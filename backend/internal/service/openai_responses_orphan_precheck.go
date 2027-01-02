package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
)

// openAIResponsesInputMayNeedOrphanCleanup only proves that cleanup is a no-op.
// Possible outputs still use the existing decoder and sanitizer, including its
// named standalone outputs, call/id fallback and item-reference rules. All byte
// spans below borrow the immutable request only for this synchronous call.
func openAIResponsesInputMayNeedOrphanCleanup(body []byte) bool {
	return openAIResponsesInputMayNeedOrphanCleanupWithOptions(body, true)
}

func openAIResponsesInputMayNeedOrphanCleanupWithOptions(body []byte, respectPreviousResponseID bool) bool {
	// Use Get directly: Parse(...).Get(...) differs from GetBytes on malformed
	// prefixes, where the old gate can still find an input and invoke the decoder.
	input := gjson.Get(openAIWSPayloadStringView(body), "input")
	if !input.IsArray() {
		return false
	}
	if !json.Valid(body) {
		// Preserve the existing decoder's malformed/trailing-JSON error path.
		return true
	}
	if body[skipOpenAIWSJSONSpace(body, 0)] != '{' || input.Index <= 0 || input.Index > len(body)-len(input.Raw) {
		return true
	}

	hasPreviousResponseID := false
	inputSeen, previousResponseIDSeen := false, false
	if !visitOpenAIResponsesOrphanPrecheckFields(body, func(key, value []byte) bool {
		switch string(key) {
		case `"input"`:
			if inputSeen {
				return false
			}
			inputSeen = true
		case `"previous_response_id"`:
			if !respectPreviousResponseID {
				return true
			}
			if previousResponseIDSeen {
				return false
			}
			previousResponseIDSeen = true
			if value[0] == '"' {
				if bytes.IndexByte(value, '\\') >= 0 {
					return false
				}
				hasPreviousResponseID = len(bytes.TrimSpace(value[1:len(value)-1])) != 0
			}
		}
		return true
	}) {
		// GJSON selects first duplicate keys; encoding/json selects the last.
		// Escaped keys and duplicate relevant keys conservatively use the latter.
		return true
	}
	if respectPreviousResponseID && hasPreviousResponseID {
		return false
	}

	rawInput := body[input.Index : input.Index+len(input.Raw)]
	for i := 1; ; {
		i = skipOpenAIWSJSONSpace(rawInput, i)
		if rawInput[i] == ']' {
			return false
		}
		start := i
		switch rawInput[i] {
		case '{', '[', '"':
			i = skipOpenAIWSJSONValue(rawInput, i)
		default:
			// The shared object-value scanner stops at '}', whereas scalar
			// array members end at ']'. No scalar item can contain a tool output.
			for rawInput[i] != ',' && rawInput[i] != ']' {
				i++
			}
		}
		if rawInput[start] == '{' {
			typeSeen := false
			if !visitOpenAIResponsesOrphanPrecheckFields(rawInput[start:i], func(key, value []byte) bool {
				if string(key) != `"type"` {
					return true
				}
				if typeSeen {
					return false
				}
				typeSeen = true
				if value[0] != '"' {
					return true
				}
				if bytes.IndexByte(value, '\\') >= 0 {
					return false
				}
				// value is an already-validated unescaped JSON string literal.
				return !isCodexToolCallOutputItemType(openAIWSPayloadStringView(value[1 : len(value)-1]))
			}) {
				return true
			}
		}
		i = skipOpenAIWSJSONSpace(rawInput, i)
		if rawInput[i] == ',' {
			i++
		}
	}
}

// sanitizeOpenAIResponsesOrphanCompatBody runs after the zero-alloc precheck
// signals that orphan cleanup (or malformed-JSON validation) may be needed in
// WS/passthrough compatibility mode. Unambiguous valid requests delegate to
// sanitizeOpenAIResponsesOrphanToolOutputsBody to keep unrelated items
// byte-identical; escaped/duplicate keys or malformed JSON fall back to
// decodeOpenAIJSONUseNumber + sanitizeOpenAIResponsesOrphanToolOutputs so
// last-key semantics and decoder errors are preserved.
func sanitizeOpenAIResponsesOrphanCompatBody(body []byte) ([]byte, bool, error) {
	if openAIResponsesOrphanCanUseRawSanitizer(body) {
		return sanitizeOpenAIResponsesOrphanToolOutputsBody(body)
	}
	var reqBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &reqBody); err != nil {
		return body, false, fmt.Errorf("normalize websocket Responses body: %w", err)
	}
	input, ok := reqBody["input"].([]any)
	if !ok {
		return body, false, nil
	}
	if !sanitizeOpenAIResponsesOrphanToolOutputs(
		reqBody,
		input,
		strings.TrimSpace(firstNonEmptyString(reqBody["previous_response_id"])) != "",
	) {
		return body, false, nil
	}
	next, err := marshalOpenAIUpstreamJSON(reqBody)
	if err != nil {
		return body, false, fmt.Errorf("serialize normalized websocket Responses body: %w", err)
	}
	return next, true, nil
}

func openAIResponsesOrphanCanUseRawSanitizer(body []byte) bool {
	if !json.Valid(body) {
		return false
	}
	start := skipOpenAIWSJSONSpace(body, 0)
	if start >= len(body) || body[start] != '{' {
		return false
	}
	// Reject any escaped keys at top level or duplicate keys or non-empty previous_response_id.
	hasPrev := false
	if !visitOpenAIResponsesOrphanPrecheckFields(body, func(key, value []byte) bool {
		if string(key) == `"previous_response_id"` && value[0] == '"' {
			if bytes.IndexByte(value, '\\') >= 0 || len(bytes.TrimSpace(value[1:len(value)-1])) != 0 {
				hasPrev = true
				return false
			}
		}
		return true
	}) || hasPrev {
		return false
	}
	root := gjson.Parse(openAIWSPayloadStringView(body))
	if !root.IsObject() || hasDuplicateJSONObjectKeys(root) {
		return false
	}
	input := root.Get("input")
	if !input.IsArray() {
		return false
	}
	clean := true
	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		if hasDuplicateJSONObjectKeys(item) {
			clean = false
			return false
		}
		if item.Index < 0 || item.Index+len(item.Raw) > len(body) {
			clean = false
			return false
		}
		// Reject escaped keys in input item objects so encoding/json handles them.
		itemBytes := body[item.Index : item.Index+len(item.Raw)]
		if !visitOpenAIResponsesOrphanPrecheckFields(itemBytes, func(_, _ []byte) bool { return true }) {
			clean = false
			return false
		}
		return true
	})
	return clean
}

// visitOpenAIResponsesOrphanPrecheckFields visits an already-validated object
// without materializing unrelated strings (including large escaped content).
// Escaped keys are deliberately left to the full decoder rather than decoded
// into potentially request-sized temporary strings here.
func visitOpenAIResponsesOrphanPrecheckFields(object []byte, visit func(key, value []byte) bool) bool {
	i := skipOpenAIWSJSONSpace(object, 0) + 1
	for {
		i = skipOpenAIWSJSONSpace(object, i)
		if object[i] == '}' {
			return true
		}
		keyStart := i
		keyEnd := scanOpenAIWSJSONString(object, i)
		key := object[keyStart:keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			return false
		}
		i = skipOpenAIWSJSONSpace(object, keyEnd) + 1 // Valid JSON guarantees ':'.
		valueStart := skipOpenAIWSJSONSpace(object, i)
		i = skipOpenAIWSJSONValue(object, valueStart)
		if !visit(key, bytes.TrimSpace(object[valueStart:i])) {
			return false
		}
		i = skipOpenAIWSJSONSpace(object, i)
		if object[i] == ',' {
			i++
		}
	}
}

func skipOpenAIWSJSONSpace(payload []byte, i int) int {
	for i < len(payload) {
		switch payload[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanOpenAIWSJSONString(payload []byte, i int) int {
	for i++; i < len(payload); i++ {
		switch payload[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(payload)
}

func skipOpenAIWSJSONValue(payload []byte, i int) int {
	if payload[i] == '"' {
		return scanOpenAIWSJSONString(payload, i)
	}
	if payload[i] != '{' && payload[i] != '[' {
		for i < len(payload) && payload[i] != ',' && payload[i] != '}' {
			i++
		}
		return i
	}
	depth := 0
	for ; i < len(payload); i++ {
		switch payload[i] {
		case '"':
			i = scanOpenAIWSJSONString(payload, i) - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(payload)
}
