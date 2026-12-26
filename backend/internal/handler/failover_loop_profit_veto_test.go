//go:build unit

package handler

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestHandleSelectionExhaustedStopsAfterProfitVeto covers V09-AC24: when the
// request already vetoed an account for profit, selection exhaustion must not take
// the single-account 503 backoff path. Clearing FailedAccountIDs cannot re-admit a
// vetoed account, so retrying would repeat the same failure in a loop.
func TestHandleSelectionExhaustedStopsAfterProfitVeto(t *testing.T) {
	ctx := service.WithProfitVetoBudget(context.Background())
	service.RecordProfitVetoForRequest(ctx, 100)

	fs := NewFailoverState(3, false)
	fs.LastFailoverErr = newTestFailoverErr(503, false, false)
	fs.SwitchCount = 1

	start := time.Now()
	action := fs.HandleSelectionExhausted(ctx)
	elapsed := time.Since(start)

	require.Equal(t, FailoverExhausted, action)
	require.Less(t, elapsed, 100*time.Millisecond, "must not sleep the single-account backoff")
}
