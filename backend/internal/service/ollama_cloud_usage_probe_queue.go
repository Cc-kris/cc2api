package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const ollamaCloudUsageProbeWorkers = 2

// OllamaCloudUsageProbeQueue runs official usage probes off the request path.
// A key group has at most one queued or running probe, so accounts sharing an
// API key can share a fetch (V09-T33a).
type OllamaCloudUsageProbeQueue struct {
	fetcher  OllamaCloudUsageFetcher
	repo     OllamaCloudUsageSnapshotRepository
	accounts AccountRepository
	interval time.Duration
	debounce time.Duration
	now      func() time.Time
	wait     func(ctx context.Context, d time.Duration) bool

	mu      sync.Mutex
	pending map[string]map[int64]ollamaCloudUsageProbeJob
	jobs    chan ollamaCloudUsageProbeJob
	workers sync.WaitGroup
}

type ollamaCloudUsageProbeJob struct {
	account        *Account
	keyGroup       string
	activityAt     time.Time
	extendCooldown bool
}

type ollamaCloudUsageProbeResult struct {
	data      *OllamaCloudUsageData
	err       error
	startedAt time.Time
	fetchedAt time.Time

	participants map[int64]ollamaCloudUsageProbeObservation
}

type ollamaCloudUsageProbeObservation struct {
	account *Account
	// A late 429 can extend this probe's own write while the account and
	// snapshot generation still match the original observation.
	writtenGeneration int64
}

// NewOllamaCloudUsageProbeQueue builds a queue with a bounded job buffer.
// Interval and debounce are clamped to the schedule bounds.
func NewOllamaCloudUsageProbeQueue(fetcher OllamaCloudUsageFetcher, repo OllamaCloudUsageSnapshotRepository, capacity int, interval, debounce time.Duration) *OllamaCloudUsageProbeQueue {
	if capacity <= 0 {
		capacity = 64
	}
	return &OllamaCloudUsageProbeQueue{
		fetcher:  fetcher,
		repo:     repo,
		interval: ClampOllamaCloudUsageInterval(interval),
		debounce: ClampOllamaCloudUsageDebounce(debounce),
		now:      time.Now,
		wait:     waitOllamaCloudUsageProbe,
		pending:  make(map[string]map[int64]ollamaCloudUsageProbeJob),
		jobs:     make(chan ollamaCloudUsageProbeJob, capacity),
	}
}

// OllamaCloudUsageKeyGroup returns the SHA-256 dedup identity for an account's
// API key. An empty string means the account has no key.
func OllamaCloudUsageKeyGroup(account *Account) string {
	if account == nil {
		return ""
	}
	key, _ := account.Credentials["api_key"].(string)
	if strings.TrimSpace(key) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// Enqueue schedules a probe for the account's key group. It returns false when
// the account is not eligible, the group already has a probe pending or running,
// or the buffer is full. It never blocks the caller.
func (q *OllamaCloudUsageProbeQueue) Enqueue(account *Account) bool {
	return q.enqueue(account, false)
}

func (q *OllamaCloudUsageProbeQueue) enqueue(account *Account, extendCooldown bool) bool {
	if q == nil || q.fetcher == nil || q.repo == nil || !IsOllamaCloudUsageAccount(account) {
		return false
	}
	group := OllamaCloudUsageKeyGroup(account)
	if group == "" {
		return false
	}
	// Capture each participant before coalescing. Edits to the live account must
	// not change the identity or cooldown against which a shared result is saved.
	job := ollamaCloudUsageProbeJob{account: cloneOllamaCloudAccount(account), keyGroup: group, activityAt: q.now(), extendCooldown: extendCooldown}
	q.mu.Lock()
	defer q.mu.Unlock()
	if participants, busy := q.pending[group]; busy {
		participants[account.ID] = mergeOllamaCloudUsageProbeJob(participants[account.ID], job)
		return false
	}
	q.pending[group] = map[int64]ollamaCloudUsageProbeJob{account.ID: job}
	select {
	case q.jobs <- job:
		return true
	default:
		delete(q.pending, group)
		return false
	}
}

// Activity events may carry an older account from the scheduler. Keep the
// account observation from the explicit 429 that requested a cooldown write.
func mergeOllamaCloudUsageProbeJob(previous, incoming ollamaCloudUsageProbeJob) ollamaCloudUsageProbeJob {
	if previous.extendCooldown && !incoming.extendCooldown {
		return previous
	}
	if previous.extendCooldown == incoming.extendCooldown && incoming.activityAt.Before(previous.activityAt) {
		return previous
	}
	return incoming
}

// Start runs the probe workers until ctx is cancelled.
func (q *OllamaCloudUsageProbeQueue) Start(ctx context.Context) {
	if q == nil {
		return
	}
	for i := 0; i < ollamaCloudUsageProbeWorkers; i++ {
		q.workers.Go(func() { q.worker(ctx) })
	}
}

func (q *OllamaCloudUsageProbeQueue) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-q.jobs:
			q.run(ctx, job)
		}
	}
}

func (q *OllamaCloudUsageProbeQueue) observeParticipants(group string, leader *Account) map[int64]ollamaCloudUsageProbeObservation {
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := q.pending[group]
	observed := make(map[int64]ollamaCloudUsageProbeObservation, len(pending)+1)
	for id, job := range pending {
		observed[id] = ollamaCloudUsageProbeObservation{account: job.account}
	}
	observed[leader.ID] = ollamaCloudUsageProbeObservation{account: leader}
	return observed
}

func (q *OllamaCloudUsageProbeQueue) takeParticipant(group string, accountID int64) (ollamaCloudUsageProbeJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	participants := q.pending[group]
	job, ok := participants[accountID]
	delete(participants, accountID)
	return job, ok
}

// Removing the group and accepting another participant use the same lock, so an
// enqueue during persistence either joins this result or starts a new job.
func (q *OllamaCloudUsageProbeQueue) nextParticipant(group string) (ollamaCloudUsageProbeJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for id, participant := range q.pending[group] {
		delete(q.pending[group], id)
		return participant, true
	}
	delete(q.pending, group)
	return ollamaCloudUsageProbeJob{}, false
}

// run fetches the official page and persists the result for the queued group.
func (q *OllamaCloudUsageProbeQueue) run(ctx context.Context, job ollamaCloudUsageProbeJob) {
	if merged, ok := q.takeParticipant(job.keyGroup, job.account.ID); ok {
		job = merged
	}
	result := q.probe(ctx, job, nil)
	for {
		participant, ok := q.nextParticipant(job.keyGroup)
		if !ok {
			return
		}
		result = q.probe(ctx, participant, result)
	}
}

func (q *OllamaCloudUsageProbeQueue) probe(ctx context.Context, job ollamaCloudUsageProbeJob, result *ollamaCloudUsageProbeResult) *ollamaCloudUsageProbeResult {
	if ctx.Err() != nil {
		return result
	}
	account := job.account
	var observed ollamaCloudUsageProbeObservation
	if result != nil {
		observed = result.participants[account.ID]
		if observed.account != nil {
			// The original account observation still guards a participant that
			// re-enqueues while the fetch is running.
			account = observed.account
		}
		if q.accounts != nil {
			current, err := q.accounts.GetByID(ctx, account.ID)
			if err != nil || !sameOllamaCloudProbeAccount(account, current) {
				return result
			}
		}
	}
	snap, err := q.repo.Get(ctx, account.ID)
	if err != nil {
		return result
	}
	alreadyWritten := observed.writtenGeneration != 0
	if alreadyWritten && (!job.extendCooldown || snap == nil || snap.Generation != observed.writtenGeneration) {
		return result
	}
	if result != nil && !alreadyWritten && snap != nil && !snap.UpdatedAt.Before(result.startedAt) {
		// A different writer updated this account during the fetch.
		return result
	}
	var expected int64
	var fetchedAt *time.Time
	scheduled := job.activityAt.Add(q.debounce)
	if snap != nil {
		expected = snap.Generation
		// A snapshot from another API key holds that key's windows. Its fetch time
		// and schedule do not apply to this key, so the probe runs on activity.
		if snap.KeyGroup == job.keyGroup {
			fetchedAt = snap.FetchedAt
			if !snap.NextDueAt.IsZero() {
				scheduled = snap.NextDueAt
			}
		}
	}
	if result == nil {
		activityAt := job.activityAt
		due := OllamaCloudUsageProbeDueAt(fetchedAt, scheduled, &activityAt, q.debounce)
		if snap != nil && snap.KeyGroup == job.keyGroup && snap.Status != OllamaCloudUsageStatusOK && due.Before(snap.NextDueAt) {
			due = snap.NextDueAt
		}
		if !q.wait(ctx, due.Sub(q.now())) || ctx.Err() != nil {
			return nil
		}

		if merged, ok := q.takeParticipant(job.keyGroup, account.ID); ok {
			job = mergeOllamaCloudUsageProbeJob(job, merged)
		}
		account = job.account
		if q.accounts != nil {
			current, err := q.accounts.GetByID(ctx, account.ID)
			if err != nil || !IsOllamaCloudUsageAccount(current) || OllamaCloudUsageKeyGroup(current) != job.keyGroup {
				return nil
			}
			account = cloneOllamaCloudAccount(current)
		}
		participants := q.observeParticipants(job.keyGroup, account)
		started := q.now()
		data, fetchErr := q.fetcher.FetchUsage(ctx, account)
		if ctx.Err() != nil {
			return nil
		}
		if fetchErr != nil && !errors.Is(fetchErr, errOllamaCloudUsageUnauthorizedHTML) {
			// Transport errors may contain credentials without a recognizable label.
			slog.Warn("ollama_cloud_usage_probe_failed", "account_id", account.ID)
		}
		result = &ollamaCloudUsageProbeResult{data: data, err: fetchErr, startedAt: started, fetchedAt: q.now(), participants: participants}
		if merged, ok := q.takeParticipant(job.keyGroup, account.ID); ok {
			job = mergeOllamaCloudUsageProbeJob(job, merged)
		}
	}
	next := ollamaCloudUsageSnapshotFromFetch(account.ID, job.keyGroup, result.data, result.err, fetchedAt, result.fetchedAt, q.interval)
	var written bool
	if writer, ok := q.repo.(ollamaCloudUsageAccountSnapshotWriter); ok {
		var extendUntil time.Time
		if job.extendCooldown && sameOllamaCloudProbeAccount(job.account, account) {
			extendUntil = ollamaCloudCooldownExtension(account, next, q.now())
		}
		if alreadyWritten && extendUntil.IsZero() {
			return result
		}
		written, err = writer.CompareAndSwapForAccount(ctx, account, expected, next, extendUntil)
	} else {
		if alreadyWritten {
			return result
		}
		written, err = q.repo.CompareAndSwap(ctx, expected, next)
	}
	if written {
		result.participants[account.ID] = ollamaCloudUsageProbeObservation{account: account, writtenGeneration: next.Generation}
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("ollama_cloud_usage_snapshot_write_failed", "account_id", account.ID)
	}
	return result
}

// ollamaCloudUsageSnapshotFromFetch maps one probe result to the stored snapshot.
// Only a successful parse moves FetchedAt, so the 15-minute floor counts from
// the last success. Failures retry after the floor, not immediately.
func ollamaCloudUsageSnapshotFromFetch(accountID int64, keyGroup string, data *OllamaCloudUsageData, fetchErr error, prevFetched *time.Time, now time.Time, interval time.Duration) *OllamaCloudUsageSnapshot {
	next := &OllamaCloudUsageSnapshot{AccountID: accountID, KeyGroup: keyGroup, UpdatedAt: now}
	switch {
	case fetchErr == nil && ollamaCloudUsageDataPresent(data):
		fetched := now
		next.Status = OllamaCloudUsageStatusOK
		next.Plan = data.Plan
		next.FiveHour = data.FiveHour
		next.SevenDay = data.SevenDay
		next.FetchedAt = &fetched
		next.NextDueAt = now.Add(interval)
	case errors.Is(fetchErr, errOllamaCloudUsageUnauthorizedHTML):
		next.Status = OllamaCloudUsageStatusUnauthorized
		next.FetchedAt = prevFetched
		next.NextDueAt = now.Add(OllamaCloudUsageMinFetchInterval)
	default:
		next.Status = OllamaCloudUsageStatusFailed
		next.FetchedAt = prevFetched
		next.NextDueAt = now.Add(OllamaCloudUsageMinFetchInterval)
	}
	return next
}

// Keep this comparison aligned with the identity and cooldown checked by the
// account snapshot repository in its write transaction.
func sameOllamaCloudProbeAccount(observed, current *Account) bool {
	if current == nil || observed.ID != current.ID || observed.Platform != current.Platform || observed.Type != current.Type ||
		!equalInt64Pointers(observed.ProxyID, current.ProxyID) ||
		!sameOllamaCloudProbeTime(observed.RateLimitedAt, current.RateLimitedAt) ||
		!sameOllamaCloudProbeTime(observed.RateLimitResetAt, current.RateLimitResetAt) {
		return false
	}
	observedSession, _ := observed.Credentials[OllamaCloudSessionCookieCredential].(string)
	currentSession, _ := current.Credentials[OllamaCloudSessionCookieCredential].(string)
	return observed.GetCredential("base_url") == current.GetCredential("base_url") &&
		observed.GetCredential("api_key") == current.GetCredential("api_key") && observedSession == currentSession
}

func sameOllamaCloudProbeTime(observed, current *time.Time) bool {
	if observed == nil || current == nil {
		return observed == current
	}
	return observed.Equal(*current)
}

// ollamaCloudCooldownExtension uses the latest reset when all exhausted windows
// have a known future reset and the request has an observed cooldown.
func ollamaCloudCooldownExtension(account *Account, snapshot *OllamaCloudUsageSnapshot, now time.Time) time.Time {
	if snapshot.Status != OllamaCloudUsageStatusOK || account.RateLimitedAt == nil || account.RateLimitResetAt == nil {
		return time.Time{}
	}
	var reset time.Time
	for _, window := range []*OllamaCloudUsageWindow{snapshot.FiveHour, snapshot.SevenDay} {
		if window == nil || window.UsedPercent < 100 {
			continue
		}
		if window.ResetAt == nil || !window.ResetAt.After(now) {
			return time.Time{}
		}
		if window.ResetAt.After(reset) {
			reset = *window.ResetAt
		}
	}
	if reset.After(*account.RateLimitResetAt) {
		return reset
	}
	return time.Time{}
}

func waitOllamaCloudUsageProbe(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
