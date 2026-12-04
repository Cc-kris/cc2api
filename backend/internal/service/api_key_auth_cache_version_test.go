package service

import (
	"context"
	"testing"
)

// A cached snapshot written before the reasoning effort policy existed must be
// rejected, so an edited group policy takes effect on the next request.
func TestAPIKeyService_RejectsPreReasoningEffortAuthSnapshot(t *testing.T) {
	svc := &APIKeyService{}

	apiKey, ok, err := svc.applyAuthCacheEntry("k-legacy-reasoning-mappings", &APIKeyAuthCacheEntry{
		Snapshot: &APIKeyAuthSnapshot{Version: 18},
	})

	if err != nil {
		t.Fatalf("expected stale snapshot to be ignored without error, got %v", err)
	}
	if ok {
		t.Fatal("expected v18 auth snapshot to be rejected after reasoning effort policy was added")
	}
	if apiKey != nil {
		t.Fatalf("expected no API key from stale snapshot, got %#v", apiKey)
	}
}

func TestAPIKeyAuthSnapshotCarriesReasoningEffortPolicy(t *testing.T) {
	svc := &APIKeyService{}
	groupID := int64(11)
	mappings := []ReasoningEffortMapping{
		{From: "max", To: "low", MatchType: "prefix", Model: "gpt"},
	}
	apiKey := &APIKey{
		ID:      3,
		UserID:  4,
		GroupID: &groupID,
		Status:  StatusActive,
		User:    &User{ID: 4, Status: StatusActive, Role: RoleUser},
		Group: &Group{
			ID:                          groupID,
			Name:                        "openai",
			Platform:                    PlatformOpenAI,
			Status:                      StatusActive,
			SubscriptionType:            SubscriptionTypeStandard,
			RateMultiplier:              1,
			MaxReasoningEffort:          "medium",
			ReasoningEffortMappings:     mappings,
			MaxReasoningEffortOverLimit: ReasoningEffortOverLimitDeny,
		},
	}

	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	if snapshot == nil || snapshot.Group == nil {
		t.Fatal("expected snapshot with group")
	}
	expect := func(cond bool, msg string) {
		t.Helper()
		if !cond {
			t.Fatal(msg)
		}
	}
	expect(snapshot.Version == apiKeyAuthSnapshotVersion, "snapshot must carry the current version")
	expect(snapshot.Group.MaxReasoningEffort == "medium", "max reasoning effort must enter the snapshot")
	expect(snapshot.Group.MaxReasoningEffortOverLimit == ReasoningEffortOverLimitDeny, "over-limit action must enter the snapshot")
	expect(len(snapshot.Group.ReasoningEffortMappings) == 1, "mappings must enter the snapshot")

	restored, ok, err := (&APIKeyService{}).applyAuthCacheEntry("k-current-reasoning", &APIKeyAuthCacheEntry{Snapshot: snapshot})
	if err != nil || !ok || restored == nil || restored.Group == nil {
		t.Fatalf("expected current snapshot to be accepted, ok=%v err=%v", ok, err)
	}
	expect(restored.Group.MaxReasoningEffort == "medium", "max reasoning effort must survive the round trip")
	expect(restored.Group.MaxReasoningEffortOverLimit == ReasoningEffortOverLimitDeny, "over-limit action must survive the round trip")
	expect(len(restored.Group.ReasoningEffortMappings) == 1 && restored.Group.ReasoningEffortMappings[0].Model == "gpt",
		"mappings must survive the round trip")
}
