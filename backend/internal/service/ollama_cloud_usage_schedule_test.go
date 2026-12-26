package service

import (
	"testing"
	"time"
)

func TestClampOllamaCloudUsageInterval(t *testing.T) {
	cases := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"zero uses default", 0, 60 * time.Minute},
		{"below floor raised", 5 * time.Minute, 15 * time.Minute},
		{"floor kept", 15 * time.Minute, 15 * time.Minute},
		{"normal kept", 30 * time.Minute, 30 * time.Minute},
		{"above max capped", 48 * time.Hour, 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClampOllamaCloudUsageInterval(tc.in); got != tc.want {
				t.Fatalf("ClampOllamaCloudUsageInterval(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestClampOllamaCloudUsageDebounce(t *testing.T) {
	if got := ClampOllamaCloudUsageDebounce(0); got != time.Minute {
		t.Fatalf("zero debounce = %v, want 1m", got)
	}
	if got := ClampOllamaCloudUsageDebounce(10 * time.Second); got != time.Minute {
		t.Fatalf("sub-minute debounce = %v, want 1m", got)
	}
	if got := ClampOllamaCloudUsageDebounce(2 * time.Hour); got != time.Hour {
		t.Fatalf("oversized debounce = %v, want 1h", got)
	}
}

func TestOllamaCloudUsageProbeDueAtFifteenMinuteFloor(t *testing.T) {
	fetched := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	scheduled := fetched.Add(60 * time.Minute)

	// Activity 2 minutes after a fetch cannot pull the probe before fetched+15m.
	activity := fetched.Add(2 * time.Minute)
	due := OllamaCloudUsageProbeDueAt(&fetched, fetched.Add(time.Minute), &activity, time.Minute)
	if want := fetched.Add(15 * time.Minute); !due.Equal(want) {
		t.Fatalf("floor not enforced: due=%v want=%v", due, want)
	}

	// Without activity the scheduled time governs.
	if due := OllamaCloudUsageProbeDueAt(&fetched, scheduled, nil, time.Minute); !due.Equal(scheduled) {
		t.Fatalf("scheduled due = %v, want %v", due, scheduled)
	}
}

func TestOllamaCloudUsageProbeDueAtActivityBringsForwardWithinBounds(t *testing.T) {
	fetched := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	scheduled := fetched.Add(60 * time.Minute)

	// Activity at +30m with a 1m debounce pulls the probe to +31m, which is past the floor.
	activity := fetched.Add(30 * time.Minute)
	due := OllamaCloudUsageProbeDueAt(&fetched, scheduled, &activity, time.Minute)
	if want := fetched.Add(31 * time.Minute); !due.Equal(want) {
		t.Fatalf("activity due = %v, want %v", due, want)
	}

	// Activity late in the window never moves the probe later than scheduled.
	late := fetched.Add(59 * time.Minute)
	if due := OllamaCloudUsageProbeDueAt(&fetched, scheduled, &late, 5*time.Minute); !due.Equal(scheduled) {
		t.Fatalf("late activity must not defer scheduled probe, got %v", due)
	}
}

func TestOllamaCloudUsageProbeIsDue(t *testing.T) {
	fetched := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	scheduled := fetched.Add(60 * time.Minute)
	if OllamaCloudUsageProbeIsDue(fetched.Add(14*time.Minute), &fetched, scheduled, nil, time.Minute) {
		t.Fatal("probe must not be due inside the 15-minute floor")
	}
	if !OllamaCloudUsageProbeIsDue(scheduled, &fetched, scheduled, nil, time.Minute) {
		t.Fatal("probe must be due at the scheduled time")
	}
}
