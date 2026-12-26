package service

import (
	"fmt"
	"net/http"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// GroupModelAllowlistPatternsKey is the only key stored in groups.model_allowlist.
// Shape: {"patterns": [string]}. An absent or empty list means no restriction.
const GroupModelAllowlistPatternsKey = "patterns"

const (
	groupModelAllowlistMaxPatterns   = 500
	groupModelAllowlistMaxPatternLen = 200
	groupModelAllowlistMaxTotalBytes = 64 * 1024
)

// normalizeGroupModelAllowlist trims entries, drops empty ones, dedupes while
// preserving order (case-sensitive), and validates limits. Invalid entries are
// rejected with 400 instead of being truncated. An empty result is stored as nil
// (no restriction).
func normalizeGroupModelAllowlist(allowlist map[string][]string) (map[string][]string, error) {
	for key := range allowlist {
		if key != GroupModelAllowlistPatternsKey {
			return nil, infraerrors.New(http.StatusBadRequest, "INVALID_MODEL_ALLOWLIST", fmt.Sprintf("model_allowlist: unknown key %q", key))
		}
	}
	raw := allowlist[GroupModelAllowlistPatternsKey]
	seen := make(map[string]struct{}, len(raw))
	patterns := make([]string, 0, len(raw))
	total := 0
	for _, pattern := range raw {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if len(pattern) > groupModelAllowlistMaxPatternLen {
			return nil, infraerrors.New(http.StatusBadRequest, "INVALID_MODEL_ALLOWLIST", "model_allowlist: pattern exceeds 200 characters")
		}
		if _, ok := seen[pattern]; ok {
			continue
		}
		seen[pattern] = struct{}{}
		total += len(pattern)
		patterns = append(patterns, pattern)
	}
	if len(patterns) > groupModelAllowlistMaxPatterns {
		return nil, infraerrors.New(http.StatusBadRequest, "INVALID_MODEL_ALLOWLIST", "model_allowlist: more than 500 patterns")
	}
	if total > groupModelAllowlistMaxTotalBytes {
		return nil, infraerrors.New(http.StatusBadRequest, "INVALID_MODEL_ALLOWLIST", "model_allowlist: total size exceeds 64 KiB")
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	return map[string][]string{GroupModelAllowlistPatternsKey: patterns}, nil
}

// GroupModelAllowlistPatterns returns the stored patterns (nil when unrestricted).
func GroupModelAllowlistPatterns(allowlist map[string][]string) []string {
	return allowlist[GroupModelAllowlistPatternsKey]
}

// GroupModelAllowlistAllows reports whether model is admitted by the allowlist.
// Empty or nil allowlist admits everything. Matching is case-sensitive and
// anchored; only '*' is a wildcard and it may appear in any position.
func GroupModelAllowlistAllows(allowlist map[string][]string, model string) bool {
	patterns := GroupModelAllowlistPatterns(allowlist)
	if len(patterns) == 0 {
		return true
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	for _, pattern := range patterns {
		if groupAllowlistPatternMatches(pattern, model) {
			return true
		}
	}
	return false
}

// FilterModelsByGroupAllowlist keeps the models admitted by the allowlist,
// preserving order.
func FilterModelsByGroupAllowlist(allowlist map[string][]string, models []string) []string {
	if models == nil {
		return nil
	}
	if len(GroupModelAllowlistPatterns(allowlist)) == 0 {
		return models
	}
	out := make([]string, 0, len(models))
	for _, model := range models {
		if GroupModelAllowlistAllows(allowlist, model) {
			out = append(out, model)
		}
	}
	return out
}

// groupAllowlistPatternMatches matches a glob where '*' matches any run of
// characters, including the empty run, at any position.
func groupAllowlistPatternMatches(pattern, model string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == model
	}
	first, last := parts[0], parts[len(parts)-1]
	if len(model) < len(first)+len(last) || !strings.HasPrefix(model, first) {
		return false
	}
	model = model[len(first):]
	for _, mid := range parts[1 : len(parts)-1] {
		idx := strings.Index(model, mid)
		if idx < 0 {
			return false
		}
		model = model[idx+len(mid):]
	}
	return strings.HasSuffix(model, last)
}

// cloneGroupModelAllowlist copies the allowlist so cached snapshots never share slices.
func cloneGroupModelAllowlist(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}
