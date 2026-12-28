package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// allowOpenAICompatibleMessagesDispatch 判断该分组的 /v1/messages 与
// /v1/messages/count_tokens 是否放行。
//
// 分组保存时 sanitizeGroupMessagesDispatchFields 会把非 openai/国产平台的
// AllowMessagesDispatch 强制置 false，因此这里不能只看该开关：
//   - Grok 与国产三家（kimi/zhipu/deepseek）的 /v1/messages 就是其主要服务
//     形态（Anthropic 协议账号原生直通 Claude Code），无需开关授权；
//   - 其它平台沿用分组开关。
//
// 本分支不登记 composite 平台（无法创建 composite 分组），故不处理目标平台解析。
func allowOpenAICompatibleMessagesDispatch(c *gin.Context, apiKey *service.APIKey) bool {
	if apiKey == nil || apiKey.Group == nil {
		return true
	}
	platform := apiKey.Group.Platform
	if platform == service.PlatformComposite && c != nil && c.Request != nil {
		if target, ok := service.ResolvedTargetPlatformFromContext(c.Request.Context()); ok {
			platform = target
		}
	}
	if platform == service.PlatformGrok || platform == service.PlatformOpenCodeGo || domain.IsCNProviderPlatform(platform) {
		return true
	}
	return apiKey.Group.AllowMessagesDispatch
}
