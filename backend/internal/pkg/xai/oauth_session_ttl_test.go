//go:build unit

package xai

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestOAuthSessionTTLIs30Minutes pins T20 requirement: OAuth session TTL
// (browser-bound pending OAuth flow lifetime) must be exactly 30 minutes.
// This constant is consumed by SessionStore cleanup and Redis session TTL.
func TestOAuthSessionTTLIs30Minutes(t *testing.T) {
	require.Equal(t, 30*time.Minute, SessionTTL,
		"T20: OAuth session TTL must be exactly 30 minutes")
}
