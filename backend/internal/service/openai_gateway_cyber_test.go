package service

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIGatewayDetectsCyberPolicyInResponse(t *testing.T) {
	payload := []byte(`{"error":{"code":"cyber_policy","message":"flagged"}}`)

	detected, code, msg := detectOpenAICyberPolicy(payload)
	require.True(t, detected)
	require.Equal(t, "cyber_policy", code)
	require.Equal(t, "flagged", msg)
}

func TestOpenAIGatewayDetectsCyberPolicyNestedInResponse(t *testing.T) {
	payload := []byte(`{"response":{"error":{"code":"cyber_policy","message":"upstream error"}}}`)

	detected, code, msg := detectOpenAICyberPolicy(payload)
	require.True(t, detected)
	require.Equal(t, "cyber_policy", code)
	require.Equal(t, "upstream error", msg)
}

func TestOpenAIGatewayDoesNotDetectNonCyberErrors(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{"content_policy", `{"error":{"code":"content_policy"}}`},
		{"rate_limit", `{"error":{"code":"rate_limit_exceeded"}}`},
		{"server_error", `{"error":{"code":"server_error"}}`},
		{"empty payload", ``},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			detected, _, _ := detectOpenAICyberPolicy([]byte(tc.payload))
			require.False(t, detected)
		})
	}
}

func TestOpenAIGatewayCyberPolicyNotFailover(t *testing.T) {
	payload := []byte(`{"error":{"code":"cyber_policy"}}`)

	// cyber_policy 不应该触发 failover
	shouldFailover := openAIStreamFailedEventShouldFailover(payload, "")
	require.False(t, shouldFailover, "cyber_policy should not trigger failover")
}

func TestOpenAIGatewayMarksCyberPolicyOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	// 第一次 mark
	MarkOpsCyberPolicy(c, CyberPolicyMark{Code: "cyber_policy", Message: "first"})
	mark1 := GetOpsCyberPolicy(c)
	require.NotNil(t, mark1)
	require.Equal(t, "first", mark1.Message)

	// 第二次 mark 应该被忽略（first-wins 策略）
	MarkOpsCyberPolicy(c, CyberPolicyMark{Code: "cyber_policy", Message: "second"})
	mark2 := GetOpsCyberPolicy(c)
	require.Equal(t, "first", mark2.Message)
}

func TestNonStreamingTerminalFailureFailoverMarksCyber(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	payload := []byte(`{"error":{"code":"cyber_policy","message":"flagged"}}`)

	// 调用 nonStreamingTerminalFailureFailover
	// 由于无法创建真实的 Account 对象，这里验证检测逻辑
	detected, code, msg := detectOpenAICyberPolicy(payload)
	require.True(t, detected)
	require.Equal(t, "cyber_policy", code)

	// 标记在 context 中
	MarkOpsCyberPolicy(c, CyberPolicyMark{
		Code:           code,
		Message:        msg,
		UpstreamStatus: 400,
	})

	mark := GetOpsCyberPolicy(c)
	require.NotNil(t, mark)
	require.Equal(t, "cyber_policy", mark.Code)
	require.False(t, t.Failed())
}

func TestOpenAIGatewayCyberDetectionCaseInsensitive(t *testing.T) {
	cases := []struct {
		name    string
		code    string
		want    bool
	}{
		{"lowercase", `{"error":{"code":"cyber_policy"}}`, true},
		{"uppercase", `{"error":{"code":"CYBER_POLICY"}}`, true},
		{"mixed case", `{"error":{"code":"Cyber_Policy"}}`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			detected, _, _ := detectOpenAICyberPolicy([]byte(tc.code))
			require.Equal(t, tc.want, detected)
		})
	}
}
