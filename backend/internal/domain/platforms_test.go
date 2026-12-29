package domain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 重构前各处手写的平台列表，作为平台清单派生结果的等价基准。
var (
	// legacyDisplayOrder 是改造前平台清单登记的展示顺序（tech-design 3.1），
	// 覆盖改造前散落在 domain / service / handler / routes 的各手写列表；
	// 新增的 Command Code 与 Cline 按展示顺序补入。
	legacyDisplayOrder = []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok,
		PlatformSeedace, PlatformOllama, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
		PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo,
	}
	// legacyQuotaPlatforms 对应 service/domain_constants.go 改造前的 AllowedQuotaPlatforms。
	legacyQuotaPlatforms = []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok,
		PlatformSeedace, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
		PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo,
	}
	// legacyGroupPlatforms 对应 handler/admin/group_handler.go 改造前的 oneof 列表。
	legacyGroupPlatforms = []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok,
		PlatformSeedace, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
		PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo,
	}
	// legacyOpenAIGateway 对应 server/routes/gateway.go 改造前的 isOpenAICompatiblePlatform。
	legacyOpenAIGateway = []string{
		PlatformOpenAI, PlatformGrok,
		PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
		PlatformCommandCode, PlatformCline, PlatformOpenCodeGo,
	}
)

func TestPlatformListMatchesLegacyLists(t *testing.T) {
	require.Equal(t, legacyDisplayOrder, ConcretePlatformIDs())
	require.Equal(t, legacyQuotaPlatforms, QuotaPlatformIDs())
	require.Equal(t, legacyGroupPlatforms, PlatformIDsWhere(func(spec PlatformSpec) bool {
		return IsGroupPlatform(spec.ID)
	}))
	for _, platform := range legacyOpenAIGateway {
		require.True(t, UsesOpenAIGateway(platform), platform)
	}
	require.Equal(t, legacyOpenAIGateway, PlatformIDsWhere(func(spec PlatformSpec) bool {
		return spec.Gateway == PlatformGatewayOpenAI
	}))
	// seedace/ollama 没有聊天网关，anthropic/gemini/antigravity/typesafe 走各自网关。
	for _, platform := range []string{PlatformSeedace, PlatformOllama, PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformTypeSafe} {
		require.False(t, UsesOpenAIGateway(platform), platform)
	}
}

func TestPlatformCatalogSeedaceAndOllama(t *testing.T) {
	require.Len(t, ConcretePlatformIDs(), 15)
	require.Contains(t, ConcretePlatformIDs(), PlatformSeedace)
	require.Contains(t, ConcretePlatformIDs(), PlatformOllama)
	require.Contains(t, ConcretePlatformIDs(), PlatformMiniMax)
	require.Contains(t, ConcretePlatformIDs(), PlatformCommandCode)
	require.Contains(t, ConcretePlatformIDs(), PlatformCline)
	require.Contains(t, ConcretePlatformIDs(), PlatformTypeSafe)

	require.Contains(t, ConcretePlatformIDs(), PlatformOpenCodeGo)
	require.Len(t, QuotaPlatformIDs(), 14)

	require.True(t, IsGroupPlatform(PlatformSeedace))
	require.False(t, IsGroupPlatform(PlatformOllama))
	require.False(t, IsGroupPlatform(PlatformComposite))

	require.False(t, UsesOpenAIGateway(PlatformSeedace))
	require.False(t, UsesOpenAIGateway(PlatformOllama))

	// IsConcretePlatform 保持「已登记」语义：ollama 是具体平台，composite 不是。
	require.True(t, IsConcretePlatform(PlatformSeedace))
	require.True(t, IsConcretePlatform(PlatformOllama))
	require.False(t, IsConcretePlatform(PlatformComposite))

	// seedace 可设额度但无聊天网关；ollama 既不分组也不设额度。
	require.True(t, IsQuotaPlatform(PlatformSeedace))
	require.False(t, IsQuotaPlatform(PlatformOllama))

	seedace, ok := LookupPlatform(PlatformSeedace)
	require.True(t, ok)
	require.Equal(t, PlatformGatewayNone, seedace.Gateway)
	require.Equal(t, "seedace", seedace.ID)

	ollama, ok := LookupPlatform(PlatformOllama)
	require.True(t, ok)
	require.Equal(t, PlatformGatewayNone, ollama.Gateway)
	require.False(t, ollama.GroupPlatform)
	require.False(t, ollama.QuotaPlatform)

	minimax, ok := LookupPlatform(PlatformMiniMax)
	require.True(t, ok)
	require.Equal(t, PlatformSpec{
		ID:              PlatformMiniMax,
		DisplayName:     "MiniMax",
		Gateway:         PlatformGatewayOpenAI,
		CNProvider:      true,
		LiteLLMProvider: "minimax",
		GroupPlatform:   true,
		QuotaPlatform:   true,
	}, minimax)
	require.True(t, IsCNProviderPlatform(PlatformMiniMax))
}

func TestPlatformsReturnsCopy(t *testing.T) {
	platforms := Platforms()
	platforms[0].ID = "mutated"
	require.Equal(t, PlatformAnthropic, Platforms()[0].ID)
}
