package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type ollamaProbeTestFetcher struct {
	calls atomic.Int32
	data  *OllamaCloudUsageData
	err   error
}

func (f *ollamaProbeTestFetcher) FetchUsage(context.Context, *Account) (*OllamaCloudUsageData, error) {
	f.calls.Add(1)
	return f.data, f.err
}

type ollamaProbeTestRepo struct {
	mu    sync.Mutex
	snap  *OllamaCloudUsageSnapshot
	swaps int
}

func (r *ollamaProbeTestRepo) Get(context.Context, int64) (*OllamaCloudUsageSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snap == nil {
		return nil, nil
	}
	cp := *r.snap
	return &cp, nil
}

func (r *ollamaProbeTestRepo) CompareAndSwap(_ context.Context, expected int64, next *OllamaCloudUsageSnapshot) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var current int64
	if r.snap != nil {
		current = r.snap.Generation
	}
	if current != expected {
		return false, nil
	}
	next.Generation = expected + 1
	cp := *next
	r.snap = &cp
	r.swaps++
	return true, nil
}

func ollamaProbeTestAccount(id int64, apiKey string) *Account {
	return &Account{
		ID:       id,
		Type:     AccountTypeAPIKey,
		Platform: PlatformOpenAI,
		Credentials: map[string]any{
			"base_url": "https://ollama.com",
			"api_key":  apiKey,
		},
	}
}

type ollamaProbeIndexedRepo struct {
	mu        sync.Mutex
	snapshots map[int64]*OllamaCloudUsageSnapshot
	swaps     map[int64]int
}

func (r *ollamaProbeIndexedRepo) Get(_ context.Context, accountID int64) (*OllamaCloudUsageSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneOllamaProbeSnapshot(r.snapshots[accountID]), nil
}

func (r *ollamaProbeIndexedRepo) CompareAndSwap(_ context.Context, expected int64, next *OllamaCloudUsageSnapshot) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.snapshots[next.AccountID]
	if current != nil && current.Generation != expected {
		return false, nil
	}
	if current == nil && expected != 0 {
		return false, nil
	}
	stored := cloneOllamaProbeSnapshot(next)
	stored.Generation = expected + 1
	r.snapshots[next.AccountID] = stored
	r.swaps[next.AccountID]++
	return true, nil
}

func (r *ollamaProbeIndexedRepo) snapshot(accountID int64) *OllamaCloudUsageSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneOllamaProbeSnapshot(r.snapshots[accountID])
}

func cloneOllamaProbeSnapshot(snapshot *OllamaCloudUsageSnapshot) *OllamaCloudUsageSnapshot {
	if snapshot == nil {
		return nil
	}
	cp := *snapshot
	if snapshot.FetchedAt != nil {
		fetchedAt := *snapshot.FetchedAt
		cp.FetchedAt = &fetchedAt
	}
	cp.FiveHour = cloneOllamaProbeWindow(snapshot.FiveHour)
	cp.SevenDay = cloneOllamaProbeWindow(snapshot.SevenDay)
	return &cp
}

func cloneOllamaProbeWindow(window *OllamaCloudUsageWindow) *OllamaCloudUsageWindow {
	if window == nil {
		return nil
	}
	cp := *window
	if window.ResetAt != nil {
		resetAt := *window.ResetAt
		cp.ResetAt = &resetAt
	}
	return &cp
}

type ollamaProbeFetcherFunc func(context.Context, *Account) (*OllamaCloudUsageData, error)

func (f ollamaProbeFetcherFunc) FetchUsage(ctx context.Context, account *Account) (*OllamaCloudUsageData, error) {
	return f(ctx, account)
}

type ollamaProbeGuardedRepo struct {
	AccountRepository
	ollamaProbeIndexedRepo
	accounts    map[int64]*Account
	beforeWrite func()
}

func (r *ollamaProbeGuardedRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	return r.accounts[id], nil
}

func (r *ollamaProbeGuardedRepo) CompareAndSwapForAccount(ctx context.Context, observed *Account, expected int64, next *OllamaCloudUsageSnapshot, extendUntil time.Time) (bool, error) {
	if r.beforeWrite != nil {
		r.beforeWrite()
	}
	current := r.accounts[observed.ID]
	if !sameOllamaCloudProbeAccount(observed, current) {
		return false, nil
	}
	written, err := r.CompareAndSwap(ctx, expected, next)
	if written {
		next.Generation = expected + 1
		if !extendUntil.IsZero() {
			current.RateLimitResetAt = &extendUntil
		}
	}
	return written, err
}

func newOllamaProbeGuardedRepo(accounts ...*Account) *ollamaProbeGuardedRepo {
	repo := &ollamaProbeGuardedRepo{
		ollamaProbeIndexedRepo: ollamaProbeIndexedRepo{
			snapshots: make(map[int64]*OllamaCloudUsageSnapshot),
			swaps:     make(map[int64]int),
		},
		accounts: make(map[int64]*Account),
	}
	for _, account := range accounts {
		repo.accounts[account.ID] = account
	}
	return repo
}

func TestOllamaCloudUsageProbeQueueMergesLeaderCooldown(t *testing.T) {
	for _, phase := range []string{"queued", "fetching", "persisting"} {
		t.Run(phase, func(t *testing.T) {
			now := time.Now()
			localReset := now.Add(time.Minute)
			officialReset := now.Add(time.Hour)
			account := ollamaProbeTestAccount(101, "leader-key")
			staleActivity := cloneOllamaCloudAccount(account)
			account.RateLimitedAt = &now
			account.RateLimitResetAt = &localReset
			repo := newOllamaProbeGuardedRepo(account)

			var q *OllamaCloudUsageProbeQueue
			merge := func() {
				t.Helper()
				if q.enqueue(account, true) || q.Enqueue(staleActivity) {
					t.Fatal("429 and subsequent activity should merge into one pending group")
				}
			}
			var fetches int
			fetcher := ollamaProbeFetcherFunc(func(context.Context, *Account) (*OllamaCloudUsageData, error) {
				fetches++
				if phase == "fetching" {
					merge()
				}
				return &OllamaCloudUsageData{FiveHour: &OllamaCloudUsageWindow{UsedPercent: 100, ResetAt: &officialReset}}, nil
			})
			q = NewOllamaCloudUsageProbeQueue(fetcher, repo, 1, 0, 0)
			q.accounts = repo
			q.wait = func(context.Context, time.Duration) bool { return true }
			if !q.Enqueue(staleActivity) {
				t.Fatal("leader should fill the queue")
			}
			if phase == "queued" {
				merge()
			}
			if phase == "persisting" {
				repo.beforeWrite = func() {
					repo.beforeWrite = nil
					merge()
				}
			}
			q.run(context.Background(), <-q.jobs)

			if fetches != 1 {
				t.Fatalf("got %d fetches, want 1", fetches)
			}
			if !account.RateLimitResetAt.Equal(officialReset) {
				t.Fatalf("cooldown reset = %v, want %v", account.RateLimitResetAt, officialReset)
			}
			wantWrites := 1
			if phase == "persisting" {
				wantWrites++
			}
			if got := repo.swaps[account.ID]; got != wantWrites {
				t.Fatalf("snapshot writes = %d, want %d", got, wantWrites)
			}
		})
	}
}

func TestOllamaCloudUsageProbeQueueRejectsChangedAccountsDuringFetch(t *testing.T) {
	for _, change := range []struct {
		name  string
		apply func(*Account)
	}{
		{"key rotation", func(a *Account) { a.Credentials["api_key"] = "replacement-key" }},
		{"session rotation", func(a *Account) { a.Credentials[OllamaCloudSessionCookieCredential] = "replacement-session" }},
		{"admin clear", func(a *Account) { a.RateLimitedAt, a.RateLimitResetAt = nil, nil }},
		{"new shorter cooldown", func(a *Account) {
			*a.RateLimitedAt = a.RateLimitedAt.Add(time.Second)
			*a.RateLimitResetAt = a.RateLimitResetAt.Add(-time.Second)
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			now := time.Now()
			localReset := now.Add(time.Minute)
			officialReset := now.Add(time.Hour)
			accounts := []*Account{
				ollamaProbeTestAccount(101, "shared-key"),
				ollamaProbeTestAccount(102, "shared-key"),
				ollamaProbeTestAccount(103, "shared-key"),
			}
			for _, account := range accounts {
				account.Credentials[OllamaCloudSessionCookieCredential] = "synthetic-session"
				account.RateLimitedAt = new(now)
				account.RateLimitResetAt = new(localReset)
			}
			leader, participant, stable := accounts[0], accounts[1], accounts[2]
			repo := newOllamaProbeGuardedRepo(accounts...)
			var q *OllamaCloudUsageProbeQueue
			var fetches int
			fetcher := ollamaProbeFetcherFunc(func(context.Context, *Account) (*OllamaCloudUsageData, error) {
				fetches++
				change.apply(leader)
				change.apply(participant)
				if OllamaCloudUsageKeyGroup(participant) == OllamaCloudUsageKeyGroup(stable) && q.enqueue(participant, true) {
					t.Fatal("updated participant should still coalesce under the same key")
				}
				return &OllamaCloudUsageData{FiveHour: &OllamaCloudUsageWindow{UsedPercent: 100, ResetAt: &officialReset}}, nil
			})
			q = NewOllamaCloudUsageProbeQueue(fetcher, repo, 1, 0, 0)
			q.accounts = repo
			q.wait = func(context.Context, time.Duration) bool { return true }
			if !q.enqueue(leader, true) || q.enqueue(participant, true) || q.enqueue(stable, true) {
				t.Fatal("same-key participants should merge even when the leader fills the buffer")
			}
			q.run(context.Background(), <-q.jobs)

			if fetches != 1 {
				t.Fatalf("got %d fetches, want 1", fetches)
			}
			for _, account := range []*Account{leader, participant} {
				if got := repo.snapshot(account.ID); got != nil {
					t.Fatalf("account %d received a stale snapshot: %+v", account.ID, got)
				}
				if account.RateLimitResetAt != nil && account.RateLimitResetAt.Equal(officialReset) {
					t.Fatalf("account %d received a stale cooldown extension", account.ID)
				}
			}
			if snap := repo.snapshot(stable.ID); snap == nil || snap.Status != OllamaCloudUsageStatusOK || !stable.RateLimitResetAt.Equal(officialReset) {
				t.Fatalf("unchanged participant did not receive the shared result: snapshot %+v, reset %v", snap, stable.RateLimitResetAt)
			}
		})
	}
}

func TestOllamaCloudUsageProbeQueueFansOutSharedResult(t *testing.T) {
	fetcher := &ollamaProbeTestFetcher{data: &OllamaCloudUsageData{
		Plan:     "pro",
		FiveHour: &OllamaCloudUsageWindow{UsedPercent: 12.5},
	}}
	repo := &ollamaProbeIndexedRepo{snapshots: make(map[int64]*OllamaCloudUsageSnapshot), swaps: make(map[int64]int)}
	q := NewOllamaCloudUsageProbeQueue(fetcher, repo, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }
	first := ollamaProbeTestAccount(101, "shared-key")
	second := ollamaProbeTestAccount(102, "shared-key")
	if !q.Enqueue(first) || q.Enqueue(second) {
		t.Fatal("expected the first account to enqueue and the second to merge")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.Start(ctx)
	waitForOllamaProbeSwaps(t, repo, 2)

	if got := fetcher.calls.Load(); got != 1 {
		t.Fatalf("shared key should be fetched once, got %d fetches", got)
	}
	for _, accountID := range []int64{first.ID, second.ID} {
		snapshot := repo.snapshot(accountID)
		if snapshot == nil || snapshot.Status != OllamaCloudUsageStatusOK || snapshot.Plan != "pro" {
			t.Fatalf("account %d did not receive the shared snapshot: %+v", accountID, snapshot)
		}
	}
}

func TestOllamaCloudUsageProbeQueueFansOutParticipantJoiningFetch(t *testing.T) {
	fetcher := &ollamaOrderedFetcher{started: make(chan struct{}, 1), release: make(chan struct{})}
	repo := &ollamaProbeIndexedRepo{snapshots: make(map[int64]*OllamaCloudUsageSnapshot), swaps: make(map[int64]int)}
	q := NewOllamaCloudUsageProbeQueue(fetcher, repo, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }
	first := ollamaProbeTestAccount(111, "in-flight-key")
	second := ollamaProbeTestAccount(112, "in-flight-key")
	if !q.Enqueue(first) {
		t.Fatal("first account should enqueue")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.Start(ctx)
	select {
	case <-fetcher.started:
	case <-time.After(3 * time.Second):
		t.Fatal("first probe did not start")
	}
	if q.Enqueue(second) {
		t.Fatal("participant joining an in-flight probe should merge")
	}
	close(fetcher.release)
	waitForOllamaProbeSwaps(t, repo, 2)

	if got := fetcher.calls.Load(); got != 1 {
		t.Fatalf("in-flight participant should reuse one fetch, got %d", got)
	}
	if repo.snapshot(second.ID) == nil {
		t.Fatal("in-flight participant did not receive a snapshot")
	}
}

func waitForOllamaProbeSwaps(t *testing.T, repo *ollamaProbeIndexedRepo, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		repo.mu.Lock()
		got := 0
		for _, count := range repo.swaps {
			got += count
		}
		repo.mu.Unlock()
		if got >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d snapshot writes, want %d", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOllamaCloudUsageProbeQueuePreservesNewerParticipantSnapshot(t *testing.T) {
	newer := time.Now().Add(time.Hour)
	first := ollamaProbeTestAccount(121, "newer-snapshot-key")
	second := ollamaProbeTestAccount(122, "newer-snapshot-key")
	repo := &ollamaProbeIndexedRepo{
		snapshots: map[int64]*OllamaCloudUsageSnapshot{
			second.ID: {
				AccountID:  second.ID,
				Generation: 4,
				KeyGroup:   OllamaCloudUsageKeyGroup(second),
				Status:     OllamaCloudUsageStatusOK,
				Plan:       "newer",
				UpdatedAt:  newer,
			},
		},
		swaps: make(map[int64]int),
	}
	fetcher := &ollamaProbeTestFetcher{data: &OllamaCloudUsageData{
		Plan:     "older",
		FiveHour: &OllamaCloudUsageWindow{UsedPercent: 10},
	}}
	q := NewOllamaCloudUsageProbeQueue(fetcher, repo, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }
	if !q.Enqueue(first) || q.Enqueue(second) {
		t.Fatal("expected the second account to merge into the first probe")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.Start(ctx)
	waitForOllamaProbeSwaps(t, repo, 1)

	if got := fetcher.calls.Load(); got != 1 {
		t.Fatalf("expected one fetch, got %d", got)
	}
	preserved := repo.snapshot(second.ID)
	if preserved == nil || preserved.Generation != 4 || preserved.Plan != "newer" {
		t.Fatalf("newer participant snapshot was overwritten: %+v", preserved)
	}
	if got := repo.snapshot(first.ID); got == nil || got.Plan != "older" {
		t.Fatalf("leader snapshot was not written: %+v", got)
	}
}

func TestOllamaCloudUsageProbeQueueCoalescesPerKeyGroup(t *testing.T) {
	q := NewOllamaCloudUsageProbeQueue(&ollamaProbeTestFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)

	if !q.Enqueue(ollamaProbeTestAccount(1, "key-a")) {
		t.Fatal("first enqueue for key group A should be accepted")
	}
	if q.Enqueue(ollamaProbeTestAccount(2, "key-a")) {
		t.Fatal("second account sharing key A must coalesce into the pending probe")
	}
	if !q.Enqueue(ollamaProbeTestAccount(3, "key-b")) {
		t.Fatal("a different key group must get its own probe")
	}
}

func TestOllamaCloudUsageProbeQueueRejectsIneligibleAccounts(t *testing.T) {
	q := NewOllamaCloudUsageProbeQueue(&ollamaProbeTestFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)

	oauth := ollamaProbeTestAccount(1, "key-a")
	oauth.Type = AccountTypeOAuth
	if q.Enqueue(oauth) {
		t.Fatal("OAuth account must not enqueue an official probe")
	}
	if q.Enqueue(nil) {
		t.Fatal("nil account must not enqueue")
	}
	if q.Enqueue(ollamaProbeTestAccount(2, "")) {
		t.Fatal("account without a key has no key group and must not enqueue")
	}
}

func TestOllamaCloudUsageProbeQueueFullBufferReleasesGroup(t *testing.T) {
	q := NewOllamaCloudUsageProbeQueue(&ollamaProbeTestFetcher{}, &ollamaProbeTestRepo{}, 1, 0, 0)

	if !q.Enqueue(ollamaProbeTestAccount(1, "key-a")) {
		t.Fatal("enqueue A should fill the buffer")
	}
	if q.Enqueue(ollamaProbeTestAccount(2, "key-b")) {
		t.Fatal("enqueue B should be rejected while the buffer is full")
	}
	<-q.jobs // drain A so the buffer has room again
	if !q.Enqueue(ollamaProbeTestAccount(3, "key-b")) {
		t.Fatal("group B must not stay pending after a rejected enqueue")
	}
}

func TestOllamaCloudUsageProbeQueueHonorsFailureBackoff(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	account := ollamaProbeTestAccount(7, "backoff-key")
	for _, status := range []string{OllamaCloudUsageStatusFailed, OllamaCloudUsageStatusUnauthorized} {
		t.Run(status, func(t *testing.T) {
			group := OllamaCloudUsageKeyGroup(account)
			repo := &ollamaProbeTestRepo{snap: &OllamaCloudUsageSnapshot{
				AccountID: account.ID, KeyGroup: group, Status: status, NextDueAt: now.Add(14 * time.Minute),
			}}
			q := NewOllamaCloudUsageProbeQueue(&ollamaProbeTestFetcher{}, repo, 8, 0, 0)
			q.now = func() time.Time { return now }
			q.wait = func(_ context.Context, wait time.Duration) bool {
				if wait != 14*time.Minute {
					t.Errorf("wait = %s, want 14m", wait)
				}
				return false
			}
			q.run(context.Background(), ollamaCloudUsageProbeJob{account: account, keyGroup: group, activityAt: now})
		})
	}
}

func TestOllamaCloudCooldownExtension(t *testing.T) {
	now := time.Now()
	short := now.Add(time.Minute)
	long := now.Add(time.Hour)
	later := long.Add(time.Hour)
	account := &Account{RateLimitedAt: &now, RateLimitResetAt: &short}
	snapshot := &OllamaCloudUsageSnapshot{
		Status:   OllamaCloudUsageStatusOK,
		FiveHour: &OllamaCloudUsageWindow{UsedPercent: 100, ResetAt: &long},
		SevenDay: &OllamaCloudUsageWindow{UsedPercent: 100, ResetAt: &later},
	}
	if reset := ollamaCloudCooldownExtension(account, snapshot, now); !reset.Equal(later) {
		t.Fatalf("extension = %v, want latest reset %v", reset, later)
	}
	snapshot.SevenDay.ResetAt = nil
	if reset := ollamaCloudCooldownExtension(account, snapshot, now); !reset.IsZero() {
		t.Fatalf("unknown exhausted reset must suppress extension: %v", reset)
	}
	snapshot.SevenDay.UsedPercent = 99
	account.RateLimitResetAt = &later
	if reset := ollamaCloudCooldownExtension(account, snapshot, now); !reset.IsZero() {
		t.Fatalf("candidate would shorten the existing reset: %v", reset)
	}
}

func TestOllamaCloudUsageProbeQueueWorkerWritesSnapshot(t *testing.T) {
	fetcher := &ollamaProbeTestFetcher{data: &OllamaCloudUsageData{
		Plan:     "pro",
		FiveHour: &OllamaCloudUsageWindow{UsedPercent: 12.5},
	}}
	repo := &ollamaProbeTestRepo{}
	q := NewOllamaCloudUsageProbeQueue(fetcher, repo, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.Start(ctx)

	if !q.Enqueue(ollamaProbeTestAccount(7, "key-a")) {
		t.Fatal("enqueue should be accepted")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		repo.mu.Lock()
		swaps := repo.swaps
		repo.mu.Unlock()
		if swaps == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not write a snapshot in time")
		}
		time.Sleep(10 * time.Millisecond)
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.snap.Status != OllamaCloudUsageStatusOK || repo.snap.Generation != 1 || repo.snap.Plan != "pro" {
		t.Fatalf("unexpected snapshot: %+v", repo.snap)
	}
	if repo.snap.FiveHour == nil || repo.snap.FiveHour.UsedPercent != 12.5 {
		t.Fatalf("five-hour window not stored: %+v", repo.snap.FiveHour)
	}
	if fetcher.calls.Load() != 1 {
		t.Fatalf("expected exactly one fetch, got %d", fetcher.calls.Load())
	}
}
