//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func fallbackNodes(nodes ...ProxyFallbackNode) func(int64) (ProxyFallbackNode, bool) {
	byID := make(map[int64]ProxyFallbackNode, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	return func(id int64) (ProxyFallbackNode, bool) {
		n, ok := byID[id]
		return n, ok
	}
}

func fallbackPtr(id int64) *int64 { return &id }

// TestProxyFallbackAC47ResolveTarget covers the fallback_mode decisions behind AC47.
func TestProxyFallbackAC47ResolveTarget(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)
	expired := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past}

	t.Run("none keeps the binding", func(t *testing.T) {
		_, ok := ResolveProxyFallbackTarget(expired, ProxyFallbackModeNone, now, fallbackNodes())
		require.False(t, ok)
	})

	t.Run("direct rebinds to direct connection", func(t *testing.T) {
		target, ok := ResolveProxyFallbackTarget(expired, ProxyFallbackModeDirect, now, fallbackNodes())
		require.True(t, ok)
		require.Nil(t, target.ProxyID)
	})

	t.Run("proxy picks an active unexpired backup", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		lookup := fallbackNodes(ProxyFallbackNode{ID: 2, Status: StatusActive, ExpiresAt: &future})
		target, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.True(t, ok)
		require.NotNil(t, target.ProxyID)
		require.Equal(t, int64(2), *target.ProxyID)
	})

	t.Run("proxy with a backup that never expires is usable", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		lookup := fallbackNodes(ProxyFallbackNode{ID: 2, Status: StatusActive})
		target, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.True(t, ok)
		require.Equal(t, int64(2), *target.ProxyID)
	})

	t.Run("proxy without a backup does not rebind", func(t *testing.T) {
		_, ok := ResolveProxyFallbackTarget(expired, ProxyFallbackModeProxy, now, fallbackNodes())
		require.False(t, ok)
	})

	t.Run("missing or deleted backup does not rebind", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(9)}
		_, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, fallbackNodes())
		require.False(t, ok)
	})

	t.Run("disabled backup does not rebind", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		lookup := fallbackNodes(ProxyFallbackNode{ID: 2, Status: StatusDisabled, ExpiresAt: &future})
		_, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.False(t, ok)
	})

	t.Run("expired backup does not rebind", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		lookup := fallbackNodes(ProxyFallbackNode{ID: 2, Status: StatusActive, ExpiresAt: &past})
		_, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.False(t, ok)
	})

	t.Run("backup expiring exactly now is expired", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		atNow := now
		lookup := fallbackNodes(ProxyFallbackNode{ID: 2, Status: StatusActive, ExpiresAt: &atNow})
		_, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.False(t, ok)
	})

	t.Run("cycle does not rebind", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		lookup := fallbackNodes(
			ProxyFallbackNode{ID: 2, Status: StatusDisabled, BackupProxyID: fallbackPtr(3)},
			ProxyFallbackNode{ID: 3, Status: StatusDisabled, BackupProxyID: fallbackPtr(2)},
		)
		_, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.False(t, ok)
	})

	t.Run("self reference does not rebind", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(1)}
		_, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, fallbackNodes())
		require.False(t, ok)
	})

	t.Run("chain skips an unusable hop to a usable one", func(t *testing.T) {
		src := ProxyFallbackNode{ID: 1, Status: StatusActive, ExpiresAt: &past, BackupProxyID: fallbackPtr(2)}
		lookup := fallbackNodes(
			ProxyFallbackNode{ID: 2, Status: StatusDisabled, BackupProxyID: fallbackPtr(3)},
			ProxyFallbackNode{ID: 3, Status: StatusActive},
		)
		target, ok := ResolveProxyFallbackTarget(src, ProxyFallbackModeProxy, now, lookup)
		require.True(t, ok)
		require.Equal(t, int64(3), *target.ProxyID)
	})
}
