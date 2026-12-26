package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestForeignAnthropicOAuthFailover_SwitchWithoutPenalty(t *testing.T) {
	for _, anyError := range []bool{false, true} {
		for _, retryable := range []bool{false, true} {
			name := "standard"
			if anyError {
				name = "any_error"
			}
			if retryable {
				name += "/retryable_flag"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				cfg := anyErrorCfg(5)
				fs := NewFailoverState(1, false)
				if anyError {
					fs = fs.WithAnyErrorFailover(ctx, cfg)
				}
				account := &service.Account{ID: 91, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
				failure := &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway,
					Reason: service.AnthropicMessagesForeignOAuthReason, RetryableOnSameAccount: retryable}
				mock := &mockTempUnscheduler{}
				require.Zero(t, anyErrorSameAccountRetryLimit(ctx, cfg, failure))
				require.Zero(t, sameAccountRetryLimit(ctx, cfg, account, failure))
				require.Zero(t, failoverSameAccountPoolLimit(failure, account))
				require.False(t, fs.willRetrySameAccount(account.ID, failure, account))
				require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, account.ID, account.Platform, failure, account))
				require.Contains(t, fs.FailedAccountIDs, account.ID)
				require.Equal(t, 1, fs.SwitchCount)
				require.Zero(t, fs.SameAccountRetryCount[account.ID])
				require.Empty(t, mock.calls)
				require.Same(t, failure, fs.LastFailoverErr)
				require.False(t, failure.ShouldReportAccountScheduleFailure())
			})
		}
	}
}

func TestForeignAnthropicOAuthFailover_RespectsSwitchBudget(t *testing.T) {
	ctx := context.Background()
	fs := NewFailoverState(1, false)
	mock := &mockTempUnscheduler{}
	failure := &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway, Reason: service.AnthropicMessagesForeignOAuthReason}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, mock, 91, service.PlatformOpenAI, failure))
	require.Equal(t, FailoverExhausted, fs.HandleFailoverError(ctx, mock, 92, service.PlatformOpenAI, failure))
	require.Len(t, fs.FailedAccountIDs, 2)
	require.Equal(t, 1, fs.SwitchCount)
	require.Empty(t, mock.calls)
}
