//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOpenAIUpstreamAccessStateClassificationTypedCodes locks the AC107 matrix:
// disabled / suspended / deactivated structured codes across workspace, account
// and organization subjects are recognized as typed access-state failures.
func TestOpenAIUpstreamAccessStateClassificationTypedCodes(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	tests := []struct {
		name string
		body string
	}{
		{"workspace_deactivated", `{"detail":{"code":"deactivated_workspace"}}`},
		{"workspace_suspended", `{"error":{"code":"workspace_suspended"}}`},
		{"account_disabled", `{"error":{"code":"account_disabled"}}`},
		{"suspended_account", `{"response":{"error":{"code":"suspended_account"}}}`},
		{"organization_deactivated", `{"detail":{"code":"organization_deactivated"}}`},
		{"org_suspended", `{"error":{"code":"org_suspended"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			require.True(t, hasOpenAIHTTPAccessStateCode(body))
			require.True(t, isOpenAIAccountAccessState(account, body))

			err := newOpenAIUpstreamFailoverError(http.StatusForbidden, nil, body, "", true)
			require.True(t, err.IsCredentialFailure())
			require.Equal(t, GatewayFailureScopeAccount, err.Scope)
			require.Equal(t, GatewayFailureReason("account_auth_error"), err.Reason)
			require.Equal(t, NextAccountRetry, err.NextAccountAction)
			require.False(t, err.RetryableOnSameAccount)
			require.Equal(t, http.StatusBadGateway, err.ClientStatusCode)
		})
	}
}

// TestOpenAIUpstreamAccessStateIgnoresEchoedJSON enforces AC107's echo safety:
// valid JSON user content that merely repeats similar words must never be
// treated as a typed credential failure.
func TestOpenAIUpstreamAccessStateIgnoresEchoedJSON(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	bodies := [][]byte{
		[]byte(`{"error":{"code":"invalid_request_error","message":"Invalid input"},"echo":{"code":"organization_deactivated","prompt":"my account is disabled"}}`),
		[]byte(`{"error":{"type":"invalid_request_error","code":"unknown_parameter","message":"Unknown parameter: account disabled"}}`),
	}
	for _, body := range bodies {
		require.False(t, hasOpenAIHTTPAccessStateCode(body))
		require.False(t, isOpenAIAccountAccessState(account, body))
		err := newOpenAIUpstreamFailoverError(http.StatusBadRequest, nil, body, "", false)
		require.False(t, err.IsCredentialFailure())
	}
}
