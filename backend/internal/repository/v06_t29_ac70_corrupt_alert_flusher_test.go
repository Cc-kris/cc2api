package repository

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// V06-AC70 requires corrupt journal entries to be skipped *and alerted*. The
// existing fixtures prove the entry is marked invalid (ReadQuotaUsage) and is
// never folded into usage as zero (ApplyQuotaUsage), but neither observes the
// local ALERT that production ReadQuotaUsage emits for the skipped entry, and
// neither re-reads the journal after the batch is acknowledged. This fixture
// drives the real flusher through the real billingCache read path with an
// in-process command hook (no socket, no network), captures the synthetic log
// sink, then runs a second flusher over the drained journal to prove a restart
// neither re-applies nor re-alerts.

type v06AC70CorruptAlertSink struct {
	mu   sync.Mutex
	msgs []string
}

func (s *v06AC70CorruptAlertSink) WriteLogEvent(event *logger.LogEvent) {
	if event == nil {
		return
	}
	s.mu.Lock()
	s.msgs = append(s.msgs, event.Message)
	s.mu.Unlock()
}

func (s *v06AC70CorruptAlertSink) count(substring string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, msg := range s.msgs {
		if strings.Contains(msg, substring) {
			n++
		}
	}
	return n
}

// v06AC70CorruptJournalHook answers the single XRANGE the flusher issues from a
// mutable in-memory journal. It refuses to dial, so a regression that reaches
// the network fails the test instead of silently using a real server.
type v06AC70CorruptJournalHook struct {
	mu    sync.Mutex
	msgs  []redis.XMessage
	reads atomic.Int64
}

func (h *v06AC70CorruptJournalHook) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("AC70 corrupt-alert fixture must stay offline")
	}
}

func (h *v06AC70CorruptJournalHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		if strings.EqualFold(cmd.Name(), "xrange") {
			h.reads.Add(1)
			h.mu.Lock()
			snapshot := append([]redis.XMessage(nil), h.msgs...)
			h.mu.Unlock()
			slice, ok := cmd.(*redis.XMessageSliceCmd)
			if !ok {
				return fmt.Errorf("unexpected XRANGE command type %T", cmd)
			}
			slice.SetVal(snapshot)
			return nil
		}
		return fmt.Errorf("unexpected Redis command %q in corrupt-alert fixture", cmd.Name())
	}
}

func (h *v06AC70CorruptJournalHook) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error {
		return fmt.Errorf("corrupt-alert fixture must not pipeline")
	}
}

// remove models the XDEL half of the ACK script after a committed batch.
func (h *v06AC70CorruptJournalHook) remove(ids ...string) {
	drop := make(map[string]bool, len(ids))
	for _, id := range ids {
		drop[id] = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := h.msgs[:0]
	for _, msg := range h.msgs {
		if !drop[msg.ID] {
			kept = append(kept, msg)
		}
	}
	h.msgs = kept
}

func (h *v06AC70CorruptJournalHook) empty() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.msgs) == 0
}

// v06AC70CorruptCache keeps the production ReadQuotaUsage (and therefore its
// alert) while recording ACKs and simulating the Redis XDEL that follows a
// commit. The ACK script itself is covered by the isolation fixtures; this test
// targets the skipped-entry alert and the restart re-read.
type v06AC70CorruptCache struct {
	*billingCache
	hook *v06AC70CorruptJournalHook
	mu   sync.Mutex
	acks [][]service.QuotaUsageEvent
}

func (c *v06AC70CorruptCache) AckQuotaUsage(_ context.Context, events []service.QuotaUsageEvent) error {
	c.mu.Lock()
	c.acks = append(c.acks, append([]service.QuotaUsageEvent(nil), events...))
	c.mu.Unlock()
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	c.hook.remove(ids...)
	return nil
}

func (c *v06AC70CorruptCache) ackCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.acks)
}

type v06AC70CorruptWriter struct {
	service.UserPlatformQuotaRepository
	mu      sync.Mutex
	batches [][]service.QuotaUsageEvent
}

func (w *v06AC70CorruptWriter) ApplyQuotaUsage(_ context.Context, events []service.QuotaUsageEvent) error {
	w.mu.Lock()
	w.batches = append(w.batches, append([]service.QuotaUsageEvent(nil), events...))
	w.mu.Unlock()
	return nil
}

func (w *v06AC70CorruptWriter) snapshot() [][]service.QuotaUsageEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([][]service.QuotaUsageEvent(nil), w.batches...)
}

func v06AC70InitAlertSink(t *testing.T) *v06AC70CorruptAlertSink {
	t.Helper()
	require.NoError(t, logger.Init(logger.InitOptions{
		Level:       "debug",
		Format:      "json",
		ServiceName: "sub2api",
		Environment: "test",
		Output:      logger.OutputOptions{ToStdout: false, ToFile: false},
		Sampling:    logger.SamplingOptions{Enabled: false},
	}))
	sink := &v06AC70CorruptAlertSink{}
	logger.SetSink(sink)
	t.Cleanup(func() { logger.SetSink(nil) })
	return sink
}

func TestV06AC70CorruptJournalEntryAlertsThroughFlusherAndRestartDoesNotRepeat(t *testing.T) {
	sink := v06AC70InitAlertSink(t)

	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	valid := redis.XMessage{ID: "2000-0", Values: map[string]any{"row": "7", "cost": "0.5", "at": at.UnixMicro()}}
	// NaN parses as a float but is not usable usage; the entry must be skipped
	// with an ALERT rather than applied as zero.
	corrupt := redis.XMessage{ID: "2001-0", Values: map[string]any{"row": "8", "cost": "NaN", "at": at.UnixMicro()}}

	hook := &v06AC70CorruptJournalHook{msgs: []redis.XMessage{valid, corrupt}}
	client := redis.NewClient(&redis.Options{Addr: "ac70-corrupt-alert.invalid:6379"})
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
	flusher.Stop()

	const corruptAlert = "ALERT: invalid quota journal entry id=2001-0; not applying usage"
	require.Equal(t, 1, sink.count(corruptAlert), "the skipped corrupt entry must reach the local ALERT sink exactly once")
	require.EqualValues(t, 1, flusher.Stats()["flush_invalid"], "the corrupt entry must be counted as invalid")
	require.EqualValues(t, 1, flusher.Stats()["flush_success"])
	require.Zero(t, flusher.Stats()["flush_error"])
	require.True(t, hook.empty(), "ACK must advance past the corrupt entry")

	batches := writer.snapshot()
	require.Len(t, batches, 1)
	batch := batches[0]
	require.Len(t, batch, 2)
	require.False(t, batch[0].Invalid)
	require.EqualValues(t, 7, batch[0].RowID)
	require.Equal(t, 0.5, batch[0].Cost)
	require.True(t, batch[1].Invalid, "the corrupt entry is flagged, not silently zeroed")
	require.Zero(t, batch[1].Cost)
	require.Equal(t, 1, cache.ackCount(), "the committed batch must be acknowledged")
	require.Len(t, cache.acks[0], 2, "the valid and the corrupt journal IDs share one acknowledged batch")

	// Restart re-read: a fresh process over the drained journal finds nothing,
	// writes nothing, acknowledges nothing, and does not repeat the alert.
	restartHook := &v06AC70CorruptJournalHook{}
	restartClient := redis.NewClient(&redis.Options{Addr: "ac70-corrupt-alert-restart.invalid:6379"})
	restartClient.AddHook(restartHook)
	t.Cleanup(func() { _ = restartClient.Close() })
	restartCache := &v06AC70CorruptCache{billingCache: &billingCache{rdb: restartClient}, hook: restartHook}
	restartWriter := &v06AC70CorruptWriter{}

	restarted := service.NewUserPlatformQuotaUsageFlusher(cfg, restartCache, restartWriter)
	restarted.Start()
	restarted.Stop()

	require.GreaterOrEqual(t, restartHook.reads.Load(), int64(1), "the restart must re-read the journal")
	require.Zero(t, restarted.Stats()["flush_success"])
	require.Zero(t, restarted.Stats()["flush_invalid"])
	require.Zero(t, restarted.Stats()["flush_error"])
	require.Empty(t, restartWriter.snapshot(), "the drained journal must not be re-applied after restart")
	require.Zero(t, restartCache.ackCount())
	require.Equal(t, 1, sink.count(corruptAlert), "the restart must not repeat the corrupt-entry alert")
}
