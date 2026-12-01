//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// orderedQuotaJournalFixture models the ordered journal cursor in memory. An ACK
// is accepted only for the current head prefix, as deleting the stream head would be.
type orderedQuotaJournalFixture struct {
	BillingCache
	events []QuotaUsageEvent
	reads  []int
	acked  []string
}

func (j *orderedQuotaJournalFixture) ReadQuotaUsage(_ context.Context, size int) ([]QuotaUsageEvent, error) {
	j.reads = append(j.reads, size)
	return append([]QuotaUsageEvent(nil), j.events[:min(size, len(j.events))]...), nil
}

func (j *orderedQuotaJournalFixture) AckQuotaUsage(_ context.Context, events []QuotaUsageEvent) error {
	if len(events) > len(j.events) {
		return errors.New("ack beyond journal head")
	}
	for i, event := range events {
		if j.events[i].ID != event.ID {
			return errors.New("ack is not the journal head prefix")
		}
		j.acked = append(j.acked, event.ID)
	}
	j.events = j.events[len(events):]
	return nil
}

// orderedQuotaWriterFixture records the IDs of each applied batch. While failing
// is set, a batch returns an error and nothing from it is committed.
type orderedQuotaWriterFixture struct {
	UserPlatformQuotaRepository
	failCall int // 1-based apply call that fails; 0 means never fail
	applied  [][]string
}

func (w *orderedQuotaWriterFixture) ApplyQuotaUsage(_ context.Context, events []QuotaUsageEvent) error {
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	w.applied = append(w.applied, ids)
	if w.failCall != 0 && len(w.applied) == w.failCall {
		return errors.New("unavailable")
	}
	return nil
}

func TestQuotaFlusherMidDrainWriteFailureRetainsUnacknowledgedSuffix(t *testing.T) {
	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 2
	journal := &orderedQuotaJournalFixture{events: []QuotaUsageEvent{
		{ID: "1-0", MS: 1, RowID: 7}, {ID: "2-0", MS: 2, RowID: 7}, {ID: "3-0", MS: 3, RowID: 7},
		{ID: "4-0", MS: 4, RowID: 7}, {ID: "5-0", MS: 5, RowID: 7},
	}}
	writer := &orderedQuotaWriterFixture{}
	f := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)

	// Batch [1,2] commits and is ACKed. Batch [3,4] (apply call 2) fails, so the
	// drain stops before it reads [5]. Nothing from [3,4] or [5] is ACKed.
	writer.failCall = 2
	f.drain(context.Background())
	require.Equal(t, [][]string{{"1-0", "2-0"}, {"3-0", "4-0"}}, writer.applied)
	require.Equal(t, []string{"1-0", "2-0"}, journal.acked)
	require.Equal(t, []string{"3-0", "4-0", "5-0"}, eventIDs(journal.events))
	require.EqualValues(t, 1, f.Stats()["flush_success"])
	require.EqualValues(t, 1, f.Stats()["flush_error"])
	require.EqualValues(t, 2, f.Stats()["flush_batch_size"])

	// The retry re-presents the unacknowledged batch [3,4], then [5]. A short
	// batch ends the drain without another read.
	writer.failCall = 0
	writer.applied = nil
	f.drain(context.Background())
	require.Equal(t, [][]string{{"3-0", "4-0"}, {"5-0"}}, writer.applied)
	require.Equal(t, []string{"1-0", "2-0", "3-0", "4-0", "5-0"}, journal.acked)
	require.Empty(t, journal.events)
	require.Equal(t, []int{2, 2, 2, 2}, journal.reads, "two reads per drain; the short tail read ends the second drain")
	require.EqualValues(t, 3, f.Stats()["flush_success"], "retry adds two successful batches")
	require.EqualValues(t, 1, f.Stats()["flush_error"], "retry must not add a failure")
	require.EqualValues(t, 5, f.Stats()["flush_batch_size"])
}

func eventIDs(events []QuotaUsageEvent) []string {
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	return ids
}
