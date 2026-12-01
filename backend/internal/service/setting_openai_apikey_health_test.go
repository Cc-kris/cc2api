//go:build unit

package service

import (
	"context"
	"testing"
)

func TestOpenAIAPIKeyHealthBreakerSettingsReadWriteRegression(t *testing.T) {
	ctx := context.Background()

	t.Run("unset returns disabled source defaults 2/10/5", func(t *testing.T) {
		svc := &SettingService{settingRepo: &settingRepoStub{values: map[string]string{}}}
		got, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := OpenAIAPIKeyHealthBreakerSettings{Enabled: false, WindowMinutes: 2, FailureThreshold: 10, CooldownMinutes: 5}
		if *got != want {
			t.Fatalf("defaults = %+v, want %+v", *got, want)
		}
	})

	t.Run("stored JSON is read with the documented field names", func(t *testing.T) {
		svc := &SettingService{settingRepo: &settingRepoStub{values: map[string]string{
			SettingKeyOpenAIAPIKeyHealthBreakerSettings: `{"enabled":true,"window_minutes":7,"failure_threshold":25,"cooldown_minutes":9}`,
		}}}
		got, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 7, FailureThreshold: 25, CooldownMinutes: 9}
		if *got != want {
			t.Fatalf("stored = %+v, want %+v", *got, want)
		}
	})

	t.Run("out-of-range values are clamped", func(t *testing.T) {
		svc := &SettingService{settingRepo: &settingRepoStub{values: map[string]string{
			SettingKeyOpenAIAPIKeyHealthBreakerSettings: `{"enabled":true,"window_minutes":0,"failure_threshold":99999,"cooldown_minutes":61}`,
		}}}
		got, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 1, FailureThreshold: 10000, CooldownMinutes: 60}
		if *got != want {
			t.Fatalf("clamped = %+v, want %+v", *got, want)
		}
	})

	t.Run("malformed JSON falls back to defaults", func(t *testing.T) {
		svc := &SettingService{settingRepo: &settingRepoStub{values: map[string]string{
			SettingKeyOpenAIAPIKeyHealthBreakerSettings: `{not-json`,
		}}}
		got, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if *got != *DefaultOpenAIAPIKeyHealthBreakerSettings() {
			t.Fatalf("malformed fallback = %+v, want defaults", *got)
		}
	})

	t.Run("repository read error is returned and not cached", func(t *testing.T) {
		svc := &SettingService{settingRepo: &settingRepoStub{err: context.DeadlineExceeded}}
		if _, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx); err == nil {
			t.Fatal("expected error from repository failure")
		}
		if svc.openAIAPIKeyHealthBreakerCache.Load() != nil {
			t.Fatal("failed read must not populate the cache")
		}
	})

	t.Run("30s cache serves the first loaded value", func(t *testing.T) {
		repo := &settingRepoStub{values: map[string]string{
			SettingKeyOpenAIAPIKeyHealthBreakerSettings: `{"enabled":true,"window_minutes":3,"failure_threshold":4,"cooldown_minutes":6}`,
		}}
		svc := &SettingService{settingRepo: repo}
		first, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		repo.values[SettingKeyOpenAIAPIKeyHealthBreakerSettings] = `{"enabled":false}`
		second, err := svc.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if *second != *first {
			t.Fatalf("cached read = %+v, want cached %+v", *second, *first)
		}
	})
}
