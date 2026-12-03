package service

import (
	"context"
	"fmt"
)

// resolveCredentialAccount 根据账号是否为影子账号返回真实账号。
// 语义对齐上游：
// - 非影子返回自身
// - 影子取 parent；parent 不存在 / 仍是影子 / 非 OpenAI OAuth 都返回错误
func resolveCredentialAccount(ctx context.Context, repo AccountRepository, account *Account) (*Account, error) {
	if account == nil {
		return nil, ErrAccountNilInput
	}

	// 非影子账号直接返回
	if !account.IsShadow() {
		return account, nil
	}

	// 影子账号必须有有效的 parent
	if account.ParentAccountID == nil || *account.ParentAccountID == 0 {
		return nil, fmt.Errorf("shadow account %d has no valid parent_account_id", account.ID)
	}

	// 查询 parent 账号
	parent, err := repo.GetByID(ctx, *account.ParentAccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve parent account %d for shadow %d: %w", *account.ParentAccountID, account.ID, err)
	}
	if parent == nil {
		return nil, fmt.Errorf("parent account %d not found for shadow %d", *account.ParentAccountID, account.ID)
	}

	// parent 不能也是影子
	if parent.IsShadow() {
		return nil, fmt.Errorf("parent account %d of shadow %d is also a shadow account", parent.ID, account.ID)
	}

	// parent 必须是 OpenAI OAuth 类型
	if parent.Platform != PlatformOpenAI || parent.Type != AccountTypeOAuth {
		return nil, fmt.Errorf("parent account %d of shadow %d is not OpenAI OAuth: platform=%s type=%s", parent.ID, account.ID, parent.Platform, parent.Type)
	}

	return parent, nil
}
