//go:build unit

package service

import (
	"bytes"
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type rebuildTimingTestCache struct {
	SchedulerCache

	lockGranted bool
	setErr      error
}

func (c *rebuildTimingTestCache) TryLockBucket(context.Context, SchedulerBucket, time.Duration) (bool, error) {
	return c.lockGranted, nil
}

func (c *rebuildTimingTestCache) UnlockBucket(context.Context, SchedulerBucket) error {
	return nil
}

func (c *rebuildTimingTestCache) CaptureBucketWriteToken(_ context.Context, bucket SchedulerBucket) (SchedulerBucketWriteToken, error) {
	return SchedulerBucketWriteToken{Bucket: bucket, Epoch: 1}, nil
}

func (c *rebuildTimingTestCache) SetSnapshot(ctx context.Context, bucket SchedulerBucket, token SchedulerBucketWriteToken, accounts []Account) error {
	return c.setErr
}

type rebuildTimingTestAccountRepo struct {
	AccountRepository
	delay time.Duration
}

func (r *rebuildTimingTestAccountRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]Account, error) {
	time.Sleep(r.delay)
	return []Account{
		{ID: 1, Platform: platform, Status: StatusActive, Schedulable: true},
		{ID: 2, Platform: platform, Status: StatusActive, Schedulable: true},
	}, nil
}

func TestSchedulerRebuildBucketElapsedDurationLogged(t *testing.T) {
	// Capture slog output to verify elapsed_ms field is present and reasonable.
	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	defer slog.SetDefault(previousLogger)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	cache := &rebuildTimingTestCache{lockGranted: true}
	accounts := &rebuildTimingTestAccountRepo{delay: 10 * time.Millisecond}

	svc := &SchedulerSnapshotService{
		cache:       cache,
		accountRepo: accounts,
	}

	bucket := SchedulerBucket{GroupID: 1, Platform: "test", Mode: SchedulerModeSingle}
	task := schedulerBucketWriteTask{
		bucket: bucket,
		token:  SchedulerBucketWriteToken{Bucket: bucket, Epoch: 1},
	}

	err := svc.rebuildBucketWithTokenPolicy(context.Background(), task, "test_reason", false)
	require.NoError(t, err)

	// Verify the log output contains elapsed_ms.
	logOutput := logBuf.String()
	t.Logf("Log output:\n%s", logOutput)
	require.Contains(t, logOutput, "rebuild ok")
	require.Contains(t, logOutput, "test_reason")
	require.Contains(t, logOutput, "size=2")

	// The injected repo delay is a time.Sleep of at least 10ms, and the timed
	// window contains that call, so the logged value must be at least 10.
	// No upper bound is asserted to avoid flakiness across machines.
	require.GreaterOrEqual(t, parseRebuildElapsedMS(t, logOutput), int64(10))
}

func TestSchedulerRebuildBucketElapsedDurationInMilliseconds(t *testing.T) {
	// Verify that elapsed_ms is logged as an integer millisecond value,
	// not a fractional second or other unit.
	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	defer slog.SetDefault(previousLogger)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	cache := &rebuildTimingTestCache{lockGranted: true}
	accounts := &rebuildTimingTestAccountRepo{delay: 1 * time.Millisecond}

	svc := &SchedulerSnapshotService{
		cache:       cache,
		accountRepo: accounts,
	}

	bucket := SchedulerBucket{GroupID: 2, Platform: "test2", Mode: SchedulerModeForced}
	task := schedulerBucketWriteTask{
		bucket: bucket,
		token:  SchedulerBucketWriteToken{Bucket: bucket, Epoch: 1},
	}

	err := svc.rebuildBucketWithTokenPolicy(context.Background(), task, "metric_test", false)
	require.NoError(t, err)

	logOutput := logBuf.String()
	// The value comes from Duration.Milliseconds() (int64, truncated). The
	// injected 1ms sleep guarantees the window is at least 1ms, so the
	// integer must be >= 1. parseRebuildElapsedMS fails outright if the field
	// is missing or not a bare integer, which is the unit-format check.
	assert.GreaterOrEqual(t, parseRebuildElapsedMS(t, logOutput), int64(1), "got:\n%s", logOutput)
}

// parseRebuildElapsedMS extracts the integer elapsed_ms value from the
// slog output of a rebuild-ok line. The regex requires a bare decimal
// integer directly after the key, so fractional or unit-suffixed values fail.
func parseRebuildElapsedMS(t *testing.T, logOutput string) int64 {
	t.Helper()
	// slog TextHandler formats key=value pairs; match the integer after elapsed_ms=
	m := regexp.MustCompile(`elapsed_ms=([0-9]+)(?:\s|$)`).FindStringSubmatch(logOutput)
	require.Len(t, m, 2, "elapsed_ms integer value not found:\n%s", logOutput)
	v, err := strconv.ParseInt(m[1], 10, 64)
	require.NoError(t, err)
	return v
}
