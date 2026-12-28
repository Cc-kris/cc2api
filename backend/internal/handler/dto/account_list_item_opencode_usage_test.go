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
