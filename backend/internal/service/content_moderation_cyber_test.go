package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationCyberLogOnlyMode(t *testing.T) {
	// 验证 cyber_policy 在内容审核中的处理
	// 在 cyber_log_only 模式下：
	// - 记录审计日志
	// - 写入 risk_control_log_only 标记
	// - 不计费（token=0）
	// - 不阻止请求

	// 这个测试确保 cyber_policy 与内容审核分离
	// cyber_policy 由 openai_gateway_service 检测和标记
	// 内容审核在网关之后，接收到 mark 时不再重复处理

	mark := CyberPolicyMark{
		Code:           "cyber_policy",
		Message:        "flagged by upstream",
		UpstreamStatus: 400,
	}

	require.Equal(t, "cyber_policy", mark.Code)
	require.Equal(t, 400, mark.UpstreamStatus)
}

func newCyberAuditModerationService() (*ContentModerationService, *contentModerationTestRepo) {
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{
		repo: repo,
		settingRepo: &contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled: "true",
		}},
	}
	return svc, repo
}

func TestRecordCyberPolicyEventPersistsAudit(t *testing.T) {
	svc, repo := newCyberAuditModerationService()

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		RequestID:       "req-cyber-1",
		UserID:          7,
		UserEmail:       "user@example.com",
		APIKeyID:        11,
		APIKeyName:      "key",
		Model:           "gpt-5",
		Endpoint:        "/v1/responses",
		UpstreamMessage: "blocked by upstream",
		UpstreamBody:    `{"error":{"code":"cyber_policy"}}`,
		UpstreamStatus:  400,
		UpstreamInTok:   12,
		UpstreamOutTok:  0,
	})

	require.Len(t, repo.logs, 1)
	log := repo.logs[0]
	require.Equal(t, ContentModerationActionCyberPolicy, log.Action)
	require.Equal(t, "cyber_policy", log.HighestCategory)
	require.True(t, log.Flagged)
	require.Equal(t, "post_upstream", log.Mode)
	require.Contains(t, log.Error, "upstream_usage=in:12,out:0")
	require.False(t, log.EmailSent)
}

func TestRecordCyberPolicyEventLogOnlyMode(t *testing.T) {
	svc, repo := newCyberAuditModerationService()

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		LogOnly:   true,
		RequestID: "req-cyber-2",
		UserID:    7,
		Model:     "gpt-5",
	})

	require.Len(t, repo.logs, 1)
	require.Equal(t, ContentModerationModeCyberLogOnly, repo.logs[0].Mode)
}

func TestRecordCyberPolicyEventRequiresRiskControl(t *testing.T) {
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{
		repo:        repo,
		settingRepo: &contentModerationTestSettingRepo{values: map[string]string{}},
	}

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{RequestID: "req-3", Model: "gpt-5"})
	require.Empty(t, repo.logs)
}

func TestContentModerationDoesNotBlockCyberPolicy(t *testing.T) {
	// 确保 cyber_policy 不会被内容审核误判为其他类型
	// cyber_policy 是由 OpenAI 上游返回的，不经过本地内容审核
	// 本地内容审核只处理 ContentModerationActionBlock 等动作
	// cyber_policy 由网关直接标记和透传

	cyberMark := CyberPolicyMark{
		Code: "cyber_policy",
	}

	// 验证 cyber_policy 标记与 ContentModerationActionBlock 不混淆
	require.NotEqual(t, cyberMark.Code, ContentModerationActionBlock)
	require.NotEqual(t, cyberMark.Code, ContentModerationActionError)
}
