//go:build unit

package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestGrokOAuthTokenRequestTimeoutIs60Seconds pins T20 requirement: Grok OAuth
// token exchange (code-to-token and refresh-token flows) must time out at exactly
// 60 seconds, independent of caller context deadline.
func TestGrokOAuthTokenRequestTimeoutIs60Seconds(t *testing.T) {
	// Create a test instance to verify the timeout value used in token requests
	client := NewGrokOAuthClient()

	// Verify that the client uses the correct timeout by checking the req client
	// This test accesses the internal timeout through the newReqClient method
	// by passing a nil transport (production code path)
	testClient, err := client.(*grokOAuthClient).newReqClient("")
	require.NoError(t, err, "newReqClient must initialize successfully")
	require.NotNil(t, testClient, "req client must not be nil")

	// The req client's underlying HTTP client should have 60 second timeout
	require.Equal(t, 60*time.Second, testClient.GetClient().Timeout,
		"T20: Grok OAuth token request must be locally bounded at 60 seconds")
}
