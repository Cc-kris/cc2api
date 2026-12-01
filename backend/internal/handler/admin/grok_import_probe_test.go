//go:build unit

package admin

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type grokImportProbeStub struct {
	mu           sync.Mutex
	calls        map[int64]int
	failures     map[int64]error
	active       int
	maxActive    int
	deadlineSeen bool
	block        <-chan struct{}
	started      chan int64
	done         chan int64
}

func newGrokImportProbeStub(buffer int) *grokImportProbeStub {
	return &grokImportProbeStub{
		calls:    make(map[int64]int),
		failures: make(map[int64]error),
		started:  make(chan int64, buffer),
		done:     make(chan int64, buffer),
	}
}

func (s *grokImportProbeStub) QueryQuota(ctx context.Context, accountID int64) (*service.GrokQuotaProbeResult, error) {
	_, deadlineSeen := ctx.Deadline()
	s.mu.Lock()
	s.calls[accountID]++
	s.active++
	if s.active > s.maxActive {
		s.maxActive = s.active
	}
	s.deadlineSeen = s.deadlineSeen || deadlineSeen
	s.mu.Unlock()

	s.started <- accountID
	var ctxErr error
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			ctxErr = ctx.Err()
		}
	}

	s.mu.Lock()
	s.active--
	failure := s.failures[accountID]
	s.mu.Unlock()
	s.done <- accountID
	if ctxErr != nil {
		return nil, ctxErr
	}
	if failure != nil {
		return nil, failure
	}
	return &service.GrokQuotaProbeResult{
		Source:         "hybrid_probe",
		Model:          "grok-4.5",
		StatusCode:     200,
		ResetSupported: false,
	}, nil
}

func (s *grokImportProbeStub) snapshot() (map[int64]int, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := make(map[int64]int, len(s.calls))
	for id, count := range s.calls {
		calls[id] = count
	}
	return calls, s.maxActive, s.deadlineSeen
}

type grokImportProbeSchedulerTestSnapshot struct {
	queued      int
	outstanding int
	workers     int
	maxWorkers  int
}

func snapshotGrokImportProbeScheduler(s *grokImportProbeScheduler) grokImportProbeSchedulerTestSnapshot {
	if s == nil {
		return grokImportProbeSchedulerTestSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return grokImportProbeSchedulerTestSnapshot{
		queued:      len(s.queue),
		outstanding: len(s.outstanding),
		workers:     s.workers,
		maxWorkers:  s.maxWorkers,
	}
}

func newGrokOAuthImportAccount(id int64) *service.Account {
	return &service.Account{
		ID:       id,
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeOAuth,
	}
}

func awaitGrokProbeSignal(t *testing.T, signals <-chan int64) int64 {
	t.Helper()
	select {
	case id := <-signals:
		return id
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for Grok import probe")
		return 0
	}
}

func TestGrokImportProbeSchedulerProbesSingleAccountOnce(t *testing.T) {
	scheduler := newGrokImportProbeScheduler(1, time.Second)
	prober := newGrokImportProbeStub(1)

	scheduler.schedule(prober, newGrokOAuthImportAccount(101))
	require.Equal(t, int64(101), awaitGrokProbeSignal(t, prober.done))

	calls, maxActive, deadlineSeen := prober.snapshot()
	require.Equal(t, map[int64]int{101: 1}, calls)
	require.Equal(t, 1, maxActive)
	require.True(t, deadlineSeen)
	require.Eventually(t, func() bool {
		snapshot := snapshotGrokImportProbeScheduler(scheduler)
		return snapshot.queued == 0 && snapshot.workers == 0
	}, time.Second, 10*time.Millisecond)
}

func TestGrokImportProbeSchedulerBoundsQueueAndDeduplicates(t *testing.T) {
	const workerCount, firstID = 3, 101
	const acceptedCount = workerCount + grokImportProbeQueueLimit
	const droppedID = firstID + acceptedCount
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	scheduler := newGrokImportProbeScheduler(workerCount, 5*time.Second)
	prober := newGrokImportProbeStub(acceptedCount + 4)
	prober.block = release
	prober.failures[150] = infraerrors.New(502, "GROK_TEST_PROBE_FAILED", "sensitive-upstream-body")

	for id := int64(firstID); id < firstID+workerCount; id++ {
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
	}
	for i := 0; i < workerCount; i++ {
		awaitGrokProbeSignal(t, prober.started)
	}
	// Duplicate the running account before the queue fills. Then duplicate a
	// queued account; neither may consume a pending slot.
	scheduler.schedule(prober, newGrokOAuthImportAccount(firstID))
	for id := int64(firstID + workerCount); id < droppedID; id++ {
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
	}
	scheduler.schedule(prober, newGrokOAuthImportAccount(droppedID))
	snapshot := snapshotGrokImportProbeScheduler(scheduler)
	require.Equal(t, grokImportProbeQueueLimit, snapshot.queued)
	require.Equal(t, acceptedCount, snapshot.outstanding)
	require.Equal(t, workerCount, snapshot.workers)
	require.Equal(t, workerCount, snapshot.maxWorkers)
	unblock()
	for i := 0; i < acceptedCount; i++ {
		awaitGrokProbeSignal(t, prober.done)
	}
	require.Eventually(t, func() bool {
		snapshot = snapshotGrokImportProbeScheduler(scheduler)
		return snapshot.queued == 0 && snapshot.workers == 0 && snapshot.outstanding == 0
	}, time.Second, 10*time.Millisecond)
	calls, maxActive, _ := prober.snapshot()
	require.Len(t, calls, acceptedCount)
	for id := int64(firstID); id < droppedID; id++ {
		require.Equal(t, 1, calls[id])
	}
	require.NotContains(t, calls, int64(droppedID))
	require.Equal(t, workerCount, maxActive)
	// A rejected task can be submitted later; a failed task can be resubmitted.
	for _, id := range []int64{droppedID, 150} {
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
		require.Equal(t, id, awaitGrokProbeSignal(t, prober.done))
	}
}

func TestGrokImportProbeSchedulerGivesQueuedAccountAFullDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scheduler := newGrokImportProbeScheduler(defaultGrokImportProbeScheduler.concurrency, defaultGrokImportProbeScheduler.timeout)
		prober := newGrokImportProbeStub(4)
		prober.block = make(chan struct{})
		start := time.Now()
		for id := int64(1); id <= 4; id++ {
			scheduler.schedule(prober, newGrokOAuthImportAccount(id))
		}
		scheduler.schedule(prober, newGrokOAuthImportAccount(4))

		synctest.Wait()
		require.Len(t, prober.started, 3)
		require.ElementsMatch(t, []int64{1, 2, 3}, []int64{<-prober.started, <-prober.started, <-prober.started})
		require.Equal(t, 1, snapshotGrokImportProbeScheduler(scheduler).queued)
		require.Equal(t, int64(4), <-prober.started)
		require.Equal(t, 25*time.Second, time.Since(start))

		time.Sleep(24 * time.Second)
		synctest.Wait()
		require.Len(t, prober.done, 3)
		require.ElementsMatch(t, []int64{1, 2, 3}, []int64{<-prober.done, <-prober.done, <-prober.done})
		require.Equal(t, int64(4), <-prober.done)
		require.Equal(t, 50*time.Second, time.Since(start))

		synctest.Wait()
		calls, maxActive, _ := prober.snapshot()
		require.Equal(t, map[int64]int{1: 1, 2: 1, 3: 1, 4: 1}, calls)
		require.Equal(t, 3, maxActive)
		require.Zero(t, snapshotGrokImportProbeScheduler(scheduler).outstanding)
	})
}

func TestGrokImportProbeSchedulerTimeoutCancelsProbe(t *testing.T) {
	neverRelease := make(chan struct{})
	scheduler := newGrokImportProbeScheduler(1, 20*time.Millisecond)
	prober := newGrokImportProbeStub(1)
	prober.block = neverRelease

	scheduler.schedule(prober, newGrokOAuthImportAccount(201))
	require.Equal(t, int64(201), awaitGrokProbeSignal(t, prober.done))

	calls, _, _ := prober.snapshot()
	require.Equal(t, 1, calls[201])
}

func TestGrokImportProbeSchedulerSkipsMissingServiceAndNonGrokAccounts(t *testing.T) {
	scheduler := newGrokImportProbeScheduler(1, time.Second)
	prober := newGrokImportProbeStub(1)

	scheduler.schedule(nil, newGrokOAuthImportAccount(301))
	scheduler.schedule(prober, &service.Account{ID: 302, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth})
	scheduler.schedule(prober, &service.Account{ID: 303, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey})

	select {
	case id := <-prober.started:
		t.Fatalf("unexpected probe for account %d", id)
	case <-time.After(50 * time.Millisecond):
	}
	calls, _, _ := prober.snapshot()
	require.Empty(t, calls)
}

type grokImportProbeLogBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *grokImportProbeLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *grokImportProbeLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestGrokImportProbeFailureLogDoesNotIncludeErrorMessage(t *testing.T) {
	var logs grokImportProbeLogBuffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previousLogger)

	scheduler := newGrokImportProbeScheduler(1, time.Second)
	prober := newGrokImportProbeStub(1)
	prober.failures[401] = infraerrors.New(502, "GROK_TEST_PROBE_FAILED", "refresh-token-secret")
	scheduler.schedule(prober, newGrokOAuthImportAccount(401))
	awaitGrokProbeSignal(t, prober.done)

	require.Eventually(t, func() bool {
		snapshot := snapshotGrokImportProbeScheduler(scheduler)
		return snapshot.queued == 0 && snapshot.workers == 0
	}, time.Second, 10*time.Millisecond)
	require.Contains(t, logs.String(), "grok_import_active_probe_failed")
	require.Contains(t, logs.String(), "GROK_TEST_PROBE_FAILED")
	require.NotContains(t, logs.String(), "refresh-token-secret")
}
