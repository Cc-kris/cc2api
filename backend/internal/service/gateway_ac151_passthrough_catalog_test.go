package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetAvailableModels_AC151PassthroughIgnoresStaleMapping(t *testing.T) {
	const stale = "stale-fixture-alias"
	groupID := int64(91)
	passthrough := Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"model_mapping": map[string]any{stale: "gpt-5.4"}},
		Extra:       map[string]any{"openai_passthrough": true},
	}
	mapped := Account{
		ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"model_mapping": map[string]any{"configured": "gpt-5.4"}},
	}
	anthropic := Account{
		ID: 3, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"model_mapping": map[string]any{"claude-fixture": "claude-sonnet-4-6"}},
	}
	for _, tt := range []struct {
		name     string
		platform string
		accounts []Account
		want     []string
		defaults bool
	}{
		{"passthrough only", PlatformOpenAI, []Account{passthrough}, nil, true},
		{"mixed account types", PlatformOpenAI, []Account{mapped, passthrough}, nil, true},
		{"ordinary allowlist", PlatformOpenAI, []Account{mapped}, []string{"configured"}, false},
		{"cross-platform maps", "", []Account{mapped, passthrough, anthropic}, []string{"claude-fixture", "configured"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := &GatewayService{accountRepo: &modelsListAccountRepoStub{byGroup: map[int64][]Account{groupID: tt.accounts}}}
			got := svc.GetAvailableModels(context.Background(), &groupID, tt.platform)
			if tt.defaults {
				// A retirement-filtered default list is allowed, but cannot
				// advertise a stale alias or omit all usable defaults.
				if got != nil {
					require.Contains(t, got, "gpt-5.4")
				}
				require.NotContains(t, got, stale)
				return
			}
			require.Equal(t, tt.want, got)
		})
	}
}
