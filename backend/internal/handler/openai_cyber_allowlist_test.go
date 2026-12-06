package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestCyberPolicyLogOnly_AllowlistedUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	// 标记 cyber_policy
	service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{
		Code:           "cyber_policy",
		Message:        "flagged",
		UpstreamStatus: 400,
	})

	// 调用 CyberPolicyLogOnly，模拟允许名单用户
	CyberPolicyLogOnly(c, nil, "123", 0)

	// 验证已标记为已记录
	require.True(t, IsCyberPolicyRecorded(c))
}

func TestCyberPolicyLogOnly_NoMark(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	// 不标记 cyber_policy，直接调用
	CyberPolicyLogOnly(c, nil, "user123", 0)

	// 验证未标记为已记录
	require.False(t, IsCyberPolicyRecorded(c))
}

func TestIsCyberPolicyRecorded_Guard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	// 初始状态：未记录
	require.False(t, IsCyberPolicyRecorded(c))

	// 标记为已记录
	MarkCyberPolicyRecorded(c)
	require.True(t, IsCyberPolicyRecorded(c))

	// 再次调用 MarkCyberPolicyRecorded，状态不变
	MarkCyberPolicyRecorded(c)
	require.True(t, IsCyberPolicyRecorded(c))
}

func TestIsCyberPolicyRecorded_NilContext(t *testing.T) {
	// 对 nil context 调用应该返回 false，不 panic
	require.False(t, IsCyberPolicyRecorded(nil))
	MarkCyberPolicyRecorded(nil) // 应该不 panic
}
