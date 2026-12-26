//go:build unit

package service

import (
	"testing"
)

func TestGroupModelAllowlistGlob(t *testing.T) {
	allow := map[string][]string{GroupModelAllowlistPatternsKey: {"gpt-5*", "*-mini"}}

	cases := []struct {
		model string
		want  bool
	}{
		{"gpt-5.4", true},
		{"o4-mini", true},
		{"claude-sonnet-5", false},
		{"gpt-4o", false},
		{"gpt-5", true},
		{"x-mini-y", false},
	}
	for _, tc := range cases {
		if got := GroupModelAllowlistAllows(allow, tc.model); got != tc.want {
			t.Errorf("allow(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}

	// Empty and nil allowlists impose no restriction.
	if !GroupModelAllowlistAllows(nil, "claude-sonnet-5") {
		t.Error("nil allowlist must not restrict")
	}
	if !GroupModelAllowlistAllows(map[string][]string{GroupModelAllowlistPatternsKey: {}}, "anything") {
		t.Error("empty patterns must not restrict")
	}

	// Wildcard in the middle.
	mid := map[string][]string{GroupModelAllowlistPatternsKey: {"gpt-*-mini"}}
	if !GroupModelAllowlistAllows(mid, "gpt-5-mini") || GroupModelAllowlistAllows(mid, "gpt-5-nano") {
		t.Error("middle wildcard matching incorrect")
	}

	// List filtering keeps order and drops non-matches.
	got := FilterModelsByGroupAllowlist(allow, []string{"claude-sonnet-5", "gpt-5.4", "o4-mini", "gpt-4o"})
	if len(got) != 2 || got[0] != "gpt-5.4" || got[1] != "o4-mini" {
		t.Errorf("filter = %v, want [gpt-5.4 o4-mini]", got)
	}
	if out := FilterModelsByGroupAllowlist(nil, []string{"a", "b"}); len(out) != 2 {
		t.Errorf("nil allowlist must not filter, got %v", out)
	}
}

func TestNormalizeGroupModelAllowlist(t *testing.T) {
	out, err := normalizeGroupModelAllowlist(map[string][]string{GroupModelAllowlistPatternsKey: {" gpt-5* ", "", "gpt-5*", "o4-mini"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p := GroupModelAllowlistPatterns(out); len(p) != 2 || p[0] != "gpt-5*" || p[1] != "o4-mini" {
		t.Errorf("normalized = %v", p)
	}
	if out, err := normalizeGroupModelAllowlist(map[string][]string{GroupModelAllowlistPatternsKey: {"  "}}); err != nil || out != nil {
		t.Errorf("blank-only should normalize to nil, got %v, %v", out, err)
	}
	if _, err := normalizeGroupModelAllowlist(map[string][]string{"bogus": {"x"}}); err == nil {
		t.Error("unknown key must be rejected")
	}
}
