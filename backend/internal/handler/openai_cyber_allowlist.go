package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"go.uber.org/zap"
)

// CyberPolicyLogOnly 检查 cyber_policy mark 并记录审计，不阻止请求。
// 允许名单用户只记录不追责，非允许名单用户记录为风控事件。
func CyberPolicyLogOnly(c *gin.Context, settingService *service.SettingService, userID string, tokens int64) {
	mark := service.GetOpsCyberPolicy(c)
	if mark == nil {
		return
	}

	// 允许名单检查：获取 cyber_policy_user_allowlist
	allowlistStr := ""
	if settingService != nil {
		allowlistStr = settingService.GetCyberPolicyUserAllowlist(c.Request.Context())
	}
	isAllowlisted := userID != "" && service.IsCyberPolicyUserAllowlisted(allowlistStr, userID)

	// 记录审计日志
	fields := []zap.Field{
		zap.String("user_id", userID),
		zap.String("code", mark.Code),
		zap.String("message", mark.Message),
		zap.Int("upstream_status", mark.UpstreamStatus),
		zap.Bool("allowlisted", isAllowlisted),
	}
	if isAllowlisted {
		logger.L().Info("cyber_policy detected but user allowlisted", fields...)
	} else {
		logger.L().Warn("cyber_policy detected: risk control trigger", fields...)
	}

	// 标记为已记录，避免 handler 末尾重复日志
	c.Set(cyberPolicyRecordedKey, true)
}

const cyberPolicyRecordedKey = "cyber_policy_recorded"

// IsCyberPolicyRecorded 检查是否已经记录过该请求的 cyber_policy 事件（幂等 guard）。
func IsCyberPolicyRecorded(c *gin.Context) bool {
	if c == nil {
		return false
	}
	val, exists := c.Get(cyberPolicyRecordedKey)
	if !exists {
		return false
	}
	recorded, ok := val.(bool)
	return ok && recorded
}

// MarkCyberPolicyRecorded 标记 cyber_policy 事件已记录。
func MarkCyberPolicyRecorded(c *gin.Context) {
	if c != nil {
		c.Set(cyberPolicyRecordedKey, true)
	}
}
