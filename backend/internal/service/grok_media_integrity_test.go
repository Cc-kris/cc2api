package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGrokT33MediaCountsOnlyDeliveredImageEntries(t *testing.T) {
	for _, body := range []string{`{}`, `{"data":[]}`, `{"data":[null,{}, {"size":"1024x1024"}, {"url":" "},{"b64_json":123}]}`} {
		usage := grokMediaUsageFromResponse(GrokMediaEndpointImagesEdits, GrokMediaRequestInfo{}, []byte(body))
		require.Zero(t, usage.ImageCount)
		require.Empty(t, usage.ImageOutputSizes)
	}
	usage := grokMediaUsageFromResponse(GrokMediaEndpointImagesGenerations, GrokMediaRequestInfo{}, []byte(`{"data":[{"url":"https://images.test/fixture.png","size":"1024x1024"},{"size":"4096x4096"},{"b64_json":"aW1hZ2U=","size":"2048x2048"}]}`))
	require.Equal(t, 2, usage.ImageCount)
	require.Equal(t, []string{"1024x1024", "2048x2048"}, usage.ImageOutputSizes)
}

type grokT33VideoBindingReader struct {
	UsageLogRepository
	grokVideoBillingRepository // unexpected writes fail; lookup must be read-only
	read                       func(context.Context, int64, int64, *int64, string) (*GrokVideoTaskBinding, error)
}

func (r *grokT33VideoBindingReader) GetGrokVideoTaskBinding(ctx context.Context, apiKeyID, userID int64, groupID *int64, taskID string) (*GrokVideoTaskBinding, error) {
	return r.read(ctx, apiKeyID, userID, groupID, taskID)
}

func TestGrokT33VideoBindingReadFailureDoesNotAuthorizeStickyAndLaterPollRecovers(t *testing.T) {
	const taskID = "task-fixture"
	const userID, apiKeyID, ownerID, staleOwnerID int64 = 41, 51, 63, 64
	groupID := int64(7)
	stored := &GrokVideoTaskBinding{AccountID: ownerID, CreatedAt: time.Unix(1700000000, 0), Billing: &GrokVideoBillingSnapshot{
		Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "720p", Duration: 5,
	}}
	readErr := errors.New("fixture temporary binding read failure")
	reads := 0
	repo := &grokT33VideoBindingReader{read: func(_ context.Context, gotKeyID, gotUserID int64, gotGroupID *int64, gotTaskID string) (*GrokVideoTaskBinding, error) {
		reads++
		require.Equal(t, apiKeyID, gotKeyID)
		require.Equal(t, userID, gotUserID)
		require.Equal(t, &groupID, gotGroupID)
		require.Equal(t, taskID, gotTaskID)
		if reads == 1 {
			return nil, readErr
		}
		snapshot := *stored.Billing
		binding := *stored
		binding.Billing = &snapshot
		return &binding, nil
	}}
	cache := &stubGatewayCache{}
	svc := &OpenAIGatewayService{usageLogRepo: repo, cache: cache}
	ctx := context.Background()
	cacheKey := svc.openAISessionCacheKey(GrokMediaVideoRequestSessionHash(taskID, userID, apiKeyID))
	require.NoError(t, cache.SetSessionAccountID(ctx, groupID, cacheKey, staleOwnerID, time.Minute))

	binding, err := svc.ResolveGrokMediaVideoTask(ctx, &groupID, taskID, userID, apiKeyID)
	require.ErrorIs(t, err, readErr)
	require.Nil(t, binding, "a sticky hint cannot authorize a poll during store failure")
	require.Equal(t, 1, reads)
	require.Equal(t, staleOwnerID, cache.sessionBindings[cacheKey])

	binding, err = svc.ResolveGrokMediaVideoTask(ctx, &groupID, taskID, userID, apiKeyID)
	require.NoError(t, err)
	require.Equal(t, 2, reads)
	require.Equal(t, stored, binding)
	require.Equal(t, ownerID, cache.sessionBindings[cacheKey])
}

func TestGrokT33VideoSettlementRejectsMissingDurationAndRetriesWithStableKey(t *testing.T) {
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	debit := &openAIRecordUsageBillingRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usage, debit, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	now := time.Now()
	input := OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{grokVideoCompletedAt: now},
		APIKey: &APIKey{ID: 1}, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformGrok, Type: AccountTypeAPIKey},
	}
	binding := &GrokVideoTaskBinding{AccountID: 3, CreatedAt: now.Add(-5 * time.Second), FirstCompletedAt: now, Billing: &GrokVideoBillingSnapshot{
		Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "720p",
	}}
	settle := func() error {
		return svc.RecordGrokVideoCompletionUsage(context.Background(), input, binding, "task-fixture")
	}
	require.ErrorContains(t, settle(), "positive billed duration")
	require.Zero(t, debit.calls)
	require.Zero(t, usage.calls)

	binding.Billing.Duration = 5
	broken := errors.New("fixture billing unavailable")
	debit.err = broken
	require.ErrorIs(t, settle(), broken)
	require.Zero(t, usage.calls)
	firstKey := debit.lastCmd.RequestID
	require.NotEmpty(t, firstKey)

	debit.err = nil
	require.NoError(t, settle())
	require.Equal(t, firstKey, debit.lastCmd.RequestID)
	require.Equal(t, 1, usage.calls)
	require.InDelta(t, .35, usage.lastLog.TotalCost, 1e-12)
	require.InDelta(t, .385, usage.lastLog.ActualCost, 1e-12) // fixture rate multiplier is 1.1

	debit.result = &UsageBillingApplyResult{Applied: false}
	require.NoError(t, settle())
	require.Equal(t, firstKey, debit.lastCmd.RequestID)
	require.Equal(t, 1, usage.calls)
}
