//go:build unit

package admin

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestMergeOpenAIAPIKeyHealthBreakerSettingsPartialAndRange(t *testing.T) {
	current := service.DefaultOpenAIAPIKeyHealthBreakerSettings()

	enabled := true
	window := 5
	got, err := mergeOpenAIAPIKeyHealthBreakerSettings(current, &OpenAIAPIKeyHealthBreakerSettingsRequest{
		Enabled:       &enabled,
		WindowMinutes: &window,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !got.Enabled || got.WindowMinutes != 5 || got.FailureThreshold != 10 || got.CooldownMinutes != 5 {
		t.Fatalf("partial merge = %+v, want enabled=true window=5 threshold=10 cooldown=5", *got)
	}

	bad := 0
	if _, err := mergeOpenAIAPIKeyHealthBreakerSettings(current, &OpenAIAPIKeyHealthBreakerSettingsRequest{WindowMinutes: &bad}); err == nil {
		t.Fatal("window_minutes=0 must be rejected, not clamped")
	}
	tooMany := 10001
	if _, err := mergeOpenAIAPIKeyHealthBreakerSettings(current, &OpenAIAPIKeyHealthBreakerSettingsRequest{FailureThreshold: &tooMany}); err == nil {
		t.Fatal("failure_threshold=10001 must be rejected")
	}
	tooLong := 61
	if _, err := mergeOpenAIAPIKeyHealthBreakerSettings(current, &OpenAIAPIKeyHealthBreakerSettingsRequest{CooldownMinutes: &tooLong}); err == nil {
		t.Fatal("cooldown_minutes=61 must be rejected")
	}
	if current.WindowMinutes != 2 || current.Enabled {
		t.Fatalf("merge mutated stored value: %+v", *current)
	}
}
