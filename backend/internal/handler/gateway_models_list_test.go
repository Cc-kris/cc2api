//go:build unit

package handler

import (
	"reflect"
	"testing"
)

func TestFilterModelsByCustomList_KeepsSelectionOrderAndDropsUnavailable(t *testing.T) {
	available := []string{"gpt-4.1", "gpt-4o", "gpt-5.1"}
	selected := []string{"gpt-5.1", "not-visible", "gpt-4.1", "gpt-5.1", " gpt-4o "}

	got := filterModelsByCustomList(available, nil, selected)
	want := []string{"gpt-5.1", "gpt-4.1", "gpt-4o"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFilterModelsByCustomList_WildcardInAvailableCatalogAllowsSelection(t *testing.T) {
	available := []string{"claude-*", "gpt-4o"}
	selected := []string{"claude-sonnet-4-5", "gemini-2.5-pro", "gpt-4o"}

	got := filterModelsByCustomList(available, nil, selected)
	want := []string{"claude-sonnet-4-5", "gpt-4o"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFilterModelsByCustomList_NilAvailableUsesFallbackCatalog(t *testing.T) {
	fallback := []string{"gpt-4.1", "gpt-4o"}
	selected := []string{"gpt-4o", "gpt-5.5"}

	got := filterModelsByCustomList(nil, fallback, selected)
	want := []string{"gpt-4o"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Regression: when every OpenAI model is retired, GetAvailableModels returns a
// non-nil empty slice. The custom list must stay empty and must not reappear
// the built-in fallback catalog, which still contains retired IDs.
func TestFilterModelsByCustomList_AllRetiredEmptySetNeverFallsBack(t *testing.T) {
	retiredEmpty := []string{}
	fallback := []string{"gpt-5.5", "gpt-5.4"}
	selected := []string{"gpt-5.5", "gpt-5.4"}

	got := filterModelsByCustomList(retiredEmpty, fallback, selected)
	if len(got) != 0 {
		t.Fatalf("all-retired empty set leaked models: %v", got)
	}
}

func TestFilterModelsByCustomList_EmptySelectionReturnsNothing(t *testing.T) {
	got := filterModelsByCustomList([]string{"gpt-4.1"}, nil, []string{"  ", ""})
	if len(got) != 0 {
		t.Fatalf("got %v, want empty", got)
	}
}

func TestGeminiCustomModelsList_UsesSelectionOrderAndVisibility(t *testing.T) {
	visibility := newGeminiModelVisibility([]string{"gemini-3-flash", "gemini-3.1-pro-preview"})
	selected := []string{"gemini-3-flash", "models/gemini-3.1-pro-preview", "gemini-3-flash"}

	got := geminiCustomModelsList(selected, visibility)
	names := make([]string, 0, len(got.Models))
	for _, model := range got.Models {
		names = append(names, model.Name)
	}
	want := []string{"models/gemini-3-flash", "models/gemini-3.1-pro-preview"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
}

func TestGeminiCustomModelsList_HiddenByVisibilityIsDropped(t *testing.T) {
	visibility := newGeminiModelVisibility([]string{"gemini-3-flash"})
	got := geminiCustomModelsList([]string{"gemini-3.1-pro-preview"}, visibility)
	if len(got.Models) != 0 {
		t.Fatalf("hidden model listed: %+v", got.Models)
	}
}

func TestGeminiCustomModelsList_KeepsVisibleModelOutsideBuiltInCatalog(t *testing.T) {
	visibility := newGeminiModelVisibility([]string{"gemini-2.5-pro", "gemini-3-flash"})
	got := geminiCustomModelsList([]string{"gemini-2.5-pro", "gemini-3-flash"}, visibility)
	names := make([]string, 0, len(got.Models))
	for _, model := range got.Models {
		names = append(names, model.Name)
	}
	want := []string{"models/gemini-2.5-pro", "models/gemini-3-flash"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
}
