package service

import (
	"math"
	"testing"
)

func TestPublicQuotaWindows_KeepsOnlyFiveHourAndSevenDay(t *testing.T) {
	resetsAt := "2030-01-15T00:00:00Z"
	ten, fifty, seventy := 10.0, 50.0, 70.0
	in := []QuotaSummaryItem{
		{Window: "five_hour", Utilization: &ten, ResetsAt: &resetsAt},
		{Window: "gemini_pro_daily", Utilization: &fifty},
		{Window: "seven_day", Utilization: &seventy, ResetsAt: nil},
	}

	got := publicQuotaWindows(in)

	if len(got) != 2 {
		t.Fatalf("want 2 public windows, got %+v", got)
	}
	if got[0].Window != "5h" || (got[0].Utilization == nil || *got[0].Utilization != 10) || got[0].ResetsAt == nil || *got[0].ResetsAt != resetsAt {
		t.Fatalf("five_hour must map to 5h with its reset time, got %+v", got[0])
	}
	if got[1].Window != "7d" || (got[1].Utilization == nil || *got[1].Utilization != 70) || got[1].ResetsAt != nil {
		t.Fatalf("seven_day must map to 7d, got %+v", got[1])
	}
}

func TestPublicQuotaWindows_EmptyInputReturnsNil(t *testing.T) {
	if got := publicQuotaWindows(nil); got != nil {
		t.Fatalf("want nil, got %+v", got)
	}
}

func TestPublicQuotaWindows_OnlyFiniteUtilizationBetweenZeroAndHundred(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value float64
		valid bool
	}{
		{"zero", 0, true}, {"hundred", 100, true},
		{"negative", -1, false}, {"above hundred", 100.1, false},
		{"NaN", math.NaN(), false}, {"positive infinity", math.Inf(1), false},
		{"negative infinity", math.Inf(-1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := publicQuotaWindows([]QuotaSummaryItem{{Window: "five_hour", Utilization: &tc.value}})
			if len(got) != 1 || (got[0].Utilization != nil) != tc.valid {
				t.Fatalf("invalid reading must retain its window with null utilization, got %+v", got)
			}
			if tc.valid && *got[0].Utilization != tc.value {
				t.Fatalf("want unchanged utilization %v, got %v", tc.value, *got[0].Utilization)
			}
		})
	}
	got := publicQuotaWindows([]QuotaSummaryItem{{Window: "seven_day"}})
	if len(got) != 1 || got[0].Utilization != nil {
		t.Fatalf("missing reading must retain its window with null utilization, got %+v", got)
	}
}
