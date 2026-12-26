package service

import "time"

// Proxy expiry fallback modes (proxies.fallback_mode). These are the per-proxy
// values; the gateway setting with the same key is a different concept.
const (
	ProxyFallbackModeNone   = "none"
	ProxyFallbackModeProxy  = "proxy"
	ProxyFallbackModeDirect = "direct"
)

// ProxyFallbackNode holds the fields of a proxy that fallback resolution reads.
type ProxyFallbackNode struct {
	ID            int64
	Status        string
	ExpiresAt     *time.Time
	BackupProxyID *int64
}

// usableForFallback reports whether a proxy can receive rebound accounts at now.
// A proxy with no expiry never expires; otherwise expires_at must be in the future.
func (n ProxyFallbackNode) usableForFallback(now time.Time) bool {
	if n.Status != StatusActive {
		return false
	}
	return n.ExpiresAt == nil || n.ExpiresAt.After(now)
}

// ResolveProxyFallbackTarget decides where accounts bound to an expired proxy move.
//
// It returns (target, true) when accounts should be rebound. A nil target.ProxyID
// means "direct connection". It returns (zero, false) when accounts must keep the
// expired proxy: mode is none, or mode is proxy and the backup chain has no usable
// proxy (missing, disabled, expired, or looping back on itself).
//
// lookup returns the fallback node for a proxy ID, or false when the proxy does not
// exist or is deleted.
func ResolveProxyFallbackTarget(
	source ProxyFallbackNode,
	mode string,
	now time.Time,
	lookup func(id int64) (ProxyFallbackNode, bool),
) (ProxyFallbackTarget, bool) {
	switch mode {
	case ProxyFallbackModeDirect:
		return ProxyFallbackTarget{}, true
	case ProxyFallbackModeProxy:
	default:
		return ProxyFallbackTarget{}, false
	}

	visited := map[int64]struct{}{source.ID: {}}
	next := source.BackupProxyID
	for next != nil {
		id := *next
		if _, seen := visited[id]; seen {
			return ProxyFallbackTarget{}, false
		}
		visited[id] = struct{}{}

		node, ok := lookup(id)
		if !ok {
			return ProxyFallbackTarget{}, false
		}
		if node.usableForFallback(now) {
			target := id
			return ProxyFallbackTarget{ProxyID: &target}, true
		}
		next = node.BackupProxyID
	}
	return ProxyFallbackTarget{}, false
}

// ProxyFallbackTarget is the outcome of a successful fallback resolution.
type ProxyFallbackTarget struct {
	// ProxyID is the proxy to bind to. Nil means the account connects directly.
	ProxyID *int64
}
