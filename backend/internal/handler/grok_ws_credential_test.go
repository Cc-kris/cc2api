//go:build unit

package handler

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGrokWSCredentialRetryRequiresAccountFailureAndReplayableFirstTurn(t *testing.T) {
	failure := &service.UpstreamFailoverError{
		Stage: service.GatewayFailureStageAccountAuth, Scope: service.GatewayFailureScopeAccount,
		NextAccountAction: service.NextAccountRetry,
	}
	require.True(t, shouldRetryGrokWSCredentialFailure(failure, 1, true))
	require.False(t, shouldRetryGrokWSCredentialFailure(failure, 1, false))
	require.False(t, shouldRetryGrokWSCredentialFailure(failure, maxOpenAIWSSilentSwitchAttempts, true))
	require.False(t, shouldRetryGrokWSCredentialFailure(context.Canceled, 1, true))
	failure.Scope = service.GatewayFailureScopeProvider
	require.False(t, shouldRetryGrokWSCredentialFailure(failure, 1, true))
	failure.Scope = service.GatewayFailureScopeRequest
	require.False(t, shouldRetryGrokWSCredentialFailure(failure, 1, true))
	failure.Scope = service.GatewayFailureScopeAccount
	failure.NextAccountAction = service.NextAccountStop
	require.False(t, shouldRetryGrokWSCredentialFailure(failure, 1, true))
}
