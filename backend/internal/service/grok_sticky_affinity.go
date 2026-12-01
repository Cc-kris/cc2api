package service

import (
	"strconv"
	"strings"
)

const grokStickyAffinitySeedPrefix = "grok-affinity:v1:"

// grokStickyAffinitySeed scopes Grok sticky account affinity by the
// client-requested model. Switching models on the same conversation must not
// inherit a stale account binding.
//
// This seed is intentionally separate from the upstream prompt_cache_key
// identity (see resolveGrokCacheIdentity / applyGrokResponsesCacheIdentity):
// sticky pins an OAuth account for multi-turn routing while the cache identity
// is tenant+model isolated for xAI server-side prompt cache. Keeping them apart
// means a cache identity change can never move a conversation to another
// account, and vice versa.
func grokStickyAffinitySeed(sessionID, model string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	model = strings.ToLower(strings.TrimSpace(model))
	// Quoting separates the model and the session even if either contains ':'.
	return grokStickyAffinitySeedPrefix + strconv.Quote(model) + ":" + sessionID
}
