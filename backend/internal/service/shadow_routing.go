package service

import (
	"context"
	"log/slog"
)

// SelectAccountByShadowRoutingPolicy 根据影子账号调度策略选择账号
// 影子账号直接返回自身（已验证）；普通账号直接返回；nil 返回 nil
func SelectAccountByShadowRoutingPolicy(account *Account) *Account {
	if account == nil {
		return nil
	}
	// 影子账号直接使用自身进行调度
	if account.IsShadow() {
		return account
	}
	// 普通账号直接返回
	return account
}

// GetShadowAccountsForParent 获取母账号的所有影子账号
// 仅用于统计或查询场景，调度路由不应使用此函数
func GetShadowAccountsForParent(ctx context.Context, parentAccount *Account, accountRepo AccountRepository) ([]*Account, error) {
	if parentAccount == nil {
		return nil, nil
	}

	// 普通账号没有影子
	if parentAccount.IsShadow() {
		slog.Warn("get_shadow_accounts_for_shadow", "shadow_id", parentAccount.ID)
		return nil, nil
	}

	shadows, err := accountRepo.ListShadowsByParent(ctx, parentAccount.ID)
	if err != nil {
		slog.Error("get_shadow_accounts_failed", "parent_id", parentAccount.ID, "error", err)
		return nil, err
	}

	return shadows, nil
}

// QuotaDimensionKey 生成配额维度键用于限流/用量跟踪
// 母账号返回 "account:{id}"，影子账号返回 "shadow:{shadow_id}:{parent_id}"
func QuotaDimensionKey(account *Account) string {
	if account == nil {
		return ""
	}

	if !account.IsShadow() {
		return "account:" + stringifyInt64(account.ID)
	}

	// 影子账号：格式 "shadow:{shadow_id}:{parent_id}"
	if account.ParentAccountID != nil {
		return "shadow:" + stringifyInt64(account.ID) + ":" + stringifyInt64(*account.ParentAccountID)
	}

	// 防守：影子账号必须有 parent_account_id
	slog.Warn("shadow_account_missing_parent_id", "shadow_id", account.ID)
	return "account:" + stringifyInt64(account.ID)
}

// IsShadowRateLimitIsolated 检查是否需要影子账号的隔离限流处理
// 母账号 429 不写入影子账号的 RateLimitResetAt
// 影子账号 429 只写自身，不影响母账号
func IsShadowRateLimitIsolated(account *Account) bool {
	if account == nil {
		return false
	}
	return account.IsShadow()
}

// MapModelToShadowRateLimitDimension 将模型映射到影子账号的限流维度
// 用于Spark影子账号按模型写 model_rate_limits 时的关键
// 返回模型名称（用于在 Extra.model_rate_limits 中存储）
func MapModelToShadowRateLimitDimension(account *Account, model string) string {
	if account == nil || model == "" {
		return model
	}

	// 影子账号按模型维度隔离限流
	if account.IsShadow() {
		return model
	}

	return model
}

// stringifyInt64 将 int64 转换为字符串（不依赖 strconv）
func stringifyInt64(n int64) string {
	if n == 0 {
		return "0"
	}
	if n < 0 {
		return "-" + stringifyInt64(-n)
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
