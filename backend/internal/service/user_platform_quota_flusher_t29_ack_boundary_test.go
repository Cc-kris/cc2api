//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// T29 fail-safe coverage for the *durable-commit + lost-ACK* boundary. The
// existing unit fixtures pin the flusher's retry order (read -> apply -> ACK)
// but their writer never advances a cursor, so none of them can distinguish
// "ACK retried without re-applying" from "ACK retried and re-applied". In
// production the ACK is a Redis XDEL *after* the PostgreSQL transaction has
// already committed both the usage snapshot and the cursor; a lost ACK re-reads
// the same entries and relies on the cursor to make the replay a no-op. The
// real ApplyQuotaUsage only exists under the `integration` build tag, so this
// fixture models exactly that contract in memory: the writer commits, advances
// a strictly-ordered cursor, and reports an effective apply only for events
// past the cursor. No Redis, database, socket or clock.

// t29AckBoundaryWriter models ApplyQuotaUsage's prefix-skip contract:
//   - events after the cursor are committed and the cursor advances;
//   - events at or before the cursor are replay and apply nothing.
//
// It records, per call, the IDs handed to it and how many of them were
// actually effective, so a double-apply is visible as an effective count > 0
// for an already-committed batch.
type t29AckBoundaryWriter struct {
	UserPlatformQuotaRepository
	ms, seq     int64
	calls       [][]string
	effective   []int
	committedAt []string // every ID that advanced the cursor, in order
}

func (w *t29AckBoundaryWriter) ApplyQuotaUsage(_ context.Context, events []QuotaUsageEvent) error {
	ids := make([]string, 0, len(events))
	var applied int
	for _, event := range events {
		ids = append(ids, event.ID)
		after := event.MS > w.ms || event.MS == w.ms && event.Seq > w.seq
		if !after {
			continue // replay of a committed prefix: a no-op, as the cursor makes it
		}
		w.ms, w.seq = event.MS, event.Seq
		w.committedAt = append(w.committedAt, event.ID)
		applied++
	}
	w.calls = append(w.calls, ids)
	w.effective = append(w.effective, applied)
	return nil
}

// t29AckBoundaryJournal models the Redis stream: ACK is the only thing that
// removes entries, and it fails on demand *after* the writer has committed.
type t29AckBoundaryJournal struct {
	BillingCache
	events   []QuotaUsageEvent
	ackErr   error // when non-nil, ACK returns it and removes nothing
	ackCalls int
}

func (j *t29AckBoundaryJournal) ReadQuotaUsage(_ context.Context, size int) ([]QuotaUsageEvent, error) {
	return append([]QuotaUsageEvent(nil), j.events[:min(size, len(j.events))]...), nil
}

func (j *t29AckBoundaryJournal) AckQuotaUsage(_ context.Context, events []QuotaUsageEvent) error {
	j.ackCalls++
	if j.ackErr != nil {
		return j.ackErr
	}
	if len(events) > len(j.events) {
		return errors.New("ack beyond journal head")
	}
	j.events = j.events[len(events):]
	return nil
}

func TestT29AC70LostACKAfterCommitReplayIsDeduplicatedByCursor(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)

	journal := &t29AckBoundaryJournal{
		events: []QuotaUsageEvent{
			{ID: "1-0", MS: 1, RowID: 7, Cost: 1},
			{ID: "2-0", MS: 2, RowID: 7, Cost: 1},
		},
		ackErr: errors.New("redis: connection reset during XDEL script"),
	}
	writer := &t29AckBoundaryWriter{}
	f := NewUserPlatformQuotaUsageFlusher(&config.Config{}, journal, writer)

	// Drain 1: read succeeds, the writer commits and advances the cursor, then
	// the ACK fails. The batch is retained, so the failure is visible and
	// counted, never reported as a success.
	f.drain(context.Background())
	require.Equal(t, [][]string{{"1-0", "2-0"}}, writer.calls, "the committed batch must reach the writer once")
	require.Equal(t, []int{2}, writer.effective, "both entries are effective on the first commit")
	require.Equal(t, []string{"1-0", "2-0"}, writer.committedAt)
	require.Equal(t, []string{"1-0", "2-0"}, eventIDs(journal.events), "a failed ACK must not remove the entries")
	require.Equal(t, 1, journal.ackCalls)
	require.EqualValues(t, 1, f.Stats()["flush_error"])
	require.Zero(t, f.Stats()["flush_success"])
	require.True(t, sink.ContainsMessage("ALERT: quota batch retained for retry: redis: connection reset during XDEL script"),
		"the lost ACK must reach the local ALERT sink")

	// Restart/drain 2: the same entries are re-read because the ACK never
	// landed, but the cursor the writer advanced makes the replay a no-op. This
	// is the property no prior unit fixture asserted.
	journal.ackErr = nil
	f.drain(context.Background())
	require.Equal(t, [][]string{{"1-0", "2-0"}, {"1-0", "2-0"}}, writer.calls,
		"an unacknowledged batch is re-presented to the writer")
	require.Equal(t, []int{2, 0}, writer.effective,
		"the replayed batch must apply nothing: the cursor deduplicates it, not the ACK")
	require.Equal(t, []string{"1-0", "2-0"}, writer.committedAt,
		"the cursor must advance exactly once, on the first commit")
	require.Empty(t, journal.events, "the successful ACK finally removes the retained entries")
	require.Equal(t, 2, journal.ackCalls)
	require.EqualValues(t, 1, f.Stats()["flush_error"], "the retry must not add a failure")
	require.EqualValues(t, 1, f.Stats()["flush_success"])
}
