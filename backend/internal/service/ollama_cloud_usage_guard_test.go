package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRedactOllamaCloudSessionMasksSecrets(t *testing.T) {
	in := "settings failed: Cookie: session=abc123secret; Path=/ Set-Cookie: token=tok987 api_key=sk-live-42 Authorization: Bearer bearer-xyz"
	out := redactOllamaCloudSession(in)
	for _, secret := range []string{"abc123secret", "tok987", "sk-live-42", "bearer-xyz"} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q leaked in %q", secret, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected redaction marker in %q", out)
	}
}

func TestRedactOllamaCloudSessionKeepsPlainText(t *testing.T) {
	in := "usage page parse failed: no windows found"
	if out := redactOllamaCloudSession(in); out != in {
		t.Fatalf("plain text changed: %q", out)
	}
}

func TestCloneOllamaCloudAccountDeepCopiesCredentials(t *testing.T) {
	original := ollamaProbeTestAccount(1, "key-a")
	original.Credentials["nested"] = map[string]any{"list": []any{"a", map[string]any{"deep": "x"}}}

	clone := cloneOllamaCloudAccount(original)
	clone.Credentials["api_key"] = "rotated"
	cloneNested, ok := clone.Credentials["nested"].(map[string]any)
	require.True(t, ok)
	cloneList, ok := cloneNested["list"].([]any)
	require.True(t, ok)
	cloneDeep, ok := cloneList[1].(map[string]any)
	require.True(t, ok)
	cloneDeep["deep"] = "changed"

	if original.Credentials["api_key"] != "key-a" {
		t.Fatalf("top-level credential shared with clone: %v", original.Credentials["api_key"])
	}
	origNested, ok := original.Credentials["nested"].(map[string]any)
	require.True(t, ok)
	origList, ok := origNested["list"].([]any)
	require.True(t, ok)
	origDeep, ok := origList[1].(map[string]any)
	require.True(t, ok)
	deep := origDeep["deep"]
	if deep != "x" {
		t.Fatalf("nested credential shared with clone: %v", deep)
	}
	if cloneOllamaCloudAccount(nil) != nil {
		t.Fatal("nil account must clone to nil")
	}
}

func TestCloneOllamaCloudAccountCopiesProbePointers(t *testing.T) {
	limitedAt := time.Now()
	resetAt := limitedAt.Add(time.Minute)
	proxyID := int64(2)
	original := ollamaProbeTestAccount(1, "key-a")
	original.RateLimitedAt = new(limitedAt)
	original.RateLimitResetAt = new(resetAt)
	original.ProxyID = new(proxyID)
	original.Proxy = &Proxy{ID: proxyID, Host: "proxy.example"}

	clone := cloneOllamaCloudAccount(original)
	*original.RateLimitedAt = limitedAt.Add(time.Second)
	*original.RateLimitResetAt = resetAt.Add(time.Minute)
	*original.ProxyID = proxyID + 1
	original.Proxy.Host = "replacement.example"

	if !clone.RateLimitedAt.Equal(limitedAt) || !clone.RateLimitResetAt.Equal(resetAt) {
		t.Fatal("the probe cooldown changed with the original account")
	}
	if *clone.ProxyID != proxyID || clone.Proxy.Host != "proxy.example" {
		t.Fatal("the probe proxy changed with the original account")
	}
}

func TestOllamaCloudUsageProbeQueueKeyChangeDiscardsOldKeySchedule(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	recent := now.Add(-2 * time.Minute)
	later := now.Add(45 * time.Minute)
	repo := &ollamaProbeTestRepo{snap: &OllamaCloudUsageSnapshot{
		AccountID:  7,
		Generation: 5,
		KeyGroup:   "previous-key-group",
		Status:     OllamaCloudUsageStatusOK,
		FetchedAt:  &recent,
		NextDueAt:  later,
	}}
	fetcher := &ollamaProbeTestFetcher{data: &OllamaCloudUsageData{
		FiveHour: &OllamaCloudUsageWindow{UsedPercent: 3},
	}}
	account := ollamaProbeTestAccount(7, "key-a")
	q := NewOllamaCloudUsageProbeQueue(fetcher, repo, 8, 0, 0)
	q.now = func() time.Time { return now }
	q.wait = func(context.Context, time.Duration) bool { return true }

	job := ollamaCloudUsageProbeJob{account: cloneOllamaCloudAccount(account), keyGroup: OllamaCloudUsageKeyGroup(account), activityAt: now}
	q.run(context.Background(), job)

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.swaps != 1 {
		t.Fatalf("expected one CAS write after key change, got %d", repo.swaps)
	}
	if repo.snap.Generation != 6 {
		t.Fatalf("generation should advance from 5 to 6, got %d", repo.snap.Generation)
	}
	if repo.snap.KeyGroup != OllamaCloudUsageKeyGroup(account) {
		t.Fatalf("snapshot must carry the new key group, got %q", repo.snap.KeyGroup)
	}
	if repo.snap.FiveHour == nil || repo.snap.FiveHour.UsedPercent != 3 {
		t.Fatalf("expected windows from the new key only: %+v", repo.snap.FiveHour)
	}
	if fetcher.calls.Load() != 1 {
		t.Fatalf("expected one fetch after key change, got %d", fetcher.calls.Load())
	}
}
