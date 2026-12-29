package adminaccess

import (
	"slices"
	"strings"
)

type Permission struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Category string `json:"category"`
	Scope    string `json:"scope"`
}

type permissionDefinition struct {
	Permission
	Routes []string
}

// 接口按方法和 Gin 完整路径精确登记；新增接口不会继承同目录权限。
// 全站权限与账户规则独立，选中分组绝不会隐式授予全站操作。
var definitions = []permissionDefinition{
	{Permission{"accounts.identity.read", "读取账户邮箱、套餐及创建时间（不含令牌）", "账户", "account"}, []string{"GET /accounts/:id"}},
	{Permission{"accounts.usage.read", "读取及主动刷新授权账户额度与快照", "账户", "account"}, []string{"GET /accounts/:id/usage", "POST /accounts/usage/batch", "GET /accounts/:id/claude/reset-credits", "GET /accounts/:id/opencode-go-usage"}},
	{Permission{"accounts.stats.read", "读取账户用量与费用统计", "账户", "account"}, []string{"GET /accounts/:id/today-stats", "POST /accounts/today-stats/batch", "GET /accounts/:id/stats"}},
	{Permission{"openai.quota.read", "查询 OpenAI 上游额度与重置次数", "OpenAI", "account"}, []string{"GET /openai/accounts/:id/quota", "POST /openai/accounts/:id/quota/refresh"}},
	{Permission{"openai.quota.reset", "消耗 OpenAI 重置次数恢复额度", "OpenAI", "account"}, []string{"POST /openai/accounts/:id/reset-quota"}},
	{Permission{"openai.referrals.read", "查询 OpenAI 邀请资格与次数", "OpenAI", "account"}, []string{"POST /openai/accounts/:id/referrals/refresh"}},
	{Permission{"openai.referrals.invite", "发送 OpenAI 邀请邮件", "OpenAI", "account"}, []string{"POST /openai/accounts/:id/referrals/invite"}},
	{Permission{"accounts.options.write", "写入 OpenAI OAuth 身份与连接选项", "账户", "account"}, []string{"POST /accounts"}},
	{Permission{"accounts.rate.write", "设置账户计费倍率", "账户", "account"}, []string{"POST /accounts", "PUT /accounts/:id"}},
	{Permission{"groups.list.read", "读取所选分组基本信息（名称、平台、状态）", "分组", "group"}, []string{"GET /groups", "GET /groups/all", "GET /groups/:id"}},
	{Permission{"groups.capacity.read", "读取所选分组容量（整个分组，不按账户类型过滤）", "分组", "group"}, []string{"GET /groups/capacity-summary"}},
	{Permission{"openai.tokens.refresh", "刷新调用方提供的 OpenAI 令牌（返回令牌，可使用所选代理）", "OAuth", "global"}, []string{"POST /openai/refresh-token"}},
	{Permission{"accounts.read", "查看账户（脱敏）", "账户", "account"}, []string{"GET /accounts", "GET /accounts/:id", "GET /accounts/:id/models"}},
	{Permission{"accounts.create", "创建账户（含复制）", "账户", "account"}, []string{"POST /accounts", "POST /accounts/import/codex-session", "POST /openai/create-from-codex-pat", "POST /accounts/:id/shadow", "POST /accounts/:id/duplicate"}},
	{Permission{"accounts.update", "编辑名称与备注", "账户", "account"}, []string{"PUT /accounts/:id"}},
	{Permission{"accounts.credentials", "写入凭证（不包含读取）", "账户", "account"}, []string{"PUT /accounts/:id", "POST /accounts/:id/apply-oauth-credentials"}},
	{Permission{"accounts.models.write", "编辑账户白名单模型 ID 与映射", "账户", "account"}, []string{"PUT /accounts/:id", "POST /accounts/bulk-update"}},
	{Permission{"accounts.network", "修改接入地址、代理与连接选项", "账户", "account"}, []string{"PUT /accounts/:id", "POST /accounts/:id/proxy/restore"}},
	{Permission{"accounts.status", "启用、停用与调度开关", "账户", "account"}, []string{"PUT /accounts/:id", "POST /accounts/:id/schedulable"}},
	{Permission{"accounts.schedule", "修改并发、优先级与有效期", "账户", "account"}, []string{"PUT /accounts/:id"}},
	{Permission{"accounts.refresh", "刷新 OAuth 凭证", "账户", "account"}, []string{"POST /accounts/:id/refresh", "POST /openai/accounts/:id/refresh"}},
	{Permission{"accounts.recover", "清除账户错误与限流状态", "账户", "account"}, []string{"POST /accounts/:id/clear-error", "POST /accounts/:id/recover-state", "POST /accounts/:id/claude/reset-credits/redeem"}},
	{Permission{"accounts.delete", "删除账户（影响共享分组）", "账户", "account"}, []string{"DELETE /accounts/:id"}},
	{Permission{"accounts.groups", "调整授权分组关联", "账户", "account"}, []string{"PUT /accounts/:id"}},
	{Permission{"groups.models.read", "读取所选分组模型白名单与候选 ID", "分组模型", "group"}, []string{"GET /groups", "GET /groups/all", "GET /groups/:id", "GET /groups/:id/models-list-candidates"}},
	{Permission{"groups.models.write", "编辑所选分组模型白名单（影响整个分组）", "分组模型", "group"}, []string{"PUT /groups/:id"}},
	{Permission{"proxies.read", "读取代理 IP 候选（分页，不含认证凭证）", "代理", "global"}, []string{"GET /proxies", "GET /proxies/all", "GET /proxies/:id"}},
	{Permission{"models.defaults.read", "读取默认白名单模型 ID（含默认映射）", "模型", "global"}, []string{"GET /accounts/antigravity/default-model-mapping", "GET /groups/:id/models-list-candidates"}},
	{Permission{"dashboard.read", "读取全站经营报表", "报表", "global"}, []string{"GET /dashboard/snapshot-v2", "GET /dashboard/stats", "GET /dashboard/realtime", "GET /dashboard/trend", "GET /dashboard/models", "GET /dashboard/groups", "GET /dashboard/api-keys-trend", "GET /dashboard/users-trend", "GET /dashboard/users-ranking", "POST /dashboard/users-usage", "POST /dashboard/api-keys-usage", "GET /dashboard/user-breakdown"}},
	{Permission{"users.read", "读取全站用户资料（含联系方式）", "用户", "global"}, []string{"GET /users", "GET /users/:id", "GET /users/:id/rpm-status", "GET /users/:id/attributes"}},
	{Permission{"users.balance.read", "读取全站用户余额及流水", "财务", "global"}, []string{"GET /users/:id/balance-history"}},
	{Permission{"users.balance.write", "增减任意用户余额", "财务", "global"}, []string{"POST /users/:id/balance"}},
	{Permission{"users.quotas.read", "读取全站用户平台额度", "用户", "global"}, []string{"GET /users/:id/platform-quotas"}},
	{Permission{"users.quotas.write", "修改与重置全站用户平台额度", "用户", "global"}, []string{"PUT /users/:id/platform-quotas", "POST /users/:id/platform-quotas/reset"}},
	{Permission{"groups.read", "读取所有分组配置", "分组", "global"}, []string{"GET /groups", "GET /groups/all", "GET /groups/:id", "GET /groups/:id/rate-multipliers", "GET /groups/:id/models-list-candidates"}},
	{Permission{"usage.read", "读取全站用量明细及用户用量", "报表", "global"}, []string{"GET /usage", "GET /usage/stats", "GET /users/:id/usage"}},
	{Permission{"payment.read", "读取全站支付订单与报表", "财务", "global"}, []string{"GET /payment/dashboard", "GET /payment/orders", "GET /payment/orders/:id"}},
	{Permission{"payment.cancel", "取消支付订单", "财务", "global"}, []string{"POST /payment/orders/:id/cancel"}},
	{Permission{"payment.fulfill", "重新履约支付订单", "财务", "global"}, []string{"POST /payment/orders/:id/retry"}},
	{Permission{"payment.refund", "发起退款及确认退款结果", "财务", "global"}, []string{"POST /payment/orders/:id/refund", "POST /payment/orders/:id/refund/query"}},
	{Permission{"payment.plans.read", "读取全部支付套餐", "财务", "global"}, []string{"GET /payment/plans", "GET /payment/subscription-cny-preview"}},
	{Permission{"payment.plans.write", "创建、修改和删除支付套餐", "财务", "global"}, []string{"POST /payment/plans", "PUT /payment/plans/:id", "DELETE /payment/plans/:id"}},
	{Permission{"subscriptions.read", "读取全站订阅记录", "订阅", "global"}, []string{"GET /subscriptions", "GET /subscriptions/:id", "GET /subscriptions/:id/progress", "GET /groups/:id/subscriptions", "GET /users/:id/subscriptions"}},
	{Permission{"subscriptions.assign", "分配全站用户订阅", "订阅", "global"}, []string{"POST /subscriptions/assign", "POST /subscriptions/bulk-assign"}},
	{Permission{"subscriptions.extend", "延长订阅有效期", "订阅", "global"}, []string{"POST /subscriptions/:id/extend"}},
	{Permission{"subscriptions.revoke", "撤销订阅", "订阅", "global"}, []string{"DELETE /subscriptions/:id"}},
	{Permission{"subscriptions.reset", "重置订阅额度", "订阅", "global"}, []string{"POST /subscriptions/:id/reset-quota"}},
	{Permission{"announcements.read", "读取所有公告与阅读记录", "内容", "global"}, []string{"GET /announcements", "GET /announcements/:id", "GET /announcements/:id/read-status"}},
	{Permission{"announcements.write", "创建、发布与修改公告", "内容", "global"}, []string{"POST /announcements", "PUT /announcements/:id"}},
	{Permission{"announcements.delete", "删除公告", "内容", "global"}, []string{"DELETE /announcements/:id"}},
	{Permission{"promo.read", "读取优惠码及使用记录", "财务", "global"}, []string{"GET /promo-codes", "GET /promo-codes/:id", "GET /promo-codes/:id/usages"}},
	{Permission{"promo.write", "创建与修改优惠码权益", "财务", "global"}, []string{"POST /promo-codes", "PUT /promo-codes/:id"}},
	{Permission{"promo.delete", "删除优惠码", "财务", "global"}, []string{"DELETE /promo-codes/:id"}},
	{Permission{"ops.read", "读取全站运维指标", "监控", "global"}, []string{"GET /ops/concurrency", "GET /ops/user-concurrency", "GET /ops/account-availability", "GET /ops/realtime-traffic", "GET /ops/incidents/overview", "GET /ops/auth-cache-invalidation/health", "GET /ops/dashboard/snapshot-v2", "GET /ops/dashboard/overview", "GET /ops/dashboard/throughput-trend", "GET /ops/dashboard/latency-histogram", "GET /ops/dashboard/error-trend", "GET /ops/dashboard/error-distribution", "GET /ops/dashboard/openai-token-stats"}},
	{Permission{"ops.errors.read", "读取全站请求错误详情（敏感）", "监控", "global"}, []string{"GET /ops/errors", "GET /ops/errors/:id", "GET /ops/unified-errors", "GET /ops/unified-errors/:id", "GET /ops/request-errors", "GET /ops/request-errors/:id", "GET /ops/request-errors/:id/upstream-errors", "GET /ops/upstream-errors", "GET /ops/upstream-errors/:id", "GET /ops/requests"}},
	{Permission{"ops.errors.resolve", "标记请求错误处理状态", "监控", "global"}, []string{"PUT /ops/errors/:id/resolve", "PUT /ops/request-errors/:id/resolve", "PUT /ops/upstream-errors/:id/resolve"}},
	{Permission{"ops.alerts.read", "读取全站告警规则与事件", "监控", "global"}, []string{"GET /ops/alert-rules", "GET /ops/alert-events", "GET /ops/alert-events/:id"}},
	{Permission{"ops.alerts.write", "修改告警规则、状态与静默", "监控", "global"}, []string{"POST /ops/alert-rules", "PUT /ops/alert-rules/:id", "DELETE /ops/alert-rules/:id", "PUT /ops/alert-events/:id/status", "POST /ops/alert-silences"}},
	{Permission{"system.read", "读取系统版本与可更新版本", "系统", "global"}, []string{"GET /system/version", "GET /system/check-updates", "GET /system/rollback-versions"}},
	// CCAI 新增全局权限（财务、上游财务、Grok、渠道监控、返利、运维扩展、审计日志）
	{Permission{"finance.read", "读取财务报表、明细、结算、对账与汇率", "财务", "global"}, []string{
		"GET /finance/overview", "GET /finance/trend", "GET /finance/breakdown",
		"GET /finance/details", "GET /finance/details/:id", "GET /finance/losses",
		"GET /finance/funds", "GET /finance/data-quality", "GET /finance/cash-flow",
		"GET /finance/alerts", "GET /finance/payment-fees", "GET /finance/fx-rates",
		"GET /finance/reconciliations", "GET /finance/settlements", "GET /finance/settlements/:id",
		"GET /finance/promotion-credit-reconciliations", "GET /finance/stats",
		"GET /dashboard/revenue-overview", "GET /dashboard/repurchase-distribution",
		"GET /usage/:id/finance",
	}},
	{Permission{"finance.write", "导入手续费、对账单，录汇率，处理告警与返利对账", "财务", "global"}, []string{
		"PUT /finance/alerts/:id", "POST /finance/payment-fees/import", "POST /finance/fx-rates",
		"POST /finance/reconciliations/import", "PUT /finance/reconciliations/:id",
		"POST /finance/promotion-credit-reconciliations/:user_id/resolve",
	}},
	{Permission{"finance.settlements.operate", "重试和重新分摊结算", "财务", "global"}, []string{
		"POST /finance/settlements/:id/retry", "POST /finance/settlements/:id/reallocate",
	}},
	{Permission{"finance.backfill", "财务回填和初始化", "财务", "global"}, []string{
		"POST /finance/backfill/preview", "POST /finance/backfill/run", "GET /finance/backfill/:job_id",
		"POST /finance/backfill/:job_id/pause", "POST /finance/backfill/:job_id/resume",
		"POST /finance/initialization/apply",
	}},
	{Permission{"finance.export", "创建和下载财务导出", "财务", "global"}, []string{
		"POST /finance/exports", "GET /finance/exports/:job_id", "GET /finance/exports/:job_id/download",
	}},
	{Permission{"upstreams.read", "读取上游、钱包、价格、同步历史与资金流水", "上游财务", "global"}, []string{
		"GET /upstreams", "GET /upstreams/stats", "GET /upstreams/:upstream_id/wallets",
		"GET /upstream-wallets/:id/prices", "GET /upstream-wallets/:id/sync-history",
		"GET /upstream-wallets/:id/fund-events",
	}},
	{Permission{"upstreams.write", "维护上游和钱包、导入价格与登记资金", "上游财务", "global"}, []string{
		"POST /upstreams", "PUT /upstreams/:id", "DELETE /upstreams/:id",
		"POST /upstreams/sync-from-accounts", "POST /upstreams/:upstream_id/wallets",
		"PUT /upstream-wallets/:id", "DELETE /upstream-wallets/:id",
		"POST /upstream-wallets/:id/accounts", "POST /upstream-wallets/:id/prices/import",
		"POST /upstream-wallets/:id/fund-events",
	}},
	{Permission{"upstreams.sync", "触发上游探测与余额、价格、额度、资金、用量同步", "上游财务", "global"}, []string{
		"POST /upstream-wallets/:id/probe", "POST /upstream-wallets/:id/sync-pricing",
		"POST /upstream-wallets/:id/sync-balance", "POST /upstream-wallets/:id/sync-quota",
		"POST /upstream-wallets/:id/sync-funding", "POST /upstream-wallets/:id/sync-account-usage",
	}},
	{Permission{"upstream_finance_protocols.read", "读取上游财务协议和版本", "上游财务", "global"}, []string{
		"GET /upstream-finance-protocols", "GET /upstream-finance-protocols/:id",
		"GET /upstream-finance-protocols/:id/versions",
	}},
	{Permission{"upstream_finance_protocols.write", "编辑、测试、发布、停用协议及检测账户协议", "上游财务", "global"}, []string{
		"POST /upstream-finance-protocols", "PUT /upstream-finance-protocols/:id/draft",
		"POST /upstream-finance-protocols/:id/test", "POST /upstream-finance-protocols/:id/publish",
		"POST /upstream-finance-protocols/:id/disable", "POST /upstream-finance-protocols/:id/copy",
		"DELETE /upstream-finance-protocols/:id/draft",
		"POST /upstream-finance-protocols/accounts/:account_id/detect",
	}},
	{Permission{"accounts.finance.read", "读取账户财务档案、就绪度与上游倍率变更", "上游财务", "global"}, []string{
		"GET /accounts/:id/finance/profile", "GET /accounts/:id/finance/readiness",
		"GET /accounts/:id/upstream-multiplier-changes",
	}},
	{Permission{"accounts.finance.write", "修改账户财务档案", "上游财务", "global"}, []string{
		"PUT /accounts/:id/finance/profile",
	}},
	{Permission{"grok.read", "读取 Grok 能力、额度、运行时健康与媒体资格", "Grok", "global"}, []string{
		"GET /grok/oauth/capabilities", "GET /grok/accounts/:id/quota",
		"GET /grok/runtime-sanity", "GET /accounts/:id/grok-media-eligibility",
	}},
	{Permission{"grok.write", "Grok OAuth 授权、SSO 转 OAuth、刷新、重置额度与媒体资格设置", "Grok", "global"}, []string{
		"POST /grok/oauth/auth-url", "POST /grok/oauth/exchange-code",
		"POST /grok/oauth/refresh-token", "POST /grok/oauth/create-from-oauth",
		"POST /grok/sso-to-oauth", "POST /grok/oauth/reconcile",
		"POST /grok/accounts/:id/refresh", "POST /grok/accounts/:id/reset-quota",
		"PUT /accounts/:id/grok-media-eligibility",
	}},
	{Permission{"channel_monitors.read", "读取渠道、渠道监控、监控模板与关联账号", "渠道监控", "global"}, []string{
		"GET /channels", "GET /channels/model-pricing", "GET /channels/pricing/sync-models", "GET /channels/:id",
		"GET /channel-monitors", "GET /channel-monitors/accounts", "GET /channel-monitors/:id", "GET /channel-monitors/:id/history",
		"GET /channel-monitor-templates", "GET /channel-monitor-templates/:id", "GET /channel-monitor-templates/:id/monitors",
	}},
	{Permission{"channel_monitors.write", "维护渠道、渠道监控、模板及触发探测", "渠道监控", "global"}, []string{
		"POST /channels", "PUT /channels/:id", "DELETE /channels/:id",
		"POST /channel-monitors", "POST /channel-monitors/import-accounts", "PUT /channel-monitors/:id", "DELETE /channel-monitors/:id", "POST /channel-monitors/:id/duplicate", "POST /channel-monitors/:id/run",
		"POST /channel-monitor-templates", "PUT /channel-monitor-templates/:id", "DELETE /channel-monitor-templates/:id", "POST /channel-monitor-templates/:id/apply",
	}},
	{Permission{"affiliates.read", "读取邀请、返利、转账记录和专属用户", "财务", "global"}, []string{
		"GET /affiliates/invites", "GET /affiliates/rebates", "GET /affiliates/transfers",
		"GET /affiliates/users", "GET /affiliates/users/lookup", "GET /affiliates/users/:user_id/overview",
	}},
	{Permission{"affiliates.write", "设置专属返利比例", "财务", "global"}, []string{
		"POST /affiliates/users/batch-rate", "PUT /affiliates/users/:user_id", "DELETE /affiliates/users/:user_id",
	}},
	{Permission{"ops.errors.export", "导出统一错误", "监控", "global"}, []string{
		"GET /ops/unified-errors/export",
	}},
	{Permission{"ops.ai_analysis.read", "读取 AI 分析配置、任务和报告", "监控", "global"}, []string{
		"GET /ops/ai-analysis/config", "GET /ops/ai-analysis/tasks", "GET /ops/ai-analysis/reports",
		"GET /ops/ai-analysis/tasks/latest-auto", "GET /ops/ai-analysis/tasks/:id",
	}},
	{Permission{"ops.ai_analysis.write", "修改 AI 分析配置、测试连接、创建任务与提交反馈", "监控", "global"}, []string{
		"PUT /ops/ai-analysis/config", "POST /ops/ai-analysis/test",
		"POST /ops/ai-analysis/tasks", "POST /ops/ai-analysis/tasks/:id/feedback",
	}},
	{Permission{"ops.settings.read", "读取告警运行时、日志级别、高级设置、指标阈值与邮件通知", "监控", "global"}, []string{
		"GET /ops/runtime/alert", "GET /ops/runtime/logging", "GET /ops/advanced-settings",
		"GET /ops/settings/metric-thresholds", "GET /ops/email-notification/config",
	}},
	{Permission{"ops.settings.write", "修改运维设置与重置日志级别", "监控", "global"}, []string{
		"PUT /ops/runtime/alert", "PUT /ops/runtime/logging", "POST /ops/runtime/logging/reset",
		"PUT /ops/advanced-settings", "PUT /ops/settings/metric-thresholds", "PUT /ops/email-notification/config",
	}},
	{Permission{"ops.system_logs.read", "读取系统日志和入库健康", "监控", "global"}, []string{
		"GET /ops/system-logs", "GET /ops/system-logs/health",
	}},
	{Permission{"ops.system_logs.cleanup", "清理系统日志", "监控", "global"}, []string{
		"POST /ops/system-logs/cleanup",
	}},
	{Permission{"audit_logs.read", "读取操作审计日志", "系统", "global"}, []string{
		"GET /audit-logs", "GET /audit-logs/:id",
	}},
}

func PermissionCatalog() []Permission {
	result := make([]Permission, 0, len(definitions))
	for _, definition := range definitions {
		result = append(result, definition.Permission)
	}
	return result
}

// CatalogRoutes 返回每个权限 ID 登记的完整管理路由（"METHOD /api/v1/admin/..."），供路由覆盖测试双向比对。
func CatalogRoutes() map[string][]string {
	result := make(map[string][]string, len(definitions))
	for _, definition := range definitions {
		routes := make([]string, 0, len(definition.Routes))
		for _, route := range definition.Routes {
			method, path, ok := strings.Cut(route, " ")
			if !ok {
				continue
			}
			routes = append(routes, method+" /api/v1/admin"+path)
		}
		result[definition.ID] = routes
	}
	return result
}

// ModelPreviewRoute sends unsaved credentials upstream. Full access only;
// never include this route in the grantable permission definitions.
const ModelPreviewRoute = "POST /api/v1/admin/accounts/models/sync-upstream-preview"

// RouteAllowed 只检查动作准入；账户资源及字段必须再由专用处理器检查。
func RouteAllowed(policy Policy, method, path string) bool {
	if policy.FullAccess {
		return strings.HasPrefix(path, "/api/v1/admin/") && !strings.HasPrefix(path, "/api/v1/admin/settings/admin-api-key")
	}
	target := method + " " + path
	if target == ModelPreviewRoute {
		return false
	}
	for _, definition := range definitions {
		matched := false
		for _, route := range definition.Routes {
			// route 的方法前缀与资源路径固定，不做前缀通配或按 HTTP 方法推断读写。
			for i, ch := range route {
				if ch == ' ' {
					matched = target == route[:i]+" /api/v1/admin"+route[i+1:]
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			continue
		}
		if definition.Scope == "global" && slices.Contains(policy.GlobalPermissions, definition.ID) {
			return true
		}
		if (definition.Scope == "account" || definition.Scope == "group") && len(policy.RulesFor(definition.ID)) > 0 {
			return true
		}
	}
	return false
}
