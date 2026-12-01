package repository

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type quotaJournalReadHook struct {
	t        *testing.T
	messages []redis.XMessage
	reads    int
}

func (*quotaJournalReadHook) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("quota read fixture must not dial Redis")
	}
}

func (h *quotaJournalReadHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, command redis.Cmder) error {
		h.t.Helper()
		h.reads++
		require.Equal(h.t, []any{"xrange", quotaJournalKey, "-", "+", "count", int64(10)}, command.Args())
		require.IsType(h.t, &redis.XMessageSliceCmd{}, command)
		command.(*redis.XMessageSliceCmd).SetVal(h.messages)
		return nil
	}
}

func (*quotaJournalReadHook) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error {
		return fmt.Errorf("quota read fixture must not pipeline")
	}
}

func TestV06AC70ReadQuotaUsageMarksCorruptEntryInvalidWithoutZeroUsage(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	messages := []redis.XMessage{
		{ID: "1000-0", Values: map[string]any{"row": "7", "cost": "0.5", "at": at.UnixMicro()}},
		{ID: "1001-0", Values: map[string]any{"row": "8", "cost": "NaN", "at": at.UnixMicro()}},
		{ID: "1002-0", Values: map[string]any{"row": "9", "cost": "0.25", "at": at.UnixMicro()}},
	}
	client := redis.NewClient(&redis.Options{Addr: "quota-fixture.invalid:6379"})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	hook := &quotaJournalReadHook{t: t, messages: messages}
	client.AddHook(hook)

	events, err := (&billingCache{rdb: client}).ReadQuotaUsage(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, hook.reads)
	require.Len(t, events, 3)
	for i, want := range []struct {
		row      int64
		cost     float64
		observed time.Time
		valid    bool
	}{{7, 0.5, at, true}, {8, 0, time.Time{}, false}, {9, 0.25, at, true}} {
		require.Equal(t, messages[i].ID, events[i].ID)
		require.EqualValues(t, 1000+i, events[i].MS)
		require.Zero(t, events[i].Seq)
		require.Equal(t, want.row, events[i].RowID, "keep the row ID for pending-marker cleanup")
		require.Equal(t, want.cost, events[i].Cost)
		require.Equal(t, want.observed, events[i].At)
		require.Equal(t, !want.valid, events[i].Invalid)
		require.Equal(t, want.valid, validQuotaEvent(events[i]))
	}
}
