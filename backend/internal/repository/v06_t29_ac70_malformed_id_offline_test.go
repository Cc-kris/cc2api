package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// V06-AC70's "corrupt entry must not block the valid entries behind it" guarantee
// is proven for field corruption (bad row/cost/at). The stream ID itself is a
// second, distinct corruption class: splitQuotaJournalID rejects a non
// "<ms>-<seq>" ID before the per-field checks, so the whole read fails instead of
// marking one entry invalid. This fixture pins the *fail-safe* half of that
// behaviour offline: no partial slice escapes, nothing is applied, nothing is
// ACKed, the batch is retained, and the operator-visible alert fires. Repairing
// the entry then lets the same retained batch drain normally.
//
// It does not claim the malformed-ID entry is skipped like a field-corrupt one;
// that remains the documented limitation (deep review §3.3).

func TestV06AC70ReadQuotaUsageMalformedIDReturnsErrorWithoutPartialEvents(t *testing.T) {
	at := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	messages := []redis.XMessage{
		{ID: "1000-0", Values: map[string]any{"row": "7", "cost": "0.5", "at": at.UnixMicro()}},
		{ID: "not-a-stream-id", Values: map[string]any{"row": "8", "cost": "1", "at": at.UnixMicro()}},
		{ID: "1002-0", Values: map[string]any{"row": "9", "cost": "0.25", "at": at.UnixMicro()}},
	}
	client := redis.NewClient(&redis.Options{Addr: "quota-malformed-id.invalid:6379"})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	hook := &quotaJournalReadHook{t: t, messages: messages}
	client.AddHook(hook)

	events, err := (&billingCache{rdb: client}).ReadQuotaUsage(t.Context(), 10)
	require.Equal(t, 1, hook.reads)
	require.ErrorContains(t, err, `malformed quota journal id "not-a-stream-id"`)
	// ReadQuotaUsage returns nil on a malformed ID, so the two valid entries that
	// precede it cannot be applied as a partial batch.
	require.Nil(t, events, "a malformed ID must not leak a partial event slice")
}

func TestV06AC70MalformedJournalIDRetainsBatchWithoutPartialApply(t *testing.T) {
	sink := v06AC70InitAlertSink(t)

	at := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	first := redis.XMessage{ID: "2000-0", Values: map[string]any{"row": "7", "cost": "0.5", "at": at.UnixMicro()}}
	malformed := redis.XMessage{ID: "not-a-stream-id", Values: map[string]any{"row": "8", "cost": "1", "at": at.UnixMicro()}}
	third := redis.XMessage{ID: "2002-0", Values: map[string]any{"row": "8", "cost": "1", "at": at.UnixMicro()}}

	hook := &v06AC70CorruptJournalHook{msgs: []redis.XMessage{first, malformed, third}}
	client := redis.NewClient(&redis.Options{Addr: "ac70-malformed-id.invalid:6379"})
	client.AddHook(hook)
	t.Cleanup(func() { _ = client.Close() })
	cache := &v06AC70CorruptCache{billingCache: &billingCache{rdb: client}, hook: hook}
	writer := &v06AC70CorruptWriter{}

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 10

	flusher := service.NewUserPlatformQuotaUsageFlusher(cfg, cache, writer)
	flusher.Start()
	flusher.Stop() // no periodic tick: only the shutdown drain runs

	require.GreaterOrEqual(t, hook.reads.Load(), int64(1), "the drain must have read the journal")
	require.EqualValues(t, 1, flusher.Stats()["flush_error"])
	require.Zero(t, flusher.Stats()["flush_success"])
	require.Zero(t, flusher.Stats()["flush_batch_size"])
	require.Empty(t, writer.snapshot(), "the valid entries before the malformed ID must not be applied partially")
	require.Zero(t, cache.ackCount(), "an unapplied batch must not be acknowledged")
	require.Equal(t, 3, v06AC70HookLen(hook), "the whole retained batch must stay in the journal")
	require.Equal(t, 1, sink.count("ALERT: quota batch retained for retry: malformed quota journal id"),
		"the read failure must reach the local ALERT sink")

	// Repairing the malformed entry lets the retained valid entries drain once,
	// without a restart and without re-applying anything already committed.
	hook.remove(malformed.ID)
	recovered := service.NewUserPlatformQuotaUsageFlusher(cfg, cache, writer)
	recovered.Start()
	recovered.Stop()

	require.EqualValues(t, 1, recovered.Stats()["flush_success"])
	require.EqualValues(t, 2, recovered.Stats()["flush_batch_size"])
	require.Zero(t, recovered.Stats()["flush_error"])
	require.Equal(t, 1, cache.ackCount(), "the recovered batch must be acknowledged exactly once")
	batches := writer.snapshot()
	require.Len(t, batches, 1, "the failed read never reaches the batch writer")
	require.Len(t, batches[0], 2)
	require.Equal(t, []string{first.ID, third.ID}, []string{batches[0][0].ID, batches[0][1].ID})
	require.Zero(t, v06AC70HookLen(hook), "the acknowledged entries must be removed from the journal")
}

func v06AC70HookLen(h *v06AC70CorruptJournalHook) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.msgs)
}
