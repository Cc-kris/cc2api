//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestGroupWebSearchPriceRepositoryAndAuthProjection(t *testing.T) {
	ctx := context.Background()
	client := testEntTx(t).Client()
	groups := newGroupRepositoryWithSQL(client, nil)
	keys := NewAPIKeyRepository(client, integrationDB)
	price := decimal.RequireFromString("123456789012.12345678")
	g := &service.Group{
		Name: t.Name(), Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1,
		WebSearchPricePerCall: &price,
	}
	require.NoError(t, groups.Create(ctx, g))
	u := mustCreateUser(t, client, &service.User{})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: u.ID, GroupID: &g.ID, Key: uuid.NewString()})

	assertStoredPrice := func(want *decimal.Decimal) *service.Group {
		t.Helper()
		stored, err := groups.GetByIDLite(ctx, g.ID)
		require.NoError(t, err)
		auth, err := keys.GetByKeyForAuth(ctx, key.Key)
		require.NoError(t, err)
		require.NotNil(t, auth.Group)
		for _, got := range []*decimal.Decimal{stored.WebSearchPricePerCall, auth.Group.WebSearchPricePerCall} {
			if want == nil {
				require.Nil(t, got)
			} else {
				require.NotNil(t, got)
				require.True(t, want.Equal(*got), "want %s, got %s", want, got)
			}
		}
		require.Nil(t, auth.Group.SearchPricePer1K)
		return stored
	}

	stored := assertStoredPrice(&price)
	zero := decimal.Zero
	stored.WebSearchPricePerCall = &zero
	require.NoError(t, groups.Update(ctx, stored))
	stored = assertStoredPrice(&zero)
	stored.WebSearchPricePerCall = nil
	require.NoError(t, groups.Update(ctx, stored))
	assertStoredPrice(nil)
}
