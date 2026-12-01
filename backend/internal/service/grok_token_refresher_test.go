//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGrokTokenRefresherPrewarmWindowIsStableAndSpread(t *testing.T) {
	windows := make(map[time.Duration]struct{})
	for id := int64(1); id <= 64; id++ {
		window := grokTokenRefreshWindowWithJitter(id, time.Hour)
		require.Equal(t, window, grokTokenRefreshWindowWithJitter(id, time.Hour))
		require.GreaterOrEqual(t, window, time.Hour-grokTokenRefreshJitterMax)
		require.LessOrEqual(t, window, time.Hour)
		windows[window] = struct{}{}
	}
	require.Greater(t, len(windows), 32)
	require.Equal(t, time.Hour, grokTokenRefreshWindowWithJitter(0, time.Hour))
	require.Equal(t, grokTokenRefreshWindowMin, grokTokenRefreshWindowWithJitter(1, grokTokenRefreshWindowMin))
}
