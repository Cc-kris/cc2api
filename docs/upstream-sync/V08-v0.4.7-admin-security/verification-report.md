# V08 v0.4.7 后台安全加固：最终验收报告

## 1. 概览

- 基线：`main` v0.3.23（`c24128c34`），最大迁移 `291_account_spark_shadow_unique_fix_notx.sql`。
- 集成分支：`feat/v0.4.7-admin-security`，HEAD `891baf225`，相对 `main` 共 106 个提交（`git log main..HEAD --oneline`）。
- 任务卡：53 张，其中 51 张代码卡（V08-T01 至 V08-T16、T18 至 T52），2 张部署卡（V08-T17、V08-T53，无代码，见第 5 节）。
- 验证时间：2026-12-07。
- 验证环境：本地 worktree，`pnpm install --frozen-lockfile` 后执行前端门禁，Go 门禁直接执行。
- 本报告只记录验证结果。本报告没有 push、没有部署动作。生产仍为 v0.3.20。

## 2. 最终质量门禁

| 门禁 | 命令 | 结果 |
|---|---|---|
| 前端单测 | `pnpm exec vitest run`（在 `frontend/` 下） | Test Files 301 passed (301)，Tests 1901 passed (1901)（合入 `te` 统一回落与 `apiError.spec.ts` 后复跑） |
| 前端类型检查 | `pnpm typecheck` | 退出码 0，`vue-tsc --noEmit` 无错误 |
| 前端构建 | `pnpm build` | 退出码 0，`built in 12.40s`，有 chunk 体积告警（非失败） |
| CSP 检查 | `grep -c 'new Function'` / `grep -c 'eval('` 于 `backend/internal/web/dist/assets/vendor-i18n-56F5En6V.js` | `new Function` 出现 0 次，`eval(` 出现 0 次（升级到 vue-i18n 11.4.26 后重建的产物） |
| 后端编译 | `go build ./...`（在 `backend/` 下） | 退出码 0 |
| 后端单测（CI 同口径） | `go test -tags=unit ./... -count=1` | 全量包通过，无 FAIL |
| 后端集成测试（CI 同口径） | `go test -tags=integration ./... -count=1` | 全量包通过，无 FAIL |
| 后端静态检查 | `go vet -tags=unit ./...` | 退出码 0 |
| 前端 lint | `pnpm run lint:check` | 0 error，6 条既有 unused-var 警告 |
| 依赖漏洞门禁 | `pnpm audit --prod --audit-level=high` + `tools/check_pnpm_audit_exceptions.py` | 无 high/critical 生产依赖漏洞，`Audit exceptions validated.` |
| 页面级 e2e | `frontend/e2e/v042-ui/run.sh start` 后 `playwright test --config=playwright.v042.config.ts v08-ui` | 12/12 通过（desktop-zh 1440×900 与 mobile-en 390×844，真实迁移 300–311、隔离 PG/Redis 与 mock 上游）；截图见 `frontend/e2e/v042-ui/shots/{desktop-zh,mobile-en}/v08-ui-*.png` |

页面级 e2e（`frontend/e2e/v042-ui/specs/v08-ui.spec.ts`）覆盖：

1. `V08-UI-01` 安全与认证页：管理员访问密钥卡片显式渲染，旧全局 Key 兼容提示存在时展示（T13–T16）。
2. `V08-UI-02` 安全与认证页：面板接口限流卡片渲染，开关切换 → 保存后 `panel_rate_limit_settings` 落库 → 重载保留（T07）。
3. `V08-UI-03` 安全与认证页：邮箱黑名单弹窗添加 → 保存 → `registration_email_blacklist` 落库 → 重载仍在（T19–T20）。
4. `V08-UI-04` 审计日志页：触发 `admin.admin_api_key.read` 敏感读取后，页面列出该记录（`GET /api/v1/admin/settings/admin-api-key`），刷新后仍在（T03–T05）。
5. `V08-UI-05` 普通读取页（用户/审计/设置）不弹出 step-up 验证弹窗（T08–T09）。
6. `V08-UI-06` 注册页：通过 UI 加入黑名单的邮箱提交注册时显示「该邮箱不允许注册，请更换其他邮箱。」（T19–T20 端到端）。

隔离栈说明：`run.sh` 检测到残留容器时拒绝启动；本轮先执行 `run.sh stop` 清理 2026-12-06 遗留的 `v042-e2e-pg`/`v042-e2e-redis` 与 `.e2e-runtime`，再重新启动，结束后已 `stop`，未复用本机 3000 端口上的其它服务。

### 2.1 首轮全量门禁暴露并已修复的阻塞（`9cc4d6310`）

首轮只跑了 3 个指定包，复跑 CI 同口径的全量 `go test -tags=unit ./...` 与 `-tags=integration ./...` 后暴露 3 处阻塞，均已在 `9cc4d6310` 修复并复跑通过：

| 现象 | 根因 | 修复 |
|---|---|---|
| `TestGeminiV1BetaDigest_T69*` 5 个用例失败（"success must save the digest chain"）；main 上全绿 | T02 把 `gemini_v1beta_handler.go` 里摘要前缀 hash 的客户端 IP 从 `ip.GetClientIP` 换成 `middleware.SecurityClientIP`，后者优先读 `SessionBindingContext` 注入的会话指纹；测试未注入该指纹，导致保存时与查询时的 prefix hash 不一致 | 用例改为先 `service.WithSessionBinding` 注入同一 IP/UA，前缀 hash 两端一致；未改产品代码，T02 的 IP 统一语义保留 |
| `TestForwardEmbeddings_UsesAccountProxy`、`TestAnthropicChatFallbackAC102_RoutingGate` 失败（`lastProxyURL` 为空） | T39 在 5 个 OpenAI 服务文件里把 `account.Proxy != nil` 收紧为 `account.ProxyID != nil && account.Proxy != nil`，与 main 上既有写法不一致，测试构造的账号只有 Proxy、没有 ProxyID | 恢复原条件。代理归属快照仍由 `opsUpstreamProxyID`/`opsUpstreamProxyName` 独立计算；后者本就要求 `ProxyID`，因此安全语义不变 |
| `TestOpsOutputTPSDistribution` 失败（违反 `usage_logs_request_type_check`） | T38 的集成测试播种 `request_type=5`，而迁移 285 的 CHECK 只允许 0–4 | 改为只播种 `Unknown(0)` 作为白名单外样本；迁移约束不变 |
| `TestExchangeVertexServiceAccountTokenUsesProxy` panic（`http.RoundTripper is *servertiming.timingRoundTripper`） | T44 给 vertex token 客户端套了 Server-Timing 包装层，用例直接断言 `Transport.(*http.Transport)` | 用例先 `Unwrap()` 再断言，包装层本身不改 |

同批还修掉了两处前端门禁与依赖问题：`apiError.spec.ts` 未使用的 `en` 导入、`LogRetentionSelect.spec.ts` 的 stub 组件名 `Select` 触发 `vue/no-reserved-component-names`；以及把 `vue-i18n` 升到 11.4.26、`dompurify` 升到 3.5.1，清除 GHSA-9qc3-h48f-7h96（`sanitizeTranslatedHtml` 绕过）与 GHSA-hrxw-jjj6-2g2j（SAFE_FOR_TEMPLATES 绕过）两个 high 级生产依赖告警。

## 3. 逐卡记录

提交短 SHA 来自 `git log main..HEAD --format='%h %s'` 中按 `v08-Txx` 匹配的提交。主要文件取自 `git show --stat` 中改动行数最多的前 2 至 4 个文件，路径中的长目录已省略。

| 任务号 | 标题 | 提交 | 主要文件 |
|---|---|---|---|
| V08-T01 | 统一客户端 IP 解析核心 | bfc7976fa | `backend/internal/pkg/ip/ip_test.go`、`backend/internal/config/config_test.go`、`setting_service_update_test.go` |
| V08-T02 | IP 消费方切换（35 处调用点）和设置页 | 454a63d92 | `frontend/src/views/admin/SettingsView.vue`、`ops_error_logger_client_ip_test.go`、`setting_handler_forwarded_ip_test.go` |
| V08-T03 | 审计日志存储、服务与迁移 300 | 648c9aae3 | `backend/internal/repository/audit_log_repo.go`、`backend/internal/service/audit_log_service.go`、`audit_log_test.go` |
| V08-T04 | 审计中间件、CCAI/V06/V07 动作表与路由挂载 | a9b3443c7 | `backend/internal/server/middleware/audit_log.go`、`audit_log_test.go`、`audit_log_ccai_test.go` |
| V08-T05 | 审计日志管理接口、页面和清空 | 10b274ecb | `frontend/src/views/admin/AuditLogView.vue`、`audit_log_handler_test.go`、`AuditLogView.spec.ts` |
| V08-T06 | 会话 IP/UA 绑定 | 4687dc8be | `backend/internal/service/auth_service.go`、`session_binding_test.go` |
| V08-T07 | 面板 API 限流 | 68f6fe47d | `frontend/src/views/admin/SettingsView.vue`、`panel_rate_limit_test.go`、`setting_panel_rate_limit_test.go` |
| V08-T08 | step-up 后端：中间件、TOTP 授权与管理员密码验证 | 37e41ab44 | `backend/internal/server/middleware/step_up_test.go`、`setting_handler_stepup_switch_test.go`、`totp_verification_method_test.go` |
| V08-T09 | step-up 路由挂载（含图片存储）、预签名下载与前端弹窗 | 34a34762f | `frontend/src/components/auth/TotpStepUpDialog.vue`、`step_up_routes_test.go`、`BackupView.spec.ts` |
| V08-T10 | 用户角色管理与创建用户默认余额 | df6e15b59 | `admin_user_role_test.go`、`user_handler_role_stepup_test.go`、`UserEditModal.spec.ts` |
| V08-T11 | API Key 创建数量和频率限制 | 718a93e22 | `backend/internal/service/api_key_service.go`、`api_key_service_create_limit_test.go`、`api_key_create_count_test.go` |
| V08-T12 | 管理员 API Key 存储、鉴权与迁移 302 | 19d6ba5ef | `backend/internal/handler/admin/idempotency_helper.go` |
| V08-T13 | 权限目录登记全量管理路由（含 V06/V07）与覆盖测试 | 7124c7a3e | `backend/internal/server/routes/admin_access_catalog_coverage_test.go` |
| V08-T14 | 账户、分组范围的资源过滤与容量约束 | 929a22988 | `custom_admin_key_accounts.go`、`custom_admin_key_scope.go`、`custom_admin_key_codex_import_test.go` |
| V08-T15 | 旧全局 key 兼容开关 | 6878705c7 | `backend/internal/server/middleware/admin_auth.go`、`admin_auth_legacy_switch_test.go`、`setting_handler_legacy_key_test.go` |
| V08-T16 | 管理员 API Key 前端与注册域名限量区保留 | cd55bc984 | `frontend/src/components/admin/settings/AdminAccessKeysSettings.vue` |
| V08-T17 | 存量别名查重和处理（上线前） | 未找到提交 | 部署清单，见第 5 节 |
| V08-T18 | 别名归一查重（合并域名限量）与迁移 301 | 99e122864 | `backend/internal/repository/user_repo.go`、`user_repo_email_alias_test.go`、`auth_service_email_bind_test.go` |
| V08-T19 | 注册邮箱精确黑名单后端与目录同步 | 3aa3be7bb | `registration_email_blacklist.go`、`registration_email_blacklist_test.go`、`email_blacklist_handler_test.go` |
| V08-T20 | 黑名单编辑器前端 | a50accb68 | `RegistrationEmailBlacklistEditor.vue`、`RegistrationEmailBlacklistEditor.spec.ts`、`frontend/src/utils/registrationEmailBlacklist.ts` |
| V08-T21 | 腾讯天御验证码与 Turnstile 加载态 | b67705424 | `frontend/src/views/admin/SettingsView.vue`、`TencentCaptchaGate.spec.ts`、`auth_service_captcha_test.go` |
| V08-T22 | 阿里云验证码 2.0、三家互斥与 CSP | ca71388ed | `frontend/src/components/AliyunCaptchaWidget.vue`、`SettingsView.vue`、`aliyun_captcha_service_test.go` |
| V08-T23 | OAuth 启动验证门与钉钉/OIDC 对齐 | 4b33b7d2e | `frontend/src/views/auth/LoginView.vue`、`auth_oauth_captcha_start_test.go`、`auth-captcha-oauth-start.spec.ts` |
| V08-T24 | Passkey 后端、安全契约与迁移 303 | 81096665c | `backend/internal/service/passkey.go`、`backend/internal/handler/passkey_handler.go`、`backend/internal/repository/passkey_repo.go` |
| V08-T25 | Passkey 前端 | 9cd60c84e | `frontend/src/components/user/profile/ProfilePasskeyCard.vue`、`frontend/src/api/passkey.ts`、`passkey.spec.ts` |
| V08-T26 | 提示词审计存储、引擎、配置恢复与迁移 304/305 | 8455c96e1 | `backend/internal/securityaudit/prompt_snapshot.go`、`prompt_config_store.go`、`prompt_worker_test.go` |
| V08-T27 | 提示词审计网关挂点与 WS 同轮 allow 去重 | 43ec56756 | `backend/internal/handler/security_audit_helper.go`、`security_audit_errors.go`、`security_audit_helper_test.go` |
| V08-T28 | 提示词审计管理页、路由与目录同步 | 31bd55689 | `frontend/src/features/prompt-audit/PromptAuditView.vue`、`frontend/src/features/prompt-audit/types.ts`、`components.spec.ts` |
| V08-T29 | 内容审核：多引擎、关键词匹配器与迁移 306/307 | 592b68ce3 | `backend/internal/service/content_moderation.go`、`content_moderation_keyword_matcher.go`、`content_moderation_engines_test.go` |
| V08-T30 | 内容审核：经代理、提醒标签、白名单、管理员豁免、分组同步与页面 | d45601ac2 | `backend/internal/service/content_moderation.go`、`content_moderation_proxy_test.go`、`content_moderation_reminder_test.go` |
| V08-T31 | 内容审核运行时快照缓存与 WS 阻断异步日志测试 | d63d2913d | `backend/internal/service/content_moderation_runtime_cache.go`、`content_moderation.go`、`content_moderation_runtime_cache_test.go` |
| V08-T32 | 管理员保护、JWT 错误和跨标签刷新 | e5dbdb5c1 | `frontend/src/api/tokenRefresh.ts`、`tokenRefresh.spec.ts`、`client.spec.ts` |
| V08-T33 | 注册、邮箱绑定、OAuth 边界与默认配额快照事务隔离 | 3156895f2 | `auth_service_quota_tx_isolation_test.go`、`auth_linuxdo_oauth_test.go`、`RegisterView.spec.ts` |
| V08-T34 | API Key 数值校验、ACL 提示与分组不可用统计 | fe92d7c00 | `api_key_auth_test.go`、`api_key_auth_google_test.go`、`api_key_handler_validation_test.go` |
| V08-T35 | 审核尾部 system 边界与提示词审计即时唤醒 | 11e4dfad9 | `backend/internal/securityaudit/prompt_worker.go`、`prompt_worker_wake_test.go`、`content_moderation_input_test.go` |
| V08-T36 | 资料/TOTP/通知邮箱交互修复与 HelpTooltip 回归 | bae986328 | `ProfileIdentityBindingsSection.spec.ts`、`ProfileBalanceNotifyCard.spec.ts`、`Totp.errors.spec.ts` |
| V08-T37 | SMTP TLS/MIME 统一与运维定时报告邮件模板 | 7bd0a385d | `backend/internal/service/notification_email_service.go`、`ops_scheduled_report_service.go`、`email_service_smtp_test.go` |
| V08-T38 | Ops 指标聚合、Output TPS、全平台 Token 与迁移 308 | c3e3a7dd2 | `ops_repo_preagg_test.go`、`ops_repo_dashboard_integration_test.go`、`ops_metrics_collector_memory_test.go` |
| V08-T39 | Ops 错误归因、OpenAI Fast 本地策略拒单、SSE 状态采集与上游事件有界 JSON | af1fcf927 | `backend/internal/service/ops_upstream_context.go`、`ops_error_logger_t39_test.go`、`ops_upstream_context_test.go` |
| V08-T40 | Ops 系统日志与请求日志独立保留期及月分区清理任务 | fe5baa9e6 | `backend/internal/service/ops_cleanup_service.go`、`request_log_retention_test.go`、`ops_cleanup_overlay_test.go` |
| V08-T41 | Ops 实时账号 selective 统计与现有 LeaderLock 周期任务接入 | 87434c3ce | `ops_realtime_account_stats_test.go`、`leader_lock_test.go`、`account_repo_ops_stats_test.go` |
| V08-T42 | Ops 看板图表、错误与请求详情弹窗、告警与窄屏卡片响应式 | 090f4b8a4 | `OpsSettingsDialog.loading.spec.ts`、`OpsRequestDetailsModal.spec.ts`、`OpsErrorDetailModal.spec.ts` |
| V08-T43 | BaseDialog 复位、首屏品牌注入、法律页骨架与侧栏导航细节 | 23b88592a | `frontend/src/components/layout/__tests__/AppSidebar.spec.ts` |
| V08-T44 | Server-Timing 跨栈观测子系统 | 339aad7ea | `backend/internal/pkg/servertiming/collector.go`、`backend/internal/repository/server_timing_sql.go`、`server_timing_test.go` |
| V08-T45 | 设置部分 PUT 与敏感/指针字段保留 | d1f0a83d3 | `backend/internal/handler/admin/setting_handler.go`、`setting_service_partial_update_test.go`、`setting_handler_partial_payload_test.go` |
| V08-T46 | 简易模式启动自检与 4 份 Docker Compose 配置对齐 | 7d74c6cdf | `simple_mode_startup_test.go`、`docker-compose-simple-mode-env-test.sh`、`config_test.go` |
| V08-T47 | Passkey 部署提示、审计保留回退、提示词批量删除与风控状态小修 | 423ecb40b | `frontend/src/views/admin/SettingsView.vue`、`SettingsView.spec.ts`、`frontend/src/i18n/locales/zh.ts` |
| V08-T48 | API Key 鉴权失效 outbox、触发器、worker、负缓存与迁移 309 | f461d8434 | `backend/internal/service/auth_cache_invalidation_outbox.go`、`auth_cache_invalidation_outbox_test.go`、`309_auth_cache_invalidation_outbox.sql` |
| V08-T49 | 单用户/API Key 事务内 tombstone 软删与外层事务复用 | bb981fc75 | `admin_service_delete_test.go`、`user_repo_delete_atomicity_unit_test.go`、`user_repo_delete_atomicity_integration_test.go` |
| V08-T50 | 无效鉴权 16 分片限流、HTTP/Body 上限、UTF-8 清洗与 Ops 健康视图 | 16545a395 | `frontend/src/views/admin/ops/components/OpsSystemLogTable.vue` |
| V08-T51 | Ops 系统日志筛选、有效 Key 前缀/早退归因与迁移 310/311 | dff3dde97 | `backend/internal/handler/ops_error_logger.go`、`api_key_auth_ops_fallback_test.go`、`OpsSystemLogTable.spec.ts` |
| V08-T52 | vue-i18n v11 基线兼容审计与测试收口 | b484068c4 | `frontend/src/i18n/locales/ru.ts`、`fr.ts`、`de.ts` |
| V08-T53 | 发布、灰度、迁移顺序核对与兼容期跟进 | 未找到提交 | 部署清单，见第 5 节 |

## 4. 安全终态核对

| # | 检查项 | 命令 | 结果 |
|---|---|---|---|
| ① | 无 `deleted_api_key_audits` 表或迁移 | `rg -n 'deleted_api_key_audits' backend --glob '!**/*_test.go'` | 无输出，即无匹配。通过 |
| ② | 无 `ops_ingress_reject` 表或页面 | `rg -n -i 'ops_ingress_reject' backend frontend/src` | 唯一匹配为 `backend/migrations/v08_t48_auth_cache_invalidation_outbox_migration_test.go:43`，该行是禁止字符串列表，用于断言 309 迁移不含此表。通过 |
| ③ | 新增 `/api/v1/admin/*` 路由均登记在 catalog 或 `fullAccessOnlyRoutes` | `go test ./internal/server/routes -run 'AdminAccess\|Catalog\|Coverage' -count=1` | `ok`，`TestAdminAccessCatalogCoversAllAdminRoutes` 与 `TestScopedAdminCCAIRouteEnforcement` 通过。用字符串 diff 做的粗略比对噪声大（残留具体 ID 等），不作为依据，以测试结果为准 |
| ④ | i18n 仍为单文件 `locales/{zh,en,de,fr,ru}.ts`，且 de/fr/ru 与 en 用户侧键一致 | `ls frontend/src/i18n/locales/`；`pnpm exec vitest run src/i18n/__tests__/userLocaleParity.spec.ts` | 目录下为 de.ts、en.ts、fr.ts、ru.ts、zh.ts；parity spec 1 文件、3 用例全部通过 |

## 5. 上线前人工清单

### 5.1 V08-T17：存量别名查重（上线前）

在生产只读副本运行 tech-design 3.9 的两段 SQL。第一段找出同一收件箱身份下的多个活跃账号；第二段把第一段结果存入临时表 `alias_dups(identity, user_id)` 后，附上活动量供人工判断。

```sql
-- 1) 找出同一收件箱身份下的多个活跃账号
WITH base AS (
  SELECT id, email, role, status, balance, created_at,
         lower(trim(email)) AS e
  FROM users
  WHERE deleted_at IS NULL
), parts AS (
  SELECT *, split_part(e, '@', 1) AS l0,
         rtrim(substr(e, strpos(e, '@') + 1), '.') AS d0
  FROM base
  WHERE strpos(e, '@') > 1 AND e NOT LIKE '%@%@%'
), plus AS (
  SELECT *, CASE WHEN strpos(l0, '+') > 1 THEN left(l0, strpos(l0, '+') - 1) ELSE l0 END AS l1
  FROM parts
), ident AS (
  SELECT *, CASE
           WHEN d0 IN ('gmail.com', 'googlemail.com')
             THEN coalesce(nullif(replace(l1, '.', ''), ''), l1) || '@gmail.com'
           ELSE l1 || '@' || d0
         END AS identity
  FROM plus
)
SELECT identity,
       count(*)                                   AS accounts,
       array_agg(id ORDER BY created_at, id)      AS user_ids,
       array_agg(email ORDER BY created_at, id)   AS emails,
       bool_or(role = 'admin')                    AS has_admin
FROM ident
GROUP BY identity
HAVING count(*) > 1
ORDER BY accounts DESC, identity;
```

```sql
-- 2) 给每个重复账号附上活动量，供人工判断（把上一步结果放进临时表 alias_dups(identity, user_id)）
SELECT d.identity, u.id, u.email, u.role, u.status, u.balance, u.created_at,
       (SELECT count(*) FROM usage_logs ul WHERE ul.user_id = u.id)        AS usage_rows,
       (SELECT count(*) FROM api_keys k WHERE k.user_id = u.id AND k.deleted_at IS NULL) AS api_keys,
       (SELECT count(*) FROM payment_orders po WHERE po.user_id = u.id)    AS orders
FROM alias_dups d JOIN users u ON u.id = d.user_id
ORDER BY d.identity, u.created_at, u.id;
```

处理规则（来自 tech-design 3.9）：

1. 不删除、不合并、不改邮箱。只允许「禁用」和「打标签」，可回退。
2. 组内有管理员或运维角色：整组只打标签 `alias-dup-review`，不禁用，人工处理。
3. 组内账号有付费订单或余额来自充值：保留，打标签。
4. 组内最早注册的账号保留。其余账号同时满足「无付费订单、usage 只消耗赠额、创建时间在最早账号之后」时判为刷号，经运营确认后用 `POST /admin/users/batch`（`action=disable`）禁用。该接口会进审计日志，因此须在 T04 审计上线后执行。
5. 其余情况打标签，留给运营。
6. 查询结果和处理清单存档到发布记录，上线后第 1、4 周各复查一次新增重复（应为 0）。

交付物：处理清单需经运营签字。通过用例 V08-AC37 需在 T18 的集成测试中验证 SQL 与函数一致。

### 5.2 V08-T53：发布、灰度与迁移顺序

前置条件与顺序：

1. 生产从 v0.3.20 升级到 v0.3.23，并完成 V07 迁移 `283–291`。这是 V08 迁移 `300–311` 的硬前置。
2. 完成 acceptance 第 4 节检查清单（见 5.3）。
3. 发布 V08，迁移 300–311 自动执行。301 与 311 为非事务迁移（`_notx`），308 至 310 为普通事务。309 的触发器与 outbox 需验证多实例收敛。

灰度顺序：

1. 第 1 天：观察审计写入。
2. 第 3 天：开启面板限流。
3. 所有管理员启用 TOTP 后，开启 step-up。
4. 视情况开启会话绑定。

回滚：回滚前先关闭 step-up、会话绑定、面板限流。兼容期内不删除旧全局 key。

兼容期跟进：

- 每周查看审计中的旧 key 使用来源，推动替换。
- V09 待办：`admin_api_key_legacy_enabled` 默认值改为 false。
- V10 待办：删除旧 key 代码和设置行。

### 5.3 acceptance 第 4 节检查清单（上线前）

- [ ] 生产已升级至 v0.3.23 并完成 V07 迁移 `283–291`
- [ ] tech-design 3.9 查重 SQL 已在只读副本运行，结果存档，处理清单经运营确认
- [ ] 迁移 300–311 已在生产快照演练通过，301 执行时长已记录，308 的两列和再聚合结果已核对，309 触发器/outbox 多实例收敛已验证，310/311 的日志筛选和索引自愈已验证
- [ ] 确认迁移目录中 300–319 没有被其它分支占用
- [ ] 所有新开关为默认值；`admin_api_key_legacy_enabled=true`
- [ ] 已通知使用 `x-api-key: admin-...` 的脚本维护者（使用者可查 Nginx 日志或上线后查审计）
- [ ] 所有管理员已启用 TOTP（开启 step-up 前必须）
- [ ] 反代部署已确认「信任转发 IP」和 `server.trusted_proxies` 配置
- [ ] 前端构建机、CI 与 Dockerfile 已核验保持 Node 24（满足 ≥ 22）
- [ ] 新 Go 依赖已通过 `govulncheck`
- [ ] 审计表磁盘已预估：按日均后台写请求数 × 180 天

### 5.4 acceptance 第 5 节观察项（上线后）

| 指标 / 日志 | 期望 | 观察期 |
|---|---|---|
| `audit_logs` 每小时写入量、审计队列丢弃日志 | 有写入，丢弃为 0 | 7 天 |
| 审计中 `auth_method=admin_api_key_legacy` 的调用来源 | 逐步降为 0 | 兼容期全程，每周看 |
| `admin.api_key.request` 中 `denial_reason=permission_denied` | 只出现在预期的越权测试 | 14 天 |
| 429 `PANEL_RATE_LIMITED` 数量（开限流后） | 每天个位数，不涉及正常用户 | 开启后 7 天 |
| 401 `SESSION_BINDING_MISMATCH`（开绑定后） | 用户投诉为 0 | 开启后 7 天 |
| 403 `STEP_UP_*` | 只出现在敏感操作 | 开启后 7 天 |
| 注册失败中「邮箱已注册」占比 | 上升后稳定 | 14 天 |
| 别名重复新增（每周跑查重 SQL） | 0 | 上线后第 1、4 周 |
| 网关 p99 延迟（R13 开启前后） | 关闭时无变化 | 7 天 |
| 前端 console 中 `[intlify]` 告警 | 无新增 | 7 天 |
| outbox 最老延迟/最大 attempts、订阅 connected、lookup rejected、无效鉴权 blocked | 无持续积压；断线可恢复；正常有效请求不过载、不误限 | 14 天 |

## 6. 残余风险

1. **旧全局 key 兼容期**（T15）：`admin_api_key_legacy_enabled` 默认 true，旧 key 在兼容期内仍可用。V09 改默认值、V10 删除代码前，旧 key 持有者仍有后台权限。
2. **`_notx` 迁移不在事务内**（T18 的 301、T51 的 311）：tasks.md 记录 311 会先清理同名 INVALID 索引再并发建索引（自愈）。301 的执行时长须在演练中记录（acceptance 第 4 节）。本报告未核实这两个迁移的回滚路径。
3. **309 触发器与 outbox**（T48）：回滚前须先停 worker（tasks.md 原文风险项）。多实例收敛须在上线前验证（acceptance 第 4 节）。
4. **浏览器回退不能绕过 Turnstile 票据的服务端一次性消费**（T23，tasks.md 原文风险项）。
5. **vue-i18n v11 的 `te` 只查当前 locale**（T52）：已按 T52 卡统一回落策略收口——`frontend/src/utils/apiError.ts` 导出 `hasI18nKey(te, key)`（`te(key) || te(key, 'en')`），`apiError.ts` 两处、`DingTalkCallbackView.vue`、`AdminAccessKeysSettings.vue`、`useAdminAccessKeyPermissions.ts`、`UsersView.vue` 全部改用该辅助函数；新增 `src/utils/__tests__/apiError.spec.ts`（4 用例）覆盖 de 下仅 en 存在的 key 回落。后续新增 `te` 守卫必须复用 `hasI18nKey`。
6. **内容审核与提示词审计的热路径**（T31、T35）：审计在 WS 阻断路径上运行，异步日志队列满时丢弃并打错误日志，不阻塞请求。丢弃量需纳入 5.4 的观察项。
7. **运维角色也要过 step-up**（T09，tasks.md 原文风险项）：上线通知须写明运维账号需启用 TOTP。
8. **别名查重的禁用须经运营确认**（T17）：SQL 只读，禁用动作需运营签字，且须在审计日志上线后执行（tasks.md 原文风险项）。
9. **`govulncheck` 未在本机跑通**：本机访问 `proxy.golang.org` 超时，无法安装/运行 `golang.org/x/vuln`。CI 的 `backend-security` job 会在 push 时跑；这是一条未在本地验证的门禁，不要当成已通过。前端 `pnpm audit` 生产依赖已复查为无 high/critical。
10. **Gemini 摘要前缀 hash 依赖会话指纹**（T02）：前缀 hash 用 `middleware.SecurityClientIP`，该函数优先取 `SessionBindingContext` 注入的 IP；若将来某个入口没挂该中间件，hash 会退化为 `server.trusted_proxies` 链取值，与历史绑定可能不一致，导致一次性的会话回落。上线后观察 `gemini.digest_fallback_matched` 日志比例可发现异常。

## 7. 本报告的边界

本报告记录的是集成分支 `feat/v0.4.7-admin-security` 在本地 worktree 的验证结果。没有 push、没有部署到生产，生产仍为 v0.3.20。第 2 节的门禁只是本机执行结果；push 后仍以 CI 的 `test`/`frontend`/`golangci-lint`/`security-scan` 四个 job 为准，其中 `govulncheck` 与 `golangci-lint` 本机未执行（见第 6 节第 9 条）。
