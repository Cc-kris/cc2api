package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUsageNotificationsBoundWorkAndCancelOnStop(t *testing.T) {
	w := newUsageNotificationWorker()
	t.Cleanup(w.stop)
	started := make(chan context.Context, usageNotificationWorkers)
	var running, queuedRan atomic.Int64
	for range usageNotificationWorkers {
		require.True(t, w.submit(func(ctx context.Context) {
			running.Add(1)
			defer running.Add(-1)
			started <- ctx
			<-ctx.Done()
		}))
	}
	for range usageNotificationWorkers {
		select {
		case ctx := <-started:
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.InDelta(t, usageNotificationTimeout.Seconds(), time.Until(deadline).Seconds(), 2)
		case <-time.After(2 * time.Second):
			t.Fatal("notification worker did not start")
		}
	}
	for range usageNotificationQueueSize {
		require.True(t, w.submit(func(context.Context) { queuedRan.Add(1) }))
	}
	require.False(t, w.submit(func(context.Context) { queuedRan.Add(1) }))
	require.Equal(t, int64(usageNotificationWorkers), running.Load())
	require.Equal(t, uint64(1), w.dropped.Load())

	w.stop()
	w.stop()
	require.Zero(t, running.Load())
	require.Zero(t, queuedRan.Load(), "shutdown must not start queued settings reads or email deliveries")
	require.False(t, w.submit(func(context.Context) { t.Error("stopped worker accepted work") }))
}

type notificationCancellationSettings struct {
	SettingRepository
	started chan context.Context
}

func (s *notificationCancellationSettings) GetValue(ctx context.Context, _ string) (string, error) {
	s.started <- ctx
	<-ctx.Done()
	return "", ctx.Err()
}

func TestBalanceNotifyStopCancelsSettingsReads(t *testing.T) {
	settings := &notificationCancellationSettings{started: make(chan context.Context, 1)}
	s := NewBalanceNotifyService(NewEmailService(settings, nil), settings, nil, nil)
	t.Cleanup(s.Stop)
	queueAccountQuotaNotification(&postUsageBillingParams{
		Cost:                  &CostBreakdown{TotalCost: 1},
		Account:               &Account{ID: 1, Type: AccountTypeAPIKey, Extra: map[string]any{"quota_limit": 100.0}},
		AccountRateMultiplier: 1,
	}, s, nil)
	select {
	case ctx := <-settings.started:
		_, ok := ctx.Deadline()
		require.True(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("notification settings read did not start")
	}
	s.Stop()
}

func TestBillingNotificationWorkerCancelledContextSkipsEmailSend(t *testing.T) {
	settings := &notificationCancellationSettings{started: make(chan context.Context, 1)}
	s := NewBalanceNotifyService(NewEmailService(settings, nil), settings, nil, nil)
	t.Cleanup(s.Stop)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Both helpers must return immediately on a cancelled context without touching SMTP settings.
	s.sendBalanceLowEmails(ctx, []string{"user@example.com"}, 1, "u", "user@example.com", 5, 10, "Site", "")
	s.sendQuotaAlertEmails(ctx, []string{"admin@example.com"}, 1, "acc", PlatformOpenAI, quotaDim{name: quotaDimDaily, limit: 100, threshold: 20}, 90, "Site")

	select {
	case <-settings.started:
		t.Fatal("cancelled notification context should not invoke email settings read")
	default:
	}
}
