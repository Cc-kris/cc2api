# V08（v0.4.7）后台安全加固 技术方案

## 1. 实施方式
- 基线：以 `main` v0.3.23（`c24128c34`，V07 已完成，最大迁移 `291_account_spark_shadow_unique_fix_notx.sql`，详见 `baseline-audit.md`）为代码起点。生产当前运行 v0.3.20（最大迁移 `282`），上线 V08 前须先完成 V07 迁移 `283–291`。不得从独立内容中心分支（`feat/content-v04`）切分支，每个需求一组提交，按依赖顺序合入。
- 方式：全部手工移植。CCAI 从没 git 合并过上游，上游这些提交改到的 `backend/internal/server/routes/admin.go`、`backend/internal/server/router.go`、`backend/cmd/server/wire_gen.go`、`frontend/src/views/admin/SettingsView.vue`、i18n 文件和本地分叉严重，cherry-pick 冲突面比手改大。上游的独立新文件（`backend/internal/server/middleware/{audit_log,step_up,session_binding,panel_rate_limit}*.go`、`backend/internal/pkg/adminaccess/*`、`backend/internal/service/{registration_email_alias,registration_email_blacklist,custom_admin_key}*.go`）整文件拷贝后改 import 和接线。
- i18n：上游已拆成 `frontend/src/i18n/locales/zh/admin/*.ts` 多文件，CCAI 仍是单文件 `frontend/src/i18n/locales/{zh,en}.ts`（另有 de/fr/ru）。所有前端文案都并进单文件，de/fr/ru 先回落英文。
- 建议提交顺序（和任务卡一致）：
  1. 真实 IP（R01）
  2. 审计日志存储与中间件（R03），会话绑定（R04），面板限流（R02）
  3. step-up（R05），角色管理（R06）
  4. 管理员 API Key（R12）：存储、鉴权、权限目录（461 条路由全覆盖）、兼容开关、前端
  5. 别名归一（R08），然后黑名单（R09）；API Key 创建限制（R07）可随时插入
  6. 人机验证 + 钉钉/OIDC 对齐（R10、R15），Passkey（R11）
  7. 提示词审计（R13），内容审核增强（R14）
  8. 边界修复与 Ops/Server-Timing/鉴权可靠性/系统日志筛选（R17–R25）
  9. vue-i18n v11 发布基线兼容审计（R16）单独一个 PR，放在其它前端改动全部合入之后

## 2. 代码落点
| 需求 ID | CCAI 文件（改动点） | 上游提交和对应文件 | 移植方式 |
|---|---|---|---|
| R01 | `backend/internal/pkg/ip/ip.go`（加 `SetForwardedIPSettings`、`GetSecurityClientIP`、自定义头解析）；`backend/internal/config/config.go:654-676`（`ForwardedClientIPSettings`）；`backend/internal/service/domain_constants.go:174`（加 `forwarded_client_ip_headers`）；`backend/internal/server/middleware/api_key_auth.go:93-95`、`api_key_auth_google.go`、`logger.go:35`；`backend/internal/handler/ops_error_logger.go:916,1113,1240`；`backend/internal/handler/auth_handler.go:177,209,236,599` 及全部 35 处非测试 `ip.GetClientIP` | 7c48f9a85、732aeef88、6e2ba0e4c、496005d68、041db5d82、f72958d53；上游 `backend/internal/pkg/ip/ip.go:20-175`、`backend/internal/config/config.go:781-828` | 手工移植 |
| R02 | 新增 `backend/internal/server/middleware/panel_rate_limit.go`、`backend/internal/service/setting_panel_rate_limit.go`；改 `backend/internal/middleware/rate_limiter.go`、`backend/internal/server/routes/{admin,auth,user,payment}.go`、`backend/internal/server/router.go`、`backend/internal/handler/admin/setting_handler*.go`；前端 `frontend/src/views/admin/SettingsView.vue`、`frontend/src/api/admin/settings.ts` | fead4c7ec | 整文件拷贝 + 改接线 |
| R03 | 新增 `backend/internal/server/middleware/audit_log.go`、`backend/internal/service/audit_log.go`、`backend/internal/service/audit_log_service.go`、`backend/internal/repository/audit_log_repo.go`、`backend/internal/handler/admin/audit_log_handler.go`、迁移 300；改 `backend/cmd/server/wire.go`、`backend/cmd/server/wire_gen.go`、`backend/internal/server/http.go`、`backend/internal/server/router.go`、`backend/internal/server/routes/{admin,auth,user,payment}.go`、Passkey finish actor/auth_method；前端 `frontend/src/views/admin/AuditLogView.vue`、`frontend/src/api/admin/audit.ts`、`frontend/src/router/index.ts`、`frontend/src/components/layout/AppSidebar.vue` | 0ddd58aaf、35748d8c51bf80eef86df0e874b8c695a9c2d925、2de6ccb0716d72bb545d86cc31763666246d830d、a1af03196、7c48f9a85、4158e73b3；上游 `backend/internal/server/middleware/audit_log.go:113-162`、`backend/internal/service/audit_log_service.go:52-214` | 整文件拷贝 + 补 CCAI 与 V06/V07 动作/omit 表、有界 body 回填和敏感键权威表；审计页用本地表格布局、Ops 时间范围和 TOTP 状态预检 |
| R04 | 新增 `backend/internal/server/middleware/session_binding.go`；改 `backend/internal/service/auth_service.go`（`JWTClaims` 加 `sid`、`bnd`，`GenerateTokenPair:1479`、refresh 校验）、`backend/internal/server/middleware/jwt_auth.go`、`backend/internal/server/middleware/admin_auth.go:157-205` | 0ddd58aaf、7c48f9a85；上游 `backend/internal/service/auth_service.go:60-68,1714,1804,1884` | 手工移植 |
| R05 | 新增 `backend/internal/server/middleware/step_up.go`；改 `backend/internal/handler/totp_handler.go`（加 `StepUp`）、`backend/internal/service/totp_service.go`（`VerifyStepUp`）、`backend/internal/repository/totp_cache.go`、`backend/internal/server/routes/user.go`（`/user/totp/step-up`）、`backend/internal/server/routes/admin.go` 的 settings/backup（含 `PUT /backups/image-storage`）/data-management/accounts/proxies/finance/redeem/ops 路由；前端 `frontend/src/composables/useStepUp.ts`、`frontend/src/components/auth/TotpStepUpDialog.vue`、`frontend/src/api/client.ts` 拦截器、Backup/Accounts 下载和取消；S3 预签名 attachment | 0ddd58aaf、35748d8c5、c64145312、2de6ccb0716d72bb545d86cc31763666246d830d；上游 `backend/internal/server/middleware/step_up.go`、`backend/internal/server/routes/admin.go:421,529,587-673` | 拷贝中间件，路由逐条挂；统一取消 sentinel 和同页下载 |
| R06 | `backend/internal/service/admin_service.go:856-861`（创建）和 `:915-935`（更新）；`backend/internal/handler/admin/user_handler.go`（DTO 加 role、创建余额可空和 step-up）；前端 `frontend/src/components/admin/user/UserCreateModal.vue`、`frontend/src/components/admin/user/UserEditModal.vue` | 7918b1a9c、35748d8c5、0560340bd4c748c436053febd9009674301ecfb2；上游 `backend/internal/service/admin_user.go:108-180`、`backend/internal/handler/admin/user_handler.go:62-82,289-367` | 手工移植，角色集合合并本地；区分创建余额省略与显式 0 |
| R07 | `backend/internal/config/config.go`（`APIKeyCreateConfig`）、`backend/internal/service/api_key_service.go:330`（`Create`）、`backend/internal/repository/api_key_cache.go`、`deploy/config.example.yaml` | 9ecb34082；上游 `backend/internal/service/api_key_service.go:34,447-466`、`backend/internal/config/config.go:1811-1816,2869-2873` | 手工移植 |
| R08 | 新增 `backend/internal/service/registration_email_alias.go`、迁移 301；改 `backend/internal/repository/user_repo.go:47`（合并既有 `CreateWithRegistrationDomainLimit` 为 `CreateWithEmailAliasGuardAndDomainLimit`，加 `ExistsByEmailAlias`、`UpdateEmailWithAliasGuard`、`emailAliasUniquenessLockKey`）、`backend/internal/service/auth_service.go:190,298,339`、`backend/internal/service/auth_oauth_email_flow.go:135,217`、`backend/internal/service/user_service.go:428` | b6f927751、bc3acd6e2 | 整文件拷贝 + 合并域名限量锁序与调用点 |
| R09 | 新增 `backend/internal/service/registration_email_blacklist.go`、`backend/internal/service/admin_user_email_blacklist.go`、`backend/internal/repository/user_repo_email_blacklist.go`、`backend/internal/handler/admin/setting_handler_email_blacklist.go`、`backend/internal/handler/admin/user_handler_email_blacklist.go`；前端 `frontend/src/components/admin/settings/RegistrationEmailBlacklistEditor.vue`、`frontend/src/utils/registrationEmailBlacklist.ts` | 721dfb282 | 整文件拷贝 |
| R10、R15 | 新增 `backend/internal/repository/tencent_captcha_service.go`、`backend/internal/repository/aliyun_captcha_verifier.go`、`backend/internal/service/aliyun_captcha_service.go`、`backend/internal/handler/auth_oauth_captcha_start.go`；改 `backend/internal/service/auth_service.go`、`backend/internal/service/setting_*`、`backend/internal/server/middleware/security_headers.go`、`backend/internal/handler/auth_{dingtalk,oidc,linuxdo,wechat,email}_oauth.go`、`backend/go.mod`；前端 `frontend/src/components/AliyunCaptchaWidget.vue`、腾讯/Turnstile 组件 | e592c5f9e、26e0a8932、8e102b3a0、a16070ccf | 手工移植 |
| R11 | 新增 `backend/internal/handler/passkey_handler.go`、`backend/internal/service/passkey.go`、`backend/internal/repository/passkey_repo.go`、`backend/internal/repository/passkey_session_store.go`、迁移 303；改 `backend/internal/config/config.go`（webauthn）、`backend/internal/server/routes/{auth,user}.go`、公开设置；finish body limit/actor/auth_method 和 BackupState；ProfilePasskeyCard | 2e432173f、38ef8dc06、4158e73b3、acad7f1a0 | 整文件拷贝 + 安全契约 + 禁用状态竞态 |
| R12 | 新增 `backend/internal/pkg/adminaccess/{catalog,policy}.go`、`backend/internal/service/custom_admin_key*.go`、`backend/internal/repository/custom_admin_key*.go`、`backend/internal/handler/admin/custom_admin_key*.go`、`backend/internal/server/routes/custom_admin_keys.go`、迁移 302；改 `backend/internal/server/middleware/admin_auth.go:49-58,121-156`；前端 `frontend/src/components/admin/settings/AdminAccessKeysSettings.vue`、`frontend/src/composables/useAdminAccessKeyPermissions.ts`，替换 `frontend/src/views/admin/SettingsView.vue:50-215` 旧卡片并完整移出保留 `:79-91` 注册域名限量区 | e445cc3e2、194d69e63、ff0429651；上游 `backend/internal/server/middleware/admin_auth.go:50-58,234-280`、`backend/internal/pkg/adminaccess/catalog.go` | 整文件拷贝 + 461 条路由全量目录/fullAccessOnly 登记 |
| R13 | 新增 `backend/internal/securityaudit/`、迁移 304、305；网关 handler 挂审计钩子及 WS turn/dedupe/logging；前端提示词审计页/EndpointPool/blocking scope | d11bdb13f、0f7f8a317、df9d9e2e4032128c994ac6aa09c28a8cb9eef623、d74e669a23cb6819f3aeacf73e7b471bfe405948、2d9920ba7dfe516ceec4c2c6d51c2e055619160e、fc495e087d8d68a4b76f5ea9df22c1b1a159b602、ac685ccaf、bfbe113f5、f6aa9dc3c、c418fd522f429e80c5606d90393d7da601ca30d5 | 整包拷贝，含配置降级恢复、全角色/窄阻断快照、SSRF/隐私边界、Qwen 兼容、日志防抖和同轮成功 allow 去重 |
| R14 | `backend/internal/service/content_moderation*.go`（补 engines、keyword_matcher、proxy、reminder、allowlist、自动封禁管理员豁免、分组删除清理与配置锁序，保留 `ContentModerationActionCyberPolicy` 与 `ModelFilter`）、迁移 306、307；前端 `frontend/src/views/admin/RiskControlView.vue`；WS 阻断异步日志测试 | 815bc6c9b、783a0a983、c40a74d983、27de27ac6496e647c59866d9ba57de61ac356771、6010c3cca989c8a6b6d68ee0e11c9d56e6976cda 及 v0.1.140–v0.2.16 相关提交 | 手工移植，跳过 typesafe；Eventually 等待日志但不延长产品阻断 |
| R16 | `frontend/package.json:38,74`、`frontend/pnpm-lock.yaml`、`frontend/vite.config.ts:55-61`、`frontend/vitest.config.ts:9-14`、测试 spec（CI 与 Dockerfile 已是 Node 24 仅核验） | d851a3847 | 审计与配置收口 |
| R17 | admin user service/handler、JWT middleware、前端 `tokenRefresh.ts` 和 client | 88d9c43b3、781a02aea、38081ef72 | 错误契约 + Web Lock |
| R18 | 邮箱绑定/后缀校验、Linux DO 回调和前端补全、注册确认、auth service 错误传播；新建 `backend/ent/tx_context.go` 与 `snapshotPlatformQuotaDefaults` | ecedc7c8d、260fda19b、aea2950b1、017cc62e4、82576e0a3、185f9c992000b69dc6441871a8a7c86e1be054a6 | 手工移植完整流程；默认配额 best-effort 快照脱离事务，无迁移（260 已删约束） |
| R19 | API Key 输入校验、ACL 错误、Google/标准鉴权统计标记 | f5c108c83、56c62c59c、00eb3abbe、bd1e98ec2 | 共用校验与统计口径 |
| R20 | `backend/internal/service/content_moderation_input.go`；`backend/internal/securityaudit/prompt_enqueue.go`、`backend/internal/securityaudit/prompt_service.go`、`backend/internal/securityaudit/prompt_worker.go` | 66843cc95、390ba9905 | 输入选择修复 + 入队唤醒 |
| R21 | 资料/TOTP/通知邮箱组件、邮件服务/模板/SMTP 设置测试接口、`frontend/src/components/common/HelpTooltip.vue` 及 spec | R21 所列提交及 de27905e88aa291acd2a292e2b439bce3de0f118 | 竞态/生命周期/MIME 与 hover 往返保持；只取 tooltip 差异，不重复上游 ID |
| R22 | `backend/internal/repository/ops_repo_dashboard.go`、`backend/internal/repository/ops_repo_openai_token_stats.go`、`backend/internal/repository/ops_repo_preagg.go`、`backend/internal/service/ops_dashboard_models.go`、Ops runtime/retention repo/service、分区删除键、迁移 308；`backend/internal/repository/account_repo.go`/`backend/internal/service/ops_concurrency.go`/实时 handler；复用已有 `backend/internal/service/leader_lock.go` 与 `backend/internal/repository/leader_lock_cache.go` 接入 `DashboardAggregationService`/`PaymentOrderExpiryService`/`SubscriptionExpiryService`；补齐 OpenAI Fast 6 处 `OpsClientBusinessLimitedReasonLocalPolicyDenied`；前端 OpsErrorDetailModal/Dashboard、LogRetentionSelect、分布/趋势/吞吐图、Header/Skeleton/OpenAITokenStats 和五个窄屏组件 | R22 所列提交及 1817a8428a、1035a4daf0、69b4654510、6582260bc860f6f8e03f20baea687e318941d582、3f2ef6046844554aca25a85314b2052cbdf43486、362f9e77bf189a17ff12970b6dee6332a4f9fefb | 补指标/样本权重、保留策略、selective stats、复用 leader lock 与呈现，保留接口与本地结构 |
| R23 | SettingsView、设置 handler/omission/cache、简易模式 config/bootstrap/compose、admin user/API Key repo（`deleteWithTombstone` 复用外层 tx）/cache、审计保留输入、prompt-audit 配置/批量删除、风控状态 i18n；新增 `backend/internal/pkg/servertiming/`、`backend/internal/server/middleware/server_timing.go`、`backend/internal/repository/server_timing_{sql,redis}.go`，改 config/CORS/router/HTTP client 和前端 API marker | R23 所列提交及 68aa26477、0b5903d45、705fe7d880（结合 b92bbf029） | 小交互、启动/事务/部分写、配置日志与默认关闭观测统一回归 |
| R24 | 新增 `backend/internal/service/auth_cache_invalidation_outbox.go`、`backend/internal/service/invalid_auth_abuse_limiter.go`、`backend/internal/repository/auth_cache_invalidation_outbox_repo.go`、迁移 309；改 `backend/internal/service/api_key_{service,auth_cache_impl}.go`、`backend/internal/repository/{api_key_cache,api_key_repo,user_repo}.go`（`deleteWithTombstone`）、标准/Google auth、HTTP server、request metadata、gateway routes、Ops 健康 handler | b92bbf029，上游 `backend/migrations/184_auth_cache_invalidation_outbox.sql` 及鉴权/入口文件 | 采纳 b92bbf029 安全终态（不建 deleted_api_key_audits/ops_ingress_reject*），按本地 schema/IP/审计手工移植 |
| R25 | `backend/internal/service/ops_system_log_sink.go`、`backend/internal/repository/ops_repo.go`、`backend/internal/handler/admin/ops_system_log_handler.go`、`backend/internal/handler/ops_error_logger.go`、`backend/internal/server/middleware/{api_key_auth,api_key_auth_google}.go`（`ContextKeyOpsFallbackAPIKey`）、迁移 310/311；前端 Ops 系统日志筛选与错误详情 Key 前缀展示、i18n | 2c2e50ba5、bad87ff53、ddf063352（仅有效 Key 8 位前缀与早退归因）、0f2ec134b；上游迁移 175、175a、154、155、147 | 手工移植系统日志 host/api_key_id 筛选与有效 Key 8 位前缀/早退归因；采纳 b92bbf029 不做已删明文 Key 留存与反查 |

## 3. 逐项设计

### 3.1 R01 客户端真实 IP
现状：`backend/internal/pkg/ip/ip.go` 只有 `GetClientIP`（无条件信任 CF-Connecting-IP、X-Real-IP、XFF）和 `GetTrustedClientIP`（Gin 可信代理链）。API Key 鉴权按 `cfg.TrustForwardedIPForAPIKeyACL()` 二选一（`backend/internal/server/middleware/api_key_auth.go:93-95`），开关已持久化在 `api_key_acl_trust_forwarded_ip`（`backend/internal/service/domain_constants.go:174`，来自上游 08c8c67df，已移植）。其它地方直接用 `GetClientIP`，非测试代码共 **35 处**（全量文件与行号清单见 `baseline-audit.md` §3）。
上游做法：`ForwardedClientIPSettings{TrustForwardedIP, Headers}` 用 atomic 指针热更新；全局中间件 `SessionBindingContext(cfg)` 每个请求调 `ip.SetForwardedIPSettings` 写进 gin context，再用 `ip.GetSecurityClientIP` 算一次 IP 放进 request context；所有安全消费方经 `middleware.SecurityClientIP(c)` 取值。开关开启时先按自定义头（有序），再走旧的 CF/X-Real-IP/XFF。
落地：
- 拷贝上游 `ip.go` 的 `SetForwardedIPSettings`、`requestForwardedIPSettings`、`resolveCustomForwardedClientIP`、`GetSecurityClientIP`、`normalizeValidIP`；`GetClientIP` 改为读请求级设置（上游 6e2ba0e4c 的统一模式）。
- `config.go`（`:654-676`）把 `trustForwardedIPForAPIKeyACLLive *atomic.Bool` 换成上游的 `forwardedClientIPSettingsLive`，保留 `TrustForwardedIPForAPIKeyACL()` 作为兼容 getter。
- 新增设置键 `forwarded_client_ip_headers`（JSON 数组，上游 `NormalizeForwardedClientIPHeaders` 校验：只允许 token 字符，禁止 `Host`、`Cookie`、`Authorization` 等）。
- 前端按 80dd2929a/344f30391 在 SystemSettings 与 UpdateSettingsRequest 加 `forwarded_client_ip_headers: string[]`；编辑器 `normalizeForwardedClientIpHeader(s)` 使用 HTTP token 正则、canonical casing、大小写去重和 16 项上限。只在 trustForwardedIP=true 显示；空格/逗号/中文逗号/Enter/Tab/blur 提交，粘贴拆分，空 Backspace 删末项，isComposing 提前返回；重复不报错，非法/满额提示。保存前、响应回填后都规范化并清草稿。
- 在 `router.go` 里 `Recovery` 之后、`RequestLogger` 之前挂 `SessionBindingContext(cfg)`。R04 没做之前也要挂，因为它是统一 IP 的入口。
- 35 处 `GetClientIP` 分两类：安全类（API Key ACL、请求日志 `middleware/logger.go:35`、审计、Turnstile/验证码 remoteIP `auth_handler.go`、`auth_oauth_pending_flow.go:513`、Ops 错误日志的 `client_ip` `ops_error_logger.go:916,1113,1240`）改走 `SecurityClientIP`；网关里写 usage 的 IP 字段（`gateway_handler*.go`、`openai_gateway_service.go:1291`、`openai_gateway_handler.go`、`openai_chat_completions.go`、`openai_embeddings.go`、`openai_alpha_search.go`、`openai_images.go`、`openai_cyber_handler.go`、`gemini_v1beta_handler.go`、`grok_media.go`）也换成同一来源，避免同一请求在 usage 和 Ops 里 IP 不同。
冲突：`ops_error_logger.go` 是 Ops 自研文件，只替换 3 处取值（`:916,1113,1240`），不动结构。

### 3.2 R02 面板限流
上游：`PanelRateLimiter` 有 `Global()`（按用户 RPM，管理员可豁免）、`Heavy()`（聚合统计接口）、`PublicIP()`（未认证接口，只对公网 IP 计数）、`MCPTransport()`。设置存 `panel_rate_limit_settings` JSON，默认 `Enabled:true, UserRPM:240, HeavyRPM:60, ExemptAdmin:true, PublicIPRPM:300`（上游 `backend/internal/service/setting_panel_rate_limit.go:46-52`）。
落地：
- 拷贝两个新文件和测试；`backend/internal/middleware/rate_limiter.go` 按 fead4c7ec 的 78 行改动合入，保持 `LimitWithOptions`、`LimitGlobal` 签名不变（供独立内容中心分支合入时兼容）。
- `DefaultPanelRateLimitSettings()` 的 `Enabled` 改成 `false`（PRD 第 7 节第 4 条），其余默认值照上游。
- 挂载点：`admin.Use(Global())`（`backend/internal/server/routes/admin.go:18-19` 之后）、`/admin/payment`、`/payment` 认证组、`/user` 认证组；`Heavy()` 挂在 `/usage`、`/dashboard/*`、`/finance/overview|trend|breakdown|details|cash-flow`；`PublicIP()` 只挂 `/api/v1/settings/public`。（注：`main` 不含 `/bi/analytics/*` 与 `/api/v1/public/*` 内容中心路由，独立内容中心分支同步主干时按各自限流保持独立。）
- 上游 `model_plaza.go` 的挂载 CCAI 没有对应路由，跳过；`/model-square` 走 JWT，自动被 user 组覆盖。

### 3.3 R03 操作审计日志
上游：`AuditLogMiddleware` 记录全部写请求，GET 只记 `auditSensitiveReads` 白名单（上游 `backend/internal/server/middleware/audit_log.go:113-123`），动作名先查 `auditActionOverrides`（`:126-149`），否则按路径推导（`deriveAuditAction`：`admin.users.update` 形式）。请求体按 `RedactAuditBody` 擦敏感键并截断，`auditBodyOmittedRoutes` 不记录请求体。写入经 `AuditLogService.Record` 进 channel，后台批量落库；`runRetentionLoop` 每天按 `audit_log_retention_days` 删旧数据；`ClearAll` 在 handler 里现场校验 TOTP 后 TRUNCATE 并写留痕。
落地：
- 迁移 300 照抄上游 180（表结构见第 4 节）。
- 挂载：`admin`、`/admin/payment`、`/auth`（只记 overrides 里的登录/注册/刷新）、`/user` 安全接口。
- CCAI 补充 `auditSensitiveReads`（基于 `c24128c34` 实测路由，不含独立内容中心分支）：
  - `GET /api/v1/admin/finance/exports/:job_id/download` → `admin.finance.export.download`
  - `GET /api/v1/admin/ops/unified-errors/export` → `admin.ops.unified_errors.export`
  - `GET /api/v1/admin/redeem-codes/export` → 上游已有
  - `GET /api/v1/admin/accounts/:id/finance/profile` → `admin.accounts.finance_profile.read`
  - `GET /api/v1/admin/backups/image-storage` → `admin.backups.image_storage.read`
- CCAI 及 V06/V07 补充 `auditBodyOmittedRoutes`（含敏感凭据/Token/密钥，整块不落审计表）：
  - V06/V07 新增：`POST /api/v1/admin/openai/create-from-codex-pat`、`POST /api/v1/admin/accounts/import/codex-session`、`POST /api/v1/admin/grok/sso-to-oauth`、`POST /api/v1/admin/grok/oauth/exchange-code`、`POST /api/v1/admin/grok/oauth/refresh-token`、`POST /api/v1/admin/grok/oauth/create-from-oauth`、`PUT /api/v1/admin/backups/image-storage`、`POST /api/v1/admin/backups/image-storage/test`、`PUT /api/v1/admin/settings/web-search-emulation`、`POST /api/v1/admin/settings/web-search-emulation/test`
  - CCAI 既有：`PUT /api/v1/admin/ops/ai-analysis/config`、`PUT /api/v1/admin/ops/email-notification/config`、`POST /api/v1/admin/upstream-wallets/:id/accounts`
  - 上游 prompt-audit 和 ollama 的条目等对应功能落地后保留（T28 同步补齐）。
- CCAI 补充 `auditActionOverrides`：`POST /finance/backfill/run` → `admin.finance.backfill.run`，`POST /finance/initialization/apply` → `admin.finance.initialization.apply`，`POST /finance/settlements/:id/reallocate` → `admin.finance.settlement.reallocate`，`POST /ops/system-logs/cleanup` → `admin.ops.system_logs.cleanup`。
- 4158e73b3：Passkey login finish 在审计前调用 `SetAuditActor(c,user.ID,user.Email)` 并设置 `auth_method=passkey`；该路径 override 为 canonical `auth.login`，保留 body omit，不能用匿名 actor 或通用认证动作替代。

和 Ops 的边界：
| 事件 | 落在哪里 | 表 | 页面 |
|---|---|---|---|
| 后台和用户安全接口的调用（谁、何时、哪个接口、结果） | 审计日志 | `audit_logs` | `/admin/audit-logs` |
| 登录、注册、刷新、2FA、step-up、会话绑定失配、管理 key 请求 | 审计日志 | `audit_logs` | 同上 |
| 网关请求错误、上游错误 | Ops | `ops_error_logs`、`ops_upstream_error_events` | `/admin/ops/errors` |
| 系统运行日志、系统日志清理审计 | Ops | `ops_system_logs`、`ops_system_log_cleanup_audits`（`backend/migrations/054_ops_system_logs.sql:4,46`） | Ops 系统日志 |
| 缓存清理、语义缓存审核、AI 分析反馈 | Ops | `ops_cache_clear_audits`（148）、语义缓存审计（150）、`153_ops_ai_analysis_report_feedback_audit` | Ops 对应页 |
| 支付订单状态流转、汇率变更、上游协议检测、返利快照 | 业务账本 | `payment_audit_logs`（093）、203、183、134 | 各业务页 |
规则：一个后台操作在审计日志里一定有一条「接口调用」记录；如果它还改了业务账本，账本表照写自己的业务明细，两边用 `request_id` 关联（审计表有 `request_id` 列，CCAI 已有 `backend/internal/server/middleware/client_request_id.go`）。审计日志不复制账本明细，Ops 也不再新增操作日志页。`POST /ops/system-logs/cleanup` 两边都会有记录：Ops 的清理审计记删了多少行，审计日志记谁调的，这是允许的唯一重叠。

### 3.4 R04 会话绑定
上游：`JWTClaims` 增加 `SessionID(sid)` 和 `BindingHash(bnd)`；签发时从 request context 的 `SessionBinding{IP,UA}` 算 hash；`enforceSessionBinding` 在 `jwt_auth` 和 `admin_auth` 的 JWT 分支里调用，失配时 `RevokeSessionFamily` 并写 `auth.session_binding_mismatch` 审计。refresh 时同样校验（上游 `backend/internal/service/auth_service.go:1804,1884`）。
落地：CCAI 的 `JWTClaims`（`backend/internal/service/auth_service.go:56-62`）只有 UserID/Email/Role/TokenVersion，按上游加两个 omitempty 字段；`GenerateTokenPair(ctx,user,familyID)`（`backend/internal/service/auth_service.go:1479`）把 familyID 作为 sid。旧 token 无 `bnd` 时放行。`validateJWTForAdmin`（`backend/internal/server/middleware/admin_auth.go:157`）里校验顺序：TokenVersion → 会话绑定 → 管理员/运维角色判断，保证 `allowOpsRoleForAdminPath` 不变。

### 3.5 R05 step-up
上游：`stepUpAuth` 关开关直接放行；开启时只认 `auth_method` 为空或 `jwt` 的真人会话（`MachineCredentialReason`），要求 TOTP 已启用、会话（按 `StepUpSessionKey`，基于 sid）在 TTL 内调过 `POST /user/totp/step-up`。`EnforceStepUp` 供 handler 按内容触发（提升为管理员），`EnforceStepUpAlways` 用于关闭开关本身。
落地：`TotpService` 增加 `VerifyStepUp`，grant 存 Redis（`backend/internal/repository/totp_cache.go`）。35748d8c51bf80eef86df0e874b8c695a9c2d925 的 `usesEmailVerification` 仅对非管理员且邮箱验证开启为 true，管理员 InitiateSetup/Disable 固定 `CheckPassword`；`GetVerificationMethod(userID)` 读取同一用户并复用判定，不返回与校验不一致的 UI 方式。挂载清单：
- 上游同款：`GET /accounts/data`、`GET /proxies/data`、`POST /settings/admin-api-key/regenerate`、`DELETE /settings/admin-api-key`、管理员 API Key 的 POST/PUT/rotate/DELETE、`PUT /backups/s3-config`、`PUT /backups/image-storage`（`admin.go:662`，修改对象存储凭据，必须挂 step-up；`POST /backups/image-storage/test` 为只读连通性测试，不挂 step-up 但挂 R03 `auditBodyOmittedRoutes`）、`POST /backups`、`GET /backups/:id/download-url`、`POST /backups/:id/restore`、数据管理 `POST/PUT /s3/profiles`、`POST /s3/profiles/:profile_id/activate`、`POST /data-management/backups`。
- CCAI 增加：`DELETE /backups/:id`、`PUT /backups/schedule`、`POST /finance/exports`、`GET /finance/exports/:job_id/download`、`POST /finance/backfill/run`、`POST /finance/initialization/apply`、`GET /redeem-codes/export`、`GET /ops/unified-errors/export`、`PUT /settings`（仅当 body 把 `step_up_enabled` 由 true 改 false 时，用 `EnforceStepUpAlways`）。
- 上游的 `/plugins/upload` CCAI 没有，跳过。
- 备份 handler 和 `backend/internal/handler/admin/data_management_handler.go` 的实现不动，幂等键逻辑（`backend/internal/handler/admin/data_management_handler.go:539`）不受影响。
- 注意：`/ops/unified-errors/export` 被 `allowOpsRoleForAdminPath`（`backend/internal/server/middleware/admin_auth.go:247`）放给运维角色；step-up 对运维角色同样生效，运维账号需要先启用 TOTP。
前端：拷贝 `useStepUp.ts`（含 c64145312 的 pending promise 共享）和 `TotpStepUpDialog.vue`，在 axios 响应拦截器里识别 `STEP_UP_REQUIRED`、`STEP_UP_TOTP_NOT_ENABLED` 等错误码。CCAI `frontend/src/api/client.ts` 拦截器会把错误拍平成 `{code,message}` 并包含 401 token 刷新 `_retry` 逻辑（无 409 自动重试），识别逻辑要按扁平对象写，并与 401 刷新重放互不干扰。BackupView 的 `saveS3Config` 按 288d3a1cc 用 `backupStepUp.run` 包住更新；`isStepUpCancelled` 分支直接结束且 finally 复位 loading，不走错误提示或成功分支。

### 3.6 R06 角色管理与创建用户默认余额
上游 `normalizeUserRole` 只接受 `admin`/`user`，DTO 用 `binding:"omitempty,oneof=admin user"`。CCAI 有本地运维角色（`backend/internal/service/field_permissions.go:20-35` 识别 ops/operation/operator/operations、business/yunying/运营、customer_service/support/cs/客服；`backend/internal/server/middleware/admin_auth.go:252-276`）。
落地：
- `normalizeUserRole` 改为接受 `admin`、`user` 加一组规范值 `ops`、`business`、`support`（取 `backend/internal/service/field_permissions.go` 的规范名）；DTO 的 oneof 同步。别名（`operator`、`客服` 等）读取时仍兼容，写入只写规范值。
- 编辑时未传 role 不改；当前角色是别名的老用户不会被改写。
- `ensureNotLastAdmin` 照抄；只在 `oldRole == admin && newRole != admin` 时调用。自降级拒绝（上游 `backend/internal/handler/admin/user_handler.go:342`）。
- 提升为管理员调 `EnforceStepUp`。
- `backend/internal/service/admin_service.go:930-932` 的「不能停用管理员」保留。
- 0560340bd4c748c436053febd9009674301ecfb2：创建请求/服务输入余额使用 `*float64`，nil 读取 `GetDefaultBalance(ctx)`，显式 0/正数精确保留；创建弹窗空字符串表示未填写并省略 JSON 字段。不能用更新接口的指针字段替代创建修复，不改变标签、默认订阅或审计流程。

### 3.7 R07 API Key 创建限制
照 9ecb3408223bbfc6a2fde9f60b7ddd24d622a8ab：`api_key_create.max_active_per_user`（200）、`max_per_user_per_hour`（60），Redis 计数；017bbcb901c6f030992a84fffad2f309d20bb7a6 把初始 20 调整为最终默认 60。`CountByUserID` 已有（`backend/internal/service/api_key_service.go:62`），需要改为只数有效 Key（上游 `backend/internal/repository/api_key_create_count_test.go`）。错误码 `API_KEY_COUNT_EXCEEDED`（403）和 `API_KEY_CREATE_RATE_LIMITED`（429）。管理员代建不受限。
- 两项配置校验为 nonnegative，0 完全跳过对应检查；用户自定义 Key 和自动生成 Key 都必须在实际写入前通过同一 `checkAPIKeyCreateLimits`，管理员代建路径不调用它。
- 先查询有效数量再增加频率计数，数量失败直接返回错误且不消耗 Redis 次数。频率计数独立键按用户隔离，`INCR` 与 `ExpireNX(time.Hour)` 在事务 pipeline 执行；仅新键设置一小时 TTL，后续 INCR 不滑动续期。修改/删除只失效鉴权缓存，不删除创建计数键。
- Redis 计数失败沿用上游 fail-open，但必须记录错误供故障观测；数据库 CountByUserID 失败 fail-closed，不得继续创建。移植固定窗口、用户隔离、零值禁用、数量优先、删除不返还及两类故障模式测试。

### 3.8 R08 别名归一
上游：`NormalizeEmailForAliasDedup`（所有域名去 `+后缀`、去根点；gmail/googlemail 去点并归 gmail.com）、`EmailAliasDedupProbes` 生成探针；仓储用点号剥离后的表达式（`REPLACE(LOWER(TRIM(email)),'.','')`）做等值和 `local+%@domain` 前缀查询，候选最多 50 条（`emailAliasCandidateLimit`），再用完整归一规则复核；并发用事务级 advisory lock，key 为收件箱身份。
落地：拷贝文件；`backend/internal/service/auth_service.go:190,298,339`、`backend/internal/service/auth_oauth_email_flow.go:135,217` 把 `ExistsByEmail` 换成 `existsByEmailOrAlias`；基线 `backend/internal/repository/user_repo.go:47` 已存在 `CreateWithRegistrationDomainLimit`（`auth_service.go:1090` 调用），将其合并为 `CreateWithEmailAliasGuardAndDomainLimit` 并固定事务锁序为 `registration-domain:<domain>` → `email-alias:<identity>`（`emailAliasUniquenessLockKey`）→ `normalizedEmailUniquenessLockKey`，同时保持外层事务复用语义；换绑邮箱（`backend/internal/service/user_service.go:428` 和 `backend/internal/service/auth_email_binding.go`）用 `UpdateEmailWithAliasGuard`。迁移 301 建表达式索引（见第 4 节）。

### 3.9 R08 上线前查重和处理规则
别名索引不是唯一索引，存量重复不会让迁移失败；但重复账号仍要在上线前摸底，因为上线后这些账号的换绑邮箱会被拒，且它们大概率是刷赠额的号。

查重 SQL（只读，和 `NormalizeEmailForAliasDedup` 同规则）：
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
已核实 `payment_orders.user_id` 为 `BIGINT NOT NULL`（`backend/migrations/092_payment_orders.sql:3`），上述查重 SQL 可直接执行。

处理规则：
1. 不删除、不合并、不改邮箱。只允许「禁用」和「打标签」，可回退。
2. 组内有管理员或运维角色：整组只打标签 `alias-dup-review`，不禁用，人工处理。
3. 组内账号有付费订单或余额来自充值：保留，打标签。
4. 组内最早注册的账号保留。其余账号同时满足「无付费订单、usage 只消耗赠额、创建时间在最早账号之后」：判为刷号，经运营确认后禁用，批量禁用走管理端 `POST /admin/users/batch`（`action=disable`），这样会进审计日志（R03 已上线）。
5. 其余情况打标签，留给运营。
6. 查询结果和处理清单存档到发布记录里，上线后一周复查一次新增重复（应为 0）。

### 3.10 R09 精确黑名单
721dfb282e3bd94b513ad6d2d65dcb27df246369：设置键 `registration_email_blacklist`（JSON 数组，不进 SystemSettings，专用接口读写，上限 20000）。匹配用 `NormalizeEmailForAliasDedup` 之后的身份，所以依赖 R08。保存接口支持预览命中用户（`backend/internal/repository/user_repo_email_blacklist.go`）和批量禁用（跳过管理员，复用 `backend/internal/service/admin_service.go:930-932` 守卫），批量禁用写审计 `admin.users.email_blacklist.disable`。路由 `backend/internal/server/routes/admin.go` 增加 5 条（须同步登记 `adminaccess/catalog.go`）。不需要迁移。
前端每批最多提交 1000 个待处理 ID，仅在服务端成功后从队列移除该批；失败时保留剩余列表、显示错误并允许断点重试，成功计数不累加失败请求。服务端对去重后的有效 ID 批量禁用非管理员、未删除且 active 的普通用户，禁用后使鉴权缓存失效；如本地 MCP 已启用则同事务撤销相关 grant。

- R01：2518691db 为 trusted_proxies 和 forwarded_client_ip_headers 注册 BindEnv 而不 SetDefault，避免改变显式配置检测；8a147fcc5 从 YAML/env 记录 TrustedProxiesConfigured，空列表不可被私有网段默认值覆盖。dd0cbe91c 的运行时 IP 配置使用独立 atomic.Pointer，值复制配置不能共享旧原子快照；live 为 nil 时惰性初始化并安全读静态配置。

### 3.11 R10、R15 人机验证和钉钉/OIDC
- 三家互斥：设置 `captcha_provider`（`turnstile`/`tencent`/`aliyun`），升级时按现有 Turnstile 开关推导，行为不变。
- Go 依赖：`github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/captcha v1.3.52`、`github.com/alibabacloud-go/captcha-20230305 v1.1.3`（上游 `backend/go.mod:9,46`），固定版本。
- CSP：`security_headers.go` 按 provider 追加 `script-src`/`frame-src`/`connect-src`，8e102b3a0 带区域域名。只追加，不删 `main` 已有来源（独立内容中心分支合入时自行保留其媒体来源）。287a9f386 还要求腾讯 `script-src` 加 `https://cloudcache.tencentcs.com`、`connect-src` 加 `https://rce.tencentrio.com`，默认策略与部署示例一致。
- 287a9f386：`TencentCaptchaGate.vue` 为 cachedProof 记录创建时间，4 分钟后 `reset(false)` 同步销毁实例并立即走新验证；正常消费同时清 cachedProof、createdAt 和已完成 pending。`frontend/src/utils/tencentCaptcha.ts` 在已有 TencentCaptcha 且 loadedRegion 与请求 region 不同时 reject 并提示刷新，不注入另一区域 SDK。
- OAuth 启动门：新增 `auth_oauth_captcha_start.go`，五个 OAuth handler 的启动入口调 `requireActionCaptchaForOAuthLoginStart`，跳转改 `respondOAuthStart`。逐行比对结果：`auth_dingtalk_oauth.go` 差 17 行、`auth_oidc_oauth.go` 差 29 行，除这两点外只有 OAuth 优惠码透传（`captureOAuthPromoCode` 等）和 `//nolint` 注释。优惠码透传依赖 `LoginOrRegisterOAuthWithTokenPairAndPromoCode`，不在本版，移植时保留 CCAI 原调用。

### 3.12 R11 Passkey
拷贝 2e432173f。依赖 `github.com/go-webauthn/webauthn v0.17.4`。配置 `webauthn.rp_id`、`rp_origins`，未配置时开关不可打开（上游 `backend/internal/config/webauthn_test.go`）。登录完成写审计 `auth.login`，请求体不记录。Passkey 登录也过人机验证（R10）。
- 38ef8dc06：`register/begin` 和 DELETE 都经 `bindPasskeyPassword`；service 在创建 user handle/删除凭据前加载真实用户并校验当前密码，空或畸形 body 为 PASSWORD_REQUIRED，错误为 PASSWORD_INCORRECT，不依赖 TOTP key。前端 `passkey.ts` 分别 POST/DELETE body 传密码；ProfilePasskeyCard 管理独立表单/删除密码状态，busy/空值禁用、失败保持删除弹窗、取消/成功清零，i18n 完整且日志/审计不落密码。
- 4158e73b3：finish handler 在解析 credential 前以 `http.MaxBytesReader` 限制 `64*1024` 字节，超限与非法输入统一 400 `Invalid passkey response`；成功后设置真实 actor 和 `auth_method=passkey`。列表 DTO 的 `Backup` 读取 `Flags.BackupState`，公开设置响应新增 `passkey_enabled`；不得把该提交误写成前端部署提示。
- 97f44b21b：`passkeySettingEnabled` 在 WebAuthn 配置不完整时固定为 false，即使数据库遗留 `passkey_enabled=true` 也不得把功能报告为可用；设置读取与更新共用此门，避免移除 RPID/origins 后普通设置保存被永久拒绝。Passkey repository 的 rows 用 defer Close 并检查 Close 错误；不改变 origin 的安全校验。

### 3.13 R12 管理员 API Key
上游：
- 新 key 格式 `adm_sc_<id>_<hex>`，库里只存 SHA-256 摘要（`key_hash`）和前缀；每次请求查库（`AuthenticateScopedAdminKey(ctx,key,ip)`），校验启用、过期、撤销、IP 白名单，并更新 `last_used_*`。
- 归属创建者：创建者不存在、停用或不再是管理员时 401。
- 授权：`adminaccess.RouteAllowed(policy, method, c.FullPath())`。目录按「方法 + Gin 完整路径」精确登记，不做前缀通配。全权（`FullAccess`）放行所有 `/api/v1/admin/` 路径，但排除 `/settings/admin-api-key*`。账户、分组范围的权限再由 `ScopedAdminKeyAccounts`、`ScopedAdminKeyGroupModels` 两个 handler 中间件过滤资源（上游 `backend/internal/server/routes/admin.go:34,333`）。
- 每次 key 请求写审计 `admin.api_key.request`（含被拒原因），同时 `SkipAudit` 避免重复记录。
- 旧全局 key（非 `adm_sc_` 前缀）仍走 `validateAdminAPIKey`，但不能访问 `/settings/admin-api-key`（上游 `backend/internal/server/middleware/admin_auth.go:55-58`）。上游没有给旧 key 设退役期。

CCAI 兼容期方案：
| 阶段 | 版本 | 行为 |
|---|---|---|
| 0 | V08 上线 | 新增设置 `admin_api_key_legacy_enabled`，默认 `true`。旧 key 照常可用，等同全权，不能管理密钥，step-up 开启时被拒。每次使用写审计，`auth_method=admin_api_key_legacy`，`extra.legacy=true`。设置页顶部提示「旧全局密钥仍在使用，最近使用时间 X」，提供「生成全权兼容密钥」按钮（实际就是新建一把 `FullAccess` 的 scoped key，名称预填「迁移自旧全局密钥」）。不做自动转换：旧 key 是明文 `admin-` 前缀，和新格式不兼容，转换等于继续沿用一把可能已泄露的 key。 |
| 1 | V09 | `admin_api_key_legacy_enabled` 默认值改为 `false`。升级时如果最近 14 天审计里仍有 legacy 使用记录，保留 `true` 并在设置页标红。 |
| 2 | V10 | 删除 `validateAdminAPIKey`、`GetAdminAPIKey`、`/settings/admin-api-key*` 三条路由和前端卡片；迁移 V10 区间里删除 `admin_api_key` 设置行。 |
开关关闭时旧 key 返回和错误 key 相同的 401 `INVALID_ADMIN_KEY`。

中间件改造（`backend/internal/server/middleware/admin_auth.go`）：保留 WebSocket 子协议分支（`backend/internal/server/middleware/admin_auth.go:35-46`）；`x-api-key` 分支按上游拆成 scoped / legacy；`validateJWTForAdmin` 不变，继续调 `allowOpsRoleForAdminPath`。scoped key 的主体角色取创建者（管理员），不会走到运维角色分支。

CCAI 自研与 V06/V07 管理路由的权限目录登记（基于 `c24128c34` 实测 461 条 `/api/v1/admin/*` 路由，详见 `baseline-audit.md` §4；路径省略 `/api/v1/admin` 前缀；按上游 `194d69e63:backend/internal/pkg/adminaccess/catalog.go` 保持 `scope="account"` 细粒度隔离模型，不合并为宽泛的全局写权限，且 `/backups/*` 与 `/settings/*` 遵循上游安全边界归入 `fullAccessOnlyRoutes`）：
- 删除 `main` 不存在的 7 条上游路由：`GET /groups/:id/composite-routes`、`GET /groups/:id/model-allowlist-candidates`、`GET /ops/ingress-rejections`、`GET /ops/ingress-rejections/health`、`GET /system/rollback-versions`、`POST /subscriptions/:id/restore`、`POST /subscriptions/:id/revoke`。其中 `POST /subscriptions/:id/restore` 是 `subscriptions.restore` 的唯一路由，删除后必须**同步删除已变空的 `subscriptions.restore` 权限条目**（及前端对应 i18n/测试键）。

| 权限 ID | Scope / 来源 | 说明 | 分类 | 路由 |
|---|---|---|---|---|
| `accounts.create` | `scope=account`（扩充上游） | 追加 V06/V07 账号创建与影子账号动作（受 `ScopedAdminKeyAccounts` 及 shadow-parent 双方授权约束） | 账户 | 追加 `POST /openai/create-from-codex-pat`、`POST /accounts/:id/shadow`（`POST /accounts/import/codex-session` 已在上游目录） |
| `accounts.usage.read` | `scope=account`（扩充上游） | 追加 Claude 重置额度查询 | 账户 | 追加 `GET /accounts/:id/claude/reset-credits` |
| `accounts.refresh` | `scope=account`（扩充上游） | 追加 OpenAI 账号凭证刷新 | 账户 | 追加 `POST /openai/accounts/:id/refresh` |
| `accounts.recover` | `scope=account`（扩充上游） | 追加账号状态恢复与 Claude 额度重置兑换 | 账户 | 追加 `POST /accounts/:id/recover-state`、`POST /accounts/:id/claude/reset-credits/redeem` |
| `ops.read` | `scope=global`（扩充上游） | 追加 CCAI 事件总览并保留鉴权缓存健康 | 监控 | 追加 `GET /ops/incidents/overview`、保留 `GET /ops/auth-cache-invalidation/health`；删掉 `GET /ops/ingress-rejections`、`/ops/ingress-rejections/health` |
| `ops.errors.read` | `scope=global`（扩充上游） | 追加统一错误视图 | 监控 | 追加 `GET /ops/unified-errors`、`/ops/unified-errors/:id` |
| `finance.read` | `scope=global`（CCAI 新增全局权限） | 读取财务报表、明细、结算、对账、汇率 | 财务 | `GET /finance/overview`、`/trend`、`/breakdown`、`/details`、`/details/:id`、`/losses`、`/funds`、`/data-quality`、`/cash-flow`、`/alerts`、`/payment-fees`、`/fx-rates`、`/reconciliations`、`/settlements`、`/settlements/:id`、`/promotion-credit-reconciliations`；`GET /finance/stats`；`GET /dashboard/revenue-overview`、`/dashboard/repurchase-distribution` |
| `finance.write` | `scope=global`（CCAI 新增全局权限） | 导入手续费、对账单，录汇率，处理告警和返利对账 | 财务 | `PUT /finance/alerts/:id`、`POST /finance/payment-fees/import`、`POST /finance/fx-rates`、`POST /finance/reconciliations/import`、`PUT /finance/reconciliations/:id`、`POST /finance/promotion-credit-reconciliations/:user_id/resolve` |
| `finance.settlements.operate` | `scope=global`（CCAI 新增全局权限） | 重试和重新分摊结算 | 财务 | `POST /finance/settlements/:id/retry`、`POST /finance/settlements/:id/reallocate` |
| `finance.backfill` | `scope=global`（CCAI 新增全局权限） | 财务回填和初始化 | 财务 | `POST /finance/backfill/preview`、`POST /finance/backfill/run`、`GET /finance/backfill/:job_id`、`POST /finance/backfill/:job_id/pause`、`POST /finance/backfill/:job_id/resume`、`POST /finance/initialization/apply` |
| `finance.export` | `scope=global`（CCAI 新增全局权限） | 创建和下载财务导出 | 财务 | `POST /finance/exports`、`GET /finance/exports/:job_id`、`GET /finance/exports/:job_id/download` |
| `upstreams.read` | `scope=global`（CCAI 新增全局权限） | 读取上游、钱包、价格、同步历史、资金流水 | 上游财务 | `GET /upstreams`、`/upstreams/stats`、`/upstreams/:upstream_id/wallets`、`/upstream-wallets/:id/prices`、`/upstream-wallets/:id/sync-history`、`/upstream-wallets/:id/fund-events` |
| `upstreams.write` | `scope=global`（CCAI 新增全局权限） | 维护上游和钱包、导入价格、登记资金 | 上游财务 | `POST /upstreams`、`PUT /upstreams/:id`、`DELETE /upstreams/:id`、`POST /upstreams/sync-from-accounts`、`POST /upstreams/:upstream_id/wallets`、`PUT /upstream-wallets/:id`、`DELETE /upstream-wallets/:id`、`POST /upstream-wallets/:id/accounts`、`POST /upstream-wallets/:id/prices/import`、`POST /upstream-wallets/:id/fund-events` |
| `upstreams.sync` | `scope=global`（CCAI 新增全局权限） | 触发上游探测和余额、价格、额度、资金、用量同步 | 上游财务 | `POST /upstream-wallets/:id/probe`、`/sync-pricing`、`/sync-balance`、`/sync-quota`、`/sync-funding`、`/sync-account-usage` |
| `upstream_finance_protocols.read` | `scope=global`（CCAI 新增全局权限） | 读取上游财务协议和版本 | 上游财务 | `GET /upstream-finance-protocols`、`/:id`、`/:id/versions` |
| `upstream_finance_protocols.write` | `scope=global`（CCAI 新增全局权限） | 编辑、测试、发布、停用协议，检测账户协议 | 上游财务 | `POST /upstream-finance-protocols`、`PUT /:id/draft`、`POST /:id/test`、`POST /:id/publish`、`POST /:id/disable`、`POST /:id/copy`、`DELETE /:id/draft`、`POST /upstream-finance-protocols/accounts/:account_id/detect` |
| `accounts.finance.read` | `scope=global`（CCAI 新增全局权限） | 读取账户财务档案、就绪度、上游倍率变更 | 上游财务 | `GET /accounts/:id/finance/profile`、`/accounts/:id/finance/readiness`、`/accounts/:id/upstream-multiplier-changes` |
| `accounts.finance.write` | `scope=global`（CCAI 新增全局权限） | 修改账户财务档案 | 上游财务 | `PUT /accounts/:id/finance/profile` |
| `grok.read` | `scope=global`（CCAI 新增全局权限） | 读取 Grok 能力、额度、运行时健康与媒体资格 | Grok | `GET /grok/oauth/capabilities`、`GET /grok/accounts/:id/quota`、`GET /grok/runtime-sanity`、`GET /accounts/:id/grok-media-eligibility` |
| `grok.write` | `scope=global`（CCAI 新增全局权限） | Grok OAuth 授权/换码/刷新、SSO 转 OAuth、重置额度与媒体资格设置 | Grok | `POST /grok/oauth/auth-url`、`POST /grok/oauth/exchange-code`、`POST /grok/oauth/refresh-token`、`POST /grok/oauth/create-from-oauth`、`POST /grok/sso-to-oauth`、`POST /grok/oauth/reconcile`、`POST /grok/accounts/:id/refresh`、`POST /grok/accounts/:id/reset-quota`、`PUT /accounts/:id/grok-media-eligibility` |
| `channel_monitors.read` | `scope=global`（CCAI 新增全局权限） | 读取渠道与渠道监控、监控模板与关联账号 | 渠道监控 | `GET /channels*`、`GET /channel-monitors*`（含 `GET /channel-monitors/accounts`）、`GET /channel-monitor-templates*` |
| `channel_monitors.write` | `scope=global`（CCAI 新增全局权限） | 维护渠道、渠道监控、模板及触发探测 | 渠道监控 | `POST/PUT/DELETE /channels*`、`POST/PUT/DELETE /channel-monitors*`、`POST/PUT/DELETE /channel-monitor-templates*` |
| `affiliates.read` | `scope=global`（CCAI 新增全局权限） | 读取邀请、返利、转账记录和专属用户 | 财务 | `GET /affiliates/invites`、`/rebates`、`/transfers`、`/affiliates/users`、`/affiliates/users/lookup`、`/affiliates/users/:user_id/overview` |
| `affiliates.write` | `scope=global`（CCAI 新增全局权限） | 设置专属返利比例 | 财务 | `POST /affiliates/users/batch-rate`、`PUT /affiliates/users/:user_id`、`DELETE /affiliates/users/:user_id` |
| `ops.errors.export` | `scope=global`（CCAI 新增全局权限） | 导出统一错误 | 监控 | `GET /ops/unified-errors/export` |
| `ops.ai_analysis.read` | `scope=global`（CCAI 新增全局权限） | 读取 AI 分析配置、任务和报告 | 监控 | `GET /ops/ai-analysis/config`、`/tasks`、`/reports`、`/tasks/latest-auto`、`/tasks/:id` |
| `ops.ai_analysis.write` | `scope=global`（CCAI 新增全局权限） | 修改配置、测试连接、创建任务、提交反馈 | 监控 | `PUT /ops/ai-analysis/config`、`POST /ops/ai-analysis/test`、`POST /ops/ai-analysis/tasks`、`POST /ops/ai-analysis/tasks/:id/feedback` |
| `ops.settings.read` | `scope=global`（CCAI 新增全局权限） | 读取告警运行时、日志级别、高级设置、指标阈值、邮件通知 | 监控 | `GET /ops/runtime/alert`、`/ops/runtime/logging`、`/ops/advanced-settings`、`/ops/settings/metric-thresholds`、`/ops/email-notification/config` |
| `ops.settings.write` | `scope=global`（CCAI 新增全局权限） | 修改上述设置、重置日志级别 | 监控 | `PUT /ops/runtime/alert`、`PUT /ops/runtime/logging`、`POST /ops/runtime/logging/reset`、`PUT /ops/advanced-settings`、`PUT /ops/settings/metric-thresholds`、`PUT /ops/email-notification/config` |
| `ops.system_logs.read` | `scope=global`（CCAI 新增全局权限） | 读取系统日志和入库健康 | 监控 | `GET /ops/system-logs`、`/ops/system-logs/health` |
| `ops.system_logs.cleanup` | `scope=global`（CCAI 新增全局权限） | 清理系统日志 | 监控 | `POST /ops/system-logs/cleanup` |

> 注：独立内容中心分支（`feat/content-v04`）的 `/content/*`、`/bi/analytics/*` 路由不在 `main` 中，待内容中心分支同步主干时再按本规范补齐其权限目录与覆盖测试。

不登记进 scoped 目录、只能全权 key 或 JWT 访问的路由（`fullAccessOnlyRoutes`，与目录共同构成 `c24128c34` 461 条 `/api/v1/admin/*` 路由的 100% 划分）：
- `/backups/*`（含 V07 新增 `GET/PUT /backups/image-storage`、`POST /backups/image-storage/test`）：遵循上游 `194d69e63` 安全边界，全部归入 `fullAccessOnlyRoutes`，不开放给 scoped key（`PUT /backups/image-storage` 同时受 R05 step-up 保护）。
- `/settings/*`（含 V06/V07 新增 `GET/PUT /settings/web-search-emulation`、`POST /settings/web-search-emulation/{test,reset-usage}`、`GET/PUT /settings/openai-apikey-health-breaker`、`GET/PUT /settings/openai-images-oauth-unavailable-cooldown`、`GET/PUT /settings/{overload-cooldown,rate-limit-429-cooldown,stream-timeout,rectifier,beta-policy}` 等）：遵循上游 `194d69e63` 安全边界，全部归入 `fullAccessOnlyRoutes`，不开放给 scoped key。
- `POST /openai/generate-auth-url`、`POST /openai/exchange-code`、`POST /openai/create-from-oauth`：遵循上游 `194d69e63` 安全边界，归入 `fullAccessOnlyRoutes`（涉及 OAuth 令牌交换或无 `:id` 凭据创建）。
- `GET /ops/ws/qps`：WebSocket，只认 JWT 子协议。
- `/admin/payment/config`、`/admin/payment/providers*`：上游目录也没登记，含支付密钥。
- `/admin/settings/admin-api-key*`、`/admin/settings/admin-api-keys*`：JWT 专属，任何管理员 API Key（含全权）均不可访问。
- 其余不在 scoped 目录中的高危系统路由（如 `/system/update`、`/system/rollback`、`/system/restart` 等）全部显式列入 `fullAccessOnlyRoutes`。
- `GET /api/v1/pages`（`backend/internal/handler/page_handler.go:322-326`，挂 adminAuth 但不在 `/api/v1/admin` 下）：`RouteAllowed` 的全权分支要求 `/api/v1/admin/` 前缀，所以任何新 key 都调不了；旧全局 key 兼容期内仍可调。这是一个小的行为差异，写进上线通知。
- `/admin/cache/*`：路由未注册（PRD 第 7 节第 6 条）。
- Seedance：没有管理路由。

覆盖测试：新增 `backend/internal/server/routes/admin_access_catalog_coverage_test.go`，遍历 `gin.Engine.Routes()` 里所有 `/api/v1/admin/` 路由（基线 461 条 + V08 新增路由），断言每条要么在目录里，要么在显式的 `fullAccessOnlyRoutes` 清单里；同时断言目录里每条路由都真实存在（无 stale 条目）且无空路由权限定义（确认已删 `subscriptions.restore`）。后续任务卡（V08-T19 黑名单、V08-T28 提示词审计、V08-T50 Ops 鉴权缓存健康）新增管理路由时须同步更新目录并通过本测试。

前端：拷贝 `AdminAccessKeysSettings.vue`、`useAdminAccessKeyPermissions.ts` 和权限中英文案（ff0429651），文案并进单文件 locale；CCAI 新增的权限 ID 补中英文案。**改造 `frontend/src/views/admin/SettingsView.vue:50-215` 替换旧 Admin API Key 卡片时，必须将嵌在其内部的 `:79-91`「注册域名限量」（`registration_domain_limit_enabled` / `registration_domain_limit_per_domain`）完整移出并保留在注册设置区域，严禁随旧卡片误删。** 权限 ID 转换按 b0db521ce 使用 `replace(/_/g, '_u').replace(/\./g, '_d')`，不使用 ES2021 的 `replaceAll`；label/category 均以 `te` 检查后分别回退 `unknownPermission {id}` / `other`，不能把后端中文标签当作本地化回退。目录完整性测试逐项比较 CCAI catalog 与两种语言的 permissions 键，拒绝漏项、重复 ID、空文案和英文残留中文。

`watch(locale)` 重置 `fullAccessConfirmed`、确认短语和确认弹窗；仅当本次已确认且 draft 存在时清除 `draft.policy.full_access`，避免语言切换复用扩权确认，同时保留已有全权 key 的权限。`ruleSummary` 的分组、账号类型和平台数组统一 `join(t('adminAccessKeys.listSeparator'))`。`main` v0.3.23 已有 `follow-redirects@<1.16.2: >=1.16.2` override，V08 保持不变且不降级 vue-i18n。

### 3.14 R13 提示词审计
整包拷贝 `backend/internal/securityaudit/`，迁移 304、305。网关挂点只在 OpenAI 兼容入口（`/v1/chat/completions`、`/v1/responses`、WS），开关关闭时只有一次 atomic 读。异步审计不阻塞请求；`block` 意图下审计服务不可用时 fail-closed。管理路由 `/admin/prompt-audit/*` 挂 step-up 和 `auditBodyOmittedRoutes`。和 Ops 不重叠：事件只存在 `prompt_audit_*` 表。
- bfbe113f5 与 f6aa9dc3c 必须一起合并：`ActiveFromStorage` 逐端点捕获解密错误、置 TokenInvalid 且强制 Enabled=false，而不是整体 return error；Public 配置只暴露 invalid 状态，不返回密文/明文。Save 在未配置固定 TOTP encryption key 且输入新 Token 时返回 `prompt_audit_encryption_key_required`；clear/重输后恢复正常。invalid ID 集合或 config version 变化时记一次 `config_token_invalid`，未变重载不重复；config_loaded 条件按 R23。
- 1b04e03cc：`backend/internal/securityaudit/prompt_snapshot.go` 的 `contentTexts` 的允许类型增加 `output_text`。完整 Responses 快照包含历史 assistant 输出，blocking 最近轮快照采用「最新用户输入 + 上一轮输出」并保持消息计数；image_url 等类型仍跳过。
- 7ed4e7e5e37c579f11d1b714d2945809dea1ea5b：按角色和文本块标记 promptSegment，将最新 user 最后一块放到优先分隔符之前；SplitRunes 分别切分优先段与历史段且移除分隔符，元数据正文仍用 `\n\n` 连接后计算 hash/length/preview。
- 18e698bed6bf98e9affda25b3a82314e31e489ed 仅移植配置/事件 tab、节点池响应式与可访问开关；其放开目标校验的中间 diff 被后续安全终态覆盖。62846bb074e686b51bf6700c8434bccc2e16a31b 将 fail-closed 与 expectedBlocking 联合判定，成功保存可信配置清 configUntrusted，无 blocking 意图时保持 ModeOff。
- 56b5f0df6：`ConfigStore.Public`、`PromptAdminService.GetConfig` 和 service 统一返回 `(PublicConfig, error)`。manager 为 nil 或 snapshot 为 nil 时返回 503 `prompt_audit_config_unavailable`，不能用 DefaultStorageConfig 伪装成功；持久化空配置成功 Reload 后可返回 config_version=1/enabled=false；后续 Reload 失败保留旧 snapshot。handler 用统一错误响应，错误体不含 secret、token 或伪造配置。
- c418fd522f429e80c5606d90393d7da601ca30d5：Responses WS `BeforeRequest` 设置 `securityAuditWSTurnContextKey=turn`，`runSecurityAudit` 仅对 `first_turn/subsequent_turn` 且存在 turn 时以 `{stage,turn,sha256(body),decision}` 保存最近成功 allow。同 key 命中返回 decision 副本；stage/turn/body 不同即重新 Check。仅 `DecisionAllow` 入缓存，Flag/Block/Unavailable 和异常均不缓存，避免失败后跳过重试；沿用既有非 WS 完成缓存和 fail-closed 规则。`0f7f8a317e14ee4f14dcef3a754c52d26f90ed34` 的 HTTP-only completion 是该去重的前置，jobs/events 的 stage 使用 181 最终列，不新增迁移。
- `2d9920ba7dfe516ceec4c2c6d51c2e055619160e`：WS 实际 Check 记录 start/done，同轮 allow 命中仅 done(cached=true)；`fc495e087d8d68a4b76f5ea9df22c1b1a159b602`：Qwen 只忽略辅助行，Safety/Categories 的必填、唯一和值校验不放松。
- `0f7f8a317e14ee4f14dcef3a754c52d26f90ed34` 与 `df9d9e2e4032128c994ac6aa09c28a8cb9eef623` 必须按顺序合入：完整快照含客户端全角色和 system instructions；`blocking_latest_turn_only` 默认 false，开启且有 user 时只取最新 user 全部块和紧邻 assistant/model，无 user 回退完整。ConfigManager 在首次加载失败、较高 blocking 版本未激活或旧快照更弱时以 configUntrusted/BlockingActivationDegraded fail-closed，成功 reload 才解除；管理员 Public 的 503 契约独立保留。
- 预览 BuildPromptPreview 先安全截断 96 rune，<32 全遮盖，否则最多 1/4 且 24 rune。NormalizeBaseURL/NewSecureHTTPClient 拒绝 RFC1918 字面量、`.local` 和危险地址，只允许公网 HTTPS 与 localhost 回环；DNS 二次验证且 localhost 只能解到 loopback，禁用环境代理。resolveProbeEndpoint 只有 ID 与规范化 base URL 同时匹配才复用旧 Token。

### 3.15 R14 内容审核增强
在 `backend/internal/service/content_moderation*.go` 上补上游的 `engines`、`keyword_matcher`、`proxy`、`reminder`、`risk_control_allowlist`；跳过 `typesafe`。**保留本地既有能力**：`content_moderation.go:42` 的 `ContentModerationActionCyberPolicy`（`cyber_policy`，V07 已合入）与 `content_moderation.go:50-52,166,275` 的 `ContentModerationModelFilter`（按模型 `all`/`include`/`exclude` 过滤）。迁移 306（命中关键词列，上游 156）、307（engine_meta，上游 238b）。settings 字段新增项都给默认值，旧 JSON 解析结果不变。
- 948b63c9cae20508b7846acea2803dc40acb66c9：ContentModerationConfig/View/Update/Test 增加 `proxy_id *int64` 和 clone/normalize，保存省略保留、非正数清除、正数由 proxyRepo.GetByID 验证存在。测试省略沿用保存配置、非正数强制直连；`moderationHTTPClient` 无配置沿用原 client，有配置经 `resolveModerationProxyURL` 和共享 `httpclient.GetClient`，任何错误直接返回，不回退默认直连。单项 atomic cache 只按 proxy_id/URL/60 秒有效期复用，UpdateConfig 成功后清缓存。日志 `content_moderation.proxy_enabled/proxy_not_active` 排除完整 URL/凭据；RiskControlView 在基础设置用现有 ProxySelector，异步加载代理列表且保存/测试同传字段。
- 1bfe0d372：RiskControlView 的 Key 面板按当前草稿 engine 读 engine_configs 中对应 profile；运行状态只能作为 active engine 的补充，不得显示另一引擎的 masked key。未配置草稿引擎显示空状态；所有引擎默认阈值来自共享默认值的独立深拷贝，加载保留已存值，只有点击重置才替换草稿，TypeSafe 只保持不开放的平台配置兼容。
- c40a74d983：`applyFlaggedAccountSideEffects` 在取得用户后、修改 status 前判断 `user.IsAdmin()`；命中时记录 autoban_skipped_admin 并返回 false，保留前面已完成的违规日志/计数，但不调用 userRepo.Update 或 invalidator。普通用户路径不变；测试需覆盖阈值下管理员、阈值达到管理员和普通用户三组。
- 27de27ac6496e647c59866d9ba57de61ac356771：分组删除事务在验证可删除后锁定 `SettingKeyContentModerationConfig`；合法 JSON 仅按原顺序从 `group_ids` 删除目标组，其他 ID 和配置字段不变。malformed JSON 不阻塞分组删除，也不得被空配置或重建配置静默覆盖；未知分组、非空分组和删除失败不得改配置。新增 `SetContentModerationConfig(ctx, value, groupIDs)`，写配置前锁定存活分组。删除与保存统一 `groups → settings` 锁序；预校验后分组被并发删除时保存返回 `ErrGroupNotFound`，服务映射 `INVALID_CONTENT_MODERATION_GROUP`。保留本地 include/exclude 和管理员豁免，无迁移。
- 6010c3cca989c8a6b6d68ee0e11c9d56e6976cda：`TestOpenAIResponsesWebSocket_ContentModerationBlocksFirstFrame` 先按原方式 Read 并断言 close code/reason，再 `require.Eventually(..., time.Second, 10*time.Millisecond)` 轮询 `repo.logSnapshot()` 至恰好一条；随后仍断言 flagged/block/input excerpt。不改 writer 或生产调度，不用 sleep 掩盖丢失日志。
- 8b37ba882：`backend/internal/service/content_moderation_runtime_cache.go` 以 atomic.Pointer 保存独立快照，TTL 1 秒；单飞后台刷新用 5 秒 timeout，失败保留 stale config 且设置 retry backoff，配置相同复用 matcher。UpdateConfig 立即替换，且必须胜过尚未完成的首载/在途刷新；所有读写和替换须 `-race` 安全。关键词配置顺序、Unicode 与大小写不敏感匹配须做旧实现及随机 parity。815bc6c9b 将实际命中的 `matched_keyword` 写入迁移 306 对应列并在读取模型暴露；Windows 测试重复 Check 到 TTL 过期，不以固定 sleep 假定单调时钟已推进。

### 3.16 R16 vue-i18n v11
现状以 `main` v0.3.23（`c24128c34:frontend/package.json`）实测为准：其中 `vue-i18n` 已是 `^11.4.18`（`:38`），已有 `follow-redirects@<1.16.2: >=1.16.2`（`:74`），没有单独钉 `@intlify/message-compiler`，也缺少 d851a3847 附带的 `decode-uri-component@<0.5.1: >=0.5.1` override。
- 保留 `^11.4.18` 或实施时更高的已验证版本，禁止按旧计划降到 11.4.16；`vue-i18n` 与编译器版本保持一致。
- `frontend/src/i18n/index.ts:23-31` 已是 `legacy: false`（Composition 模式），`warnHtmlMessage: false`。
- legacy API 用法 grep 结果：`$tc`、`tc(`、`v-t`、`$te`、`$tm`、`$rt`、`$i18n`、`<i18n-t>`、`allowComposition`、`__VUE_I18N_LEGACY_API__` 都是 0 处。
- Composition 用法：`useI18n` 实测 **358 个文件**（注：独立内容中心分支的 `ContentCenterView.vue` 不在 `main` 中）。
- 模板里的全局 `$t`：依赖 `globalInjection`，v11 默认开启，不受影响。
- `i18n.global.t` 与 `i18n.global.locale.value`（`frontend/src/i18n/index.ts`、`stores/app.ts`、`utils/format.ts`、`router/title.ts`）：v11 Composition 模式下 `locale` 仍是 ref，写法不变。
- `te`：非测试 3 处（`frontend/src/utils/apiError.ts:59,111`，`frontend/src/views/auth/DingTalkCallbackView.vue:775`）。v10 起 `te` 默认只查当前 locale，不再查 fallback；CCAI 的 de/fr/ru 部分键缺失，`te` 会返回 false，调用方回落到原始错误文案。要么调用处改成 `te(key, fallbackLocale)` 兜底，要么接受。
- 复数与字面量 `{'@'}`：v11 消息编译器语法相同，保留 `t(key, n)` 形式。
- `createI18n` 实测 **32 个文件**：`frontend/src/i18n/index.ts` 和 **31 个 `*.spec.ts` 测试文件**。v9 runtime-only 构建下测试里 `t()` 原样返回 key，v11 恒开 JIT 会渲染真实文案，按 key 断言的测试要逐个核查并像 d851a3847 那样更新断言。
- 构建：`frontend/vite.config.ts:55` 与 `frontend/vitest.config.ts:14` 的 runtime 别名保留；**两处残留的 `__INTLIFY_JIT_COMPILATION__: true`（`frontend/vite.config.ts:61` 与 `frontend/vitest.config.ts:9`）均须删除**。`frontend/vite.config.ts:95` 的 chunk 规则不变。
- CI 与镜像：`.github/workflows/backend-ci.yml:53`、`release.yml:68`、`security-scan.yml:44` 与 `Dockerfile:9` **均已是 Node 24**，无需改动，仅核验不倒退。
- 附带：pnpm overrides 保留 `follow-redirects@<1.16.2: >=1.16.2`，补加 `"decode-uri-component@<0.5.1": ">=0.5.1"`。
结论：CCAI 已使用 v11 且没有 legacy API，兼容审计主要风险在 `te` 语义、`vite/vitest` JIT 常量清理和 31 个单测断言。

### 3.17 2026-11-12 增量设计
- R17：保护错误映射为稳定 400 契约；JWT 仅 NotFound 映射 401；浏览器 Web Lock 以当前用户/会话为键，锁不可用时有明确回退并仍遵守服务端原子轮换。
- R18：邮箱绑定复用注册后缀策略；Linux DO 回调不泄露待验证邮箱，补全/直登由服务端状态决定；注册密码在前端和服务端契约一致；消除 err 遮蔽。185f9c992000b69dc6441871a8a7c86e1be054a6 新建手写 `backend/ent/tx_context.go` 提供 `WithoutTx(ctx)`（当前基线不存在该文件），删除 context 中 ent Tx 后返回基础 context；`snapshotPlatformQuotaDefaults` 构造 records 前调用，保证邮箱、邀请码、邮箱 OAuth/钉钉自助注册的快照失败不污染主事务。所有调用点共用 helper，注册/邀请码/OAuth session 主事务仍原子；V06 迁移 `260_drop_platform_check_constraints.sql` 已删除 `user_platform_quotas_platform_check` 约束，不新增上游 157 或任何迁移。
- R19：所有数值在入库前统一拒绝非有限值和负数；ACL 只回显请求者 IP；业务限制标记由标准和 Google 中间件共用。
- R20：内容审核从尾部 system 之前定位最新用户输入；审计队列入队成功发非阻塞唤醒信号，worker 仍保留轮询兜底。
- R21：表单通过编辑 revision/请求序号忽略过期响应，卸载清理 timer；SMTP 统一连接构造器，MIME 和报告模板以标准解析测试验证。de27905e88aa291acd2a292e2b439bce3de0f118 仅改 `HelpTooltip.vue`：mouseleave 检查 relatedTarget 是否仍在 trigger/tooltip，tooltip 以 `before:top-full` 桥接 8px 空隙并启用 selection 样式；挂载真实 DOM 的 spec 验证往返/离开和文本选取，click 生命周期不变。本地 upstream_request_id 的 service/DB/DTO/UI 主功能已有，不再新增迁移或重接字段。
- R22：路由/详情状态可恢复，诊断载荷仅向授权管理员显示；图表统一 SLA 字段；移动断点用卡片代替宽表。指标扩展分三项：
  1. `GetDashboardOverview` 在 raw/preagg/auto 三种模式下都通过独立 `opsRawLatencyQueryTimeout` 调用 `queryOutputTPS`，预聚合分位数不做小时平均。SQL 以 `output_tokens * 1000.0 / NULLIF(duration_ms,0)` 计算单请求速率，只取正输出/正耗时、无图片输入输出、非 image billing 的 Sync/Stream/WSV2/CyberBlocked 样本，沿用 `buildUsageWhere` 筛选。`output_tps` 返回可空 P5/P10/P50/Avg 和 sample_count；查询超时不让总览失败，其他错误照常返回，前端显示卡片/样本数、1 位小数及完整中英文 tooltip（1817a8428a）。
  2. `GetOpenAITokenStats` 删除隐式 `ul.model LIKE 'gpt%'`，继续使用统一时间/platform/group_id 条件和现有分页/TopN；兼容 `/ops/dashboard/openai-token-stats` 路径及响应契约，只更新 handler 注释、卡片和中英文设置文案（1035a4daf0）。
  3. `queryUsageLatency` 额外返回 `COUNT(first_token_ms)`；hourly/daily 写入和 upsert 保存 `ttft_sample_count`，raw/preagg/head/tail 及日聚合的 P50/P90/Avg 都改用该样本数加权，P95/P99/Max 保持原近似规则。308 只加两个 `BIGINT NOT NULL DEFAULT 0` 列，历史行为 0 后由下一小时再聚合回填，不能把成功请求数继续作为回退权重（69b4654510）。
- R23：清空保留天数在输入规范化层回退 180；批量删除携带筛选条件和确认；暗色覆盖删除后做桌面/手机截图。`ConfigManager.Reload` 在清除 lastLoadError 时保留 recovered，并以 `previous==nil || configVersion 变化 || RiskControlEnabled 变化 || recovered` 决定 config_loaded；版本不变但全局开关变化必须记录（f6aa9dc3c）。
- R24：迁移 309 建 `auth_cache_invalidation_outbox` 和 available/lease/cache_key/created_at 索引，以及 api_keys/users/groups/user_allowed_groups 的触发器；事务内仅写 SHA-256 hex。Key 的 key/status/deleted_at/user_id/group_id/IP ACL/expires_at 变化排队，用户 status/role/deleted_at、分组 status/is_exclusive/deleted_at 和专属 allowed-group 增删改排队；**采纳上游 `b92bbf029` 安全终态**：删除 Key 走事务内 `deleteWithTombstone` 软删 + 触发器写 SHA-256 outbox，不创建 `deleted_api_key_audits`，不留存明文凭证。
  - `Claim` 用 `FOR UPDATE SKIP LOCKED` 同时认领未领取和租约过期项；重试/二阶段/确认均校验 worker ownership。`SubscribeAuthCacheInvalidation` 改为阻塞消费并在确认订阅后标 connected，外层 1–30 秒退避重连；Stop 先 cancel 再 wait。不要保留原实现里“函数已启动 goroutine、外层又启动”的双层生命周期。
  - 独立 `authNegativeCacheL1` 大小为 min(l1_size,16384)，负项使用 negativeTTL；不存在的 Key 只写该 L1。lookup semaphore 非阻塞抢槽，上下文已取消则返回取消，容量满为 503；singleflight 保留。所有直接 DB/Ent 写入也靠触发器失效，不能只改 service。
  - allowed-group 同步改成“查旧集合、只删差量、只插差量”，不再全删全插，保持唯一冲突幂等；触发器必须覆盖 OLD/NEW 两侧专属关系。
  - `invalidAuthAbuseLimiter` 为 16 shard + 容量原子计数 + 100ms 轮转到期的清理；overflow 单独计数且容量满时仍能阻断。身份使用 R01 SecurityClientIP，未规范化/不可信原始头不能成为 key。所有限流/上限在真实查库前生效，Retry-After 向上取整至少 1 秒。
  - 新增 request_metadata 的 UTF-8 安全截断与 64 字节 ID/512 字节 UA 规则，并在 RequestLogger、ClientRequestID、session binding 和 Ops 持久化共用；Caddy 入口限制只作为第二层，后端限制不可省略。
  - 上游 183 入口聚合表、cleanup 工具、`ops_ingress_reject*` service/repository/handler、Caddy edge-security 额外页面及删除本地错误详情字段均不移植；健康信息合并到现有 Ops 页面，不新增第二套系统日志。
- R23 Server-Timing：collector 为请求级并发安全结构，对重叠区间取并集而非求和，最多 2048 区间/指标、48 字符安全模块名和 4096 字节 header；SQL/Redis/外部 HTTP 仅在 context 有 collector 时计时，关闭时无包装开销。response writer 在 WriteHeaderNow/Write/WriteString/Flush 前一次性 finalize，WebSocket 使用同一 role/path gate 生成 upgrade header；CORS expose Server-Timing 并允许受控 UI marker。
  - 管理路径或 `X-Admin-UI-Request:1` 可采集，但最终 header 必须有有效 admin role；`X-User-UI-Request:1` 和用户路径可采集，普通用户最终 header 仍须 allowlist。allowlist 精确限定 auth/me 等认证接口、user/keys/usage/announcements/redeem/subscriptions/channel-monitors、groups available/rates、channels available 和非 public/webhook payment；不能仅按 `/api/v1` 或 `/payment` 泛匹配。
  - 966afd1b4 必须随基础一起落：Antigravity 等调用方用 `servertiming.Do(client,req)`，不替换其可配置的 Transport 类型；SQL wrapper 对只实现 Begin/Exec/Query 的旧 driver 保持 database/sql fallback，不能因实现 context 接口而返回 ErrSkip 破坏查询。
- 9c56fe0b0bd72c7d3630830deda1412e341fe6b2：`OpsClientBusinessLimitedReasonLocalPolicyDenied` 已存在于 `backend/internal/service/ops_upstream_context.go:48`，且 Grok chat bridge（`openai_gateway_grok_chat_bridge.go:666`）与 Messages（`openai_gateway_messages.go:329`）已接入；本版补齐其余 6 处 OpenAI Fast 本地策略拒绝路径（`openai_gateway_service.go:3507,4246`、`openai_gateway_chat_completions.go:306`、`openai_gateway_chat_completions_raw.go:123`、`openai_gateway_responses_chat_fallback.go:166`、`openai_ws_forwarder.go:3314`、`openai_ws_v2_passthrough_adapter.go:289,494,518`），统一标业务限制并排出 SLA，不写 upstream failure。
- R22 扩展行为（不复制上游整套 Ops）：
  - `formatDateTimeLocalInput` 初始化自定义时间；SLA request_count_sla=0 返回中性；趋势图使用固定 360px；formatBytes 的档位下界为 0。告警编辑器 Number.isInteger 校验 sustained 1–1440/cooldown 0–1440，阈值允许小数。设置面板每次打开清 settingsLoaded，所有请求成功才允许保存。告警分页 requestId 使筛选和卸载后的旧响应/错误/loading 失效，loadMore 捕获同一代 ID。
  - TTFT 请求详情 raw/preagg 查询分别读取 `ul.first_token_ms`、`o.time_to_first_token_ms`，新增 sort=ttft_desc 和 nullable first_token_ms 响应，不加表列（e9f5add97）；账号名前端仅收集当前页正整数 account_id，经 accounts API 映射并缓存，失败/未知回退 `#id`（ba280b3d5）。Ops 错误参数 complete custom range 改 start_time/end_time，不完整回退 1h；系统清理按 error code 显示具体原因。
  - Google `SetOpsLocalErrorType` 记录 type/code；4xx 映射 invalid_request/authentication/permission/not_found，平台配置错误保持平台归因，request-scoped 错误保留上游明细但不归上游（3abd64658）。指标 SQL 加 `is_count_tokens=FALSE`（03ae510c6）。业务限制理由只扩展现有 context/error JSON，count_tokens 已存在列无需迁移；model config 404 仍清楚对客但 SLA 排除（5c4101ac5、6b0ec50f2）。
  - SSE `MarkOpsStreamError` 只记录第一根因及 intendedStatus，status<400 分支也生成日志；不得改对客 200 或重复计数。opsCaptureWriter 全部方法检查释放后的 ResponseWriter，Hijack 等返回明确错误。
  - `OpsUpstreamErrorEvent` JSON 增 proxy_id/proxy_name/dropped_earlier_attempts，不加数据库列；只存 ID、名称和 direct/no_proxy/unknown，永不存代理 URL/凭据，WS 无托管代理按 unknown。读取旧 JSON 用定点 sjson 补键，保留未知字段/顺序。事件数组最新优先，最多 256/512KiB，最新 16 保留 body/detail，旧项 URL/message 最多 512，最旧项记录丢弃数，最新单项超预算也保留（e9e3c46cb、4c1f920d5）。
  - 系统日志 access 持久化默认 false，warning/error/audit 保持；Ops cleanup 用独立 SystemLogRetentionDays 和 runtime retention，部署默认 30 天，1–3650 覆盖，配置解析失败用安全默认，重载同步 sink 与 cleanup。内存数据在 cgroup used+concrete limit 齐全时全取 cgroup，否则全取 host，不混源；明确零与 unavailable null 分开。告警指标 account_temp_unscheduled_count 仅统计当前 TempUnschedulableUntil>now 的账号。
  - 6582260bc860f6f8e03f20baea687e318941d582：`OpsRuntimeLogConfig.RequestRetentionDays *int` 区分缺省与显式 0，范围 0–3650；系统日志 retention 仍 1–3650。未配置时读取 `dashboard_aggregation.retention.usage_logs_days`，聚合关闭的旧部署回退 0；显式保存后聚合关闭仍调度 `dashboard:retention`。读取失败/非法值跳过本轮，usage_billing_dedup 截止不晚于请求日志且 0 时两者均永久。按月分区先删过期分区，再清边界分区旧行；usage 清理及 rollup invalidation 均按 `(tableoid,ctid)` 匹配。即使聚合关闭也注册清理任务，running CAS、后台超时和 leader lock 防重入。前端 LogRetentionSelect 提供预设/自定义/永久，加载失败禁止保存并补中英文。
  - RecordErrorBatch 失败直接返回，不 fallback 单插；清理成功 info 日志；websearch ErrSettingNotFound 缓存空禁用配置，其他错误不伪装首次启动；BaseDialog show=false→true 重置 modal-body scrollTop。
  - 首屏 favicon 服务端与 Vite 开发注入共用只允许单斜杠相对路径、data:image 和 http(s) 的规则，HTML 属性转义；app store 公开设置到达前法律页品牌骨架而非默认 logo 闪烁（500f24169）。安全审计侧栏项移除 hideInSimpleMode（0d7b6ae64）。
  - 3f2ef6046844554aca25a85314b2052cbdf43486：仓储新增 `ListOpsAccountsForStats(ctx, platform, groupID)`，Ent Select 仅 PRD 所列 11 个统计字段、按 id 稳定排序，group 用 `HasAccountGroupsWith` 在 DB 过滤；service 优先走该接口，fallback 分页也传 groupID，让并发和可用性共享集合。GetConcurrencyStats、GetUserConcurrencyStats、GetAccountAvailability、GetRealtimeTrafficSummary 对 context canceled 和 `canceling statement due to user request` 直接结束，避免二次响应。
  - 362f9e77bf189a17ff12970b6dee6332a4f9fefb：基线已存在 `backend/internal/service/leader_lock.go`（`LeaderLockCache` 接口）与 `backend/internal/repository/leader_lock_cache.go`（`NewLeaderLockCache`，Redis `SET NX PX` + Lua compare-delete，前缀 `leader:lock:`，已在 `repository/wire.go:183` 注入），且 `ops_advisory_lock.go:16` 已有 `tryAcquireDBAdvisoryLock`。本版直接复用已有接口与实现，抽共用 `tryAcquireSingletonLeaderLock` 接入尚未覆盖的三项周期任务（`DashboardAggregationService`、`PaymentOrderExpiryService`、`SubscriptionExpiryService`）：优先 Redis，错误时降级 PostgreSQL advisory lock，无缓存/DB 返回 no-op release 和 true；dashboard TTL 5min、payment 3min、subscription reminder 5min，每轮 defer release 且 Redis release 独立 2 秒 timeout；保留每服务 running CAS、原后台 timeout、watermark、对账/邮件幂等，无迁移。
- R23：`userRepo.Delete` 先取 `dbent.TxFromContext`，存在则复用当前 executor 不 commit；无外层事务才开启/提交自己的事务，失败回滚用户与审计（bba86f97d）。705fe7d880 结合 `b92bbf029` 安全终态：`apiKeyRepo.Delete` / `deleteWithTombstone` 同样复用外层 tx，`DeleteUser` 按 1000/页、id 升序枚举全部 Key，在同一事务逐 Key 软删（触发器写 SHA-256 outbox，不建/不写 `deleted_api_key_audits`）后再删用户；commit 后逐 Key/user 失效缓存，任何列表/删除错误中止且回滚。
- R23 设置 PUT（0b5903d45）：同一 body 先解为原始字段 map 再解 `UpdateSettingsRequest`；反射 value-typed 顶层字段 JSON tag 建立字段→设置键映射，把未出现键加入 `OmittedSettingKeys` 并在 `SetMultiple` 前删除。显式空/false/0 不属于 omission；指针字段不走通用过滤，`forwarded_client_ip_headers`、`api_key_acl_trust_forwarded_ip` 等继续专门 merge/fail-closed 规范化，`smtp_from_email` 特映射 `SettingKeySMTPFrom`。部分写完成后从存储重读刷新缓存，失败只 warning，禁止用带零值的请求 struct 覆盖缓存；旧调用 nil/empty omitted set 保持整文档语义，step-up/秘密字段守卫不绕过。
- R23 简易模式（68aa26477）：`SimpleModeConfig.AutoCreateDefaultGroups` 应用默认 true；env 仅显式非空 true/false 覆盖 YAML，空值不覆盖，Load/LoadForBootstrap 共用解析。启动编排中 false 仅跳过 `ensureSimpleModeDefaultGroups`，不删组、不改运行时绑定；管理员初始化作为独立步骤继续，分组 seeding 失败则整体停止且不得初始化管理员，standard 不进入此流程。四个 compose、env/config 示例和部署说明一致，shell 空参数不得把 YAML false 变回 true。
- R25：采纳 `b92bbf029` 安全终态，迁移 310 只加 `ops_system_logs.host VARCHAR(255)`、`ops_system_logs.api_key_id BIGINT` 和 `ops_error_logs.api_key_prefix VARCHAR(32)`（不建 `deleted_api_key_audits`，不加 `attempted_key_prefix`/`deleted_key_owner_user_id`/`deleted_key_name`，不做已删明文 Key 反查）。sink host trim/unknown/255 rune；筛选 host 精确或 api_key_id 正整数。有效 Key 发生错误时保存最多 8 字符可空前缀；鉴权早退 fallback 使用专用 `ContextKeyOpsFallbackAPIKey` 含 user/group/platform 快照，Ops 日志与前端绝不保存或展示完整 Key。
  - 前端 `shouldMarkAdminUIRequest` 只负责标识，不是安全边界；生产不展示额外敏感诊断。普通用户收到的依赖明细也只允许安全枚举，后续如需降粒度可用同一 collector 输出裁剪，不得泄露 SQL/命令体。

## 4. 数据库迁移
| 编号 | 文件名 | 内容 | 对应上游迁移 | 回滚方式 |
|---|---|---|---|---|
| 300 | `backend/migrations/300_audit_logs.sql` | 建 `audit_logs`（id、created_at、actor_user_id、actor_email、actor_role、auth_method、credential_masked、action、method、path、request_id、client_ip、user_agent、request_body、status_code、latency_ms、extra jsonb），4 个索引：`(created_at DESC,id DESC)`、`(actor_user_id,created_at DESC)`、`(action)`、`(client_ip)` | 180_audit_logs.sql | 新表，代码回滚后保留不用；确需清理时手工 `DROP TABLE audit_logs` |
| 301 | `backend/migrations/301_add_users_email_alias_dedup_index_notx.sql` | `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_email_dot_stripped ON users ((REPLACE(LOWER(TRIM(email)),'.','')) text_pattern_ops) WHERE deleted_at IS NULL;` 普通索引，不是唯一索引 | 190_add_users_email_alias_dedup_index_notx.sql | `DROP INDEX CONCURRENTLY IF EXISTS idx_users_email_dot_stripped` |
| 302 | `backend/migrations/302_scoped_admin_api_keys.sql` | 建 `scoped_admin_api_keys`（含 `deleted_at`），`created_by` 外键 `users(id)` | 247_scoped_admin_api_keys.sql | 新表，保留不用 |
| 303 | `backend/migrations/303_passkey_credentials.sql` | `passkey_user_handles`、`passkey_credentials` 及 2 个索引 | 191_passkey_credentials.sql | 新表，保留不用 |
| 304 | `backend/migrations/304_prompt_audit.sql` | 提示词审计 jobs/events/配置表 | 181_prompt_audit.sql | 新表，保留不用 |
| 305 | `backend/migrations/305_prompt_audit_full_prompt.sql` | `prompt_audit_events.full_prompt` | 182_prompt_audit_full_prompt.sql | 列保留不用 |
| 306 | `backend/migrations/306_content_moderation_matched_keyword.sql` | `content_moderation_logs.matched_keyword` | 156_content_moderation_matched_keyword.sql | 列保留不用 |
| 307 | `backend/migrations/307_content_moderation_engine_meta.sql` | `content_moderation_logs.engine_meta jsonb` | 238b_content_moderation_engine_meta.sql | 列保留不用 |
| 308 | `backend/migrations/308_ops_metrics_ttft_sample_count.sql` | 普通事务、幂等迁移：`ops_metrics_hourly` 与 `ops_metrics_daily` 分别 `ADD COLUMN IF NOT EXISTS ttft_sample_count BIGINT NOT NULL DEFAULT 0`；沿用上游 `SET LOCAL lock_timeout='5s'` 和 `statement_timeout='10min'`，无 CONCURRENTLY | 145_ops_metrics_ttft_sample_count.sql（69b4654510） | 旧代码不读新列，回滚代码即可；确需撤销时手工删除两列 |
| 309 | `backend/migrations/309_auth_cache_invalidation_outbox.sql` | 普通事务：建持久认证失效 outbox、4 个索引、enqueue 函数和 api_keys/users/groups/user_allowed_groups 触发器；只存 SHA-256 cache_key，不存明文 | 184_auth_cache_invalidation_outbox.sql（b92bbf029） | 新表保留不用；回滚代码前可停止 worker，确需撤销须手工逐表 DROP TRIGGER/FUNCTION/TABLE，不改已应用文件 |
| 310 | `backend/migrations/310_ops_log_filters_and_key_attribution.sql` | 普通事务：`ops_system_logs` 新增可空 `host VARCHAR(255)`、`api_key_id BIGINT`；`ops_error_logs` 新增可空有效 Key 前缀 `api_key_prefix VARCHAR(32)`（采纳 `b92bbf029` 不新建 `deleted_api_key_audits`，不加已删明文反查列） | 175、154、147（2c2e50ba5、bad87ff53、ddf063352 有效前缀部分） | 列保留不用；确需回滚手工删列 |
| 311 | `backend/migrations/311_ops_system_log_filter_indexes_notx.sql` | `_notx`：host+created_at DESC、api_key_id+created_at DESC 并发索引；先清理同名 INVALID 索引再 CREATE INDEX CONCURRENTLY | 175a、155（同上） | DROP INDEX CONCURRENTLY |
| 312–319 | 留空 | | | |
说明：生产当前停在 v0.3.20（最大迁移 `282`），执行 300–311 前**必须先完成 V07 迁移 `283–291`**。`users` 是大表，301 必须 `_notx` 非事务执行（`backend/internal/repository/migrations_runner.go:53,208,450-451`）。302 依赖 `users`，300/302 不建外键到 `audit_logs`。309 是普通事务 DDL/触发器迁移，不含 CONCURRENTLY。310 仅普通 ADD COLUMN，311 含 CONCURRENTLY 且按 V04 的 INVALID 索引自愈执行。会话绑定、面板限流、step-up、黑名单、人机验证和 Server-Timing 只用 settings、Redis 和配置，不建表。所有文件一经上线不得修改（runner 按文件名记 SHA256）。

## 5. 配置与开关
| 键 | 位置 | 默认值 | 说明 |
|---|---|---|---|
| `api_key_acl_trust_forwarded_ip` | settings（已有） | false | R01 信任转发 IP |
| `forwarded_client_ip_headers` | settings（新增），`security.forwarded_client_ip_headers`（config） | `[]` | R01 自定义 IP 头 |
| `panel_rate_limit_settings` | settings | `{"enabled":false,"user_rpm":240,"heavy_rpm":60,"exempt_admin":true,"public_ip_rpm":300}` | R02，CCAI 改默认关 |
| `audit_log_retention_days` | settings | 180 | R03，≤0 永久 |
| `session_binding_enabled` | settings | false | R04 |
| `step_up_enabled` | settings | false | R05 |
| `api_key_create.max_active_per_user` | config.yaml | 200 | R07，0 不限 |
| `api_key_create.max_per_user_per_hour` | config.yaml | 60 | R07 |
| `registration_email_blacklist` | settings | `[]` | R09，上限 20000 |
| `captcha_provider` 及腾讯/阿里云参数 | settings | 由现有 Turnstile 配置推导 | R10，密钥只写 |
| `passkey_enabled`、`webauthn.rp_id`、`webauthn.rp_origins` | settings / config | false / 空 | R11 |
| `admin_api_key_legacy_enabled` | settings（CCAI 新增） | true（V09 改 false） | R12 兼容期 |
| 提示词审计总开关 | settings | false | R13 |
| `server.enable_server_timing` | config.yaml / env | false | R23，响应观测 |
| `simple_mode.auto_create_default_groups` / `SIMPLE_MODE_AUTO_CREATE_DEFAULT_GROUPS` | config.yaml / env | true | R23，仅控制启动默认分组补齐，空 env 不覆盖 YAML |
| `server.max_header_bytes` / `server.read_header_timeout` | config.yaml | 65536 / 30（保留本地） | R24 |
| `gateway.text_max_body_size` | config.yaml | 33554432 | R24，≤通用上限 |
| `api_key_auth_cache.lookup_concurrency` | config.yaml | 64 | R24 |
| `api_key_auth_cache.invalid_abuse.*` | config.yaml | true / 120 / 60s / 60s / 16384 | R24，enabled、threshold、window、block、capacity |

## 6. 接口契约变化
新增：
- `GET /api/v1/admin/audit-logs`、`GET /:id`、`POST /clear`（body 带 `totp_code`）
- `POST /api/v1/user/totp/step-up` → `{expires_in}`
- `GET/POST /api/v1/admin/settings/admin-api-keys`、`PUT/DELETE /:id`、`POST /:id/rotate`；`GET .../permissions`（权限目录）
- 黑名单：`GET/PUT /admin/settings/registration-email-blacklist`、`POST /admin/users/email-blacklist/preview`、`POST /admin/users/email-blacklist/disable`（以 721dfb282 实际路径为准）
- Passkey：`/auth/passkey/login/{begin,finish}`、`/user/passkeys/*`
- 提示词审计：`/admin/prompt-audit/*`
- 鉴权缓存失效健康（R24）：`GET /api/v1/admin/ops/auth-cache-invalidation/health`（归属 `ops.read`，返回 outbox 待处理/最老延迟/最大尝试/错误、订阅连接态、lookup 并发与无效鉴权限流计数）
变化：
- 新错误码：`STEP_UP_REQUIRED`、`STEP_UP_TOTP_NOT_ENABLED`、`STEP_UP_ADMIN_API_KEY_FORBIDDEN`（403）；`SESSION_BINDING_MISMATCH`（401）；`PANEL_RATE_LIMITED`（429 + `Retry-After`）；`LAST_ADMIN_DEMOTE_FORBIDDEN`（400）；`API_KEY_COUNT_EXCEEDED`（403）、`API_KEY_CREATE_RATE_LIMITED`（429）；`INVALID_AUTH_RATE_LIMITED`（429 + `Retry-After`）、`API_KEY_AUTH_OVERLOADED`（503，Google 为 RESOURCE_EXHAUSTED）；`PROMPT_AUDIT_CONFIG_UNAVAILABLE`（503）；管理 key 越权 403 `FORBIDDEN`。
- `POST/PUT /admin/users` 接受 `role`；`POST /admin/users` 的 `balance` 改为 `*float64`（区分缺省采用系统默认与显式 0）。
- `GET/PUT /admin/settings` 增加上表各字段且 `PUT` 支持真正的部分字段写（未传顶层 value 字段不覆盖）；旧字段不变。
- JWT 增加 `sid`、`bnd` 两个可选 claim，旧 token 兼容。
- OAuth 启动接口：浏览器跳转仍 302；`Accept: application/json` 时返回 `{auth_url}`。
- Ops 指标与保留（R22）：`GET /api/v1/admin/ops/dashboard/overview` 新增 `output_tps`（可空 P5/P10/P50/Avg 与 `sample_count`）；`GET /api/v1/admin/ops/dashboard/openai-token-stats` 路径不变但默认覆盖全平台模型；`GET /api/v1/admin/ops/requests` 新增 `sort=ttft_desc` 与可空 `first_token_ms`；`OpsRuntimeLogConfig` 新增 `request_retention_days *int`（0–3650，0 永久，nil 保持原值）。
- Server-Timing（R23）：开启 `server.enable_server_timing` 后，已认证管理员请求与 allowlist 内普通用户 Web API 响应新增 `Server-Timing` 头（CORS expose `Server-Timing`、允许 `X-Admin-UI-Request` / `X-User-UI-Request` 标识头）；公开/网关/未认证请求始终不返回该头。
- Ops 系统日志筛选与有效 Key 归因（R25）：`GET /api/v1/admin/ops/system-logs` 与 `POST /api/v1/admin/ops/system-logs/cleanup` 新增 `host`（精确匹配）与 `api_key_id`（正整数）筛选参数；`ops_error_logs` 详情响应新增可空 `api_key_prefix`（最多 8 字符，绝不返回完整 Key）。

## 7. 测试方案
移植的上游测试（构建标签 `unit` 或 `integration`，照上游文件头）：
- `backend/internal/server/middleware/audit_log_test.go`、`backend/internal/server/middleware/session_binding_test.go`、`backend/internal/server/middleware/step_up_test.go`、`backend/internal/server/middleware/panel_rate_limit_test.go`、`backend/internal/server/middleware/custom_admin_keys_test.go`、`backend/internal/server/middleware/custom_admin_key_rate_limit_test.go`、`backend/internal/server/middleware/admin_auth_test.go`（合并本地运维角色用例）
- `backend/internal/service/audit_log_test.go`、`backend/internal/service/setting_panel_rate_limit_test.go`、`backend/internal/service/registration_email_alias_test.go`、`backend/internal/service/registration_email_blacklist_test.go`、`backend/internal/service/admin_user_email_blacklist_test.go`、`backend/internal/service/auth_registration_email_blacklist_test.go`、`backend/internal/service/api_key_service_create_limit_test.go`、`backend/internal/service/totp_verification_method_test.go`、`backend/internal/service/custom_admin_key_*_test.go`、`backend/internal/service/passkey_test.go`、`backend/internal/service/aliyun_captcha_service_test.go`、`backend/internal/service/auth_service_captcha_test.go`
- `backend/internal/repository/user_repo_email_alias_test.go`、`backend/internal/repository/user_repo_email_blacklist_integration_test.go`、`backend/internal/repository/custom_admin_keys_postgres_test.go`、`backend/internal/repository/api_key_create_count_test.go`
- `backend/internal/pkg/adminaccess/*_test.go`、`backend/internal/pkg/ip/ip_test.go`
- `backend/internal/handler/admin/user_handler_role_stepup_test.go`、`backend/internal/handler/admin/email_blacklist_handler_test.go`、`backend/internal/handler/auth_oauth_captcha_start_test.go`、`backend/internal/handler/passkey_handler_test.go`
- `backend/internal/server/routes/custom_admin_key_access_test.go`、`backend/internal/server/routes/custom_admin_key_full_access_test.go`
- 前端：`frontend/src/composables/__tests__/useStepUp.spec.ts`、`frontend/src/components/admin/settings/__tests__/AdminAccessKeysSettings*.spec.ts`、`frontend/src/components/admin/settings/__tests__/RegistrationEmailBlacklistEditor.spec.ts`、`frontend/src/utils/__tests__/registrationEmailBlacklist.spec.ts`、`frontend/src/views/admin/__tests__/SettingsView.spec.ts` 相关段
新增：
- `backend/internal/server/routes/admin_access_catalog_coverage_test.go`（3.13）
- `backend/internal/server/middleware/admin_auth_legacy_switch_test.go`：兼容开关开/关、legacy 使用写审计
- `backend/internal/server/middleware/admin_auth_test.go` 追加：scoped key 访问 `/ops/unified-errors/export` 需 `ops.errors.export`；运维角色 JWT 放行清单不变
- `backend/internal/server/middleware/audit_log_ccai_test.go`：CCAI 敏感读取和 omit 表命中
- `backend/internal/pkg/ip` 追加：Ops 错误日志和 API Key ACL 对同一请求取到同一 IP
- `backend/internal/service/admin_user_role_test.go`：本地运维角色写入、别名角色编辑不被改写、最后管理员
- SQL 回归：把 3.9 的查重 SQL 放进 `repository` 集成测试，用造好的别名数据断言结果和 `NormalizeEmailForAliasDedup` 一致
命令：
```
cd backend && go test -tags=unit ./internal/pkg/... ./internal/server/... ./internal/service/... ./internal/handler/...
cd backend && go test -tags=integration ./internal/repository/...
cd frontend && pnpm install && pnpm test -- --run && pnpm typecheck && pnpm build
```

## 8. 发布与回滚
- 生产前置：生产当前运行 v0.3.20（最大迁移 `282`），部署 V08（迁移 `300–311`）前**必须先完成 V07（v0.3.23，迁移 `283–291`）发布与迁移**，且执行 3.9 存量邮箱别名只读查重 SQL 并完成处理。
- 上线顺序：确认 V07 迁移 `283–291` 与 3.9 查重处理完成 → 发布 V08，迁移 300–311 自动执行（301/311 非事务，308–310 普通事务，309 触发器/outbox 与 310/311 筛选索引随发布验证）；除本版明确的无效鉴权保护外，其余新开关保持默认关闭。
- 灰度开开关：第 1 天确认审计写入正常 → 第 3 天开面板限流（先观察 429 量）→ 管理员都启用 TOTP 后开 step-up → 最后视情况开会话绑定。
- 通知脚本维护者生成新 key 并替换旧 key。
- 回滚：代码回滚到上一版即可，新表和新列不影响旧代码；先把 `step_up_enabled`、`session_binding_enabled`、面板限流关掉再回滚，避免回滚后前端没有对应弹窗。已签发的带 `sid/bnd` 的 JWT 旧代码能解析（多余 claim 被忽略）。scoped key 回滚后全部失效，只剩旧全局 key，所以兼容期内不要删除旧 key。

## 9. 风险
- 统一 IP 改变 Ops 错误日志和 usage 里的 IP 字段语义，反代部署不开开关会看到代理 IP。
- 审计中间件读请求体：大体积导入（账号 `POST /accounts/data`、价格导入）只读到上限，需确认 `AuditRequestBodyCaptureLimit` 和 CCAI `request_body_limit.go` 的上限配合，不能让 handler 读不到完整 body。
- 权限目录按 FullPath 精确匹配，CCAI 路由改名会让对应权限静默失效，靠覆盖测试兜底。
- 账户、分组范围的资源过滤中间件依赖上游 handler 结构，CCAI 的账号 handler 有本地字段（finance profile、team workspace），资源过滤要逐个核对。
- step-up 对运维角色也生效，运维账号没开 TOTP 时会被挡在导出之外。
- vue-i18n 的 `te` 语义变化影响多语言错误提示回落。
- 新 Go 依赖（腾讯云、阿里云、webauthn）增大二进制，需过安全扫描。
