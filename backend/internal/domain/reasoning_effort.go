package domain

// Reasoning effort mapping match types. A mapping with a non-empty Model is
// scoped to that model; MatchType decides how Model is compared.
const (
	ReasoningEffortMatchExact  = "exact"
	ReasoningEffortMatchPrefix = "prefix"
	ReasoningEffortMatchSuffix = "suffix"
)

// ReasoningEffortMapping rewrites one requested reasoning effort value into
// another before the per-group ceiling is applied.
//
// From is the requested value (case/whitespace-insensitive). To is the stored
// replacement. Model scopes the mapping: an empty Model applies globally,
// otherwise MatchType (exact/prefix/suffix) decides how the request model is
// compared against Model.
type ReasoningEffortMapping struct {
	From      string `json:"from"`
	To        string `json:"to"`
	MatchType string `json:"match_type,omitempty"`
	Model     string `json:"model,omitempty"`
}
