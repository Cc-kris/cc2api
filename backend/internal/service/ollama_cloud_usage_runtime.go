package service

import (
	"context"
	"time"
)

// OllamaCloudUsageProbeRuntime owns the lifetime of the probe workers.
type OllamaCloudUsageProbeRuntime struct {
	queue  *OllamaCloudUsageProbeQueue
	cancel context.CancelFunc
}

// ProvideOllamaCloudUsageProbeQueue builds the official usage probe queue with
// the production fetcher and the default schedule (60 minute interval, 1 minute
// debounce).
func ProvideOllamaCloudUsageProbeQueue(httpUpstream HTTPUpstream, repo OllamaCloudUsageSnapshotRepository, accounts AccountRepository) *OllamaCloudUsageProbeQueue {
	queue := NewOllamaCloudUsageProbeQueue(
		NewHTTPOllamaCloudUsageFetcher(httpUpstream),
		repo,
		0,
		time.Duration(ollamaCloudUsageDefaultIntervalMinutes)*time.Minute,
		time.Duration(ollamaCloudUsageDefaultDebounceMinutes)*time.Minute,
	)
	queue.accounts = accounts
	return queue
}

// ProvideOllamaCloudUsageProbeRuntime starts the probe workers. The returned
// runtime must be stopped at shutdown.
func ProvideOllamaCloudUsageProbeRuntime(queue *OllamaCloudUsageProbeQueue) *OllamaCloudUsageProbeRuntime {
	ctx, cancel := context.WithCancel(context.Background())
	queue.Start(ctx)
	return &OllamaCloudUsageProbeRuntime{queue: queue, cancel: cancel}
}

// Queue returns the started queue, or nil for a nil runtime.
func (r *OllamaCloudUsageProbeRuntime) Queue() *OllamaCloudUsageProbeQueue {
	if r == nil {
		return nil
	}
	return r.queue
}

// Stop cancels the probes and waits for workers to exit before shutdown proceeds.
// It is safe to call more than once and on nil.
func (r *OllamaCloudUsageProbeRuntime) Stop() {
	if r == nil || r.cancel == nil {
		return
	}
	r.cancel()
	if r.queue != nil {
		r.queue.workers.Wait()
	}
}
