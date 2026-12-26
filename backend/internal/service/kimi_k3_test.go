//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKimiK3ExactModelAndFallback(t *testing.T) {
	billing := NewBillingService(nil, nil)
	for _, tc := range []struct {
		model string
		match bool
	}{
		{"kimi-k3", true}, {"kimi-k3[1m]", true}, {"moonshotai/kimi-k3", true},
		{"moonshot/kimi-k3[1m]", true}, {"vendor/models/KIMI-K3", true},
		{"k3", true}, {"k3-256k", true}, {"kimi-code/k3", true}, {"vendor/path/k3-256k", true},
		{"kimi-k30", false}, {"foo-k3", false}, {"moonshot/kimi-k30", false},
		{"vendor/foo-k3", false}, {"kimi-code/k3-other", false}, {"kimi-k3[1m]x", false},
		{"foo-kimi-k3-bar", false}, {"k3-256k-other", false}, {"kimi-k3/other", false},
		{"kimi-k3-20260101", false}, {"k3[1m]", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			platform, ok := DetectModelPlatform(tc.model)
			require.Equal(t, tc.match, ok)
			require.Equal(t, tc.match, supportsOpenAIReasoningEffortMax(tc.model))
			price, err := billing.GetModelPricing(tc.model)
			if !tc.match {
				require.Empty(t, platform)
				require.Equal(t, ThinkingProtocolUnknown, ResolveThinkingProtocol(tc.model))
				require.ErrorIs(t, err, ErrModelPricingUnavailable)
				require.Nil(t, price)
				return
			}
			require.Equal(t, PlatformKimi, platform)
			require.Equal(t, ThinkingProtocolPassbackRequired, ResolveThinkingProtocol(tc.model))
			require.NoError(t, err)
			require.Equal(t, 3e-6, price.InputPricePerToken)
			require.Equal(t, 15e-6, price.OutputPricePerToken)
			require.Equal(t, 0.30e-6, price.CacheReadPricePerToken)
			cost, err := billing.CalculateCost(tc.model, UsageTokens{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheReadTokens: 1_000_000}, 1)
			require.NoError(t, err)
			require.InDelta(t, 18.30, cost.TotalCost, 1e-10)
		})
	}
}

func TestKimiK3PreservesOtherFamilies(t *testing.T) {
	for _, model := range []string{"kimi-k1.5", "kimi-k2-thinking", "kimi-v1-8k", "kimi-coding-v2", "kimi-for-coding", "moonshot-v1-32k"} {
		platform, ok := DetectModelPlatform(model)
		require.True(t, ok, model)
		require.Equal(t, PlatformKimi, platform)
		require.Equal(t, ThinkingProtocolPassbackRequired, ResolveThinkingProtocol(model))
		require.False(t, isKimiK3Model(model))
	}
}

func TestKimiK3DynamicPricePrecedesFallback(t *testing.T) {
	pricing := &PricingService{pricingData: map[string]*LiteLLMModelPricing{"kimi-k3": {InputCostPerToken: 7e-6}}}
	billing := NewBillingService(nil, pricing)
	price, err := billing.GetModelPricing("kimi-k3")
	require.NoError(t, err)
	require.Equal(t, 7e-6, price.InputPricePerToken)
	for _, model := range []string{"kimi-k30", "foo-k3", "kimi-k3-20260101"} {
		_, err := billing.GetModelPricing(model)
		require.ErrorIs(t, err, ErrModelPricingUnavailable, model)
	}
}

func TestKimiK3OpenAIOAuthMapping(t *testing.T) {
	for _, model := range []string{"k3", "k3-256k", "provider/k3", "provider/K3-256K", "kimi-k3[1m]"} {
		t.Run(model, func(t *testing.T) {
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			require.False(t, account.IsModelSupported(model))
			account.Credentials = map[string]any{"model_mapping": map[string]any{}}
			require.False(t, account.IsModelSupported(model))
			account.Credentials["model_mapping"] = map[string]any{model: "gpt-5.4"}
			require.True(t, account.IsModelSupported(model))
			require.Equal(t, "gpt-5.4", resolveOpenAIForwardModel(account, model, ""))
			require.True(t, (&Account{Platform: PlatformKimi, Type: AccountTypeAPIKey}).IsModelSupported(model))
		})
	}
	for _, alias := range []string{"foo-k3", "k3-local", "k3-256k-other"} {
		require.True(t, isOpenAIOAuthServableModel(alias))
	}
}

// Deliberately return a mixed pool so even a retry cannot rely on repository filtering.
type kimiCompositePool struct{ AccountRepository }

func (kimiCompositePool) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]Account, error) {
	return []Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true},
		{ID: 2, Platform: PlatformKimi, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true},
		{ID: 3, Platform: PlatformZhipu, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true},
	}, nil
}

func TestCompositeKimiK3SelectionAndRetryStayOnTarget(t *testing.T) {
	groupID := int64(72)
	gateway := &OpenAIGatewayService{accountRepo: kimiCompositePool{}}
	for _, tc := range []struct {
		platform string
		id       int64
	}{{PlatformKimi, 2}, {PlatformZhipu, 3}} {
		t.Run(tc.platform, func(t *testing.T) {
			store := &t03Store{}
			if tc.platform != PlatformKimi {
				store.routes = []CompositeModelRoute{{ID: 1, GroupID: groupID, Enabled: true, PublicModel: "k3", TargetPlatform: tc.platform, UpstreamModel: "glm-5"}}
			}
			route, err := NewCompositeRouteResolver(store).Resolve(t.Context(), groupID, "k3", CompositeRouteEndpointChatCompletions, nil)
			require.NoError(t, err)
			require.Equal(t, tc.platform, route.TargetPlatform)
			ctx := WithCompositeRouteDecision(t.Context(), groupID, "k3", *route)
			choose := func(excluded map[int64]struct{}) (*AccountSelectionResult, error) {
				selection, _, err := gateway.SelectAccountWithSchedulerForCapability(ctx, &groupID, "", "", route.UpstreamModel, excluded, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityChatCompletions, false, false, false, PlatformOpenAI)
				return selection, err
			}
			selection, err := choose(nil)
			require.NoError(t, err)
			require.Equal(t, tc.id, selection.Account.ID)
			selection.ReleaseFunc()
			selection, err = choose(map[int64]struct{}{tc.id: {}})
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Nil(t, selection)
		})
	}
}
