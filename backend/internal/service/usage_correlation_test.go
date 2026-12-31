//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

type correlationWriter struct {
	UsageLogRepository
	log *UsageLog
}

func (w *correlationWriter) CreateBestEffort(_ context.Context, l *UsageLog) error {
	w.log = l
	return nil
}

func TestUsageCorrelationDoesNotChangeBilling(t *testing.T) {
	for _, up := range []string{"upstream-id", ""} {
		parent, cancel := context.WithCancel(context.WithValue(context.Background(), ctxkey.ClientRequestID, "logical-uuid"))
		w := new(correlationWriter)
		task := WithUsageCorrelation(parent, func(bg context.Context) {
			require.NoError(t, bg.Err())
			require.Nil(t, bg.Value(ctxkey.ClientRequestID))
			id := resolveUsageBillingRequestID(bg, up)
			if up != "" {
				require.Equal(t, up, id)
			}
			writeUsageLogBestEffort(bg, w, &UsageLog{RequestID: id}, "test")
		})
		cancel()
		task(context.Background())
		require.NotNil(t, w.log)
		require.Equal(t, "logical-uuid", w.log.OpsRequestID)
		require.NotEqual(t, "client:logical-uuid", w.log.RequestID)
	}
}
