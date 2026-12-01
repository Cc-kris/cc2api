//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestV06T52AC136GrokCapacityClassifierRequires429 pins the boundary between
// Grok capacity pressure and every other upstream failure: only a 429 may be
// classified as capacity. A 5xx that merely mentions capacity must stay a
// generic failure so it keeps the ordinary 5xx handling instead of the
// one-minute capacity cooldown. This complements the AC63 tests, which only
// exercise 429 inputs.
func TestV06T52AC136GrokCapacityClassifierRequires429(t *testing.T) {
	capacityBody := []byte(`{"error":{"code":"model_capacity","message":"model capacity exhausted, please retry"}}`)

	require.True(t, isGrokModelCapacityRejection(http.StatusTooManyRequests, capacityBody))

	for _, status := range []int{
		http.StatusBadRequest,
		http.StatusPaymentRequired,
		http.StatusForbidden,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		529,
	} {
		require.False(t, isGrokModelCapacityRejection(status, capacityBody),
			"status %d with capacity wording must not become the capacity branch", status)
	}

	require.False(t, isGrokModelCapacityRejection(http.StatusTooManyRequests, nil))
	require.False(t, isGrokModelCapacityRejection(http.StatusTooManyRequests, []byte("{}")))
}

// TestV06T52AC136PoolModeDefault429StaysRetryable pins how a pool-mode
// API-key account differs from an OAuth account on 429: the ordinary pool
// retries 429 inside the pool instead of taking the default account cooldown,
// and a tenant that configures its own status list can still remove 429.
func TestV06T52AC136PoolModeDefault429StaysRetryable(t *testing.T) {
	account := &Account{
		ID:          13631,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"pool_mode": true},
	}
	require.True(t, account.IsPoolMode())
	require.True(t, account.IsPoolModeRetryableStatus(http.StatusTooManyRequests),
		"unconfigured pool mode keeps 429 in the default retry list")
	require.False(t, account.IsPoolModeRetryableStatus(http.StatusInternalServerError),
		"500 is outside the default pool retry list")

	account.Credentials = map[string]any{
		"pool_mode":                    true,
		"pool_mode_retry_status_codes": []any{float64(http.StatusBadGateway)},
	}
	require.False(t, account.IsPoolModeRetryableStatus(http.StatusTooManyRequests),
		"an explicit list replaces the default, so 429 stops being retried")
	require.True(t, account.IsPoolModeRetryableStatus(http.StatusBadGateway))
}
