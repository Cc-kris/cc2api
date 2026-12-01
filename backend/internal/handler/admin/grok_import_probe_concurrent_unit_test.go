//go:build unit

package admin

import (
	"context"
	"sync"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const grokImportConcurrentSubmitters = 20

// grokImportModeProber blocks each probe until release is closed, then panics
// (ID%3==0), fails (ID%3==1), or succeeds (otherwise). It records per-ID calls
// and peak concurrent probes. Every probe reports on finished, including panics.
type grokImportModeProber struct {
	release   <-chan struct{}
	finished  chan int64
	mu        sync.Mutex
	calls     map[int64]int
	active    int
	maxActive int
}

func newGrokImportModeProber(release <-chan struct{}, buffer int) *grokImportModeProber {
	return &grokImportModeProber{
		release:  release,
		finished: make(chan int64, buffer),
		calls:    make(map[int64]int),
	}
}

func (p *grokImportModeProber) QueryQuota(_ context.Context, accountID int64) (*service.GrokQuotaProbeResult, error) {
	p.mu.Lock()
	p.calls[accountID]++
	p.active++
	if p.active > p.maxActive {
		p.maxActive = p.active
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
		p.finished <- accountID
	}()

	<-p.release
	switch accountID % 3 {
	case 0:
		panic("synthetic prober panic")
	case 1:
		return nil, infraerrors.New(502, "GROK_TEST_PROBE_FAILED", "synthetic-upstream-failure")
	default:
		return &service.GrokQuotaProbeResult{
			Source:     "hybrid_probe",
			Model:      "grok-4.5",
			StatusCode: 200,
		}, nil
	}
}

func (p *grokImportModeProber) snapshot() (map[int64]int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := make(map[int64]int, len(p.calls))
	for id, count := range p.calls {
		calls[id] = count
	}
	return calls, p.maxActive
}

// submitGrokImportProbesConcurrently releases grokImportConcurrentSubmitters
// goroutines from a shared barrier. Each goroutine submits a disjoint slice of
// ids, and the call returns only after every submission has returned.
func submitGrokImportProbesConcurrently(
	scheduler *grokImportProbeScheduler,
	prober grokImportProber,
	ids []int64,
) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < grokImportConcurrentSubmitters; g++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			<-start
			for i := offset; i < len(ids); i += grokImportConcurrentSubmitters {
				scheduler.schedule(prober, newGrokOAuthImportAccount(ids[i]))
			}
		}(g)
	}
	close(start)
	wg.Wait()
}

func TestGrokImportProbeSchedulerConcurrentSubmissionsDrainAfterPanicsAndFailures(t *testing.T) {
	const workerCount = 3
	const acceptedCount = workerCount + grokImportProbeQueueLimit
	const submitCount = 200

	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	scheduler := newGrokImportProbeScheduler(workerCount, 5*time.Second)
	prober := newGrokImportModeProber(release, submitCount+acceptedCount)

	ids := make([]int64, submitCount)
	for i := range ids {
		ids[i] = int64(1000 + i)
	}

	// Start the workers serially and wait until they have popped their tasks.
	// Otherwise the queue depth seen by the concurrent phase is timing-dependent.
	for _, id := range ids[:workerCount] {
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
	}
	require.Eventually(t, func() bool {
		snapshot := snapshotGrokImportProbeScheduler(scheduler)
		return snapshot.queued == 0 && snapshot.workers == workerCount
	}, time.Second, time.Millisecond)

	// Probes block until unblock, so the accepted set is fixed while the
	// concurrent submitters race: exactly the pending capacity is admitted.
	submitGrokImportProbesConcurrently(scheduler, prober, ids[workerCount:])
	snapshot := snapshotGrokImportProbeScheduler(scheduler)
	require.Equal(t, grokImportProbeQueueLimit, snapshot.queued)
	require.Equal(t, acceptedCount, snapshot.outstanding)
	require.Equal(t, workerCount, snapshot.workers)
	require.Equal(t, workerCount, snapshot.maxWorkers)

	unblock()
	for i := 0; i < acceptedCount; i++ {
		awaitGrokProbeSignal(t, prober.finished)
	}
	require.Eventually(t, func() bool {
		snapshot := snapshotGrokImportProbeScheduler(scheduler)
		return snapshot.queued == 0 && snapshot.workers == 0 && snapshot.outstanding == 0
	}, time.Second, 10*time.Millisecond)

	calls, maxActive := prober.snapshot()
	require.Len(t, calls, acceptedCount)
	require.Equal(t, workerCount, maxActive)
	for _, count := range calls {
		require.Equal(t, 1, count)
	}

	// Pick a panicking ID (1002, 1002%3==0) and a rejected ID, then resubmit both
	// after the drain. Neither may be blocked by stale outstanding state.
	var rejectedID int64
	for _, id := range ids {
		if _, probed := calls[id]; !probed {
			rejectedID = id
			break
		}
	}
	require.NotZero(t, rejectedID)
	const panickedID = int64(1002)
	require.Equal(t, 1, calls[panickedID])
	for _, id := range []int64{panickedID, rejectedID} {
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
		require.Equal(t, id, awaitGrokProbeSignal(t, prober.finished))
	}
	require.Eventually(t, func() bool {
		snapshot := snapshotGrokImportProbeScheduler(scheduler)
		return snapshot.queued == 0 && snapshot.workers == 0 && snapshot.outstanding == 0
	}, time.Second, 10*time.Millisecond)
	calls, _ = prober.snapshot()
	require.Equal(t, 2, calls[panickedID])
	require.Equal(t, 1, calls[rejectedID])
}
