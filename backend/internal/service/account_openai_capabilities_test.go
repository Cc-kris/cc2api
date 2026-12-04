package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// V07-R48 / V07-AC132：空 openai_capabilities 容器（{} / []）与未配置等价，
// 不排除调度；非空全 false 与非法类型仍按显式限制处理。
func TestAccountOpenAIEndpointCapabilityEmptyContainers(t *testing.T) {
	cases := []struct {
		name        string
		credentials map[string]any
	}{
		{name: "未配置（credentials 缺键）", credentials: nil},
		{name: "未配置（值为 nil）", credentials: map[string]any{"openai_capabilities": nil}},
		{name: "空 map[string]any", credentials: map[string]any{"openai_capabilities": map[string]any{}}},
		{name: "空 map[string]bool", credentials: map[string]any{"openai_capabilities": map[string]bool{}}},
		{name: "空 []any", credentials: map[string]any{"openai_capabilities": []any{}}},
		{name: "空 []string", credentials: map[string]any{"openai_capabilities": []string{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Credentials: tc.credentials,
			}
			require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions))
			require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses))
			require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch))

			// 空容器不改变生图能力判定（OAuth 可承接 native/basic）。
			require.True(t, account.SupportsOpenAIImageCapability(OpenAIImagesCapabilityNative))
			require.True(t, account.SupportsOpenAIImageRequest(OpenAIImagesCapabilityNative, "gpt-image-2"))
		})
	}
}

func TestAccountOpenAIEndpointCapabilityExplicitRestrictionsStillEnforced(t *testing.T) {
	cases := []struct {
		name                 string
		capabilities         any
		wantChat             bool
		wantEmbeddings       bool
		wantAlphaSearch      bool
		wantResponsesViaChat bool
	}{
		{
			name:                 "非空全 false 的 map 视为显式禁用",
			capabilities:         map[string]any{"chat_completions": false},
			wantChat:             false,
			wantEmbeddings:       false,
			wantAlphaSearch:      false,
			wantResponsesViaChat: false,
		},
		{
			name:                 "非空 []string 只声明 embeddings",
			capabilities:         []string{"embeddings"},
			wantChat:             false,
			wantEmbeddings:       true,
			wantAlphaSearch:      false,
			wantResponsesViaChat: false,
		},
		{
			name:                 "非空 []any 显式声明 chat 时放行 alpha search",
			capabilities:         []any{"chat_completions"},
			wantChat:             true,
			wantEmbeddings:       false,
			wantAlphaSearch:      true,
			wantResponsesViaChat: true,
		},
		{
			name:                 "非法类型（字符串）视为已配置但无能力",
			capabilities:         "chat_completions",
			wantChat:             false,
			wantEmbeddings:       false,
			wantAlphaSearch:      false,
			wantResponsesViaChat: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// API Key 账号才能承接 embeddings 能力，用它验证显式能力集的解析语义。
			account := &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"openai_capabilities": tc.capabilities,
				},
			}
			require.Equal(t, tc.wantChat, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions))
			require.Equal(t, tc.wantEmbeddings, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityEmbeddings))
			require.Equal(t, tc.wantAlphaSearch, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch))
			require.Equal(t, tc.wantResponsesViaChat, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses))
		})
	}
}

func newOpenAICapabilityTestOAuthAccount(id int64) Account {
	return Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "token"},
	}
}

func TestSchedulerAdmitsOAuthEmptyCapabilityContainersForTextAndImages(t *testing.T) {
	cases := []struct {
		name         string
		capabilities any
	}{
		{name: "未配置", capabilities: nil},
		{name: "空 map", capabilities: map[string]any{}},
		{name: "空 []any", capabilities: []any{}},
		{name: "空 []string", capabilities: []string{}},
	}
	for _, mode := range openAIImageSizeSchedulerModes {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				groupID := int64(96001)
				account := newOpenAICapabilityTestOAuthAccount(91001)
				account.AccountGroups = []AccountGroup{{AccountID: account.ID, GroupID: groupID}}
				if tc.capabilities != nil {
					account.Credentials["openai_capabilities"] = tc.capabilities
				}
				svc := newOpenAIImageSizeSchedulerTestService(mode, []Account{account}, nil, schedulerTestConcurrencyCache{})
				svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{account}}

				selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "", "", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				require.NotNil(t, selection.Account)
				require.Equal(t, int64(91001), selection.Account.ID)
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}

				imageSelection, _, err := svc.SelectAccountWithSchedulerForImages(context.Background(), &groupID, "", "gpt-image-2", nil, OpenAIImagesCapabilityNative)
				require.NoError(t, err)
				require.NotNil(t, imageSelection)
				require.NotNil(t, imageSelection.Account)
				require.Equal(t, int64(91001), imageSelection.Account.ID)
				if imageSelection.ReleaseFunc != nil {
					imageSelection.ReleaseFunc()
				}
			})
		}
	}
}

func TestSchedulerAdmissionPredicateRejectsExplicitCapabilityRestrictions(t *testing.T) {
	oauth := func(capabilities any) *Account {
		account := newOpenAICapabilityTestOAuthAccount(92001)
		account.Credentials["openai_capabilities"] = capabilities
		return &account
	}

	// 空容器：视为未配置，调度准入放行。
	require.True(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), oauth(map[string]any{}), PlatformOpenAI, "", false, OpenAIEndpointCapabilityChatCompletions))
	require.True(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), oauth([]any{}), PlatformOpenAI, "", false, OpenAIEndpointCapabilityChatCompletions))

	// 显式限制：非空全 false / 非法类型仍拒绝文本准入。
	require.False(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), oauth(map[string]any{"chat_completions": false}), PlatformOpenAI, "", false, OpenAIEndpointCapabilityChatCompletions))
	require.False(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), oauth("chat_completions"), PlatformOpenAI, "", false, OpenAIEndpointCapabilityChatCompletions))

	// 非空列表只声明 embeddings 时，chat 拒绝、embeddings 放行（embeddings 仅 API Key 可承接）。
	embeddingsOnly := oauth([]string{"embeddings"})
	require.False(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), embeddingsOnly, PlatformOpenAI, "", false, OpenAIEndpointCapabilityChatCompletions))
	embeddingsAPIKey := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Status:   StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "openai_capabilities": []string{"embeddings"}},
	}
	require.True(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), embeddingsAPIKey, PlatformOpenAI, "", false, OpenAIEndpointCapabilityEmbeddings))
}

func TestAlphaSearchSchedulingHonorsOpenAICapabilityContainers(t *testing.T) {
	groupID := int64(96002)
	svc := &OpenAIGatewayService{}
	ctx := context.WithValue(context.Background(), alphaSearchGroupContextKey{}, groupID)

	withCapabilities := func(capabilities any) *Account {
		account := newOpenAICapabilityTestOAuthAccount(93001)
		account.AccountGroups = []AccountGroup{{AccountID: account.ID, GroupID: groupID}}
		account.Credentials["openai_capabilities"] = capabilities
		return &account
	}

	// 空容器等同未配置，alpha search 可选。
	require.True(t, svc.alphaSearchSelectionAllows(ctx, withCapabilities(map[string]any{})))
	require.True(t, svc.alphaSearchSelectionAllows(ctx, withCapabilities([]any{})))

	// 显式限制仍生效。
	require.False(t, svc.alphaSearchSelectionAllows(ctx, withCapabilities(map[string]any{"chat_completions": false})))
	require.False(t, svc.alphaSearchSelectionAllows(ctx, withCapabilities([]string{"embeddings"})))
	require.False(t, svc.alphaSearchSelectionAllows(ctx, withCapabilities("chat_completions")))
	require.True(t, svc.alphaSearchSelectionAllows(ctx, withCapabilities([]string{"chat_completions"})))
}
