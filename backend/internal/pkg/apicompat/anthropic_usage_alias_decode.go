package apicompat

import "encoding/json"

// anthropicUsageWire is the single decode target for AnthropicUsage. The
// canonical counts are typed, so a wrong type fails the decode. The alias
// fields are RawMessage, so a wrong type cannot fail it.
type anthropicUsageWire struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`

	PromptTokens          json.RawMessage `json:"prompt_tokens"`
	CachedTokens          json.RawMessage `json:"cached_tokens"`
	PromptTokensDetails   json.RawMessage `json:"prompt_tokens_details"`
	PromptCacheHitTokens  json.RawMessage `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens json.RawMessage `json:"prompt_cache_miss_tokens"`
}

// UnmarshalJSON decodes an AnthropicUsage object in one pass. The four canonical
// counts keep strict decoding, so a malformed canonical count still fails the
// enclosing event. The OpenAI-style alias fields decode leniently: a value of
// the wrong type counts as absent. Without this, one bad alias such as
// "prompt_tokens":"40" fails the whole SSE frame and drops the canonical
// output_tokens and stop reason in that frame.
//
// Merge semantics follow encoding/json. A key missing from the input keeps the
// value already in u. Key matching is case-insensitive, as it is by default.
func (u *AnthropicUsage) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	// Seed the typed canonical fields from u so omitted keys keep prior values.
	w := anthropicUsageWire{
		InputTokens:              u.InputTokens,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}

	u.InputTokens = w.InputTokens
	u.OutputTokens = w.OutputTokens
	u.CacheCreationInputTokens = w.CacheCreationInputTokens
	u.CacheReadInputTokens = w.CacheReadInputTokens

	// An absent alias key leaves its RawMessage nil. Only present keys are applied.
	if len(w.PromptTokens) > 0 {
		u.PromptTokens = lenientAliasInt(w.PromptTokens)
	}
	if len(w.CachedTokens) > 0 {
		u.CachedTokens = lenientAliasInt(w.CachedTokens)
	}
	if len(w.PromptTokensDetails) > 0 {
		u.PromptTokensDetails = lenientPromptTokensDetails(w.PromptTokensDetails)
	}
	if len(w.PromptCacheHitTokens) > 0 {
		u.PromptCacheHitTokens = lenientAliasIntPtr(w.PromptCacheHitTokens)
	}
	if len(w.PromptCacheMissTokens) > 0 {
		u.PromptCacheMissTokens = lenientAliasIntPtr(w.PromptCacheMissTokens)
	}
	return nil
}

// lenientAliasInt returns the integer value of a raw alias field, or 0 when the
// field is null or not an integer.
func lenientAliasInt(raw json.RawMessage) int {
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0
	}
	return v
}

// lenientAliasIntPtr keeps the absent-versus-zero distinction. Null and
// non-integer values return nil. An explicit integer, zero included, returns a
// pointer to it.
func lenientAliasIntPtr(raw json.RawMessage) *int {
	if string(raw) == "null" {
		return nil
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return &v
}

// lenientPromptTokensDetails decodes prompt_tokens_details. A non-object value
// yields nil, and a non-integer cached_tokens inside it counts as zero.
func lenientPromptTokensDetails(raw json.RawMessage) *AnthropicPromptTokensDetails {
	if string(raw) == "null" {
		return nil
	}
	var d struct {
		CachedTokens json.RawMessage `json:"cached_tokens"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil
	}
	return &AnthropicPromptTokensDetails{CachedTokens: lenientAliasInt(d.CachedTokens)}
}
