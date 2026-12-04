//go:build unit

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// V07-R48 / V07-AC132：调度快照只 read 投影。openai_capabilities 必须进投影，
// 否则显式能力限制在快照里退化为「未配置即放行」，与 DB/导入结果不一致；
// 空容器由能力集归一等价未配置，保留亦不改变默认放行语义。
func TestSchedulerSnapshotKeepsOpenAICapabilityContainers(t *testing.T) {
	ctx := context.Background()
	cache := newSchedulerCacheUnit(t)
	bucket := service.SchedulerBucket{
		GroupID:  96,
		Platform: service.PlatformOpenAI,
		Mode:     service.SchedulerModeSingle,
	}
	token, err := cache.CaptureBucketWriteToken(ctx, bucket)
	require.NoError(t, err)

	accounts := []service.Account{
		{
			ID:          96101,
			Name:        "oauth-empty-map",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"access_token":        "token",
				"refresh_token":       "not-projected",
				"openai_capabilities": map[string]any{},
			},
		},
		{
			ID:          96102,
			Name:        "oauth-empty-list",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"access_token":        "token",
				"openai_capabilities": []any{},
			},
		},
		{
			ID:          96103,
			Name:        "oauth-explicit-false",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"access_token":        "token",
				"openai_capabilities": map[string]any{"chat_completions": false},
			},
		},
		{
			ID:          96104,
			Name:        "apikey-embeddings-only",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":             "sk-test",
				"openai_capabilities": []string{"embeddings"},
			},
		},
	}
	require.NoError(t, cache.SetSnapshot(ctx, bucket, token, accounts))

	snapshot, hit, err := cache.GetSnapshot(ctx, bucket)
	require.NoError(t, err)
	require.True(t, hit)
	require.Len(t, snapshot, len(accounts))

	byID := make(map[int64]*service.Account, len(snapshot))
	for _, account := range snapshot {
		byID[account.ID] = account
	}

	// 空容器：快照保留配置或等价未配置，OAuth 文本/生图能力放行。
	for _, id := range []int64{96101, 96102} {
		account := byID[id]
		require.NotNil(t, account)
		require.True(t, account.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityChatCompletions))
		require.True(t, account.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityResponses))
		require.True(t, account.SupportsOpenAIImageRequest(service.OpenAIImagesCapabilityNative, "gpt-image-2"))
	}

	// 显式全 false：快照内仍按显式禁用处理。
	require.False(t, byID[96103].SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityChatCompletions))
	require.False(t, byID[96103].SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityResponses))

	// 非空列表只声明 embeddings：chat 拒绝、embeddings 放行。
	require.False(t, byID[96104].SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityChatCompletions))
	require.True(t, byID[96104].SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityEmbeddings))

	// 投影仍只保留白名单键，不会顺手把 refresh_token 等敏感凭据写进快照。
	require.NotContains(t, byID[96101].Credentials, "refresh_token")
}

func TestSchedulerMetadataKeepsOpenAICapabilityContainersVerbatim(t *testing.T) {
	empty := service.Account{
		ID:       96201,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":        "token",
			"openai_capabilities": map[string]any{},
		},
	}
	projected := buildSchedulerMetadataAccount(empty)
	require.Contains(t, projected.Credentials, "openai_capabilities")
	require.Equal(t, map[string]any{}, projected.Credentials["openai_capabilities"])

	explicit := service.Account{
		ID:       96202,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":        "token",
			"openai_capabilities": map[string]any{"chat_completions": false},
		},
	}
	projected = buildSchedulerMetadataAccount(explicit)
	require.Equal(t, map[string]any{"chat_completions": false}, projected.Credentials["openai_capabilities"])
	require.False(t, projected.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityChatCompletions))
}
