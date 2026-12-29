//go:build unit

package dto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 账号列表页固定传 lite=1，lite 投影（AccountListItemFromService）必须与完整
// Account DTO 一样携带 opencode_go_usage，且受管 extra 键不得在 extra 中泄露。
func TestAccountListItemFromService_CarriesOpenCodeGoUsage(t *testing.T) {
	now := time.Now().UTC()
	eligible := &service.Account{
		ID: 164, Name: "DeepSeek OpenCode", Platform: service.PlatformDeepSeek, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://opencode.ai/zen/go/v1", "api_key": "test-key"},
		Extra: map[string]any{
			"custom_tag":                               "keep",
			service.OpenCodeGoUsageAutoRefreshExtraKey: true,
			service.OpenCodeGoUsageSnapshotExtraKey: &service.OpenCodeGoUsageSnapshot{
				Status:        service.OpenCodeGoUsageStatusOK,
				Data:          &service.OpenCodeGoUsageData{Rolling: service.OpenCodeGoUsageWindow{Status: "ok", Percent: 6}},
				LastAttemptAt: now, NextRefreshAt: now.Add(time.Hour),
			},
		},
		Status: service.StatusActive,
	}

	full := AccountFromServiceShallow(eligible)
	require.NotNil(t, full.OpenCodeGoUsage)
	require.True(t, full.OpenCodeGoUsage.Eligible)
	require.True(t, full.OpenCodeGoUsage.AutoRefreshEnabled)
	require.Equal(t, 6.0, full.OpenCodeGoUsage.Snapshot.Data.Rolling.Percent)
	require.NotContains(t, full.Extra, service.OpenCodeGoUsageAutoRefreshExtraKey)
	require.NotContains(t, full.Extra, service.OpenCodeGoUsageSnapshotExtraKey)
	require.Equal(t, "keep", full.Extra["custom_tag"])
	require.Nil(t, full.CNProviderQuotaSnapshot)

	item := AccountListItemFromService(eligible)
	require.NotNil(t, item.OpenCodeGoUsage)
	require.True(t, item.OpenCodeGoUsage.Eligible)
	require.True(t, item.OpenCodeGoUsage.AutoRefreshEnabled)
	require.NotNil(t, item.OpenCodeGoUsage.Snapshot)
	require.NotNil(t, item.OpenCodeGoUsage.Snapshot.Data)
	require.Equal(t, 6.0, item.OpenCodeGoUsage.Snapshot.Data.Rolling.Percent)

	raw, err := json.Marshal(item)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"opencode_go_usage"`)
	require.Contains(t, string(raw), `"eligible":true`)
	require.NotContains(t, string(raw), "test-key")

	// opencode_go 平台 Go 账号同样携带 opencode_go_usage；Zen 模式不携带。
	goPlatform := &service.Account{
		ID: 166, Name: "OpenCode Go", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"account_mode": service.AccountModeGo, "api_key": "test-go"},
		Status:      service.StatusActive,
	}
	require.NotNil(t, AccountListItemFromService(goPlatform).OpenCodeGoUsage)

	zenPlatform := &service.Account{
		ID: 167, Name: "OpenCode Zen", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"account_mode": service.AccountModeZen, "api_key": "test-zen"},
		Status:      service.StatusActive,
	}
	require.Nil(t, AccountListItemFromService(zenPlatform).OpenCodeGoUsage)

	// 对照：base_url 指向 api.deepseek.com 的普通 deepseek 账号不参与用量窗口
	ineligible := &service.Account{
		ID: 165, Name: "DeepSeek Direct", Platform: service.PlatformDeepSeek, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://api.deepseek.com", "api_key": "test-key-2"},
		Status:      service.StatusActive,
	}

	plainItem := AccountListItemFromService(ineligible)
	require.Nil(t, plainItem.OpenCodeGoUsage)

	plainRaw, err := json.Marshal(plainItem)
	require.NoError(t, err)
	require.NotContains(t, string(plainRaw), `"opencode_go_usage"`)
}

func TestAccountListItemFromService_OpenCodeGoUsageLiteProjection(t *testing.T) {
	now := time.Now().UTC()
	boolPtr := func(v bool) *bool { return &v }
	usageExtra := map[string]any{
		service.OpenCodeGoUsageAutoRefreshExtraKey: true,
		service.OpenCodeGoUsageSnapshotExtraKey: &service.OpenCodeGoUsageSnapshot{
			Status:        service.OpenCodeGoUsageStatusOK,
			Data:          &service.OpenCodeGoUsageData{Rolling: service.OpenCodeGoUsageWindow{Status: "ok", Percent: 12}},
			LastAttemptAt: now, NextRefreshAt: now.Add(time.Hour),
		},
	}

	for _, tc := range []struct {
		name         string
		account      service.Account
		wantEligible bool
	}{
		{
			name: "lite opencode_go Go eligible",
			account: service.Account{
				ID: 201, Name: "Lite OpenCode Go", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(true),
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: true,
		},
		{
			name: "lite opencode_go Zen ineligible omits opencode_go_usage",
			account: service.Account{
				ID: 202, Name: "Lite OpenCode Zen", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(false),
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: false,
		},
		{
			name: "lite opencode_go OAuth stays ineligible even if projection true",
			account: service.Account{
				ID: 203, Name: "Lite OpenCode OAuth", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeOAuth,
				OpenCodeGoUsageEligible: boolPtr(true),
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: false,
		},
		{
			name: "lite mounted openai eligible",
			account: service.Account{
				ID: 204, Name: "Lite OpenAI Mounted Go", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(true),
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: true,
		},
		{
			name: "lite mounted minimax eligible suppresses CN quota display",
			account: service.Account{
				ID: 205, Name: "Lite MiniMax Mounted Go", Platform: service.PlatformMiniMax, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(true),
				Extra: map[string]any{
					service.OpenCodeGoUsageAutoRefreshExtraKey: true,
					service.OpenCodeGoUsageSnapshotExtraKey:    usageExtra[service.OpenCodeGoUsageSnapshotExtraKey],
					service.CNQuotaSnapshotExtraKey: map[string]any{
						"state": "fresh", "remaining": 90.0, "limit": 100.0,
					},
				},
				Status: service.StatusActive,
			},
			wantEligible: true,
		},
		{
			name: "lite non-whitelist grok ineligible",
			account: service.Account{
				ID: 206, Name: "Lite Grok", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(false),
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: false,
		},
		{
			name: "full zen credentials override stale true projection",
			account: service.Account{
				ID: 207, Name: "Full Zen Overrides Stale True", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(true),
				Credentials:             map[string]any{"account_mode": service.AccountModeZen, "api_key": "synthetic-zen"},
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: false,
		},
		{
			name: "full mounted credentials override stale false projection",
			account: service.Account{
				ID: 208, Name: "Full Mount Overrides Stale False", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				OpenCodeGoUsageEligible: boolPtr(false),
				Credentials:             map[string]any{"base_url": "https://opencode.ai/zen/go/v1", "api_key": "synthetic-mount"},
				Extra:                   usageExtra,
				Status:                  service.StatusActive,
			},
			wantEligible: true,
		},
		{
			name: "full non-string account_mode matches Go default",
			account: service.Account{
				ID: 209, Name: "Full Non-String Mode", Platform: service.PlatformOpenCodeGo, Type: service.AccountTypeAPIKey,
				Credentials: map[string]any{"account_mode": 123, "api_key": "synthetic-num"},
				Extra:       usageExtra,
				Status:      service.StatusActive,
			},
			wantEligible: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full := AccountFromServiceShallow(&tc.account)
			lite := AccountListItemFromService(&tc.account)

			raw, err := json.Marshal(lite)
			require.NoError(t, err)
			require.NotContains(t, string(raw), `"credentials"`)
			require.NotContains(t, string(raw), "synthetic-")

			if tc.wantEligible {
				require.NotNil(t, full.OpenCodeGoUsage)
				require.True(t, full.OpenCodeGoUsage.Eligible)
				require.NotNil(t, lite.OpenCodeGoUsage)
				require.True(t, lite.OpenCodeGoUsage.Eligible)
				require.True(t, lite.OpenCodeGoUsage.AutoRefreshEnabled)
				require.NotNil(t, lite.OpenCodeGoUsage.Snapshot)
				require.Equal(t, 12.0, lite.OpenCodeGoUsage.Snapshot.Data.Rolling.Percent)
				require.Nil(t, lite.CNProviderQuotaSnapshot)
				require.Contains(t, string(raw), `"opencode_go_usage"`)
				require.Contains(t, string(raw), `"eligible":true`)
			} else {
				require.Nil(t, full.OpenCodeGoUsage)
				require.Nil(t, lite.OpenCodeGoUsage)
				require.NotContains(t, string(raw), `"opencode_go_usage"`)
			}
		})
	}
}
