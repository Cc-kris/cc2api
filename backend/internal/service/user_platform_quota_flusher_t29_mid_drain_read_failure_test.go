//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// T29 / AC70 fail-safe coverage for a *transient journal read failure that lands
// after a committed batch in the same drain*. The neighbouring fixtures pin the
// failure of the first read (TestQuotaFlusherReadErrorSkipsApplyAndAckThenRetries)
// and a mid-drain write failure (TestQuotaFlusherMidDrainWriteFailureRetainsUnacknowledgedSuffix),
// but not this interleaving. It is the one path where a successful commit and ACK
// coexist with a failed read in a single drain: the committed prefix must not be
// re-applied or un-ACKed, the unread suffix must stay in the journal, the drain
// must stop instead of hot-looping on the failing read, and the next drain must
// resume at the retained head.
//
// The fixture is an in-memory ordered journal, so the test needs no Redis, no
// database, no sockets and no clock.

type t29MidDrainReadFixture struct {
	BillingCache
	events     []QuotaUsageEvent
	reads      int
	failOnRead int // 1-based read call that returns an error; 0 means never fail
	acked      []string
}

func (j *t29MidDrainReadFixture) ReadQuotaUsage(_ context.Context, size int) ([]QuotaUsageEvent, error) {
	j.reads++
	if j.failOnRead == j.reads {
		return nil, errors.New("redis: i/o timeout")
	}
	return append([]QuotaUsageEvent(nil), j.events[:min(size, len(j.events))]...), nil
}

// AckQuotaUsage accepts only the current head prefix, as deleting stream head
// entries does, and records what was acknowledged.
func (j *t29MidDrainReadFixture) AckQuotaUsage(_ context.Context, events []QuotaUsageEvent) error {
	if len(events) > len(j.events) {
		return errors.New("ack beyond journal head")
	}
	for i, event := range events {
		if j.events[i].ID != event.ID {
			return errors.New("ack is not the journal head prefix")
		}
	}
	for _, event := range events {
		j.acked = append(j.acked, event.ID)
	}
	j.events = j.events[len(events):]
	return nil
}

func TestT29AC70MidDrainReadFailureKeepsCommittedPrefixAndRetriesSuffix(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)

	journal := &t29MidDrainReadFixture{
		events: []QuotaUsageEvent{
			{ID: "1-0", MS: 1, RowID: 7},
			{ID: "2-0", MS: 2, RowID: 7},
			{ID: "3-0", MS: 3, RowID: 8},
			{ID: "4-0", MS: 4, RowID: 8},
			{ID: "5-0", MS: 5, RowID: 8},
		},
		failOnRead: 2,
	}
	writer := &orderedQuotaWriterFixture{}

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 2
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)

	flusher.drain(context.Background())

	// Read 1 returns [1,2]; it is applied and ACKed before read 2 fails. The
	// drain must return on that failure rather than re-reading the same head.
	require.Equal(t, 2, journal.reads, "the drain must stop after the failed read")
	require.Equal(t, [][]string{{"1-0", "2-0"}}, writer.applied, "the committed prefix must be applied exactly once")
	require.Equal(t, []string{"1-0", "2-0"}, journal.acked, "nothing past the committed prefix may be ACKed")
	require.Equal(t, []string{"3-0", "4-0", "5-0"}, eventIDs(journal.events),
		"ACK must precede the failed read, so the unread suffix alone stays in the journal")
	require.EqualValues(t, 1, flusher.Stats()["flush_success"])
	require.EqualValues(t, 1, flusher.Stats()["flush_error"])
	require.EqualValues(t, 2, flusher.Stats()["flush_batch_size"],
		"the failed read must not be counted as a flushed batch")
	require.True(t, sink.ContainsMessage("ALERT: quota batch retained for retry: redis: i/o timeout"),
		"the transient read failure must reach the local ALERT sink")

	// The transient failure clears. The retry resumes at the retained head: it
	// never re-presents the already-committed prefix and never re-alerts it.
	journal.failOnRead = 0
	flusher.drain(context.Background())

	require.Equal(t, [][]string{{"1-0", "2-0"}, {"3-0", "4-0"}, {"5-0"}}, writer.applied,
		"the retry must apply only the retained suffix")
	require.Equal(t, []string{"1-0", "2-0", "3-0", "4-0", "5-0"}, journal.acked,
		"every entry is acknowledged exactly once, in order")
	require.Empty(t, journal.events)
	require.EqualValues(t, 3, flusher.Stats()["flush_success"], "the retry adds the two remaining batches")
	require.EqualValues(t, 1, flusher.Stats()["flush_error"], "the retry must not add a failure")
	require.EqualValues(t, 5, flusher.Stats()["flush_batch_size"])
}
