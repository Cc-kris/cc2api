//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIModelAliasGPT56(t *testing.T) {
	oauth := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	for _, tc := range []struct{ model, want string }{
		{"gpt-5.6", "gpt-5.6-sol"},
		{"openai/gpt-5.6", "gpt-5.6-sol"},
		{"gpt5.6", "gpt-5.6-sol"},
		{"gpt-5.6-high", "gpt-5.6-sol"},
		{"gpt-5.6-max", "gpt-5.6-sol"},
		{"gpt-5.6-2026-07-09", "gpt-5.6-sol"},
		{"gpt-5.6-openai-compact", "gpt-5.6-sol"},
		{"gpt-5.6-sol", "gpt-5.6-sol"},
		{"gpt-5.6-terra", "gpt-5.6-terra"},
		{"gpt-5.6-luna", "gpt-5.6-luna"},
		{"gpt-5.6-unknown-xyz", ""},
	} {
		t.Run(tc.model, func(t *testing.T) {
			require.Equal(t, tc.want, normalizeKnownOpenAICodexModel(tc.model))
			wantUpstream := tc.want
			if wantUpstream == "" {
				wantUpstream = tc.model
			}
			require.Equal(t, wantUpstream, normalizeOpenAIModelForUpstream(oauth, tc.model))
		})
	}
}

func TestGPT56AliasUsageBilling(t *testing.T) {
	require.Equal(t, []string{"gpt-5.6", "gpt-5.6-sol"}, usageBillingModelCandidates("gpt-5.6"))
	require.Equal(t, []string{"gpt-5.6-unknown-xyz"}, usageBillingModelCandidates("gpt-5.6-unknown-xyz"))
	svc := newTestBillingService()
	bare, err := svc.GetModelPricing("gpt-5.6")
	require.NoError(t, err)
	sol, err := svc.GetModelPricing("gpt-5.6-sol")
	require.NoError(t, err)
	require.Equal(t, sol, bare)
}
