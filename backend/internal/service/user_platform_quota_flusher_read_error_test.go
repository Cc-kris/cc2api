//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// A failed journal read must stop the batch before any PG write or ACK, leave
// the retained entries in place, and retry them once the read recovers.
func TestQuotaFlusherReadErrorSkipsApplyAndAckThenRetries(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{ID: "1-0", MS: 1, RowID: 7, Cost: 1}}}
	journal.readErr = errors.New("read timeout")
	writer := &quotaBatchFake{}
	f := NewUserPlatformQuotaUsageFlusher(&config.Config{}, journal, writer)

	f.drain(context.Background())
	require.Equal(t, 1, journal.read)
	require.Zero(t, writer.calls, "a failed read must not reach the batch writer")
	require.Zero(t, journal.ack, "a failed read must not ACK")
	require.Len(t, journal.events, 1, "entries must remain in the journal")
	require.True(t, sink.ContainsMessage("ALERT: quota batch retained for retry: read timeout"), "missing read failure alert")
	require.EqualValues(t, 1, f.Stats()["flush_error"])
	require.Zero(t, f.Stats()["flush_success"])

	journal.readErr = nil
	f.drain(context.Background())
	require.Equal(t, 1, writer.calls)
	require.Equal(t, 1, journal.ack)
	require.Empty(t, journal.events)
	require.EqualValues(t, 1, f.Stats()["flush_success"])
	require.EqualValues(t, 1, f.Stats()["flush_error"])
}
