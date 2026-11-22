package service

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// ac57PollBoundaryRepo records how often the service persists the first observation.
type ac57PollBoundaryRepo struct {
	*openAIRecordUsageLogRepoStub
	observed []time.Time
}

func (*ac57PollBoundaryRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, GrokVideoBillingSnapshot) error {
	panic("unexpected video creation")
}

func (*ac57PollBoundaryRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*GrokVideoTaskBinding, error) {
	panic("unexpected video lookup")
}

func (r *ac57PollBoundaryRepo) ObserveGrokVideoTaskCompletion(_ context.Context, _, _ int64, _ *int64, _ string, _ int64, at time.Time) (time.Time, error) {
	r.observed = append(r.observed, at)
	return r.observed[0], nil
}

type ac57TimedPollUpstream struct{ grokMediaContentUpstreamStub }

const ac57PollLatency = 75 * time.Millisecond

func (s *ac57TimedPollUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	time.Sleep(ac57PollLatency) // advances only the synctest clock
	return s.grokMediaContentUpstreamStub.Do(req, proxy, accountID, concurrency)
}

func TestGrokVideoPollBoundary_SettlementUsesFirstObservedCompletion(t *testing.T) {
	const done = `{"id":"task-1","status":"done","video":{"url":"https://vidgen.x.ai/task-1.mp4?token=fixture","duration":8}}`
	for _, tc := range []struct {
		name          string
		createdOffset time.Duration // zero means the original timestamp is missing
		wantDuration  time.Duration
	}{
		{"valid created-at", -time.Minute, time.Minute + 3*ac57PollLatency},
		{"missing created-at", 0, ac57PollLatency},
		{"future created-at", time.Hour, ac57PollLatency},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage := &openAIRecordUsageLogRepoStub{inserted: true}
			debit := &openAIRecordUsageBillingRepoStub{}
			repo := &ac57PollBoundaryRepo{openAIRecordUsageLogRepoStub: usage}
			// The gateway owns a long-running cache janitor; start it outside the virtual clock.
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(repo, debit, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				account := grokMediaContentTestAccount()
				binding := &GrokVideoTaskBinding{AccountID: account.ID, Billing: &GrokVideoBillingSnapshot{
					Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "720p", Duration: 8,
				}}
				if tc.createdOffset != 0 {
					binding.CreatedAt = time.Now().Add(tc.createdOffset)
				}
				upstream := &ac57TimedPollUpstream{grokMediaContentUpstreamStub{responses: []*http.Response{
					grokMediaContentStatusResponse(`{"id":"task-1","status":"pending"}`),
					grokMediaContentStatusResponse(`{"id":"task-1","status":"failed"}`),
					grokMediaContentStatusResponse(done),
					grokMediaContentStatusResponse(done),
				}}}
				svc.httpUpstream = upstream
				key, user := &APIKey{ID: 1}, &User{ID: 2}
				poll := func() *OpenAIForwardResult {
					c, _ := grokMediaContentTestContext(http.MethodGet, "https://api.example/v1/videos/task-1", nil)
					res, err := svc.ForwardGrokMedia(ctx, c, account, GrokMediaEndpointVideoStatus, "task-1", nil, "")
					require.NoError(t, err)
					require.NotNil(t, res)
					return res
				}
				for _, status := range []string{"pending", "failed"} {
					res := poll()
					require.False(t, binding.NeedsSettlement(res), status)
					require.NoError(t, svc.ObserveGrokVideoCompletion(ctx, key, user.ID, "task-1", binding, res))
				}
				require.Empty(t, repo.observed)
				require.True(t, binding.FirstCompletedAt.IsZero())

				first := poll()
				require.True(t, binding.NeedsSettlement(first))
				require.NoError(t, svc.ObserveGrokVideoCompletion(ctx, key, user.ID, "task-1", binding, first))
				later := poll()
				require.True(t, later.grokVideoCompletedAt.After(first.grokVideoCompletedAt))
				require.NoError(t, svc.ObserveGrokVideoCompletion(ctx, key, user.ID, "task-1", binding, later))
				require.Equal(t, []time.Time{first.grokVideoCompletedAt}, repo.observed)
				require.Equal(t, first.grokVideoCompletedAt, binding.FirstCompletedAt)
				require.Len(t, upstream.requests, 4)

				// The later attempt uses the previously observed timestamp rather than inflating duration.
				input := OpenAIRecordUsageInput{Result: later, APIKey: key, User: user, Account: account}
				require.NoError(t, svc.RecordGrokVideoCompletionUsage(ctx, input, binding, "task-1"))
				require.Equal(t, 1, debit.calls)
				require.Equal(t, 1, usage.calls)
				require.NotNil(t, usage.lastLog.DurationMs)
				require.Equal(t, int(tc.wantDuration.Milliseconds()), *usage.lastLog.DurationMs)
			})
		})
	}
}
