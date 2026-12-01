package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ac57OverlapObserveRepo holds the first two first-completion observations at
// the repository entry until both have arrived, then applies first-writer-wins
// under a mutex, mirroring the COALESCE in the SQL update.
type ac57OverlapObserveRepo struct {
	*openAIRecordUsageLogRepoStub
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	stored  time.Time
	seen    []time.Time
}

func (*ac57OverlapObserveRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, GrokVideoBillingSnapshot) error {
	panic("unexpected video creation")
}

func (*ac57OverlapObserveRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*GrokVideoTaskBinding, error) {
	panic("unexpected video lookup")
}

func (r *ac57OverlapObserveRepo) ObserveGrokVideoTaskCompletion(ctx context.Context, _, _ int64, _ *int64, _ string, _ int64, at time.Time) (time.Time, error) {
	r.entered <- struct{}{}
	select {
	case <-r.release:
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, at)
	if r.stored.IsZero() {
		r.stored = at
	}
	return r.stored, nil
}

func TestGrokVideoOverlappingFirstObservationsKeepOneStoredCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	repo := &ac57OverlapObserveRepo{
		openAIRecordUsageLogRepoStub: usage,
		entered:                      make(chan struct{}, 2),
		release:                      make(chan struct{}),
	}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(repo, &openAIRecordUsageBillingRepoStub{}, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	key, user := &APIKey{ID: 1}, &User{ID: 2}
	created := time.Now().Add(-time.Minute)
	completedA := created.Add(time.Minute)
	completedB := created.Add(time.Minute + 75*time.Millisecond)

	// Each request loads its own binding copy, as the real handler does.
	newBinding := func() *GrokVideoTaskBinding {
		return &GrokVideoTaskBinding{AccountID: 3, CreatedAt: created, Billing: &GrokVideoBillingSnapshot{
			Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "720p", Duration: 8,
		}}
	}
	bindings := []*GrokVideoTaskBinding{newBinding(), newBinding()}
	results := []*OpenAIForwardResult{
		{grokVideoCompletedAt: completedA},
		{grokVideoCompletedAt: completedB},
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range bindings {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = svc.ObserveGrokVideoCompletion(ctx, key, user.ID, "task-1", bindings[i], results[i])
		}(i)
	}
	// Hold both calls at the repository entry before either can write.
	for range bindings {
		select {
		case <-repo.entered:
		case <-ctx.Done():
			wg.Wait()
			t.Fatal("both observations did not reach the repository")
		}
	}
	close(repo.release)
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Len(t, repo.seen, 2)
	require.Contains(t, []time.Time{completedA, completedB}, repo.stored)
	for _, b := range bindings {
		require.Equal(t, repo.stored, b.FirstCompletedAt)
	}
	// Settlement after the overlap uses the one stored first completion.
	account := grokMediaContentTestAccount()
	account.ID = bindings[1].AccountID // settlement must match the bound owner
	input := OpenAIRecordUsageInput{Result: &OpenAIForwardResult{grokVideoCompletedAt: completedB}, APIKey: key, User: user, Account: account}
	require.NoError(t, svc.RecordGrokVideoCompletionUsage(ctx, input, bindings[1], "task-1"))
	require.NotNil(t, usage.lastLog.DurationMs)
	require.Equal(t, int(repo.stored.Sub(created).Milliseconds()), *usage.lastLog.DurationMs)
}
