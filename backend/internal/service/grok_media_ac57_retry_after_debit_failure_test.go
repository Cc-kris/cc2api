package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestGrokVideoSettlementRetryAfterDebitFailureKeepsFirstObservedDuration covers
// a transient billing write failure on the first settlement attempt, followed by
// a retry on a later poll. The retry sees a later completion time, but the
// duration must still come from the first persisted observation, and the retry
// must reuse the same debit request key.
func TestGrokVideoSettlementRetryAfterDebitFailureKeepsFirstObservedDuration(t *testing.T) {
	now := time.Now()
	created := now.Add(-time.Minute)
	firstCompleted := now.Add(-30 * time.Second)
	laterCompleted := now

	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	debit := &openAIRecordUsageBillingRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usage, debit, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	key, user := &APIKey{ID: 1}, &User{ID: 2}
	account := &Account{ID: 3, Platform: PlatformGrok, Type: AccountTypeAPIKey}
	const taskID = "task-retry-fixture"

	binding := &GrokVideoTaskBinding{
		AccountID:        account.ID,
		CreatedAt:        created,
		FirstCompletedAt: firstCompleted,
		Billing: &GrokVideoBillingSnapshot{
			Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "720p", Duration: 8,
		},
	}
	firstPoll := &OpenAIForwardResult{grokVideoCompletedAt: firstCompleted}
	laterPoll := &OpenAIForwardResult{grokVideoCompletedAt: laterCompleted}

	// Attempt 1: the first completion is persisted, then the debit write fails.
	broken := errors.New("fixture transient billing write failure")
	debit.err = broken
	require.ErrorIs(t, svc.RecordGrokVideoCompletionUsage(context.Background(), OpenAIRecordUsageInput{
		Result: firstPoll, APIKey: key, User: user, Account: account,
	}, binding, taskID), broken)
	require.Equal(t, 1, debit.calls)
	require.Zero(t, usage.calls)
	firstKey := debit.lastCmd.RequestID
	require.NotEmpty(t, firstKey)

	// Attempt 2: a later poll observes a later completion time. The handler
	// reloads the binding, so FirstCompletedAt is still the persisted value.
	debit.err = nil
	require.NoError(t, svc.RecordGrokVideoCompletionUsage(context.Background(), OpenAIRecordUsageInput{
		Result: laterPoll, APIKey: key, User: user, Account: account,
	}, binding, taskID))
	require.Equal(t, 2, debit.calls)
	require.Equal(t, firstKey, debit.lastCmd.RequestID)
	require.Equal(t, 1, usage.calls)
	require.NotNil(t, usage.lastLog.DurationMs)
	require.Equal(t, int((firstCompleted.Sub(created)).Milliseconds()), *usage.lastLog.DurationMs)
}
