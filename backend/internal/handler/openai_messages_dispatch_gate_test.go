//go:build unit

package handler

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestAllowOpenAICompatibleMessagesDispatch 覆盖 V09-AC108 / V09-AC111：
// 国产三家与 Grok 分组即使 allow_messages_dispatch=false（保存时被 sanitize 置 false）
// 也必须放行 /v1/messages 与 count_tokens；其它平台沿用分组开关。
func TestAllowOpenAICompatibleMessagesDispatch(t *testing.T) {
	for _, platform := range []string{
		service.PlatformKimi,
		service.PlatformZhipu,
		service.PlatformDeepSeek,
		service.PlatformGrok,
	} {
		t.Run("exempt/"+platform, func(t *testing.T) {
			apiKey := &service.APIKey{Group: &service.Group{Platform: platform, AllowMessagesDispatch: false}}
			require.True(t, allowOpenAICompatibleMessagesDispatch(nil, apiKey),
				"%s groups must not be blocked by the dispatch switch", platform)
			// 开关为 true 时同样放行。
			apiKey.Group.AllowMessagesDispatch = true
			require.True(t, allowOpenAICompatibleMessagesDispatch(nil, apiKey))
		})
	}

	t.Run("openai follows the switch", func(t *testing.T) {
		apiKey := &service.APIKey{Group: &service.Group{Platform: service.PlatformOpenAI, AllowMessagesDispatch: false}}
		require.False(t, allowOpenAICompatibleMessagesDispatch(nil, apiKey))
		apiKey.Group.AllowMessagesDispatch = true
		require.True(t, allowOpenAICompatibleMessagesDispatch(nil, apiKey))
	})

	t.Run("nil group or key is allowed (auth already passed)", func(t *testing.T) {
		require.True(t, allowOpenAICompatibleMessagesDispatch(nil, &service.APIKey{}))
		require.True(t, allowOpenAICompatibleMessagesDispatch(nil, nil))
	})
}

// TestDispatchGateNeededBecauseCNGroupsCannotEnableSwitch 记录为什么必须豁免：
// service 层的 sanitize 会把国产分组的 AllowMessagesDispatch 清成 false
// （见 internal/service/admin_service_group_test.go），所以闸门只看开关
// 会让国产分组永久 403。这里直接从持久化形态构造分组，断言闸门仍放行。
func TestDispatchGateNeededBecauseCNGroupsCannotEnableSwitch(t *testing.T) {
	for _, platform := range []string{service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepSeek} {
		// 这就是 store 里的形态：平台国产 + 开关被 sanitize 成 false。
		stored := &service.Group{Platform: platform, AllowMessagesDispatch: false}
		require.True(t, allowOpenAICompatibleMessagesDispatch(nil, &service.APIKey{Group: stored}),
			"%s group must pass the gate even though the switch is false", platform)
	}
}
