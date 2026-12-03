package service

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestShouldFailoverOpenAICyberPolicy_CyberPolicyDetected(t *testing.T) {
	// cyber_policy 不应该 failover
	payload := []byte(`{"error":{"code":"cyber_policy","message":"flagged"}}`)
	should := ShouldFailoverOpenAICyberPolicy(payload)
	require.False(t, should, "cyber_policy should not failover")
}

func TestShouldFailoverOpenAICyberPolicy_OtherErrorDetected(t *testing.T) {
	// 其他错误可以 failover
	payload := []byte(`{"error":{"code":"rate_limit_exceeded"}}`)
	should := ShouldFailoverOpenAICyberPolicy(payload)
	require.True(t, should, "other errors should failover")
}

func TestShouldFailoverOpenAICyberPolicy_ContentPolicyNotCyber(t *testing.T) {
	// content_policy 不是 cyber_policy
	payload := []byte(`{"error":{"code":"content_policy"}}`)
	should := ShouldFailoverOpenAICyberPolicy(payload)
	require.True(t, should, "content_policy is not cyber_policy")
}

func TestHandleOpenAICyberPolicyDetection_DetectAndMark(t *testing.T) {
	// 在 gin context 中标记 cyber_policy
	payload := []byte(`{"error":{"code":"cyber_policy","message":"flagged for ops"}}`)

	// 创建 gin context
	c, rec := newTestGinContext()
	defer func() { _ = rec }()

	result := HandleOpenAICyberPolicyDetection(c, payload, 400, nil)
	require.True(t, result, "should detect cyber_policy")

	// 验证标记已设置
	mark := GetOpsCyberPolicy(c)
	require.NotNil(t, mark)
	require.Equal(t, "cyber_policy", mark.Code)
	require.Equal(t, "flagged for ops", mark.Message)
	require.Equal(t, 400, mark.UpstreamStatus)
}

func TestHandleOpenAICyberPolicyDetection_WithUsage(t *testing.T) {
	payload := []byte(`{"error":{"code":"cyber_policy"}}`)
	c, rec := newTestGinContext()
	defer func() { _ = rec }()

	usage := &OpenAIUsage{
		InputTokens:  150,
		OutputTokens: 0,
	}
	result := HandleOpenAICyberPolicyDetection(c, payload, 400, usage)
	require.True(t, result)

	mark := GetOpsCyberPolicy(c)
	require.NotNil(t, mark)
	require.Equal(t, 150, mark.UpstreamInTok)
	require.Equal(t, 0, mark.UpstreamOutTok)
}

func TestIsCyberPolicyAllowedForUser_InAllowlist(t *testing.T) {
	allowlist := "user1,user2,admin"
	require.True(t, IsCyberPolicyAllowedForUser(allowlist, "user1"))
	require.True(t, IsCyberPolicyAllowedForUser(allowlist, "admin"))
}

func TestIsCyberPolicyAllowedForUser_NotInAllowlist(t *testing.T) {
	allowlist := "user1,user2"
	require.False(t, IsCyberPolicyAllowedForUser(allowlist, "user3"))
}

func TestIsCyberPolicyAllowedForUser_EmptyAllowlist(t *testing.T) {
	require.False(t, IsCyberPolicyAllowedForUser("", "user1"))
}

// newTestGinContext 创建测试 gin context
func newTestGinContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	return c, rec
}
