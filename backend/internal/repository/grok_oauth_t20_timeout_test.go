//go:build unit

package repository

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// TestGrokT20SSOConversionTimeoutIs120Seconds pins the AC40 value: the SSO
// authorization exchange is locally bounded at exactly 120 seconds, not the
// generic API client budget.
func TestGrokT20SSOConversionTimeoutIs120Seconds(t *testing.T) {
	require.Equal(t, 120*time.Second, xai.SSOConversionTimeout,
		"AC40: SSO conversion must be locally bounded at 120 seconds")
}

// TestGrokT20ConvertSSOCapsLongerCallerDeadline pins the "local timeout" half
// of AC40 that the existing 120s deadline test does not: when the caller hands
// in a context with a longer budget, the repository still caps the outbound
// exchange at 120 seconds. In-process transport only, no listener or network.
func TestGrokT20ConvertSSOCapsLongerCallerDeadline(t *testing.T) {
	var (
		requests  int
		remaining time.Duration
	)
	client := &grokOAuthClient{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			requests++
			deadline, ok := r.Context().Deadline()
			require.True(t, ok, "every SSO hop must carry a deadline")
			remaining = time.Until(deadline)
			return nil, context.DeadlineExceeded
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	started := time.Now()
	_, err := client.ConvertSSOToBuild(ctx, "sso=fixture-cookie", "")
	elapsed := time.Since(started)

	require.Error(t, err)
	require.Equal(t, 1, requests)
	require.InDelta(t, float64(120*time.Second), float64(remaining), float64(2*time.Second),
		"a one-hour caller budget must be capped at the 120s local timeout")
	require.Less(t, elapsed, 10*time.Second, "the deadline must come from the context, not a blocking wait")
}

// TestGrokT20ConvertSSOHonoursShorterCallerDeadline proves the 120s value is a
// cap and not an extension: a caller with a shorter budget keeps its own
// deadline, so the local timeout can never outlive the request that owns it.
func TestGrokT20ConvertSSOHonoursShorterCallerDeadline(t *testing.T) {
	var remaining time.Duration
	client := &grokOAuthClient{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			require.True(t, ok, "every SSO hop must carry a deadline")
			remaining = time.Until(deadline)
			return nil, context.DeadlineExceeded
		}),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err := client.ConvertSSOToBuild(ctx, "sso=fixture-cookie", "")
	require.Error(t, err)
	require.InDelta(t, float64(3*time.Second), float64(remaining), float64(time.Second),
		"the repository must not extend a caller budget shorter than 120s")
	require.Less(t, remaining, 10*time.Second)
}
