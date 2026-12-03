package service

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// TestCodexPATLifecycle 验证 PAT 账号的完整生命周期：创建、凭据规范化、FedRAMP 头处理
func TestCodexPATLifecycle(t *testing.T) {
	ctx := context.Background()

	// 1. 模拟 PAT 验证响应
	transport := &codexPATFakeTransport{
		status: http.StatusOK,
		body:   `{"email":"pat@example.com","chatgpt_user_id":"user-pat","chatgpt_account_id":"acct-pat","chatgpt_plan_type":"pro","chatgpt_account_is_fedramp":true}`,
	}
	validator, err := NewCodexPATValidator(transport)
	if err != nil {
		t.Fatalf("NewCodexPATValidator: %v", err)
	}

	// 2. 验证 PAT token
	whoami, err := validator.Validate(ctx, "at-test-pat-token")
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !whoami.ChatGPTAccountFedRAMP {
		t.Fatalf("expected FedRAMP true in whoami response")
	}

	// 3. 构建账号凭据
	oauthService := &OpenAIOAuthService{}
	creds := oauthService.BuildCodexPATAccountCredentials("at-test-pat-token", whoami)

	// 4. 检查凭据包含 FedRAMP 标记
	if isFedRAMP := creds["chatgpt_account_is_fedramp"]; isFedRAMP != true {
		t.Fatalf("expected chatgpt_account_is_fedramp=true in credentials, got %v", isFedRAMP)
	}
	if authMode := creds[openAIAuthModeCredentialKey]; authMode != OpenAIAuthModePersonalAccessToken {
		t.Fatalf("expected auth_mode=personalAccessToken, got %v", authMode)
	}

	// 5. 创建模拟账号
	account := &Account{
		ID:          1,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: creds,
		CreatedAt:   time.Now(),
	}

	// 6. 检查 PAT 标记识别
	if !account.IsOpenAIPersonalAccessToken() {
		t.Fatalf("expected IsOpenAIPersonalAccessToken to be true")
	}

	// 7. 检查 FedRAMP 凭据读取
	if !account.GetCredentialAsBool("chatgpt_account_is_fedramp") {
		t.Fatalf("expected GetCredentialAsBool to return true for FedRAMP")
	}

	// 8. 测试 FedRAMP 头处理
	h := make(http.Header)
	setOpenAIChatGPTAccountHeaders(h, account)
	if got := h.Get("x-openai-fedramp"); got != "true" {
		t.Fatalf("expected x-openai-fedramp=true in header, got %q", got)
	}

	// 9. 测试非 FedRAMP 账号删除头
	account2 := &Account{
		ID:       2,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":                    "at-test",
			openAIAuthModeCredentialKey:       OpenAIAuthModePersonalAccessToken,
			"chatgpt_account_is_fedramp":      false,
		},
	}
	h2 := make(http.Header)
	h2.Set("x-openai-fedramp", "true")
	setOpenAIChatGPTAccountHeaders(h2, account2)
	if got := h2.Get("x-openai-fedramp"); got != "" {
		t.Fatalf("expected x-openai-fedramp to be deleted for non-FedRAMP account, got %q", got)
	}
}

// TestCodexPATIsNotRefreshed 验证 PAT 账号不会被 token refresher 刷新
func TestCodexPATIsNotRefreshed(t *testing.T) {
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":              "at-test-pat",
			openAIAuthModeCredentialKey: OpenAIAuthModePersonalAccessToken,
		},
	}

	refresher := &OpenAITokenRefresher{}
	if refresher.CanRefresh(account) {
		t.Fatalf("expected CanRefresh to return false for PAT account")
	}
}
