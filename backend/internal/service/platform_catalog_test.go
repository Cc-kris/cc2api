package service

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

const frontendBuiltinPlatformCatalogPath = "../../../frontend/src/constants/platformCatalog.builtin.json"

// TestFrontendBuiltinPlatformCatalogInSync 保证后端平台清单与前端内置清单
// 逐字节一致。后端清单变化后必须运行 `make generate-platform-catalog`
// 重新生成 frontend/src/constants/platformCatalog.builtin.json。
func TestFrontendBuiltinPlatformCatalogInSync(t *testing.T) {
	expected, err := MarshalPlatformCatalogJSON()
	if err != nil {
		t.Fatalf("MarshalPlatformCatalogJSON: %v", err)
	}
	got, err := os.ReadFile(frontendBuiltinPlatformCatalogPath)
	if err != nil {
		t.Fatalf("read builtin catalog (run `make generate-platform-catalog`): %v", err)
	}
	if !bytes.Equal(got, expected) {
		t.Errorf("frontend builtin platform catalog is out of sync with BuildPlatformCatalog();\nrun `make generate-platform-catalog` to regenerate %s", frontendBuiltinPlatformCatalogPath)
	}
}

// TestGenerateFrontendBuiltinPlatformCatalog 是 `make generate-platform-catalog`
// 的执行入口：设置 GENERATE_PLATFORM_CATALOG=1 时把当前清单写入前端内置清单
// 文件，否则跳过。普通 `go test` 不会改写工作区文件。
func TestGenerateFrontendBuiltinPlatformCatalog(t *testing.T) {
	if os.Getenv("GENERATE_PLATFORM_CATALOG") == "" {
		t.Skip("set GENERATE_PLATFORM_CATALOG=1 to regenerate the frontend builtin catalog")
	}
	data, err := MarshalPlatformCatalogJSON()
	if err != nil {
		t.Fatalf("MarshalPlatformCatalogJSON: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(frontendBuiltinPlatformCatalogPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(frontendBuiltinPlatformCatalogPath, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", frontendBuiltinPlatformCatalogPath, err)
	}
	t.Logf("wrote %s (%d bytes)", frontendBuiltinPlatformCatalogPath, len(data))
}

func TestBuildPlatformCatalogMatchesDomain(t *testing.T) {
	catalog := BuildPlatformCatalog()
	specs := domain.Platforms()
	if len(catalog.Platforms) != len(specs) {
		t.Fatalf("platform count = %d, want %d", len(catalog.Platforms), len(specs))
	}
	for i, spec := range specs {
		if catalog.Platforms[i].PlatformSpec != spec {
			t.Errorf("platforms[%d] = %+v, want %+v", i, catalog.Platforms[i].PlatformSpec, spec)
		}
	}
	wantIDs := domain.ConcretePlatformIDs()
	if len(catalog.CompositePrecedence) != len(wantIDs) {
		t.Fatalf("composite_precedence len = %d, want %d", len(catalog.CompositePrecedence), len(wantIDs))
	}
	for i, id := range wantIDs {
		if catalog.CompositePrecedence[i] != id {
			t.Errorf("composite_precedence[%d] = %q, want %q", i, catalog.CompositePrecedence[i], id)
		}
	}
}

func TestBuildPlatformCatalogMirrorsPlatformListAndProfiles(t *testing.T) {
	catalog := BuildPlatformCatalog()
	require.Equal(t, domain.ConcretePlatformIDs(), catalog.CompositePrecedence)
	require.Len(t, catalog.Platforms, len(domain.ConcretePlatformIDs()))

	for i, entry := range catalog.Platforms {
		require.Equal(t, domain.ConcretePlatformIDs()[i], entry.ID)
		profile := LookupProviderProfile(entry.ID)
		if profile == nil {
			require.Nil(t, entry.MultiProtocol, entry.ID)
			continue
		}
		require.NotNil(t, entry.MultiProtocol, entry.ID)
		require.Equal(t, profile.DefaultMode, entry.MultiProtocol.DefaultMode, entry.ID)
		require.Equal(t, profile.DefaultMode, entry.MultiProtocol.Modes[0].Mode, entry.ID)
		require.Equal(t, profile.ResponsesPath, entry.MultiProtocol.ResponsesPath, entry.ID)
		require.Equal(t, profile.ModelCatalog, entry.MultiProtocol.ModelCatalog, entry.ID)
		require.Len(t, entry.MultiProtocol.Modes, len(profile.Modes), entry.ID)
		for _, mode := range entry.MultiProtocol.Modes {
			endpoints := profile.Modes[mode.Mode]
			require.Equal(t, endpoints.BaseURLs, mode.BaseURLs, "%s/%s", entry.ID, mode.Mode)
			require.Equal(t, len(endpoints.ProtocolRules), len(mode.ProtocolRules), "%s/%s", entry.ID, mode.Mode)
			for j, rule := range endpoints.ProtocolRules {
				require.Equal(t, rule, mode.ProtocolRules[j])
			}
		}
	}
}

func TestBuildPlatformCatalogJSONShape(t *testing.T) {
	raw, err := json.Marshal(BuildPlatformCatalog())
	require.NoError(t, err)

	type modeJSON struct {
		Mode          string            `json:"mode"`
		BaseURLs      map[string]string `json:"base_urls"`
		ProtocolRules []ProtocolRule    `json:"protocol_rules"`
	}
	type platformJSON struct {
		ID            string `json:"id"`
		DisplayName   string `json:"display_name"`
		Gateway       string `json:"gateway"`
		CNProvider    *bool  `json:"cn_provider"`
		MultiProtocol *struct {
			DefaultMode   string     `json:"default_mode"`
			Routing       string     `json:"routing"`
			ResponsesPath string     `json:"responses_path"`
			ModelCatalog  bool       `json:"model_catalog"`
			Modes         []modeJSON `json:"modes"`
		} `json:"multi_protocol"`
	}
	var decoded struct {
		Platforms           []platformJSON `json:"platforms"`
		CompositePrecedence []string       `json:"composite_precedence"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, domain.ConcretePlatformIDs(), decoded.CompositePrecedence)
	byID := map[string]platformJSON{}
	for _, p := range decoded.Platforms {
		byID[p.ID] = p
	}

	anthropic := byID[PlatformAnthropic]
	require.Equal(t, "Anthropic", anthropic.DisplayName)
	require.Equal(t, "anthropic", anthropic.Gateway)
	require.NotNil(t, anthropic.CNProvider)
	require.False(t, *anthropic.CNProvider)
	require.Nil(t, anthropic.MultiProtocol)
	require.NotContains(t, string(raw), `"multi_protocol":null`)

	// Seedace / Ollama 保持非多协议且不带 multi_protocol 字段。
	require.Nil(t, byID[PlatformSeedace].MultiProtocol)
	require.Nil(t, byID[PlatformOllama].MultiProtocol)

	kimi := byID[PlatformKimi].MultiProtocol
	require.NotNil(t, kimi)
	require.Equal(t, AccountModePayG, kimi.DefaultMode)
	require.Equal(t, string(ProviderRoutingByInbound), kimi.Routing)
	require.Len(t, kimi.Modes, 2)
	require.Equal(t, AccountModePayG, kimi.Modes[0].Mode)
	require.Equal(t, DefaultKimiPayGBaseURL, kimi.Modes[0].BaseURLs[APIProtocolChatCompletions])
	require.Equal(t, DefaultKimiPayGAnthropicBaseURL, kimi.Modes[0].BaseURLs[APIProtocolAnthropic])
	require.Equal(t, AccountModeCoding, kimi.Modes[1].Mode)
	require.Equal(t, DefaultKimiCodingBaseURL, kimi.Modes[1].BaseURLs[APIProtocolChatCompletions])
	require.Equal(t, DefaultKimiCodingAnthropicBaseURL, kimi.Modes[1].BaseURLs[APIProtocolAnthropic])

	zhipu := byID[PlatformZhipu].MultiProtocol
	require.NotNil(t, zhipu)
	require.Equal(t, DefaultZhipuPayGBaseURL, zhipu.Modes[0].BaseURLs[APIProtocolChatCompletions])
	require.Equal(t, DefaultZhipuCodingBaseURL, zhipu.Modes[1].BaseURLs[APIProtocolChatCompletions])
	require.NotContains(t, zhipu.Modes[0].BaseURLs, APIProtocolResponses)
	require.NotContains(t, zhipu.Modes[1].BaseURLs, APIProtocolResponses)

	deepseek := byID[PlatformDeepSeek].MultiProtocol
	require.NotNil(t, deepseek)
	require.Equal(t, string(ProviderRoutingByInbound), deepseek.Routing)
	require.Equal(t, "/responses", deepseek.ResponsesPath)
	require.Equal(t, DefaultDeepSeekBaseURL, deepseek.Modes[0].BaseURLs[APIProtocolChatCompletions])
	require.Equal(t, DefaultDeepSeekAnthropicBaseURL, deepseek.Modes[0].BaseURLs[APIProtocolAnthropic])

	minimax := byID[PlatformMiniMax].MultiProtocol
	require.NotNil(t, minimax)
	require.Equal(t, AccountModePayG, minimax.DefaultMode)
	require.Equal(t, string(ProviderRoutingByInbound), minimax.Routing)
	require.Empty(t, minimax.ResponsesPath)
	require.Len(t, minimax.Modes, 2)
	require.Equal(t, AccountModePayG, minimax.Modes[0].Mode)
	require.Equal(t, DefaultMiniMaxBaseURL, minimax.Modes[0].BaseURLs[APIProtocolChatCompletions])
	require.Equal(t, DefaultMiniMaxBaseURL, minimax.Modes[0].BaseURLs[APIProtocolResponses])
	require.Equal(t, DefaultMiniMaxAnthropicBaseURL, minimax.Modes[0].BaseURLs[APIProtocolAnthropic])
	require.Equal(t, AccountModeCoding, minimax.Modes[1].Mode)
	require.Equal(t, DefaultMiniMaxBaseURL, minimax.Modes[1].BaseURLs[APIProtocolChatCompletions])
	require.Equal(t, DefaultMiniMaxBaseURL, minimax.Modes[1].BaseURLs[APIProtocolResponses])
	require.Equal(t, DefaultMiniMaxAnthropicBaseURL, minimax.Modes[1].BaseURLs[APIProtocolAnthropic])
}

// 下发的是副本：调用方修改结果不影响内置 profile。
func TestBuildPlatformCatalogReturnsCopies(t *testing.T) {
	catalog := BuildPlatformCatalog()
	for _, entry := range catalog.Platforms {
		if entry.MultiProtocol == nil {
			continue
		}
		for _, mode := range entry.MultiProtocol.Modes {
			for protocol := range mode.BaseURLs {
				mode.BaseURLs[protocol] = "mutated"
			}
			for i := range mode.ProtocolRules {
				mode.ProtocolRules[i].Protocol = "mutated"
			}
		}
	}
	require.Equal(t, DefaultKimiPayGBaseURL, LookupProviderProfile(PlatformKimi).DefaultBaseURL(AccountModePayG, APIProtocolChatCompletions))
	require.Equal(t, DefaultZhipuCodingBaseURL, LookupProviderProfile(PlatformZhipu).DefaultBaseURL(AccountModeCoding, APIProtocolChatCompletions))
	require.Equal(t, DefaultDeepSeekBaseURL, LookupProviderProfile(PlatformDeepSeek).DefaultBaseURL(AccountModePayG, APIProtocolChatCompletions))
	require.Equal(t, DefaultMiniMaxBaseURL, LookupProviderProfile(PlatformMiniMax).DefaultBaseURL(AccountModePayG, APIProtocolChatCompletions))
}
