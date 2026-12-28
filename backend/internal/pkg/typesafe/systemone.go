package typesafe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

var ErrStreamingUnsupported = errors.New("typesafe system one does not support streaming")

type systemOneEnvelope struct {
	Model     json.RawMessage `json:"model"`
	State     json.RawMessage `json:"state"`
	Questions json.RawMessage `json:"questions"`
	Stream    json.RawMessage `json:"stream"`
}

var (
	systemOneRequestFields  = []string{"model", "state", "questions", "stream"}
	systemOneQuestionFields = []string{"type", "instructions", "criteria"}
)

func ValidateSystemOneRequest(body []byte) (string, error) {
	var envelope systemOneEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return "", errors.New("invalid JSON request")
	}
	// encoding/json matches struct fields case-insensitively and keeps the last
	// duplicate, while the raw body is forwarded upstream unchanged. Reject any
	// spelling the upstream could read differently from this validator.
	if err := checkSystemOneObjectKeys(body, "request", systemOneRequestFields, false); err != nil {
		return "", err
	}

	model, err := requiredString(envelope.Model, "model")
	if err != nil {
		return "", err
	}
	if model != JevLatestModel {
		return "", fmt.Errorf("model must be %s", JevLatestModel)
	}
	if err := validateStringObjectOrArray(envelope.State, "state"); err != nil {
		return "", err
	}
	questionsRaw := bytes.TrimSpace(envelope.Questions)
	var questions map[string]json.RawMessage
	if len(questionsRaw) == 0 || questionsRaw[0] != '{' || json.Unmarshal(questionsRaw, &questions) != nil || len(questions) == 0 {
		return "", errors.New("questions must be a non-empty object")
	}
	if err := checkSystemOneObjectKeys(questionsRaw, "questions", nil, false); err != nil {
		return "", err
	}
	if len(envelope.Stream) > 0 && string(envelope.Stream) != "null" {
		var stream bool
		if err := json.Unmarshal(envelope.Stream, &stream); err != nil {
			return "", errors.New("stream must be a boolean")
		}
		if stream {
			return "", ErrStreamingUnsupported
		}
	}
	for id, raw := range questions {
		if err := validateQuestion(id, raw); err != nil {
			return "", err
		}
	}
	// Check duplicate keys in state and any top-level extension subtrees.
	if err := checkSystemOneTopLevelChildren(body); err != nil {
		return "", err
	}
	return model, nil
}

func validateQuestion(id string, raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	var question struct {
		Type         json.RawMessage `json:"type"`
		Instructions json.RawMessage `json:"instructions"`
		Criteria     json.RawMessage `json:"criteria"`
	}
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &question) != nil {
		return fmt.Errorf("question %q must be an object", id)
	}
	if err := checkSystemOneObjectKeys(raw, fmt.Sprintf("question %q", id), systemOneQuestionFields, true); err != nil {
		return err
	}
	typ, err := requiredString(question.Type, "question type")
	if err != nil {
		return fmt.Errorf("question %q: %w", id, err)
	}
	// Mirror the wire schema generated from https://api.typesafe.ai/openapi.json
	// in TypeSafe SDK v0.5.7: instructions are optional and nullable for all types.
	if err := validateOptionalDesc(question.Instructions, "instructions"); err != nil {
		return fmt.Errorf("question %q: %w", id, err)
	}

	switch typ {
	case "noul":
		criteria := bytes.TrimSpace(question.Criteria)
		if len(criteria) == 0 || bytes.Equal(criteria, []byte("null")) {
			return nil
		}
		var descriptions map[string]json.RawMessage
		if criteria[0] != '{' || json.Unmarshal(criteria, &descriptions) != nil {
			return fmt.Errorf("question %q: noul criteria must be an object", id)
		}
		for _, outcome := range []string{"true", "false"} {
			if err := validateOptionalDesc(descriptions[outcome], "noul criteria "+outcome); err != nil {
				return fmt.Errorf("question %q: %w", id, err)
			}
		}
	case "choice":
		var criteria map[string]json.RawMessage
		if json.Unmarshal(question.Criteria, &criteria) != nil || criteria == nil {
			return fmt.Errorf("question %q: choice criteria must be an object", id)
		}
		for _, value := range criteria {
			if err := validateOptionalDesc(value, "choice criteria value"); err != nil {
				return fmt.Errorf("question %q: %w", id, err)
			}
		}
	case "score":
		var criteria []json.RawMessage
		if json.Unmarshal(question.Criteria, &criteria) != nil || len(criteria) == 0 {
			return fmt.Errorf("question %q: score criteria must contain at least one level", id)
		}
		for _, value := range criteria {
			if err := validateStringObjectOrArray(value, "score criteria value"); err != nil {
				return fmt.Errorf("question %q: %w", id, err)
			}
		}
	default:
		return fmt.Errorf("question %q: unsupported type %q", id, typ)
	}
	return nil
}

func validateOptionalDesc(raw json.RawMessage, name string) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	return validateStringObjectOrArray(raw, name)
}

func requiredString(raw json.RawMessage, name string) (string, error) {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s must be a non-empty string", name)
	}
	return value, nil
}

func validateStringObjectOrArray(raw json.RawMessage, name string) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return fmt.Errorf("%s is required", name)
	}
	switch raw[0] {
	case '{', '[':
		return nil
	case '"':
		if rawString(raw) {
			return nil
		}
	}
	return fmt.Errorf("%s must be a string, object, or array", name)
}

func rawString(raw json.RawMessage) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil
}

// checkSystemOneTopLevelChildren checks nested objects/arrays inside top-level
// fields other than "questions" (which has its own canonical-key validation).
func checkSystemOneTopLevelChildren(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("request must be an object")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return errors.New("invalid JSON request")
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return errors.New("invalid JSON request")
		}
		if key == "questions" {
			continue
		}
		if err := checkNestedDuplicateKeys(value, key); err != nil {
			return err
		}
	}
	return nil
}

// checkSystemOneObjectKeys rejects duplicate keys and non-canonical spellings
// (any case variant) of the known fields in one JSON object level. When
// recurse is true, nested objects and arrays are also checked for duplicate keys.
func checkSystemOneObjectKeys(raw []byte, scope string, canonical []string, recurse bool) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("%s must be an object", scope)
	}
	seen := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return errors.New("invalid JSON request")
		}
		key, _ := token.(string)
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf("%s contains duplicate field %q", scope, key)
		}
		seen[key] = struct{}{}
		for _, field := range canonical {
			if key != field && strings.EqualFold(key, field) {
				return fmt.Errorf("%s field %q must be written as %q", scope, key, field)
			}
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return errors.New("invalid JSON request")
		}
		if recurse {
			if err := checkNestedDuplicateKeys(value, scope+"."+key); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkNestedDuplicateKeys(raw json.RawMessage, scope string) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	switch trimmed[0] {
	case '{':
		return checkSystemOneObjectKeys(trimmed, scope, nil, true)
	case '[':
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
			return errors.New("invalid JSON request")
		}
		for idx := 0; decoder.More(); idx++ {
			var elem json.RawMessage
			if err := decoder.Decode(&elem); err != nil {
				return errors.New("invalid JSON request")
			}
			if err := checkNestedDuplicateKeys(elem, fmt.Sprintf("%s[%d]", scope, idx)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ExtractSystemOneTexts recursively extracts every client-controlled text from a
// decoded System One JSON document in deterministic, key-order-independent order:
//   1. questions (sorted by question ID; question fields sorted by key, skipping
//      the validated "type" field and canonical "instructions"/"criteria" names,
//      including unknown question extension keys and values)
//   2. unknown top-level extension fields (sorted by key, excluding "model",
//      "stream", "state", "questions")
//   3. state (emitted last so prioritized latest-segment scans favor state)
//
// Nested object keys are sorted with sort.Strings and emitted alongside their
// values; arrays preserve their original element order.
func ExtractSystemOneTexts(document any) []string {
	root, ok := document.(map[string]any)
	if !ok || root == nil {
		return nil
	}
	texts := make([]string, 0, 4)
	questions, isObject := root["questions"].(map[string]any)
	if !isObject {
		texts = appendSystemOneTexts(texts, root["questions"])
	}
	for _, id := range sortedSystemOneMapKeys(questions) {
		texts = appendSystemOneTexts(texts, id)
		question, ok := questions[id].(map[string]any)
		if !ok {
			texts = appendSystemOneTexts(texts, questions[id])
			continue
		}
		for _, field := range sortedSystemOneMapKeys(question) {
			switch field {
			case "type":
				continue
			case "instructions", "criteria":
			default:
				texts = appendSystemOneTexts(texts, field)
			}
			texts = appendSystemOneTexts(texts, question[field])
		}
	}
	for _, field := range sortedSystemOneMapKeys(root) {
		switch field {
		case "model", "stream", "state", "questions":
			continue
		}
		texts = appendSystemOneTexts(texts, field)
		texts = appendSystemOneTexts(texts, root[field])
	}
	texts = appendSystemOneTexts(texts, root["state"])
	return texts
}

// DecodeSystemOneJSON decodes raw System One JSON with UseNumber so arbitrarily
// large valid JSON numbers (such as 1e400) match the wire validator's acceptance
// boundary instead of failing float64 conversion.
func DecodeSystemOneJSON(body []byte) (any, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("empty JSON body")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var document any
	if err := dec.Decode(&document); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON data")
	}
	return document, nil
}

// ExtractSystemOneTextsFromJSON decodes raw JSON using UseNumber and extracts
// every client-controlled System One text in deterministic sorted-key order.
// Callers must distinguish decode failures from valid JSON with no text.
func ExtractSystemOneTextsFromJSON(body []byte) ([]string, error) {
	document, err := DecodeSystemOneJSON(body)
	if err != nil {
		return nil, err
	}
	return ExtractSystemOneTexts(document), nil
}

func appendSystemOneTexts(texts []string, value any) []string {
	switch typed := value.(type) {
	case string:
		if text := strings.TrimSpace(typed); text != "" {
			texts = append(texts, text)
		}
	case []any:
		for _, item := range typed {
			texts = appendSystemOneTexts(texts, item)
		}
	case map[string]any:
		for _, key := range sortedSystemOneMapKeys(typed) {
			texts = appendSystemOneTexts(texts, key)
			texts = appendSystemOneTexts(texts, typed[key])
		}
	}
	return texts
}

func sortedSystemOneMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
