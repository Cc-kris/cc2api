package service

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const openAICapacityShedDefaultClientMessage = "Upstream model is temporarily overloaded, please retry later"

func isOpenAICapacityShedMessage(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "model is at capacity") ||
		strings.Contains(lower, "model at capacity") ||
		strings.Contains(lower, "server is overloaded") ||
		strings.Contains(lower, "server_is_overloaded")
}

func isOpenAIUpstreamCapacityShedEvent(payload []byte) bool {
	if !gjson.ValidBytes(payload) {
		return false
	}
	for _, path := range []string{"response.error.code", "error.code", "code"} {
		field := gjson.GetBytes(payload, path)
		if field.Type != gjson.String {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(field.Str)) {
		case "server_is_overloaded", "slow_down":
			return true
		}
	}
	for _, path := range []string{"response.error.message", "error.message", "message", "detail"} {
		field := gjson.GetBytes(payload, path)
		if field.Type != gjson.String {
			continue
		}
		message := field.Str
		if inner := strings.TrimSpace(message); path == "error.message" && strings.HasPrefix(inner, "{") && gjson.Valid(inner) {
			wrapped := gjson.Get(inner, "error.message")
			if wrapped.Type != gjson.String {
				continue
			}
			message = wrapped.Str
		}
		if isOpenAICapacityShedMessage(message) {
			return true
		}
	}
	return false
}

func openAICapacityShedClientMessage(upstreamMsg string, payload []byte) string {
	for _, candidate := range []string{
		upstreamMsg,
		gjson.GetBytes(payload, "response.error.message").String(),
		gjson.GetBytes(payload, "error.message").String(),
	} {
		if msg := sanitizeUpstreamErrorMessage(strings.TrimSpace(candidate)); msg != "" {
			return msg
		}
	}
	return openAICapacityShedDefaultClientMessage
}

// openAICapacityShedRuleBody extracts only the actual upstream error fields
// (code/type/message) for explicit model-cooldown rule matching so echoed
// prompt/input content in a larger payload cannot falsely trigger a rule.
func openAICapacityShedRuleBody(responseBody []byte) []byte {
	if !gjson.ValidBytes(responseBody) {
		return responseBody
	}
	errObj := map[string]string{}
	for _, spec := range []struct {
		key   string
		paths []string
	}{
		{key: "code", paths: []string{"error.code", "response.error.code", "code"}},
		{key: "type", paths: []string{"error.type", "response.error.type", "type"}},
		{key: "message", paths: []string{"error.message", "response.error.message", "message"}},
	} {
		for _, path := range spec.paths {
			field := gjson.GetBytes(responseBody, path)
			if field.Type != gjson.String {
				continue
			}
			if value := strings.TrimSpace(field.Str); value != "" {
				errObj[spec.key] = value
				break
			}
		}
	}
	if len(errObj) == 0 {
		return nil
	}
	encoded, err := json.Marshal(map[string]any{"error": errObj})
	if err != nil {
		return responseBody
	}
	return encoded
}

const openAICapacityShedRetryableClientCode = "server_error"

func sanitizeOpenAICapacityShedErrorCodeForClient(payload []byte) ([]byte, bool) {
	if !gjson.ValidBytes(payload) || !isOpenAIUpstreamCapacityShedEvent(payload) {
		return payload, false
	}
	updated := append([]byte(nil), payload...)
	changed := false
	for _, path := range []string{"response.error.code", "error.code"} {
		parent := strings.TrimSuffix(path, ".code")
		if !gjson.GetBytes(updated, parent).Exists() {
			continue
		}
		code := strings.ToLower(gjson.GetBytes(updated, path).String())
		if code != "" && code != "server_is_overloaded" && code != "slow_down" {
			continue
		}
		next, err := sjson.SetBytes(updated, path, openAICapacityShedRetryableClientCode)
		if err != nil {
			return payload, false
		}
		updated = next
		changed = true
	}
	return updated, changed
}
