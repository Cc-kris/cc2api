package service

import "time"

// ClampOllamaCloudUsageInterval bounds a configured refresh interval. Zero means
// the default; anything below the 15-minute floor is raised to it (V09-T33a).
func ClampOllamaCloudUsageInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return ollamaCloudUsageDefaultIntervalMinutes * time.Minute
	}
	if d < OllamaCloudUsageMinFetchInterval {
		return OllamaCloudUsageMinFetchInterval
	}
	if upper := ollamaCloudUsageMaxIntervalMinutes * time.Minute; d > upper {
		return upper
	}
	return d
}

// ClampOllamaCloudUsageDebounce bounds the window in which activity events are
// coalesced into one scheduled probe.
func ClampOllamaCloudUsageDebounce(d time.Duration) time.Duration {
	if d <= 0 {
		return ollamaCloudUsageDefaultDebounceMinutes * time.Minute
	}
	if d < ollamaCloudUsageMinDebounceMinutes*time.Minute {
		return ollamaCloudUsageMinDebounceMinutes * time.Minute
	}
	if upper := ollamaCloudUsageMaxDebounceMinutes * time.Minute; d > upper {
		return upper
	}
	return d
}

// OllamaCloudUsageProbeDueAt returns when the next official probe for a group
// may run.
//
// The 15-minute floor applies to every successful fetch: no probe is due before
// fetchedAt + OllamaCloudUsageMinFetchInterval. Without activity the probe is due
// at scheduled (the stored next_due_at or fetchedAt + interval), but never before
// the floor. With activity at activityAt, the probe is due at activityAt + debounce
// at the earliest, which can bring a scheduled probe forward. Activity still
// never moves it before the floor.
func OllamaCloudUsageProbeDueAt(fetchedAt *time.Time, scheduled time.Time, activityAt *time.Time, debounce time.Duration) time.Time {
	due := scheduled
	if activityAt != nil {
		candidate := activityAt.Add(ClampOllamaCloudUsageDebounce(debounce))
		if candidate.Before(due) {
			due = candidate
		}
	}
	if fetchedAt != nil {
		floor := fetchedAt.Add(OllamaCloudUsageMinFetchInterval)
		if due.Before(floor) {
			due = floor
		}
	}
	return due
}

// OllamaCloudUsageProbeIsDue reports whether a probe may run at now.
func OllamaCloudUsageProbeIsDue(now time.Time, fetchedAt *time.Time, scheduled time.Time, activityAt *time.Time, debounce time.Duration) bool {
	return !now.Before(OllamaCloudUsageProbeDueAt(fetchedAt, scheduled, activityAt, debounce))
}
