package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestWSResponseCreate_UserLevelBlockUsesTrustedUserOnly is the frame-level
// counterpart of the HTTP user-scoped block test. User 42 is blocked for
// service_tier=priority, user 43 passes. The frame carries a forged body
// "user" field naming 42 in both cases, which must not affect the decision.
func TestWSResponseCreate_UserLevelBlockUsesTrustedUserOnly(t *testing.T) {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	blockSettings := &OpenAIFastPolicySettings{
		Rules: []OpenAIFastPolicyRule{{
			ServiceTier: OpenAIFastTierPriority,
			Action:      BetaPolicyActionBlock,
			Scope:       BetaPolicyScopeAll,
			UserIDs:     []int64{42},
		}},
	}
	raw, err := json.Marshal(blockSettings)
	require.NoError(t, err)
	repo := &openAIFastPolicyRepoStub{values: map[string]string{
		SettingKeyOpenAIFastPolicySettings: string(raw),
	}}
	svc := &OpenAIGatewayService{
		cfg:            cfg,
		settingService: NewSettingService(repo, cfg),
	}
	account := &Account{
		ID:          903,
		Name:        "openai-ws-user-block",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
	}
	frame := []byte(`{"type":"response.create","model":"gpt-5.5","stream":false,"service_tier":"priority","user":"42"}`)

	blockedCtx := context.WithValue(context.Background(), ctxkey.UserID, int64(42))
	_, blocked, err := svc.applyOpenAIFastPolicyToWSResponseCreate(blockedCtx, account, "gpt-5.5", frame)
	require.NoError(t, err)
	require.NotNil(t, blocked, "user 42 must be blocked by the user-scoped rule")

	allowedCtx := context.WithValue(context.Background(), ctxkey.UserID, int64(43))
	out, blocked, err := svc.applyOpenAIFastPolicyToWSResponseCreate(allowedCtx, account, "gpt-5.5", frame)
	require.NoError(t, err)
	require.Nil(t, blocked, "user 43 must pass; the body user field must not be trusted")
	require.Equal(t, OpenAIFastTierPriority, gjson.GetBytes(out, "service_tier").String())
}
