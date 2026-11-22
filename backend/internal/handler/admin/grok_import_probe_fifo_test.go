//go:build unit

package admin

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Queued Grok import probes must start in submission order when a single
// worker drains them, so earlier imported accounts are not starved.
func TestGrokImportProbeSchedulerDispatchesQueuedTasksInSubmissionOrder(t *testing.T) {
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	scheduler := newGrokImportProbeScheduler(1, 5*time.Second)
	prober := newGrokImportProbeStub(4)
	prober.block = release

	submitted := []int64{401, 402, 403}
	for _, id := range submitted {
		scheduler.schedule(prober, newGrokOAuthImportAccount(id))
	}
	require.Equal(t, submitted[0], awaitGrokProbeSignal(t, prober.started))
	require.Equal(t, 2, snapshotGrokImportProbeScheduler(scheduler).queued)

	unblock()
	for i, want := range submitted {
		if i > 0 {
			require.Equal(t, want, awaitGrokProbeSignal(t, prober.started))
		}
		require.Equal(t, want, awaitGrokProbeSignal(t, prober.done))
	}
	calls, maxActive, _ := prober.snapshot()
	require.Equal(t, 1, maxActive)
	for _, id := range submitted {
		require.Equal(t, 1, calls[id])
	}
}
