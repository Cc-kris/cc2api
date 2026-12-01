//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGrokStickyAffinitySeedScopesByRequestModel(t *testing.T) {
	basic := grokStickyAffinitySeed("sess-1", "grok-4.5")
	require.NotEmpty(t, basic)
	require.Equal(t, basic, grokStickyAffinitySeed(" sess-1 ", " GROK-4.5 "))
	require.NotEqual(t, basic, grokStickyAffinitySeed("sess-1", "grok-4.6"))
	require.NotEqual(t, basic, grokStickyAffinitySeed("sess-2", "grok-4.5"))
	require.NotEqual(t, basic, grokStickyAffinitySeed("sess-1", ""))
	require.NotEqual(t, basic, grokStickyAffinitySeed("grok-4.5:sess-1", ""))
	require.Empty(t, grokStickyAffinitySeed("", "grok-4.5"))
}

func TestGrokStickyAffinityEntryPointsKeepCacheIdentitySeparate(t *testing.T) {
	gateway := &OpenAIGatewayService{}
	c := newGrokCacheTestContext(78001)
	c.Request.Header.Set("session_id", "sess-1")
	first := []byte(`{"model":"grok-4.5","prompt_cache_key":"cache-1"}`)
	changedCache := []byte(`{"model":"grok-4.5","prompt_cache_key":"cache-2"}`)
	sibling := []byte(`{"model":"grok-4.6","prompt_cache_key":"cache-1"}`)

	sticky := gateway.GenerateSessionHash(c, first)
	require.Equal(t, sticky, gateway.GenerateHTTPStableSessionHash(c, changedCache))
	require.Equal(t, sticky, gateway.GenerateSessionHashWithFallback(c, first, "unused"))
	require.NotEqual(t, sticky, gateway.GenerateSessionHash(c, sibling))
	require.Equal(t, sticky, gateway.GenerateGrokMediaSessionHash(c, []byte("multipart fixture"), "grok-4.5"))
	require.NotEqual(t, sticky, gateway.GenerateGrokMediaSessionHash(c, []byte("multipart fixture"), "grok-4.6"))
	require.Equal(t, "sess-1", gateway.ExtractSessionID(c, first))
	require.Equal(t, resolveGrokCacheIdentity(c, first, "", "grok-4.5"), resolveGrokCacheIdentity(c, sibling, "", "grok-4.5"))

	c.Set("api_key", &APIKey{ID: 78001, Group: &Group{Platform: PlatformOpenAI}})
	require.Equal(t, gateway.GenerateSessionHash(c, first), gateway.GenerateHTTPStableSessionHash(c, sibling))
	require.NotEqual(t, sticky, gateway.GenerateSessionHash(c, first))
}

func TestGrokStickyAffinitySelectionSkipsBlockedModelAndKeepsSiblingPin(t *testing.T) {
	preferred := grokFreeQuotaSelectionAccount(78111, 1, "super")
	pinned := grokFreeQuotaSelectionAccount(78112, 2, "super")
	gateway := &OpenAIGatewayService{
		accountRepo: &mockAccountRepoForPlatform{
			accounts:     []Account{preferred, pinned},
			accountsByID: map[int64]*Account{preferred.ID: &preferred, pinned.ID: &pinned},
		},
		cache: &mockGatewayCacheForPlatform{},
	}
	ctx := context.Background()
	groupID := int64(78002)
	const firstModel, siblingModel = "grok-4.5", "grok-4.6"
	c := newGrokCacheTestContext(78002)
	c.Request.Header.Set("session_id", "sess-1")
	first := gateway.GenerateHTTPStableSessionHash(c, []byte(`{"model":"grok-4.5"}`))
	sibling := gateway.GenerateHTTPStableSessionHash(c, []byte(`{"model":"grok-4.6"}`))
	require.NotEqual(t, first, sibling)
	choose := func(model, hash string, wantAccount int64, wantSticky bool, excluded map[int64]struct{}) {
		t.Helper()
		selection, decision, err := gateway.selectCompatiblePlatformAccount(ctx, &groupID, hash, model, excluded, OpenAIEndpointCapabilityResponses, PlatformGrok)
		require.NoError(t, err)
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		require.Equal(t, wantAccount, selection.Account.ID)
		require.Equal(t, wantSticky, decision.StickySessionHit)
		require.Equal(t, wantSticky, selection.stickySessionHit)
	}

	// Pin only the first model on the lower-priority account. The sibling's
	// first request still starts from normal priority.
	choose(firstModel, first, pinned.ID, false, map[int64]struct{}{preferred.ID: {}})
	choose(firstModel, first, pinned.ID, true, nil)
	choose(siblingModel, sibling, preferred.ID, false, nil)
	choose(siblingModel, sibling, pinned.ID, false, map[int64]struct{}{preferred.ID: {}})

	// The account snapshots still have no model limits. The local block must
	// reject just the pinned model before the durable projection arrives.
	now := time.Now()
	markGrokModelQuotaBlock(pinned.ID, firstModel, now.Add(time.Hour), now)
	t.Cleanup(func() { grokModelQuotaBlockUntil(pinned.ID, firstModel, now.Add(time.Hour)) })
	choose(firstModel, first, preferred.ID, false, nil)
	choose(siblingModel, sibling, pinned.ID, true, nil)
}
