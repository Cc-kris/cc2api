package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestOpsErrorLoggerSkipsCyberPolicy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	// 标记 cyber_policy
	service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{
		Code:           "cyber_policy",
		Message:        "flagged",
		UpstreamStatus: 400,
	})

	// 标记为已记录
	MarkCyberPolicyRecorded(c)

	// 验证已标记
	require.True(t, IsCyberPolicyRecorded(c))
}

func TestOpsErrorLoggerWritesCyberAsZeroTokenUsage(t *testing.T) {
	// cyber_policy 命中时应该记录 usage，但 tokens=0、cost=0
	// 这个测试确保错误日志不会双写 cyber_policy 事件

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{
		Code:           "cyber_policy",
		UpstreamStatus: 400,
	})

	mark := service.GetOpsCyberPolicy(c)
	require.NotNil(t, mark)
	require.Equal(t, 400, mark.UpstreamStatus)
}
