//go:build unit

package service

import (
	"context"
	"testing"
)

func TestGetGroupModelsListCandidatesIncludesSchedulableMappingKeys(t *testing.T) {
	groupRepo := &groupRepoStubForAdmin{getByID: &Group{ID: 7, Platform: PlatformGemini}}
	accountRepo := &modelsListAccountRepoStub{byGroup: map[int64][]Account{
		7: {
			{Platform: PlatformGemini, Credentials: map[string]any{"model_mapping": map[string]any{"public-gemini-alias": "gemini-2.5-pro"}}},
			{Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"claude-foreign": "x"}}},
		},
	}}
	svc := &adminServiceImpl{groupRepo: groupRepo, accountRepo: accountRepo}

	got, err := svc.GetGroupModelsListCandidates(context.Background(), 7, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	seen := map[string]bool{}
	for _, id := range got {
		seen[id] = true
	}
	if !seen["public-gemini-alias"] {
		t.Fatalf("mapping key from schedulable gemini account missing: %v", got)
	}
	if seen["claude-foreign"] {
		t.Fatalf("mapping key from other platform leaked into candidates: %v", got)
	}
	if !seen["gemini-3-flash"] {
		t.Fatalf("platform default missing: %v", got)
	}
}

func TestGetGroupModelsListCandidatesCreateReturnsDefaultsOnly(t *testing.T) {
	accountRepo := &modelsListAccountRepoStub{byGroup: map[int64][]Account{
		0: {{Platform: PlatformGemini, Credentials: map[string]any{"model_mapping": map[string]any{"should-not-appear": "x"}}}},
	}}
	svc := &adminServiceImpl{accountRepo: accountRepo}
	got, err := svc.GetGroupModelsListCandidates(context.Background(), 0, PlatformGemini)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, id := range got {
		if id == "should-not-appear" {
			t.Fatalf("create-time candidates included account mapping: %v", got)
		}
	}
}
