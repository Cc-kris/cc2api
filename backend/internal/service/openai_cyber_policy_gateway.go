package service

import (
	"github.com/gin-gonic/gin"
)

// ShouldFailoverOpenAICyberPolicy 检查是否是 cyber_policy 错误。
// cyber_policy 不应该 failover，直接返回给客户端。
func ShouldFailoverOpenAICyberPolicy(payload []byte) bool {
	hit, _, _ := detectOpenAICyberPolicy(payload)
	return !hit // cyber_policy 不 failover
}

// HandleOpenAICyberPolicyDetection 在网关出口检测 cyber_policy 并标记。
// 返回 true 表示检测到 cyber_policy（需要透传，不计费）。
func HandleOpenAICyberPolicyDetection(c *gin.Context, payload []byte, upstreamStatus int, usage *OpenAIUsage) bool {
	return markOpenAICyberPolicyEvent(c, payload, upstreamStatus, usage)
}

// IsCyberPolicyAllowedForUser 检查用户是否在允许名单中。
// 允许名单用户 cyber_policy 只记录不封禁。
func IsCyberPolicyAllowedForUser(allowlistStr string, userID string) bool {
	return IsCyberPolicyUserAllowlisted(allowlistStr, userID)
}
