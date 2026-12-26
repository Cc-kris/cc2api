package handler

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestUserMonitorViewToItem_OmitsQuotaSummaryWhenNotPopulated(t *testing.T) {
	item := userMonitorViewToItem(&service.UserMonitorView{ID: 1, Name: "m", Timeline: []service.UserMonitorTimelinePoint{}})

	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got["quota_summary"]; ok {
		t.Fatalf("quota_summary must be omitted when the switch is off, got %s", raw)
	}
}

func TestUserMonitorViewToItem_QuotaSummaryHasOnlyPublicFields(t *testing.T) {
	resetsAt := "2030-01-15T00:00:00Z"
	utilization := 12.5
	item := userMonitorViewToItem(&service.UserMonitorView{
		ID:   1,
		Name: "m",
		QuotaSummary: []service.UserQuotaWindow{
			{Window: "5h", Utilization: &utilization, ResetsAt: &resetsAt},
			{Window: "7d", Utilization: nil, ResetsAt: nil},
		},
	})

	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got struct {
		QuotaSummary []map[string]any `json:"quota_summary"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.QuotaSummary) != 2 {
		t.Fatalf("want 2 windows, got %s", raw)
	}
	for i, w := range got.QuotaSummary {
		if len(w) != 3 {
			t.Fatalf("window %d must carry exactly window/utilization/resets_at, got %v", i, w)
		}
		for _, key := range []string{"window", "utilization", "resets_at"} {
			if _, ok := w[key]; !ok {
				t.Fatalf("window %d missing %q: %v", i, key, w)
			}
		}
	}
	if got.QuotaSummary[0]["window"] != "5h" || got.QuotaSummary[1]["window"] != "7d" {
		t.Fatalf("unexpected window names: %s", raw)
	}
	if got.QuotaSummary[0]["utilization"] != 12.5 || got.QuotaSummary[1]["utilization"] != nil {
		t.Fatalf("expected numeric and null utilization, got %s", raw)
	}
	if got.QuotaSummary[1]["resets_at"] != nil {
		t.Fatalf("null resets_at must serialize as null, got %v", got.QuotaSummary[1]["resets_at"])
	}
}

func TestUserMonitorDetailToResponse_QuotaSummaryOmittedWhenDisabled(t *testing.T) {
	resp := userMonitorDetailToResponse(&service.UserMonitorDetail{ID: 2, Name: "d"})

	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got["quota_summary"]; ok {
		t.Fatalf("detail quota_summary must be omitted when disabled, got %s", raw)
	}
}
