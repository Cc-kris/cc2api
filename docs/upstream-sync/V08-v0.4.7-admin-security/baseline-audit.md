# V08 基线审计（2026-12-06，基于 main v0.3.23）

基线：`main` v0.3.23（`c24128c34`，工作区 `/Users/mac/Documents/Dev/sub2apis-v07-v0320`，分支 `main-merge-v0.3.23`）。
生产现状：线上运行 v0.3.20（`schema_migrations` 止于 V06 迁移 `282_group_web_search_price_per_call.sql`），V07 迁移 `283–291` 尚未在生产应用。

## 1. 结论摘要

1. **基线从 v0.3.15（`64f81588b`）前移至 v0.3.23（`c24128c34`）。** 仓库现有 **281** 个 SQL 迁移文件，最大迁移为 `291_account_spark_shadow_unique_fix_notx.sql`。V08 迁移使用分配区间 `300–311`（连续无空洞、无冲突），生产执行前**必须先完成 V07（`283–291`）发布与迁移**。
2. **内容中心（`feat/content-v04`）不在 `main` 范围内。** 实测确认 `routes/content_admin.go`、`routes/content_analytics.go`、`routes/public_content.go`、`ContentCenterView.vue`、`locales/contentV04.ts`、`content-browser-v04.spec.ts`、`content-public-v04.spec.ts`、`contentV04Locales.spec.ts` 在 `c24128c34` 均不存在。V08 文档（PRD、技术方案、任务卡、验收标准）全面移除对内容中心路由/文件/测试的硬绑定，注明其属独立 fork 内容中心分支。
3. **`deleted_api_key_audits` 架构拍板：采纳上游 `b92bbf029` 安全终态。** `main` 中不存在 `deleted_api_key_audits` 表，也不存在 `ops_error_logs.api_key_prefix`、`attempted_key_prefix`、`deleted_key_owner_user_id`、`deleted_key_name`、`ops_ingress_reject_aggregates`（上游 183）或 `auth_cache_invalidation_outbox`（上游 184）。上游 `ddf063352` 曾新增 `deleted_api_key_audits`（明文留存），但 `b92bbf029` 已基于安全原因移除明文留存（`DeleteWithAudit` 改为事务内 `deleteWithTombstone` 软删，不再留存明文凭证；`184` outbox 全程仅存 SHA-256 哈希）。V08 完全采纳 `b92bbf029`：**不新建 `deleted_api_key_audits`、不留存已删明文 Key、不做已删明文反查**；R25 仅保留有效 Key 的 8 位前缀快照 `ops_error_logs.api_key_prefix`（上游 147）、`ContextKeyOpsFallbackAPIKey` 鉴权早退归因与 `ops_system_logs` 的 `host`/`api_key_id` 筛选（迁移 `310/311`）。
4. **管理路由全量实测：461 条 `/api/v1/admin/*` 路由。** `admin.go` 注册 444 条、`payment.go` 注册 17 条；与上游 `194d69e63` 的 `adminaccess/catalog.go`（129 条）双向比对，有 340 条属于 CCAI/V06/V07 本地或增量路由（含 `/grok/*`、OpenAI PAT/OAuth/quota/referrals/codex-session、`/backups/image-storage*`、`/settings/web-search-emulation*`、`/channel-monitors*` 等），有 8 条上游路由在 `main` 不存在（其中 `GET /ops/auth-cache-invalidation/health` 由 V08 R24 新增，其余 7 条须从目录剔除）。
5. **多项原文档假设与 v0.3.23 代码事实不符，已逐项核正：**
   - `LeaderLockCache`（`service/leader_lock.go`）与 `NewLeaderLockCache`（`repository/leader_lock_cache.go`）已存在并接入 `wire`，但 `DashboardAggregationService`、`PaymentOrderExpiryService`、`SubscriptionExpiryService` 尚未接入；现 `V08-T41` 收窄为复用现有接口接入三项周期任务。
   - 非测试 `ip.GetClientIP` 共 **35 处**（原文档写 28 处），新增了 V07 的 `openai_cyber_handler.go`、`openai_alpha_search.go`、`openai_embeddings.go` 及 `middleware/logger.go`、`openai_gateway_service.go` 等。
   - `user_repo.go:47` 已存在 `CreateWithRegistrationDomainLimit`，R08 须与邮箱别名去重合并事务与锁序。
   - `SettingsView.vue:79-91` 的「注册域名限量」UI 嵌在旧 Admin API Key 卡片内部，R12 替换旧卡片时必须完整保留该区域。
   - `content_moderation.go:42` 已落地 `ContentModerationActionCyberPolicy`（`cyber_policy`）及 `:166,275` 的 `ModelFilter`，R14 必须纳入保护清单。
   - `.github/workflows/{backend-ci,release,security-scan}.yml` 与 `Dockerfile:9` 均已是 Node 24；`frontend/vitest.config.ts:9` 仍残留 `__INTLIFY_JIT_COMPILATION__: true` 需清理；`createI18n` 实测共 32 个文件（含 31 个 `.spec.ts` 测试）。
   - `user_platform_quotas_platform_check` 已在 V06 `260_drop_platform_check_constraints.sql:12` 删除；`backend/ent/tx_context.go` 当前不存在需新建；`frontend/src/api/client.ts` 无 409 自动重试逻辑（仅 401 刷新 `_retry`）；`payment_orders.user_id` 已确认是 `BIGINT NOT NULL`（`092_payment_orders.sql:3`）；`OpsClientBusinessLimitedReasonLocalPolicyDenied` 已存在于 `ops_upstream_context.go:48`，已接入 `openai_gateway_grok_chat_bridge.go:666` 和 `openai_gateway_messages.go:329`，尚缺 Chat、raw Chat、Responses、WS、WSv2 passthrough 等 OpenAI Fast 拒绝路径。

---

## 2. 基线代码与迁移事实

| 维度 | `main`（`c24128c34`）实测值 |
|---|---|
| 分支 / HEAD | `main-merge-v0.3.23` / `c24128c34`（v0.3.23） |
| SQL 迁移总数 / 最大号 | 281 个 / `291_account_spark_shadow_unique_fix_notx.sql` |
| 生产部署前置 | 生产当前为 v0.3.20（max 282）；V08 迁移 `300–311` 必须以 V07 `283–291` 为前置 |
| `deleted_api_key_audits` | 不存在；`api_key_repo.go:295` 仅有 `Delete(ctx, id)`，无 `DeleteWithAudit` |
| `ops_error_logs` Key 归因列 | 均不存在（无 `api_key_prefix`、`attempted_key_prefix`、`deleted_key_owner_user_id`、`deleted_key_name`） |
| `ops_system_logs` 筛选列 | `054_ops_system_logs.sql` 建表，当前无 `host`、`api_key_id` 列及对应索引 |
| `ops_metrics_{hourly,daily}` | 当前无 `ttft_sample_count` 列 |
| `auth_cache_invalidation_outbox` | 不存在（V08 迁移 `309` 新建，仅存 SHA-256 哈希） |
| `ops_ingress_reject_aggregates` | 不存在（V08 不移植上游 183） |
| `user_platform_quotas_platform_check` | 已于 `260_drop_platform_check_constraints.sql:12` 删除 |
| `payment_orders.user_id` | 已确认 `BIGINT NOT NULL`（`092_payment_orders.sql:3`） |
| `backend/ent/tx_context.go` | 不存在，R18 需新建（提供 `WithoutTx`） |
| `backend/internal/pkg/adminaccess` | 不存在，R12 新建 |
| `backend/internal/securityaudit` | 不存在，R13 新建 |
| 内容中心文件（8 项） | 全部不存在（属独立 fork 内容中心分支，不在 V08 `main` 范围） |

---

## 3. `ip.GetClientIP` 非测试调用点全量实测（35 处）

在 `/Users/mac/Documents/Dev/sub2apis-v07-v0320/backend` 排除 `*_test.go` 后，`ip.GetClientIP` 共 **35 处**（另 `api_key_auth.go:93` 调用 `ip.GetTrustedClientIP`）：

| 类别 | 文件与行号 | 数量 |
|---|---|---|
| 认证与安全中间件 | `backend/internal/server/middleware/api_key_auth.go:95`（`:93` 另有 `GetTrustedClientIP`）、`backend/internal/server/middleware/logger.go:35` | 2 |
| 注册/登录/OAuth 验证码 | `backend/internal/handler/auth_handler.go:177,209,236,599`、`backend/internal/handler/auth_oauth_pending_flow.go:513` | 5 |
| Ops 错误日志 | `backend/internal/handler/ops_error_logger.go:916,1113,1240` | 3 |
| OpenAI 网关与子接口 | `backend/internal/service/openai_gateway_service.go:1291`、`backend/internal/handler/openai_gateway_handler.go:598,1434,2201,3148`、`backend/internal/handler/openai_chat_completions.go:384`、`backend/internal/handler/openai_embeddings.go:219`、`backend/internal/handler/openai_alpha_search.go:160`、`backend/internal/handler/openai_images.go:415`、`backend/internal/handler/openai_cyber_handler.go:222,232,258,329` | 13 |
| 通用/Claude/Gemini/Grok 网关 | `backend/internal/handler/gateway_handler.go:298,533,608,1915`、`backend/internal/handler/gateway_handler_chat_completions.go:192,355`、`backend/internal/handler/gateway_handler_responses.go:182,192`、`backend/internal/handler/gemini_v1beta_handler.go:405,448,648`、`backend/internal/handler/grok_media.go:582` | 12 |

---

## 4. 管理路由安全清单实测（461 条 `/api/v1/admin/*`）

`main` 中全部 `/api/v1/admin/*` 路由仅在两处注册：`backend/internal/server/routes/admin.go`（444 条）和 `backend/internal/server/routes/payment.go`（17 条），总计 **461 条**。

### 4.1 与上游 `194d69e63` 权限目录的差异
- 上游 `catalog.go` 登记 129 条，其中 **8 条在 `main` 不存在**：
  - `GET /ops/auth-cache-invalidation/health`：由 V08 R24 新增，保留在 `ops.read`。
  - 其余 7 条在 `main` 不存在，移植时必须删除：`GET /groups/:id/composite-routes`、`GET /groups/:id/model-allowlist-candidates`、`GET /ops/ingress-rejections`、`GET /ops/ingress-rejections/health`、`GET /system/rollback-versions`、`POST /subscriptions/:id/restore`、`POST /subscriptions/:id/revoke`。其中 `POST /subscriptions/:id/restore` 是 `subscriptions.restore` 的唯一路由，删除该路由后必须同步删除已变空的 `subscriptions.restore` 权限条目（及对应前端 i18n/测试键）。
- `main` 中不在上游 `catalog.go` 的 **340 条路由** 必须全部在 V08 中落入「权限目录」或显式 `fullAccessOnlyRoutes` 清单，包括 V06/V07 新增的：
  - Grok 体系：`GET/POST /grok/oauth/*`、`POST /grok/sso-to-oauth`、`POST /grok/accounts/:id/{refresh,reset-quota}`、`GET /grok/accounts/:id/quota`、`GET /grok/runtime-sanity`、`GET/PUT /accounts/:id/grok-media-eligibility`（归 CCAI 新增全局权限 `grok.read` / `grok.write`）。
  - OpenAI/Claude 账号扩展：`POST /openai/create-from-codex-pat`、`POST /accounts/:id/shadow` 归上游 `scope="account"` 权限 `accounts.create`；`POST /openai/accounts/:id/refresh` 归 `accounts.refresh`；`POST /accounts/:id/recover-state`、`POST /accounts/:id/claude/reset-credits/redeem` 归 `accounts.recover`；`GET /accounts/:id/claude/reset-credits` 归 `accounts.usage.read`；`POST /openai/{generate-auth-url,exchange-code,create-from-oauth}` 遵循上游 `194d69e63` 边界归入 `fullAccessOnlyRoutes`（注：`POST /accounts/import/codex-session`、`GET/POST /openai/accounts/:id/quota*`、`POST /openai/accounts/:id/referrals/*` 已在上游目录中）。
  - 备份与图片存储：`GET/PUT /backups/image-storage`、`POST /backups/image-storage/test`（`admin.go:661-663`，`backup_handler.go:214-242`）——遵循上游 `194d69e63` 安全边界，全部 `/backups/*` 归入 `fullAccessOnlyRoutes`，不纳入 scoped 权限目录。
  - 设置与模拟：`GET/PUT /settings/web-search-emulation`、`POST /settings/web-search-emulation/{test,reset-usage}`、`GET/PUT /settings/openai-apikey-health-breaker`、`GET/PUT /settings/openai-images-oauth-unavailable-cooldown` 等——遵循上游 `194d69e63` 安全边界，全部 `/settings/*` 归入 `fullAccessOnlyRoutes`，不纳入 scoped 权限目录。
  - 渠道与监控：`/channels*`、`/channel-monitors*`（含 `GET /channel-monitors/accounts`）、`/channel-monitor-templates*`（归 CCAI 新增全局权限 `channel_monitors.read` / `channel_monitors.write`）。
  - 财务/上游/返利/风控/Ops 扩展（详细归组见 `tech-design.md` §3.13）。

### 4.2 V06/V07 新增路由的 R05（Step-up）与 R03（审计 omit）评估
- **R05 Step-up 新增**：`PUT /backups/image-storage`（修改 S3/对象存储访问凭据与存储桶配置，高危写接口，必须纳入 step-up）；`POST /backups/image-storage/test` 为只读连通性测试（不落库），不挂 step-up 但挂 R03 `auditBodyOmittedRoutes` 防请求体密钥落审计表。
- **R03 `auditBodyOmittedRoutes` 新增（含敏感凭据/Token/密钥）**：
  - `POST /api/v1/admin/openai/create-from-codex-pat`（含 Codex PAT）
  - `POST /api/v1/admin/accounts/import/codex-session`（含 Codex Session 凭据）
  - `POST /api/v1/admin/grok/sso-to-oauth`、`POST /api/v1/admin/grok/oauth/exchange-code`、`POST /api/v1/admin/grok/oauth/refresh-token`、`POST /api/v1/admin/grok/oauth/create-from-oauth`（含 Grok SSO/OAuth 凭据）
  - `PUT /api/v1/admin/backups/image-storage`、`POST /api/v1/admin/backups/image-storage/test`（含对象存储 AccessKey/SecretKey）
  - `PUT /api/v1/admin/settings/web-search-emulation`、`POST /api/v1/admin/settings/web-search-emulation/test`（含搜索服务 API Key）
  - 原 CCAI 保留：`PUT /api/v1/admin/ops/ai-analysis/config`、`PUT /api/v1/admin/ops/email-notification/config`、`POST /api/v1/admin/upstream-wallets/:id/accounts`；移除不存在的 `/admin/content/*`。

---

## 5. 关键模块现状核实

### 5.1 LeaderLock 与周期任务（R22）
- 已存在：`backend/internal/service/leader_lock.go`（`LeaderLockCache` 接口）、`backend/internal/repository/leader_lock_cache.go`（Redis `SET NX` + Lua compare-delete，前缀 `leader:lock:`）、`backend/internal/repository/wire.go:183`（`NewLeaderLockCache` 已 wired）、`backend/internal/service/ops_advisory_lock.go:16`（`tryAcquireDBAdvisoryLock`）。
- 已接入 `LeaderLockCache` 的服务：`ClaudeResetCreditService`、`OpenAIQuotaAutoResetService`；Ops 侧 `OpsMetricsCollector`/`OpsCleanupService`/`OpsAlertEvaluatorService`/`OpsScheduledReportService`/`OpsAggregationService` 已有各自的 Redis+Advisory lock 实现。
- **尚未接入跨实例 LeaderLock 的目标周期任务**（V08 实施范围）：
  1. `DashboardAggregationService`（`backend/internal/service/dashboard_aggregation_service.go:52`）
  2. `PaymentOrderExpiryService`（`backend/internal/service/payment_order_expiry_service.go:21`）
  3. `SubscriptionExpiryService`（`backend/internal/service/subscription_expiry_service.go:26`）

### 5.2 注册域名限量与邮箱别名合并（R08）
- `backend/internal/repository/user_repo.go:47` 已有 `CreateWithRegistrationDomainLimit(ctx, userIn, limit)`，其内部顺序为：复用外层 Ent tx（`dbent.TxFromContext`）→ 若为 Postgres 且 domain 非空则 `pg_advisory_xact_lock(hashtext('registration-domain:' || domain))` → 计数校验 `limit` → `lockRepositoryScopedKeys(..., normalizedEmailUniquenessLockKey(userIn.Email))`。
- R08 合并方案：保留外层事务复用语义，在 `CreateWithEmailAliasGuardAndDomainLimit(ctx, userIn, limit)` 中固定锁序为 **`registration-domain:<domain>` → `email-alias:<identity>`（`emailAliasUniquenessLockKey`）→ `normalizedEmailUniquenessLockKey`**，防止并发注册同时触发域名限量与别名查重时产生死锁或绕过。

### 5.3 R12 前端 `SettingsView.vue` 嵌套区域保护
- `frontend/src/views/admin/SettingsView.vue:50-215` 是旧 Admin API Key 卡片；其中 **第 79–91 行** 嵌入了「注册域名限量」开关与数量输入（`form.registration_domain_limit_enabled` / `form.registration_domain_limit_per_domain`）。
- R12 替换旧 Admin API Key 卡片为 `AdminAccessKeysSettings.vue` 时，必须把第 79–91 行的「注册域名限量」完整移出到独立的注册设置卡片或保留区，严禁随旧卡片一并删除。

### 5.4 R14 内容审核本地能力保护清单
- `backend/internal/service/content_moderation.go:42`：`ContentModerationActionCyberPolicy = "cyber_policy"`（V07 新增的 cyber 策略硬阻断动作）。
- `backend/internal/service/content_moderation.go:50-52,166,275,2217`：`ContentModerationModelFilter`（`all` / `include` / `exclude`，含 `normalizeContentModerationModelFilter`、`cloneContentModerationModelFilter`）。
- R14 移植上游多引擎/关键词/代理/白名单/分组同步时，上述两项本地行为必须原样保留并纳入回归。

### 5.5 R16 `vue-i18n` v11 与前端构建/CI 现状
- `frontend/package.json:38`：`vue-i18n: "^11.4.18"`；`:74` 已有 `follow-redirects@<1.16.2: >=1.16.2`，缺 `decode-uri-component@<0.5.1: >=0.5.1`。
- `.github/workflows/backend-ci.yml:53`、`release.yml:68`、`security-scan.yml:44` 与 `Dockerfile:9` **均已是 Node 24**，无需再改 Node 20→24。
- `frontend/vite.config.ts:61` 与 `frontend/vitest.config.ts:9` 均残留 `__INTLIFY_JIT_COMPILATION__: true`，R16 须一并清理；两处 runtime alias（`vite.config.ts:55`、`vitest.config.ts:14`）保留。
- `frontend/src/` 中 `useI18n` 共 358 个文件，`createI18n` 共 **32 个文件**（`frontend/src/i18n/index.ts` + **31 个 `.spec.ts` 测试文件**），`te(` 非测试调用 3 处（`apiError.ts:59,111`、`DingTalkCallbackView.vue:775`）。

### 5.6 R22 OpenAI Fast `OpsClientBusinessLimitedReasonLocalPolicyDenied` 接入现状
- 常量已定义在 `backend/internal/service/ops_upstream_context.go:48`。
- 已接入调用点：`gateway.go:100,195`、`openai_reasoning_effort_policy.go:47`、`openai_gateway_grok_chat_bridge.go:666`、`antigravity_gateway_compat.go:232`、`openai_gateway_messages.go:329`。
- **尚未接入该标记的 OpenAI Fast 拒绝路径**（V08 R22 补齐目标）：
  1. `backend/internal/service/openai_gateway_service.go:3507,4246`（Responses / `writeOpenAIFastPolicyBlockedResponse`）
  2. `backend/internal/service/openai_gateway_chat_completions.go:306`（Chat Completions）
  3. `backend/internal/service/openai_gateway_chat_completions_raw.go:123`（raw Chat Completions）
  4. `backend/internal/service/openai_gateway_responses_chat_fallback.go:166`（Responses chat fallback）
  5. `backend/internal/service/openai_ws_forwarder.go:3314`（WS）
  6. `backend/internal/service/openai_ws_v2_passthrough_adapter.go:289,494,518`（WSv2 passthrough）

### 5.7 其他核正行号与事实
- `backend/internal/server/middleware/admin_auth.go`: `validateAdminAPIKey` 位于 `:121`、`validateJWTForAdmin` 位于 `:157`、`allowOpsRoleForAdminPath` 位于 `:194,:209-249`。
- `backend/internal/service/admin_service.go`: `CreateUser` 位于 `:856`（`:861` 硬编码 `RoleUser`），`UpdateUser` 位于 `:915`（`:930-932` 拒绝停用管理员）。
- `backend/internal/service/setting_service.go`: `GetAdminAPIKeyStatus` 位于 `:4284`、`GetAdminAPIKey` 位于 `:4308`。
- `backend/internal/service/domain_constants.go`: `SettingKeyAPIKeyACLTrustForwardedIP` 位于 `:174`、`SettingKeyAdminAPIKey` 位于 `:318`、`AdminAPIKeyPrefix` 位于 `:559`。
- `backend/internal/config/config.go`: `trustForwardedIPForAPIKeyACLLive` 位于 `:654-676`。
- `frontend/src/api/client.ts`: 仅存在 401 token 刷新 `_retry` 逻辑（`:153-183`），**不存在** 409 自动重试机制。
