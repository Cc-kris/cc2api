package service

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

// CleanGeminiNativeThoughtSignatures replaces account-scoped thought signatures
// with the existing compatibility marker when a request switches accounts.
func CleanGeminiNativeThoughtSignatures(body []byte) []byte {
	// A key with Unicode-escaped characters also needs inspection.
	if !bytes.Contains(body, []byte(`"thoughtSignature"`)) && !bytes.Contains(body, []byte(`\u`)) {
		return body
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var data, trailing any
	if err := decoder.Decode(&data); err != nil || decoder.Decode(&trailing) != io.EOF {
		return body
	}
	if !replaceThoughtSignaturesRecursive(data) {
		// Preserve the original wire body and usage hash when no edit is needed.
		return body
	}
	result, err := json.Marshal(data)
	if err != nil {
		return body
	}
	return result
}

// replaceThoughtSignaturesRecursive edits only the freshly decoded tree.
func replaceThoughtSignaturesRecursive(data any) bool {
	changed := false
	switch v := data.(type) {
	case map[string]any:
		for key, value := range v {
			if key == "thoughtSignature" {
				if current, _ := value.(string); current != antigravity.DummyThoughtSignature {
					v[key] = antigravity.DummyThoughtSignature
					changed = true
				}
				continue
			}
			changed = replaceThoughtSignaturesRecursive(value) || changed
		}
	case []any:
		for _, item := range v {
			changed = replaceThoughtSignaturesRecursive(item) || changed
		}
	}
	return changed
}
