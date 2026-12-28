//go:build unit

package routes

import (
	"context"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/moduleflags"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// fullAccessOnlyRoutes 显式登记不进入 scoped 权限目录、仅允许全权密钥或 JWT 访问的管理路由。
// 与 adminaccess.CatalogRoutes() 共同构成全量 /api/v1/admin/* 路由的 100% 互斥划分。
var fullAccessOnlyRoutes = map[string]struct{}{
	// 1. 备份与对象存储（遵循上游 194d69e63 安全边界，全部 /backups/* 归入 fullAccessOnly）
	"GET /api/v1/admin/backups":                     {},
	"POST /api/v1/admin/backups":                    {},
	"GET /api/v1/admin/backups/:id":                 {},
	"DELETE /api/v1/admin/backups/:id":              {},
	"GET /api/v1/admin/backups/:id/download-url":    {},
	"POST /api/v1/admin/backups/:id/restore":        {},
	"GET /api/v1/admin/backups/s3-config":           {},
	"PUT /api/v1/admin/backups/s3-config":           {},
	"POST /api/v1/admin/backups/s3-config/test":     {},
	"GET /api/v1/admin/backups/image-storage":       {},
	"PUT /api/v1/admin/backups/image-storage":       {},
	"POST /api/v1/admin/backups/image-storage/test": {},
	"GET /api/v1/admin/backups/schedule":            {},
	"PUT /api/v1/admin/backups/schedule":            {},

	// 2. 系统设置与管理员密钥管理（遵循上游 194d69e63 安全边界，全部 /settings/* 归入 fullAccessOnly；
	// 其中 /settings/admin-api-key* 即使全权密钥也由 middleware 拒绝，仅 JWT 管理员可访问）
	"GET /api/v1/admin/settings":                                                  {},
	"PUT /api/v1/admin/settings":                                                  {},
	"POST /api/v1/admin/settings/test-smtp":                                       {},
	"POST /api/v1/admin/settings/send-test-email":                                 {},
	"GET /api/v1/admin/settings/email-templates":                                  {},
	"POST /api/v1/admin/settings/email-template-preview":                          {},
	"GET /api/v1/admin/settings/email-templates/:event/:locale":                   {},
	"PUT /api/v1/admin/settings/email-templates/:event/:locale":                   {},
	"POST /api/v1/admin/settings/email-templates/:event/:locale/restore-official": {},
	"GET /api/v1/admin/settings/admin-api-key":                                    {},
	"POST /api/v1/admin/settings/admin-api-key/regenerate":                        {},
	"DELETE /api/v1/admin/settings/admin-api-key":                                 {},
	"GET /api/v1/admin/settings/admin-api-keys":                                   {},
	"POST /api/v1/admin/settings/admin-api-keys":                                  {},
	"PUT /api/v1/admin/settings/admin-api-keys/:id":                               {},
	"POST /api/v1/admin/settings/admin-api-keys/:id/rotate":                       {},
	"DELETE /api/v1/admin/settings/admin-api-keys/:id":                            {},
	"DELETE /api/v1/admin/settings/admin-api-keys/:id/record":                     {},
	"GET /api/v1/admin/settings/overload-cooldown":                                {},
	"PUT /api/v1/admin/settings/overload-cooldown":                                {},
	"GET /api/v1/admin/settings/rate-limit-429-cooldown":                          {},
	"PUT /api/v1/admin/settings/rate-limit-429-cooldown":                          {},
	"GET /api/v1/admin/settings/panel-rate-limit":                                 {},
	"PUT /api/v1/admin/settings/panel-rate-limit":                                 {},
	"GET /api/v1/admin/settings/openai-images-oauth-unavailable-cooldown":         {},
	"PUT /api/v1/admin/settings/openai-images-oauth-unavailable-cooldown":         {},
	"GET /api/v1/admin/settings/registration-email-blacklist":                     {},
	"PUT /api/v1/admin/settings/registration-email-blacklist":                     {},
	"GET /api/v1/admin/settings/openai-apikey-health-breaker":                     {},
	"PUT /api/v1/admin/settings/openai-apikey-health-breaker":                     {},
	"GET /api/v1/admin/settings/stream-timeout":                                   {},
	"PUT /api/v1/admin/settings/stream-timeout":                                   {},
	"GET /api/v1/admin/settings/rectifier":                                        {},
	"PUT /api/v1/admin/settings/rectifier":                                        {},
	"GET /api/v1/admin/settings/beta-policy":                                      {},
	"PUT /api/v1/admin/settings/beta-policy":                                      {},
	"GET /api/v1/admin/settings/web-search-emulation":                             {},
	"PUT /api/v1/admin/settings/web-search-emulation":                             {},
	"POST /api/v1/admin/settings/web-search-emulation/test":                       {},
	"POST /api/v1/admin/settings/web-search-emulation/reset-usage":                {},

	// 3. OpenAI / Gemini / Antigravity OAuth 令牌交换与无 :id 凭据创建（上游 194d69e63 安全边界）
	"POST /api/v1/admin/openai/generate-auth-url":        {},
	"POST /api/v1/admin/openai/exchange-code":            {},
	"POST /api/v1/admin/openai/create-from-oauth":        {},
	"POST /api/v1/admin/gemini/oauth/auth-url":           {},
	"POST /api/v1/admin/gemini/oauth/exchange-code":      {},
	"GET /api/v1/admin/gemini/oauth/capabilities":        {},
	"POST /api/v1/admin/antigravity/oauth/auth-url":      {},
	"POST /api/v1/admin/antigravity/oauth/exchange-code": {},
	"POST /api/v1/admin/antigravity/oauth/refresh-token": {},

	// 4. Ops WebSocket（仅 JWT 子协议）
	"GET /api/v1/admin/ops/ws/qps": {},

	// 5. 支付配置与渠道密钥（含支付商户凭据，不纳入 scoped 目录）
	"GET /api/v1/admin/payment/config":           {},
	"PUT /api/v1/admin/payment/config":           {},
	"GET /api/v1/admin/payment/providers":        {},
	"POST /api/v1/admin/payment/providers":       {},
	"PUT /api/v1/admin/payment/providers/:id":    {},
	"DELETE /api/v1/admin/payment/providers/:id": {},

	// 6. 审计日志清空（handler 显式拒绝机器凭证，强制现场 TOTP）
	"POST /api/v1/admin/audit-logs/clear": {},

	// 7. 高危系统运维（升级、回滚、重启）
	"POST /api/v1/admin/system/update":   {},
	"POST /api/v1/admin/system/rollback": {},
	"POST /api/v1/admin/system/restart":  {},

	// 7.1 OpenCode Go 用量全局设置、组级自动刷新开关与主动外呼刷新（V11-R03/R15）
	"GET /api/v1/admin/accounts/opencode-go-usage/settings":         {},
	"PUT /api/v1/admin/accounts/opencode-go-usage/settings":         {},
	"PUT /api/v1/admin/accounts/:id/opencode-go-usage/auto-refresh": {},
	"POST /api/v1/admin/accounts/:id/opencode-go-usage/refresh":     {},

	// 8. 数据管理与外部 S3/数据源配置
	"GET /api/v1/admin/data-management/agent/health":                                        {},
	"GET /api/v1/admin/data-management/config":                                              {},
	"PUT /api/v1/admin/data-management/config":                                              {},
	"GET /api/v1/admin/data-management/sources/:source_type/profiles":                       {},
	"POST /api/v1/admin/data-management/sources/:source_type/profiles":                      {},
	"PUT /api/v1/admin/data-management/sources/:source_type/profiles/:profile_id":           {},
	"DELETE /api/v1/admin/data-management/sources/:source_type/profiles/:profile_id":        {},
	"POST /api/v1/admin/data-management/sources/:source_type/profiles/:profile_id/activate": {},
	"POST /api/v1/admin/data-management/s3/test":                                            {},
	"GET /api/v1/admin/data-management/s3/profiles":                                         {},
	"POST /api/v1/admin/data-management/s3/profiles":                                        {},
	"PUT /api/v1/admin/data-management/s3/profiles/:profile_id":                             {},
	"DELETE /api/v1/admin/data-management/s3/profiles/:profile_id":                          {},
	"POST /api/v1/admin/data-management/s3/profiles/:profile_id/activate":                   {},
	"POST /api/v1/admin/data-management/backups":                                            {},
	"GET /api/v1/admin/data-management/backups":                                             {},
	"GET /api/v1/admin/data-management/backups/:job_id":                                     {},

	// 9. 账户高危批量、导入导出与 OAuth/诊断操作（上游未纳入 scoped 目录）
	"GET /api/v1/admin/accounts/data":                      {},
	"POST /api/v1/admin/accounts/data":                     {},
	"POST /api/v1/admin/accounts/batch":                    {},
	"POST /api/v1/admin/accounts/batch-test-active":        {},
	"POST /api/v1/admin/accounts/batch-update-credentials": {},
	"POST /api/v1/admin/accounts/batch-delete":             {},
	"POST /api/v1/admin/accounts/batch-refresh-tier":       {},
	"POST /api/v1/admin/accounts/batch-clear-error":        {},
	// V09-AC223：按原代理批量恢复账号仅全权密钥/JWT 可用，tech-design 6.8 明确不登记进 scoped 目录。
	"POST /api/v1/admin/proxies/:id/restore-accounts":       {},
	"POST /api/v1/admin/accounts/batch-refresh":             {},
	"POST /api/v1/admin/accounts/check-mixed-channel":       {},
	"POST /api/v1/admin/accounts/sync/crs":                  {},
	"POST /api/v1/admin/accounts/sync/crs/preview":          {},
	"POST /api/v1/admin/accounts/generate-auth-url":         {},
	"POST /api/v1/admin/accounts/generate-setup-token-url":  {},
	"POST /api/v1/admin/accounts/exchange-code":             {},
	"POST /api/v1/admin/accounts/exchange-setup-token-code": {},
	"POST /api/v1/admin/accounts/cookie-auth":               {},
	"POST /api/v1/admin/accounts/setup-token-cookie-auth":   {},
	"POST /api/v1/admin/accounts/:id/test":                  {},
	"GET /api/v1/admin/accounts/:id/team-workspace":         {},
	"POST /api/v1/admin/accounts/:id/set-privacy":           {},
	"POST /api/v1/admin/accounts/:id/refresh-tier":          {},
	"POST /api/v1/admin/accounts/:id/clear-rate-limit":      {},
	"POST /api/v1/admin/accounts/:id/reset-quota":           {},
	"GET /api/v1/admin/accounts/:id/temp-unschedulable":     {},
	"DELETE /api/v1/admin/accounts/:id/temp-unschedulable":  {},
	"POST /api/v1/admin/accounts/:id/upstream-models":       {},
	"POST /api/v1/admin/accounts/:id/models/sync-upstream":  {},
	adminaccess.ModelPreviewRoute:                           {},
	"GET /api/v1/admin/accounts/:id/scheduled-test-plans":   {},

	// 10. 用户写操作、标签、API Key 读取与分组写操作（上游未纳入 scoped 目录）
	"POST /api/v1/admin/users":                         {},
	"PUT /api/v1/admin/users/:id":                      {},
	"DELETE /api/v1/admin/users/:id":                   {},
	"POST /api/v1/admin/users/batch":                   {},
	"POST /api/v1/admin/users/batch-concurrency":       {},
	"POST /api/v1/admin/users/batch-disable":           {},
	"POST /api/v1/admin/users/blacklist-matches":       {},
	"POST /api/v1/admin/users/:id/auth-identities":     {},
	"POST /api/v1/admin/users/:id/replace-group":       {},
	"GET /api/v1/admin/users/:id/api-keys":             {},
	"PUT /api/v1/admin/users/:id/attributes":           {},
	"GET /api/v1/admin/users/tags":                     {},
	"POST /api/v1/admin/users/tags":                    {},
	"DELETE /api/v1/admin/users/tags/:tagID":           {},
	"PUT /api/v1/admin/api-keys/:id":                   {},
	"POST /api/v1/admin/groups":                        {},
	"DELETE /api/v1/admin/groups/:id":                  {},
	"POST /api/v1/admin/groups/:id/duplicate":          {},
	"PUT /api/v1/admin/groups/sort-order":              {},
	"GET /api/v1/admin/groups/usage-summary":           {},
	"GET /api/v1/admin/groups/live-capability":         {},
	"GET /api/v1/admin/groups/:id/stats":               {},
	"PUT /api/v1/admin/groups/:id/rate-multipliers":    {},
	"DELETE /api/v1/admin/groups/:id/rate-multipliers": {},
	"PUT /api/v1/admin/groups/:id/rpm-overrides":       {},
	"DELETE /api/v1/admin/groups/:id/rpm-overrides":    {},
	"GET /api/v1/admin/groups/:id/api-keys":            {},

	"GET /api/v1/admin/groups/:id/composite-routes":              {},
	"POST /api/v1/admin/groups/:id/composite-routes":             {},
	"POST /api/v1/admin/groups/:id/composite-routes/preview":     {},
	"PUT /api/v1/admin/groups/:id/composite-routes/:route_id":    {},
	"DELETE /api/v1/admin/groups/:id/composite-routes/:route_id": {},

	// 11. 订阅高危批量操作与恢复/POST 撤销路由（保持不把 subscriptions.restore 加入 scoped 目录，保留 V08 护栏，仅全权密钥或 JWT 管理员可访问）
	"POST /api/v1/admin/subscriptions/bulk-action":  {},
	"POST /api/v1/admin/subscriptions/:id/revoke":   {},
	"POST /api/v1/admin/subscriptions/:id/restore":  {},

	// 12. 代理写操作与导入导出、卡密、风控、规则/模板/属性/清理等管理路由（上游未纳入 scoped 目录）
	"GET /api/v1/admin/proxies/data":                       {},
	"POST /api/v1/admin/proxies/data":                      {},
	"POST /api/v1/admin/proxies":                           {},
	"PUT /api/v1/admin/proxies/:id":                        {},
	"DELETE /api/v1/admin/proxies/:id":                     {},
	"POST /api/v1/admin/proxies/:id/test":                  {},
	"POST /api/v1/admin/proxies/:id/quality-check":         {},
	"GET /api/v1/admin/proxies/:id/stats":                  {},
	"GET /api/v1/admin/proxies/:id/accounts":               {},
	"POST /api/v1/admin/proxies/batch-delete":              {},
	"POST /api/v1/admin/proxies/batch":                     {},
	"GET /api/v1/admin/redeem-codes":                       {},
	"GET /api/v1/admin/redeem-codes/stats":                 {},
	"GET /api/v1/admin/redeem-codes/export":                {},
	"GET /api/v1/admin/redeem-codes/:id":                   {},
	"POST /api/v1/admin/redeem-codes/create-and-redeem":    {},
	"POST /api/v1/admin/redeem-codes/generate":             {},
	"DELETE /api/v1/admin/redeem-codes/:id":                {},
	"POST /api/v1/admin/redeem-codes/batch-delete":         {},
	"POST /api/v1/admin/redeem-codes/batch-update":         {},
	"POST /api/v1/admin/redeem-codes/:id/expire":           {},
	"GET /api/v1/admin/risk-control/config":                {},
	"PUT /api/v1/admin/risk-control/config":                {},
	"POST /api/v1/admin/risk-control/api-keys/test":        {},
	"GET /api/v1/admin/risk-control/status":                {},
	"GET /api/v1/admin/risk-control/logs":                  {},
	"POST /api/v1/admin/risk-control/users/:user_id/unban": {},
	"DELETE /api/v1/admin/risk-control/hashes":             {},
	"DELETE /api/v1/admin/risk-control/hashes/all":         {},
	// 独立提示词审计（含节点 API Key 与完整提示词，仅全权密钥或 JWT 管理员可访问）
	"GET /api/v1/admin/prompt-audit/config":                   {},
	"PUT /api/v1/admin/prompt-audit/config":                   {},
	"POST /api/v1/admin/prompt-audit/endpoints/probe":         {},
	"GET /api/v1/admin/prompt-audit/runtime":                  {},
	"GET /api/v1/admin/prompt-audit/events":                   {},
	"GET /api/v1/admin/prompt-audit/events/:id":               {},
	"DELETE /api/v1/admin/prompt-audit/events/:id":            {},
	"POST /api/v1/admin/prompt-audit/events/batch-delete":     {},
	"POST /api/v1/admin/prompt-audit/events/delete-preview":   {},
	"POST /api/v1/admin/prompt-audit/events/delete-by-filter": {},
	"GET /api/v1/admin/user-attributes":                       {},
	"POST /api/v1/admin/user-attributes":                      {},
	"POST /api/v1/admin/user-attributes/batch":                {},
	"PUT /api/v1/admin/user-attributes/reorder":               {},
	"PUT /api/v1/admin/user-attributes/:id":                   {},
	"DELETE /api/v1/admin/user-attributes/:id":                {},
	"GET /api/v1/admin/error-passthrough-rules":               {},
	"GET /api/v1/admin/error-passthrough-rules/:id":           {},
	"POST /api/v1/admin/error-passthrough-rules":              {},
	"PUT /api/v1/admin/error-passthrough-rules/:id":           {},
	"DELETE /api/v1/admin/error-passthrough-rules/:id":        {},
	"GET /api/v1/admin/tls-fingerprint-profiles":              {},
	"GET /api/v1/admin/tls-fingerprint-profiles/:id":          {},
	"POST /api/v1/admin/tls-fingerprint-profiles":             {},
	"PUT /api/v1/admin/tls-fingerprint-profiles/:id":          {},
	"DELETE /api/v1/admin/tls-fingerprint-profiles/:id":       {},
	"POST /api/v1/admin/scheduled-test-plans":                 {},
	"PUT /api/v1/admin/scheduled-test-plans/:id":              {},
	"DELETE /api/v1/admin/scheduled-test-plans/:id":           {},
	"GET /api/v1/admin/scheduled-test-plans/:id/results":      {},
	"GET /api/v1/admin/usage/search-users":                    {},
	"GET /api/v1/admin/usage/search-api-keys":                 {},
	"GET /api/v1/admin/usage/cleanup-tasks":                   {},
	"POST /api/v1/admin/usage/cleanup-tasks":                  {},
	"POST /api/v1/admin/usage/cleanup-tasks/:id/cancel":                {},
	"POST /api/v1/admin/dashboard/aggregation/backfill":                {},
	"POST /api/v1/admin/affiliates/users/:user_id/offline-withdrawals": {},
}

// pendingV08Routes 为 V08 后续任务卡新增、已按 tech-design §3.13 提前保留在目录中的路由。
// 当对应任务卡将路由注册到 admin.go 后，此处可自动兼容或移除。
var pendingV08Routes = map[string]struct{}{}

func buildAllAdminRoutesForCoverage() map[string]struct{} {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	h := &handler.Handlers{
		Admin: &handler.AdminHandlers{
			AuditLog:    &adminhandler.AuditLogHandler{},
			PromptAudit: securityaudit.NewPromptAdminHandler(nil),
		},
	}
	noopAdminAuth := middleware.AdminAuthMiddleware(func(c *gin.Context) { c.Next() })
	noopAudit := middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() })
	noopStepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() })
	noopJWT := middleware.JWTAuthMiddleware(func(c *gin.Context) { c.Next() })

	RegisterAdminRoutes(v1, h, noopAdminAuth, noopAudit, noopStepUp, nil)
	RegisterPaymentRoutes(v1, &handler.PaymentHandler{}, &handler.PaymentWebhookHandler{}, &adminhandler.PaymentHandler{}, noopJWT, noopAdminAuth, noopAudit, nil, nil, nil)

	// 当编译期开关 moduleflags.FinanceEnabled == false 时，补齐 admin.go 中受该开关门控的财务路由，
	// 确保目录中的 finance.* / upstream_finance_protocols.* / upstreams.* 路由同样接受双向覆盖校验。
	if !moduleflags.FinanceEnabled {
		finAdmin := v1.Group("/admin")
		registerFinanceRoutes(finAdmin, h, noopStepUp, nil)
		registerUpstreamFinanceProtocolRoutes(finAdmin, h)
		finWallets := finAdmin.Group("/upstream-wallets")
		finWallets.POST("/:id/sync-pricing", h.Admin.UpstreamWallet.SyncPricing)
		finWallets.POST("/:id/sync-funding", h.Admin.UpstreamWallet.SyncFunding)
		finWallets.GET("/:id/prices", h.Admin.UpstreamWallet.ListPrices)
		finWallets.POST("/:id/prices/import", h.Admin.UpstreamWallet.ImportPrices)
		finWallets.GET("/:id/fund-events", h.Admin.UpstreamWallet.ListFundEvents)
		finWallets.POST("/:id/fund-events", h.Admin.UpstreamWallet.CreateFundEvent)
		finAdmin.GET("/finance/stats", h.Admin.Upstream.FinanceStats)
	}

	liveRoutes := make(map[string]struct{})
	for _, route := range r.Routes() {
		if !strings.HasPrefix(route.Path, "/api/v1/admin/") && route.Path != "/api/v1/admin" {
			continue
		}
		liveRoutes[route.Method+" "+route.Path] = struct{}{}
	}
	return liveRoutes
}

// TestAdminAccessCatalogCoversAllAdminRoutes 覆盖 V08-AC56、V08-AC107：
// 双向比对全量 /api/v1/admin/* 路由与 adminaccess 目录 + fullAccessOnlyRoutes，
// 断言零未登记路由、零 stale 路由、零重叠、零空路由权限，且 /backups/* 与 /settings/* 全部归入 fullAccessOnlyRoutes。
func TestAdminAccessCatalogCoversAllAdminRoutes(t *testing.T) {
	liveRoutes := buildAllAdminRoutesForCoverage()
	require.GreaterOrEqual(t, len(liveRoutes), 460, "expected full admin route set to be registered")

	catalogByPerm := adminaccess.CatalogRoutes()
	catalogRoutes := make(map[string][]string)
	for _, perm := range adminaccess.PermissionCatalog() {
		routes := catalogByPerm[perm.ID]
		require.NotEmpty(t, routes, "permission %s must not have empty routes", perm.ID)
		require.NotEqual(t, "subscriptions.restore", perm.ID, "subscriptions.restore must be removed")
		for _, r := range routes {
			catalogRoutes[r] = append(catalogRoutes[r], perm.ID)
		}
	}

	// 1. 每条真实注册的管理路由必须落在 catalogRoutes 或 fullAccessOnlyRoutes，且二者互斥
	var unregistered []string
	var overlapped []string
	for route := range liveRoutes {
		_, inCatalog := catalogRoutes[route]
		_, inFullOnly := fullAccessOnlyRoutes[route]
		if !inCatalog && !inFullOnly {
			unregistered = append(unregistered, route)
		}
		if inCatalog && inFullOnly {
			overlapped = append(overlapped, route)
		}
	}
	sort.Strings(unregistered)
	sort.Strings(overlapped)
	require.Empty(t, unregistered, "unregistered /api/v1/admin/* routes (add to catalog.go or fullAccessOnlyRoutes): %v", unregistered)
	require.Empty(t, overlapped, "routes must not be in both catalog and fullAccessOnlyRoutes: %v", overlapped)

	// 2. 目录中不得存在已删除或不存在的 stale 路由
	var staleCatalog []string
	for route := range catalogRoutes {
		if _, ok := liveRoutes[route]; ok {
			continue
		}
		if _, pending := pendingV08Routes[route]; pending {
			continue
		}
		staleCatalog = append(staleCatalog, route)
	}
	sort.Strings(staleCatalog)
	require.Empty(t, staleCatalog, "stale routes in adminaccess/catalog.go: %v", staleCatalog)

	// 3. fullAccessOnlyRoutes 中不得存在 stale 路由
	var staleFullOnly []string
	for route := range fullAccessOnlyRoutes {
		if _, ok := liveRoutes[route]; !ok {
			staleFullOnly = append(staleFullOnly, route)
		}
	}
	sort.Strings(staleFullOnly)
	require.Empty(t, staleFullOnly, "stale routes in fullAccessOnlyRoutes: %v", staleFullOnly)

	// 4. 上游安全边界：所有 /backups/*、/settings/* 与 OpenAI OAuth 换码/建号必须位于 fullAccessOnlyRoutes
	for route := range liveRoutes {
		_, path, _ := strings.Cut(route, " ")
		if strings.HasPrefix(path, "/api/v1/admin/backups") ||
			strings.HasPrefix(path, "/api/v1/admin/settings") ||
			route == "POST /api/v1/admin/openai/generate-auth-url" ||
			route == "POST /api/v1/admin/openai/exchange-code" ||
			route == "POST /api/v1/admin/openai/create-from-oauth" {
			_, inFullOnly := fullAccessOnlyRoutes[route]
			_, inCatalog := catalogRoutes[route]
			require.True(t, inFullOnly, "route %s must be in fullAccessOnlyRoutes", route)
			require.False(t, inCatalog, "route %s must not be in scoped catalog", route)
		}
	}

	// 5. 拥有全部目录权限的受限密钥依然不能访问任何 fullAccessOnlyRoutes 或未知路由（无隐式放行）
	allScoped := adminaccess.Policy{}
	for _, perm := range adminaccess.PermissionCatalog() {
		if perm.Scope == "global" {
			allScoped.GlobalPermissions = append(allScoped.GlobalPermissions, perm.ID)
		} else {
			allScoped.Rules = append(allScoped.Rules, adminaccess.Rule{
				Permissions:      []string{perm.ID},
				AllGroups:        true,
				IncludeUngrouped: true,
				AccountTypes:     []string{"oauth", "apikey"},
			})
		}
	}
	for route := range fullAccessOnlyRoutes {
		method, path, _ := strings.Cut(route, " ")
		require.False(t, adminaccess.RouteAllowed(allScoped, method, path), "fullAccessOnly route must be denied for scoped keys: %s", route)
	}
	require.False(t, adminaccess.RouteAllowed(allScoped, "GET", "/api/v1/admin/xxx"), "unknown route must be denied")
}

// TestScopedAdminCCAIRouteEnforcement 通过真实 adminAuth 中间件验证 V08-AC47、V08-AC48、V08-AC49。
func TestScopedAdminCCAIRouteEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newKeyAndRouter := func(t *testing.T, policy adminaccess.Policy) (string, *gin.Engine) {
		t.Helper()
		keys := &scopedRouteKeys{}
		settings := service.NewSettingService(nil, nil)
		settings.SetScopedAdminKeyRepository(keys)
		key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{
			Name:    "ccai-catalog-check",
			Enabled: true,
			Policy:  policy,
		}, 9)
		require.NoError(t, err)

		auth := middleware.NewAdminAuthMiddleware(nil, service.NewUserService(&scopedRouteUsers{}, nil, nil, nil), settings, nil)
		r := gin.New()
		admin := r.Group("/api/v1/admin")
		admin.Use(gin.HandlerFunc(auth))
		okHandler := func(c *gin.Context) { c.JSON(200, gin.H{"ok": true}) }
		admin.GET("/finance/overview", okHandler)
		admin.POST("/finance/exports", okHandler)
		admin.GET("/users", okHandler)
		admin.GET("/grok/runtime-sanity", okHandler)
		admin.POST("/grok/sso-to-oauth", okHandler)
		admin.GET("/channel-monitors", okHandler)
		admin.GET("/channel-monitors/accounts", okHandler)
		admin.POST("/channel-monitors", okHandler)
		admin.GET("/ops/incidents/overview", okHandler)
		admin.GET("/ops/auth-cache-invalidation/health", okHandler)
		admin.GET("/ops/unified-errors/export", okHandler)
		return key, r
	}

	cases := []struct {
		name   string
		policy adminaccess.Policy
		checks []struct {
			method, path string
			want         int
		}
	}{
		{
			name:   "V08-AC47 finance.read",
			policy: adminaccess.Policy{GlobalPermissions: []string{"finance.read"}},
			checks: []struct {
				method, path string
				want         int
			}{
				{"GET", "/api/v1/admin/finance/overview", 200},
				{"POST", "/api/v1/admin/finance/exports", 403},
				{"GET", "/api/v1/admin/users", 403},
			},
		},
		{
			name:   "V08-AC48 grok.read",
			policy: adminaccess.Policy{GlobalPermissions: []string{"grok.read"}},
			checks: []struct {
				method, path string
				want         int
			}{
				{"GET", "/api/v1/admin/grok/runtime-sanity", 200},
				{"POST", "/api/v1/admin/grok/sso-to-oauth", 403},
				{"GET", "/api/v1/admin/channel-monitors", 403},
			},
		},
		{
			name:   "V08-AC48 channel_monitors.read",
			policy: adminaccess.Policy{GlobalPermissions: []string{"channel_monitors.read"}},
			checks: []struct {
				method, path string
				want         int
			}{
				{"GET", "/api/v1/admin/channel-monitors/accounts", 200},
				{"POST", "/api/v1/admin/channel-monitors", 403},
			},
		},
		{
			name:   "V08-AC49 ops.read",
			policy: adminaccess.Policy{GlobalPermissions: []string{"ops.read"}},
			checks: []struct {
				method, path string
				want         int
			}{
				{"GET", "/api/v1/admin/ops/incidents/overview", 200},
				{"GET", "/api/v1/admin/ops/auth-cache-invalidation/health", 200},
				{"GET", "/api/v1/admin/ops/unified-errors/export", 403},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, r := newKeyAndRouter(t, tc.policy)
			for _, chk := range tc.checks {
				req := httptest.NewRequest(chk.method, chk.path, nil)
				req.Header.Set("x-api-key", key)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				require.Equal(t, chk.want, w.Code, "%s %s: %s", chk.method, chk.path, w.Body.String())
			}
		})
	}
}
