# V08（v0.4.7）后台安全加固 验收标准

> 基线：`main` v0.3.23（`c24128c34`，最大迁移 `291_account_spark_shadow_unique_fix_notx.sql`，详见 `baseline-audit.md`）。生产当前运行 v0.3.20（最大迁移 `282`），上线 V08 前须先完成 V07 迁移 `283–291`。独立内容中心分支（`feat/content-v04`）不在 `main` V08 范围；`deleted_api_key_audits` 采纳上游 `b92bbf029` 安全终态（不新建该表、不留存/反查已删明文 Key）。

## 1. 完成定义
- R01–R25 每个需求的用例全部通过，反向用例（攻击或异常输入）全部被拒。
- 迁移 300–311 在一份已完成 V07（`283–291`）的生产库快照上执行成功；301/311 以非事务方式执行并处理 INVALID 索引，308 普通事务只新增两个 `ttft_sample_count` 列，309 普通事务新建 SHA-256 `auth_cache_invalidation_outbox` 与四表触发器，310 普通事务只新增可空 `ops_system_logs.{host,api_key_id}` 与 `ops_error_logs.api_key_prefix`（不新建 `deleted_api_key_audits`）；`schema_migrations` 记录全部 12 个文件名和 SHA256。
- 所有新开关在升级后保持默认值（面板限流、会话绑定、step-up、Passkey、提示词审计、Server-Timing 都是关闭）。不改设置时，现有登录、后台、网关行为和 V07 一致。
- `backend/internal/server/routes/admin_access_catalog_coverage_test.go` 通过：每条 `/api/v1/admin/` 路由（基线 461 条 + V08 新增路由）要么登记在权限目录，要么在 `fullAccessOnlyRoutes` 清单里，且目录无不存在的 stale 路由。
- 上线前查重 SQL（tech-design 3.9）已在生产只读副本上跑过，结果和处理清单已存档。
- 后端 `go test -tags=unit`、`-tags=integration`，前端 `pnpm test`、`typecheck`、`build` 全部通过（注：独立内容中心分支的 e2e 不在 `main` V08 范围）。

## 2. 验收用例
| 用例 ID | 关联需求 | 前置条件 | 步骤 | 预期结果 | 验证方式 |
|---|---|---|---|---|---|
| V08-AC01 | R01 | 信任转发 IP 关闭，`server.trusted_proxies` 为空 | 带 `X-Forwarded-For: 1.2.3.4` 请求一个有 IP 白名单 `1.2.3.4` 的 API Key | 403 `ACCESS_DENIED`；伪造的转发头不被信任 | `backend/internal/pkg/ip/ip_test.go`、`backend/internal/server/middleware/api_key_auth_test.go` |
| V08-AC02 | R01 | 信任转发 IP 开启，自定义头 `["CF-Connecting-IP"]` | 同时带 `CF-Connecting-IP: 5.6.7.8` 和 `X-Real-IP: 9.9.9.9` | 取 5.6.7.8；API Key ACL、审计、Ops 错误日志及全部 35 处非测试消费方 IP 一致 | `backend/internal/pkg/ip` 新增一致性用例 |
| V08-AC03 | R01 | 开关开/关；编辑器已有 16 项及重复项；可注入非法后端输入 | 保存 `Host`、`Authorization`、`X Bad`；输入不同大小写/空格/非法 token，按 Enter/Tab/失焦/粘贴/空 Backspace，组字时按 Enter；保存并重进 | 后端对危险/非法头 400 且不落库；前端只在开关开启显示，规范化、大小写去重、最多 16 项，非法/超限提示，组字不提交，空 Backspace 删末项，保存后规范化且草稿清空（80dd2929a、344f30391） | 上游 `NormalizeForwardedClientIPHeaders` 测试 + SettingsView spec |
| V08-AC04 | R01 | 两个实例 | 在 A 实例改设置 | B 实例在下一个请求起用新设置，不需要重启 | 手工 |
| V08-AC05 | R02 | 面板限流开启，`user_rpm=5`，管理员豁免关 | 同一普通用户 1 分钟请求 `/api/v1/user/profile` 6 次 | 第 6 次 429 `PANEL_RATE_LIMITED`，带 `Retry-After` | `backend/internal/server/middleware/panel_rate_limit_test.go` |
| V08-AC06 | R02 | 同上 | 同一用户 1 分钟内调 `/v1/chat/completions` 10 次 | 网关不受面板限流 | 手工 + 路由测试 |
| V08-AC07 | R02 | `public_ip_rpm=3` | 从公网 IP 调 `/api/v1/settings/public` 4 次；从 127.0.0.1 调 10 次 | 公网第 4 次 429 `PANEL_RATE_LIMITED`；回环/内网地址不计数 | `backend/internal/server/middleware/panel_rate_limit_test.go` |
| V08-AC08 | R02 | 升级后不改设置 | 读 `GET /admin/settings` | `panel_rate_limit_settings.enabled=false` | `backend/internal/service/setting_panel_rate_limit_test.go`（改默认后） |
| V08-AC09 | R03 | 审计页含长操作者/动作/路径、不同认证方式、成功/4xx/5xx 和各时间范围数据 | 管理员 `PUT /admin/groups/:id`；打开列表/详情；切换预设、自定义并取消/确认、三个下拉及重置 | 落库含 actor、`auth_method=jwt`、动作、request_id、状态和脱敏 body；列表显示方法/路径/耗时、长文本 title 和本地化认证方式，详情分区且正文纯文本；预设即查，自定义本地时分转 RFC3339、取消不改原范围，下拉即查和重置正确（35748d8c51bf80eef86df0e874b8c695a9c2d925） | `backend/internal/server/middleware/audit_log_test.go`、AuditLogView spec + 浏览器 |
| V08-AC10 | R03 | — | `POST /admin/openai/create-from-codex-pat`、`POST /admin/grok/sso-to-oauth`、`PUT /admin/backups/image-storage`、`POST /admin/backups/image-storage/test`、`PUT /admin/settings/web-search-emulation`、`POST /admin/upstream-wallets/:id/accounts`（body 含 PAT/SSO/S3/搜索 API Key） | 记录存在，`request_body` 为 `<credential-bearing body omitted>` | `backend/internal/server/middleware/audit_log_ccai_test.go` |
| V08-AC11 | R03 | — | 调 `GET /admin/finance/exports/:job_id/download`、`GET /admin/ops/unified-errors/export`、`GET /admin/accounts/:id/finance/profile`、`GET /admin/backups/image-storage` | 四次敏感 GET 各写一条，动作名按 tech-design 3.3 | `audit_log_ccai_test.go` |
| V08-AC12 | R03 | — | 调普通 GET `/admin/users`；触发一次网关 502 | 审计不写；网关错误只进 `ops_error_logs`，审计表无新行 | `audit_log_ccai_test.go` + 手工查表 |
| V08-AC13 | R03 | 管理员未启用 TOTP；另模拟状态接口失败/重复点击和已启用 | 打开清空入口并直接请求 `POST /admin/audit-logs/clear` | 未启用时直接提示先启用且不弹验证码/确认；状态读取失败不打开确认，重复点击不并发状态请求；已启用才进入确认，后端无 TOTP 仍拒绝且表不变（35748d8c51bf80eef86df0e874b8c695a9c2d925） | 上游 `audit_log_handler` 测试 + AuditLogView spec |
| V08-AC14 | R03 | 管理员已启用 TOTP | 带错误 TOTP 清空；再带正确 TOTP 清空 | 错误时拒绝；正确时表清空后只剩一条清空留痕；没有单条删除接口（`DELETE /admin/audit-logs/:id` 返回 404） | 同上 + 路由测试 |
| V08-AC15 | R03 | `audit_log_retention_days=1` | 插入 2 天前的记录，触发 `runRetentionOnce` | 旧记录被删，新记录保留 | `backend/internal/service/audit_log_test.go` |
| V08-AC16 | R03 | 数据库只读或写入失败 | 管理员改设置 | 业务请求成功，审计丢失有错误日志 | `audit_log_test.go` |
| V08-AC17 | R03 | 运维角色账号 | 访问 `/admin/audit-logs` | 403 | `admin_auth_test.go` |
| V08-AC18 | R04 | 会话绑定开启 | 在 IP-A 登录，用同一 access token 从 IP-B 请求 | 401 `SESSION_BINDING_MISMATCH`；该会话家族 refresh token 全部失效；审计写 `auth.session_binding_mismatch` | `backend/internal/server/middleware/session_binding_test.go` |
| V08-AC19 | R04 | 开启前签发的旧 token（无 `bnd`） | 开启后请求 | 放行；下一次刷新后 token 带 `bnd` | `session_binding_test.go` |
| V08-AC20 | R04 | 会话绑定关闭 | 换 IP 请求 | 放行 | 同上 |
| V08-AC21 | R05 | step-up 开启，管理员已启用 TOTP，未验证 | `POST /admin/backups`、`PUT /admin/backups/image-storage`；另调只读测试 `POST /admin/backups/image-storage/test` | 前两者 403 `STEP_UP_REQUIRED`，前端弹框输入正确 TOTP 后自动重试成功；`image-storage/test` 不被 step-up 拦截但审计省略请求体 | `step_up_test.go`、`useStepUp.spec.ts`、手工 |
| V08-AC22 | R05 | 同上 | 同时触发 3 个受保护请求 | 只弹一个框，验证后 3 个请求都重试 | `useStepUp.spec.ts`（c64145312） |
| V08-AC23 | R05 | step-up 开启 | 用旧全局 key、全权 scoped key 分别调 `POST /admin/backups/:id/restore`、`PUT /admin/backups/image-storage`、`POST /admin/finance/exports` | 全部 403 `STEP_UP_ADMIN_API_KEY_FORBIDDEN`，敏感写操作不执行 | `step_up_test.go` + CCAI 路由用例 |
| V08-AC24 | R05 | step-up 开启，管理员未启用 TOTP | `GET /admin/accounts/data` | 403 `STEP_UP_TOTP_NOT_ENABLED` | `step_up_test.go` |
| V08-AC25 | R05 | step-up 开启 | `PUT /admin/settings` 把 `step_up_enabled` 改为 false，不带 step-up | 403；验证后可关闭 | 上游 `EnforceStepUpAlways` 用例 |
| V08-AC26 | R05 | step-up 关闭 | 调全部受保护接口 | 行为和 V07 一致；备份幂等键重复提交仍返回同一任务 | `data_management_handler_test.go` 回归 |
| V08-AC74 | R05 | step-up 开启，BackupView 已加载 S3 表单 | 未验证时保存 S3，完成 TOTP 后自动重试；再次保存但在验证框取消 | 成功后只保存一次并刷新配置；取消时不显示网络错误或保存成功、不发出更新请求，loading 均复位 | `BackupView.spec.ts`、`useStepUp.spec.ts`（288d3a1cc）+ 浏览器 |
| V08-AC27 | R06 | step-up 开启，管理员和普通用户分别启停 TOTP；创建管理员时可在验证框取消 | 创建用户 `role=admin`；创建不传 role；分别省略/留空余额、显式填 0 或正数；查询 TOTP 验证方式后实际启停 | 创建管理员需 step-up，取消保留表单不伪报成功，成功后审计有记录；不传 role 是普通用户；管理员 TOTP 始终密码、普通用户按邮箱开关且方式查询一致；余额缺省采用系统默认，显式 0/正数精确保留（35748d8c51bf80eef86df0e874b8c695a9c2d925、0560340bd4c748c436053febd9009674301ecfb2） | `user_handler_role_stepup_test.go`、`totp_verification_method_test.go`、`admin_service_create_user_test.go`、UserCreateModal spec |
| V08-AC28 | R06 | 只有一个管理员 | 把他改成 user | 400 `LAST_ADMIN_DEMOTE_FORBIDDEN` | `admin_user_role_test.go` |
| V08-AC29 | R06 | — | 管理员把自己降级；传 `role=superadmin` | 都被拒 | 同上 |
| V08-AC30 | R06 | 存在 `role=operator` 的老用户 | 编辑他的余额备注（不传 role） | 角色仍为 `operator`；他仍能访问 `/admin/ops/unified-errors/export`，访问 `/admin/users` 403 | `admin_user_role_test.go`、`admin_auth_test.go` |
| V08-AC31 | R07 | `max_active_per_user=2` | 普通用户建第 3 个 Key | 403 `API_KEY_COUNT_EXCEEDED`；删一个后可建 | `api_key_service_create_limit_test.go` |
| V08-AC32 | R07 | `max_per_user_per_hour=2` | 1 小时内建、删、再建共 3 次 | 第 3 次 429 `API_KEY_CREATE_RATE_LIMITED` | 同上 |
| V08-AC33 | R08 | 已有 `user@gmail.com` | 用 `u.s.e.r+x@googlemail.com`、`USER@gmail.com.` 注册和发验证码 | 都提示已注册 | `registration_email_alias_test.go`、`auth_service_register_test.go` |
| V08-AC34 | R08 | 已有 `john.doe@example.com` | 用 `johndoe@example.com` 注册；用 `+tag@example.com` 注册 | 前者允许（非 Gmail 点号有意义）；后者不被并入 `@example.com` | 同上 |
| V08-AC35 | R08 | 开启注册域名限量（如 `limit=1`）与无域名限量两种场景 | 两个并发请求分别用 `a.b@gmail.com` 和 `ab+1@gmail.com` 注册；再并发触发同域名不同收件箱注册 | 同一收件箱别名并发最多一个成功；域名限量与别名锁序（`registration-domain` → `email-alias` → `normalized-email`）无死锁且限量语义保留 | `user_repo_email_alias_test.go`（integration） |
| V08-AC36 | R08 | 已有别名重复的存量账号 A、B | 执行迁移 301；B 换绑到 A 的另一个别名 | 迁移成功；换绑被拒 | 迁移测试 + `auth_service_email_bind_test.go` |
| V08-AC37 | R08 | 造好别名重复数据 | 跑 3.9 查重 SQL | 结果分组和 `NormalizeEmailForAliasDedup` 计算一致 | repository 集成测试 |
| V08-AC38 | R09 | 黑名单含 `ab@gmail.com` | 用 `a.b+x@gmail.com` 注册、发验证码、走 OAuth 邮箱自动注册 | 全部被拒 | `registration_email_blacklist_test.go`、`auth_email_oauth_blacklist_test.go` |
| V08-AC39 | R09 | 黑名单命中普通用户、已禁用用户和管理员，超过 1000 个待处理项；可让中途一批失败 | 保存后预览并确认禁用；让第一批成功、第二批失败再重试 | 预览身份准确；每批最多 1000，管理员/已禁用用户跳过，普通用户禁用且鉴权缓存失效；失败保留未提交队列，重试不重复成功批或伪报全部成功，审计与实际禁用一致；已有 MCP grant 同事务撤销（721dfb282e3bd94b513ad6d2d65dcb27df246369） | `admin_user_email_blacklist_test.go`、RegistrationEmailBlacklistEditor spec |
| V08-AC40 | R09 | — | 保存 20001 条；保存非法地址 | 400，返回错误样例（最多 10 条） | 同上 |
| V08-AC41 | R10 | provider=tencent | 注册时不带票据、带伪造票据 | 都被拒 | `auth_service_captcha_test.go`、`tencent_captcha_service_test.go` |
| V08-AC42 | R10 | provider=aliyun | 正常完成验证码后登录 | 成功；页面 CSP 放行阿里云脚本域名 | `aliyun_captcha_service_test.go`、`security_headers_test.go` |
| V08-AC43 | R10 | 升级前 Turnstile 已开 | 升级后不改设置登录 | 仍要求 Turnstile | `setting_handler_partial_payload_test.go` |
| V08-AC44 | R10 | — | `GET /admin/settings` | 腾讯 SecretKey、阿里云 AccessKey Secret 为脱敏值 | 契约测试 |
| V08-AC45 | R11 | Passkey 开启，RPID 已配置；分别完成和取消注册/删除表单 | 输入当前密码注册 Passkey；退出后用 Passkey 登录；再输密码撤销 | 成功；API 在 begin POST/DELETE body 携带密码；取消/成功清空密码且 busy 防重；审计 `auth.login`，密码和凭据请求体未记录 | `passkey_handler_test.go`、`passkey.spec.ts`、ProfilePasskeyCard spec、浏览器 |
| V08-AC46 | R11 | 未配置 TOTP 也可测；Passkey 已配置 | 以缺失/畸形 body、空密码、错误密码注册/撤销；观察删除弹窗；未配 RPID 时打开开关；已存 passkey_enabled=true 后移除 RPID/origins 再保存普通设置 | 分别 PASSWORD_REQUIRED/PASSWORD_INCORRECT 或对应可见消息，副作用前拒绝且删除弹窗保留可重试；未配 RPID 不可开启；不依赖 TOTP；97f44b21b 下遗留 true 被当作禁用且普通设置保存不被旧值阻塞 | `passkey_test.go`（38ef8dc06）、`webauthn_test.go`、前端错误/重试用例 |
| V08-AC47 | R12 | 创建只含 `finance.read` 的 key | 调 `GET /admin/finance/overview`；调 `POST /admin/finance/exports`；调 `GET /admin/users` | 200；403；403 | `backend/internal/server/routes/custom_admin_key_access_test.go` + CCAI 目录用例 |
| V08-AC48 | R12 | 创建只含 `grok.read` 的 key；另建只含 `channel_monitors.read` 的 key | 前者调 `GET /admin/grok/runtime-sanity`、`POST /admin/grok/sso-to-oauth`、`GET /admin/channel-monitors`；后者调 `GET /admin/channel-monitors/accounts`、`POST /admin/channel-monitors` | 前者 200；403；403；后者 200；403 | 同上 |
| V08-AC49 | R12 | 只含 `ops.read` 的 key | `GET /admin/ops/incidents/overview`、`GET /admin/ops/auth-cache-invalidation/health`；`GET /admin/ops/unified-errors/export` | 前两者 200；后者 403 | 同上 |
| V08-AC50 | R12 | 全权 key | 调 `/admin/settings/admin-api-keys`、`/admin/settings/admin-api-key/regenerate`；调 `/admin/payment/config` | 前两者 403；后者 200 | `custom_admin_key_full_access_test.go` |
| V08-AC51 | R12 | — | 用已撤销、已过期、IP 不在白名单、创建者已被降级的 key 请求；用随机 `adm_sc_` 字符串请求 | 全部 401 `INVALID_ADMIN_KEY`，响应完全相同；审计记录被拒原因 | `custom_admin_keys_test.go` |
| V08-AC52 | R12 | — | 创建全权 key 不带 `confirm_full_access` | 400 | `custom_admin_key_permissions_test.go` |
| V08-AC53 | R12 | — | 查库 `scoped_admin_api_keys` | 只有 `key_hash` 和前缀，没有明文 | `custom_admin_keys_postgres_test.go` |
| V08-AC54 | R12 | `admin_api_key_legacy_enabled=true` | 用旧 `admin-...` key 调 `GET /admin/groups` 和 `/admin/settings/admin-api-key` | 前者 200，审计 `auth_method=admin_api_key_legacy`；后者 403 | `admin_auth_legacy_switch_test.go` |
| V08-AC55 | R12 | `admin_api_key_legacy_enabled=false` | 用旧 key 调 `GET /admin/groups` | 401 `INVALID_ADMIN_KEY`，和错误 key 一致 | 同上 |
| V08-AC56 | R12 | — | 跑覆盖测试（覆盖基线 461 条 + V08 新增路由）；临时加一条未登记的 `/admin/xxx` 路由 | 正常通过，无 stale 路由且无空路由权限（确认已删 `subscriptions.restore`），`/backups/*` 与 `/settings/*` 均在 `fullAccessOnlyRoutes`；加路由后失败 | `admin_access_catalog_coverage_test.go` |
| V08-AC57 | R12 | 账户范围规则只授权平台 openai；权限含点/下划线及未知 ID；新建已确认全权及编辑已有全权 key 各一份；设置页打开安全/注册区域 | 用该 key 读 anthropic 账户；在 ES2020 构建下查看权限标签和分类；逐项比较 catalog 与中英文案；确认全权后切换中英文；编辑已有全权 key 时切换语言；查看中英文规则摘要；在 SettingsView 中修改并保存「注册域名限量」（原 `:79-91`） | 403 或 404，不泄露内容；不依赖 replaceAll，已登记项本地化，未知 label 回退带 ID 的 unknownPermission、category 回退 other，无裸 key；目录无漏项/重复/空文案；语言切换撤销未保存全权选择和确认短语，重新确认才允许保存，但已有 `full_access` 保留；分组、账号类型和平台摘要使用 listSeparator；`registration_domain_limit_enabled` / `registration_domain_limit_per_domain` 完整保留且保存回显正常 | 上游 `custom_admin_key_accounts_test.go` + `AdminAccessKeysSettings*.spec.ts` + `SettingsView.spec.ts` + 权限 composable spec + 构建 |
| V08-AC58 | R13 | 提示词审计关闭 | 压测 `/v1/chat/completions` | p99 延迟和 V07 相比增加 < 1ms | 压测 |
| V08-AC59 | R13 | 开启，意图 `block`，审计节点不可达 | 发送请求 | 请求被拒（fail-closed）；意图 `audit` 时放行 | 上游 securityaudit 测试 |
| V08-AC60 | R13 | 提示词审计开启、模式 `block`，显式开启 `blocking_latest_turn_only=true`（默认 `false` 行为由 V08-AC105 覆盖） | 构造多轮对话，旧轮次含违规内容、紧邻上一轮输出与最新用户输入正常；再在默认 `blocking_latest_turn_only=false` 下发送相同请求对照；管理页查询事件 | 显式开启 `blocking_latest_turn_only=true` 时只审最新用户全部文本块及紧邻上一轮输出，不误报；默认关闭时扫描完整多轮快照并触发拦截/事件；管理页可按条件查询且完整提示词仅管理员可见 | 上游 securityaudit 引擎测试 + `PromptAuditView` spec |
| V08-AC61 | R14 | 升级前已有风控配置（含本地 `ContentModerationActionCyberPolicy` 与按模型 include/exclude 的 `ModelFilter`） | 升级后请求被排除模型与命中 `cyber_policy` 动作的场景 | 行为不变，`cyber_policy` 动作与按模型过滤均完整保留 | `content_moderation_test.go` 回归 |
| V08-AC62 | R14 | 关键词拦截开启 | 命中关键词 | 日志里有 `matched_keyword`；白名单用户不被拦 | 上游 keyword_matcher、allowlist 测试 |
| V08-AC63 | R14 | 各协议 pre-block、关键词及组合/API-only 模式 | 分别在违规词前后、独立块和 reminder 内放关键词，并加入超长 reminder、旧轮/assistant/tool/function 对照 | 各协议和 prefix/suffix/separate/inside 均在调用外部审核及 hash 前拦截并记录关键词；语义 API 仍剔除 reminder，API-only 不因本修复拦截；不扩扫非最近用户轮；observe/off、采样、范围和模型策略不变 | 上游 `content_moderation_reminder_test.go`（7b4de8b6a） |
| V08-AC64 | R15 | R10 开启 | 钉钉、OIDC 登录启动不带验证码票据 | 被拒；带票据后 302 到授权页；`Accept: application/json` 返回 `{auth_url}` | `auth_oauth_captcha_start_test.go` |
| V08-AC65 | R16 | 以 `main` v0.3.23（`c24128c34`）的 `vue-i18n ^11.4.18` 为基线 | 检查 package/lock、`vite.config.ts` 与 `vitest.config.ts` 别名及 `__INTLIFY_JIT_COMPILATION__` 清理、`follow-redirects` + `decode-uri-component` overrides、31 个 `createI18n` spec 与 CI/Dockerfile Node 24；切换 zh/en/de/fr/ru 逐页检查 | 不因 d851a3847 降到 11.4.16；`vite.config.ts:61` 与 `vitest.config.ts:9` 均无残留 JIT 常量，i18n 与编译器一致，安全 overrides 齐全；31 个 `createI18n` 单测全绿；文案、复数、`{'@'}` 显示正常，de/fr/ru 缺失键 `te` 回落合理 | 依赖/构建配置检查 + `pnpm test` + 手工 |
| V08-AC66 | R16 | — | `pnpm build` 后 grep 产物 | 没有 `new Function`、`eval`；CSP 不需要 `unsafe-eval` | 命令 |
| V08-AC67 | R17 | 管理员保护规则、临时 DB 错误、两个标签页 | 停用/删除管理员；模拟非 NotFound；同时刷新 | 400 和指定码；临时故障 5xx 不登出；一次轮换后两标签均用新会话 | 后端契约 + tokenRefresh 多标签测试 |
| V08-AC68 | R18 | 邮箱后缀白名单、Linux DO 两种配置、注册页 | 绑定白名单外邮箱；需/不需邮箱验证回调；确认密码不一致；注入邮箱身份创建失败 | 全部按契约拒绝或正确补全/直登；待验证响应无邮箱；创建失败不伪装成功 | OAuth/注册前后端测试 + 浏览器 |
| V08-AC69 | R19 | API Key 编辑和 ACL/不可用分组 | 输入 NaN/Inf/负数；触发 ACL 和分组拒绝，分别走 Google/标准 | 非有限/负数 400；显示自身 IP/unknown；两入口均业务限制不刷上游错误率 | API Key/鉴权/Ops 统计测试 |
| V08-AC70 | R20 | 多轮审核和提示词审计 worker | 尾部追加 system；以 assistant/tool 结尾对照；入队审计 | 最新用户轮不被漏审；原循环规则不变；秒级开始且轮询兜底仍在 | moderation/securityaudit 测试 |
| V08-AC71 | R21 | 资料/TOTP/邮箱表单和 SMTP 测试服务 | 编辑时保存/刷新、快速改输入、卸载；测试 TLS/MIME/报告邮件 | 草稿不被覆盖、旧响应无效、timer 停止；输入与错误规范；邮件结构/TLS/模板正确 | 组件 specs + SMTP 标准解析测试 |
| V08-AC72 | R22 | Ops 有筛选、诊断和 SLA 数据 | 打开详情返回；检查图例/单位；375/768px 检查五表格、Header、骨架和趋势图 | 筛选恢复、诊断分区清楚；图表 SLA 口径和单位正确；无横向溢出且内容可读 | 组件 specs + 浏览器截图 |
| V08-AC73 | R23 | Passkey 未配置、审计/prompt 日志和暗色设置页 | 查看提示；清空保留天数；筛选批量删除；切换中英文/暗色 | 提示明确；回退 180；仅删筛选结果且有确认；异步状态文案与暗色可读 | 后端/组件测试 + 浏览器 |
| V08-AC113 | R22 | usage_logs 含多平台/分组、流式与非流式、图片及无效耗时样本；预聚合表已有历史行 | raw/preagg/auto 查询 Output TPS；模拟查询超时；查询全平台及 platform/group 过滤的 Token 统计；执行 308 后再聚合小时/日窗口并检查 TTFT | Output TPS 为单请求速率分位数，筛选正确、样本排除图片/Live/无效值，超时显示 — 而非总览失败；Token 统计含 Claude/Gemini/OpenAI 等模型且可按平台/分组缩小，路径不变；308 两表各新增一个 BIGINT 列，普通事务可重跑，TTFT 以真实流式样本数加权且不被非流式成功数稀释，历史行由再聚合回填 | `ops_repo_dashboard*`、`ops_repo_openai_token_stats_test.go`、`ops_repo_preagg` 测试 + `OpsDashboardHeader`/`OpsOpenAITokenStatsCard` specs + 迁移集成测试 |
| V08-AC75 | R23 | prompt-audit 配置管理器每 5 秒重载 | 首次加载；重复加载两次；依次改变全局风控开关、配置版本；注入一次加载失败后恢复 | config_loaded 依次为首次 1 次、未变不增加、开关 +1、版本 +1、失败不增加、恢复 +1；失败状态不被伪报为成功 | `prompt_config_test.go`（f6aa9dc3c） |
| V08-AC76 | R23 | Server-Timing 开/关；admin、普通 user、匿名；管理/用户 allowlist/公开支付/webhook/网关路径；普通及旧 SQL driver、流式和 WS | 切换开关并携带/伪造 UI marker 请求各路径；检查响应头、CORS、数据库查询、外部 client Transport、提前写头和 WS upgrade | 关闭或无合法角色时无头；admin 仅管理/共享 UI 范围，user 仅精确 allowlist，匿名/公开/webhook/网关永不返回，伪造 marker 不提权；header 仅有聚合指标且有界，不含 SQL/URL/凭据；旧 Begin/Exec/Query fallback、流式和 WS 原行为不变 | `servertiming/*`、`server_timing*_test.go`、`cors_test.go`、`adminUIRequest.spec.ts`（54d228dda、966afd1b4、324a49167） |
| V08-AC77 | R24 | 两实例；同一 Key 的正/负缓存；Redis 订阅断开、outbox 暂停后恢复；事务直接更新 Key/用户/分组/allowed-group | 禁用/删除/改 Key/改 ACL/撤专属授权；注入失败并观察租约接管、重试和二阶段；查库与健康摘要 | 事务提交即产生 SHA-256 事件；无单次 Pub/Sub 丢失后陈旧权限；正负 L1/L2 最终失效，失败重试且 30 秒安全 pass 后删除，其他实例可接管；无明文 Key；删除 Key 走事务内 `deleteWithTombstone` 软删，不新建 `deleted_api_key_audits`；健康指标准确；现有财务/业务账本不变 | outbox repo/service 集成、多实例缓存/订阅测试（b92bbf029） |
| V08-AC78 | R24 | 随机高基无效凭据、有效 Key、停用 Key、DB/Redis 故障；lookup 槽耗尽；limiter 容量耗尽；标准/Google 入口 | 在限制窗口内逐步增加无效请求；观察 Redis 写入、回源和状态；越过各上限并等待过期/恢复 | 不存在 Key 仅写独立有界本机负缓存；lookup 满载立即 503；仅指定无效类别计数，正常及故障不消耗；容量满仍有界且 overflow 能限制，超限 429 + Retry-After，过期后恢复；协议错误码正确且不提前查库 | auth cache/limiter/middleware 单测及 Redis/DB 故障测试 |
| V08-AC79 | R24 | 长/非法 UTF-8 的 ID 和 UA、长 header/凭据、文本及多媒体 body、allowed-group 已有关系 | 分别请求标准/Google/WS/嵌入/搜索/含图入口；重复保存授权并直接 SQL 改关系 | 64 字节以上/非法 ID 被安全替换，UA 以合法 UTF-8 截至 512；header/凭据及文本 body 按契约拒绝，多媒体不变；read-header 默认仍 30；allowed-group 只改差量且专属授权失效触发 OLD/NEW 两侧；无 ingress 新表/页面 | config/HTTP/request metadata/gateway/session/user repo 测试 + 浏览器健康摘要 |
| V08-AC80 | R13 | 一个 Token 密文不可解、其他节点正常；固定 encryption key 未配置；中英文 EndpointPool | 打开并保存配置；对失效节点重输/清除 Token；重复重载；无固定 key 时新增 Token | 配置始终可见且其他节点可用，失效节点禁用并显示 invalid/重输提示，恢复后可保存；不泄露密文/明文；invalid warning 仅变化时记录；无固定 key 新 Token 返回 prompt_audit_encryption_key_required | prompt_config/store 测试 + EndpointPool spec（bfbe113f5） |
| V08-AC81 | R08、R10、R11 | 同一邮箱别名并发换绑；Turnstile SDK 延迟/失败；Passkey 开关切换 | 两个并发换绑同收件箱；SDK 加载成功/失败/无 siteKey；功能禁用或返回 PASSKEY_DISABLED | 换绑最多一个成功且使用统一事务守卫；loading 可访问且结束，失败表单不可提交；Passkey 禁用不请求、清空列表、无错误 toast，字符串 reason 正确识别 | auth_email_binding 集成 + TurnstileWidget/ProfilePasskeyCard specs（4ca86c52e、a16070ccf、acad7f1a0） |
| V08-AC82 | R10 | 腾讯国际站已预加载票据；同页先加载国内站再请求国际站 | 将预加载票据放置 4 分钟后验证；观察实例、SDK script 和 CSP | 过期票据不提交，旧实例销毁且本次创建新实例取得新票据；正常消费只使用一次；区域切换明确报刷新错误且不注入第二份 SDK；CSP 含 cloudcache.tencentcs.com script 与 rce.tencentrio.com connect | `TencentCaptchaGate.spec.ts`、tencentCaptcha loader、`security_headers_test.go`（287a9f386） |
| V08-AC83 | R13 | Responses 历史含 assistant output_text；无成功快照、合法空配置及有旧快照后重载失败三种配置状态 | 提取完整和最近轮审计快照；分别读取管理配置并注入含 secret 的底层错误 | output_text 进入完整及最近轮上一轮输出，旧用户输入不混入，image_url 被忽略；无快照返回 503 prompt_audit_config_unavailable 且不泄露 secret/伪造配置，空配置可返回默认，重载失败保留最后成功快照 | `prompt_snapshot_test.go`、`prompt_config_test.go`、`prompt_handler_test.go`（1b04e03cc、56b5f0df6） |
| V08-AC84 | R01 | trusted proxies/header 未配置、YAML/env 显式空和非空；配置发生值复制 | 加载各组合，检查 AllKeys/env 可达性；运行中更新并复制配置后读取和 race 测试 | 显式配置不被私有默认覆盖，空列表 configured 保留；env 可达；复制不共享 atomic 快照，更新无 race/nil panic | config/env reachability/race 测试（2518691db、8a147fcc5、dd0cbe91c） |
| V08-AC85 | R14 | active 与草稿引擎有不同 Key 状态、未配置草稿和已保存阈值 | 切换引擎、刷新运行状态、重置阈值但不保存 | 面板只显示草稿引擎 Key，不串 active，空配置显示空态；默认阈值独立复制，加载值不被重置覆盖，TypeSafe 不启用 | RiskControlView.spec、引擎默认值测试（1bfe0d372） |
| V08-AC86 | R22 | 本地非 UTC 时区、无 SLA 样本、加载中/失败设置、旧分页响应、raw/preagg 明细和自定义筛选 | 初始化自定义时间；检查趋势/单位/提示；保存设置、翻页后改筛选；按 TTFT 排序看账号/耗时/错误列和清理错误 | 时区只换算一次；空 SLA 中性、亚字节为 Bytes、趋势不无限长；未加载不可保存，旧响应不覆盖；TTFT 不用总耗时、账号名未知回退 #ID，筛选及独立列保留，清理原因可见 | Ops 组件 specs + request details repo 测试（2bfc49477、18182f112、3a1a37b7b、0d5e3ca9b、9707dedca、b07b1fb5d、81bd85ec5、b47204251、e9f5add97、ba280b3d5、266ac9c11、82ccc187c、61a80114e、fe8952733） |
| V08-AC87 | R22 | Google 各本地/上游错误、count_tokens、已固化 200 SSE、释放 writer、托管/直连/WS 代理和超长事件队列；OpenAI Fast 配置本地拒绝 | 注入失败并检查日志/指标/对客响应/旧 JSON/有界边界；分别经 Chat、raw Chat、Responses、Responses chat fallback、Messages、WS、WSv2 passthrough 触发 Fast 本地拒绝 | 本地与上游归因正确；count_tokens 排除；OpenAI Fast 全入口（含补齐的 6 处与既有 Messages/Grok bridge）均为 `OpsClientBusinessLimitedReasonLocalPolicyDenied`、业务限制且不进 SLA/不记上游失败；带内错误 wire 200 不变；writer 不 panic；代理无秘密、根因/丢弃/旧字段正确（9c56fe0b0bd72c7d3630830deda1412e341fe6b2） | gateway/Ops/queue 单测（3abd64658、03ae510c6、c3e747699、c782c2d9c、5c4101ac5、6b0ec50f2、5aba53d54、89a551b96、bc3cb2902、e9e3c46cb、4c1f920d5） |
| V08-AC88 | R22 | 默认 access 配置、保留期重载、有限/无限容器、0/null 指标、临时不可调度账号、批量写失败；缺 websearch 配置、重开弹窗和首屏品牌 | 检查入库、清理和指标；改保留期；注入批量失败；打开 Dialog/法律页/简易侧栏并传非法品牌 URL | access 默认不入库而 warn/error/audit 保留，保留期独立且合法；内存不混 cgroup/host，0 不丢；临时账号告警正确，批量失败无单条重放；空配置可用、弹窗回顶、品牌不闪且非法 URL 拒绝，简易模式安全审计可见 | Ops runtime/metrics/alert 测试 + web/embed/branding/BaseDialog/sidebar specs（163eb7ffa、cd05772e9、9ddf69698、f20e6bf76、5f1943310、0353cdadf、2526a0422、500f24169、0d7b6ae64） |
| V08-AC89 | R23 | 批量用户删除含审计，任一步失败；单用户有超过一页 Key；有外层事务与无外层事务 | 注入用户/Key 删除或审计失败并回滚外层，再成功执行并检查缓存 | 外层事务不被 user/API Key 内层提前提交，失败用户、Key 与审计均回滚；单用户按 1000/页、id 升序逐 Key 执行 `deleteWithTombstone` 软删并写 SHA-256 失效 outbox（不建/不写 `deleted_api_key_audits`，不留存明文 Key）后再删用户，成功提交后逐 Key/user 失效缓存；独立调用正常提交 | `user_repo_delete_atomicity_integration_test.go`、`admin_service_delete_test.go`、API Key 事务/缓存测试（bba86f97d、705fe7d880 结合 b92bbf029） |
| V08-AC90 | R25 | 已完成 V07（`283–291`）的生产快照含现有 `ops_system_logs` 与 `ops_error_logs` 表（无 `deleted_api_key_audits`）；长 Unicode host、无 host、Key ID 筛选 | 执行 310/311 两次、制造 INVALID 同名索引后重跑；写日志并筛选/清理 | 310 普通事务仅加可空 `ops_system_logs.{host,api_key_id}` 与 `ops_error_logs.api_key_prefix`（不建 `deleted_api_key_audits`），311 并发索引有效且自愈；host trim/unknown/255 rune，host/Key ID 精确过滤，原权限不变 | 迁移/repo/sink/handler 集成测试（2c2e50ba5、bad87ff53、0f2ec134b） |
| V08-AC91 | R25 | 有效 Key 报错、认证早退（分组/Key 状态/额度/用户/IP 拒绝）、无效/已删 Key、DB 故障 | 触发各类错误并查 Ops 响应/存储和前端 | 有效 Key 报错保存最多 8 字符可空 `api_key_prefix`；早退经 `ContextKeyOpsFallbackAPIKey` 补齐用户/分组/平台归因且不改变鉴权结果；采纳 `b92bbf029` 安全终态，不建 `deleted_api_key_audits`、不做已删明文 Key 反查，无效/已删 Key 不放大查库；故障不阻塞响应；Ops 与前端绝不保存或展示完整 Key | ops_error_logger/api_key_auth/repo 测试（ddf063352 有效前缀与早退部分 + b92bbf029） |
| V08-AC92 | R03、R11 | Passkey 已配置；登录 finish 请求分别为合法、非法和超过 64KiB；credential 含 BackupEligible/BackupState 不同值 | 完成登录并查看审计、公开设置和凭据列表；提交异常 body | 合法登录的审计 actor 为真实用户 ID/email、auth_method=passkey、canonical auth.login 且 credential body 不记录；非法/超限 400 `Invalid passkey response`；Backup 展示 BackupState 而非 BackupEligible；公开设置含 passkey_enabled | `passkey_handler_test.go`、`webauthn_test.go`、审计/公开设置契约测试（4158e73b3） |
| V08-AC93 | R23 | 设置已有非零值和秘密/指针字段；调用方发送部分或完整文档；存储回源可失败 | 分别省略 value 字段、显式发送空串/false/0、提交指针字段和 smtp_from_email；部分写后刷新并注入回源失败 | 仅 value 顶层未发送键从 updates 删除，显式零值主动保存；指针继续专门 merge/fail-closed 重规范化，SMTP 别名正确；部分写后从存储回源刷新而非用零值 struct，失败 warning；旧 nil/empty omission 整文档行为及 step-up/秘密守卫不变 | `setting_handler_partial_payload_test.go`、设置缓存/指针字段测试（0b5903d45） |
| V08-AC94 | R23 | simple mode；配置来源覆盖未设置、空 env、显式 true/false、YAML false；可控制 seeding 和管理员初始化 | 分别执行 Load/LoadForBootstrap、启动 simple/standard；false 时检查已有组和运行时绑定；注入分组 seeding 失败 | 默认 true，空 env 不覆盖 YAML，显式 env 覆盖且两加载入口一致；false 仅跳过启动补组，不删已有组、不改运行时绑定，管理员初始化仍独立执行；seeding 失败不继续管理员初始化；standard 不执行 simple 流程；四 compose 与示例配置语义一致 | config/env/bootstrap 测试、compose 静态检查和部署文档核对（68aa26477） |
| V08-AC95 | R14 | 内容审核达到/未达到自动封禁阈值，账号分别为管理员和普通用户 | 写入 flagged 审计并触发副作用，检查计数、AutoBanned、状态、缓存和日志 | 管理员在阈值下仅审计，到阈值仍计数但不改 status、不失效用户缓存、不标 AutoBanned，并记 autoban_skipped_admin；普通用户仍禁用并失效缓存；不虚构禁用触发 Key 行为 | `content_moderation_test.go` 管理员/普通用户对照（c40a74d983） |
| V08-AC96 | R14 | 审核配置含多个有序 group_ids 和其他字段；另有 malformed JSON、未知/非空分组；可并发删除和保存 | 删除目标组；注入删除失败；并发保存同一组及其他组；观察事务锁、配置和错误 | 合法配置只移除目标 ID，其余顺序/字段不变；malformed 不阻塞删除也不被覆盖，失败不改配置；groups→settings 锁序一致，预校验后删除使保存返回 ErrGroupNotFound/INVALID_CONTENT_MODERATION_GROUP，无死锁或失效引用 | 分组删除/审核配置事务及竞态集成测试（27de27ac6496e647c59866d9ba57de61ac356771） |
| V08-AC97 | R22 | 可控制 Ops 设置、聚合开关、按月分区、dedup 和多实例 leader lock；旧客户端不发送 request_retention_days | 覆盖 nil/0/边界/非法值及读失败；运行整月/边界清理、rollup invalidation 和并发调度；浏览器选择预设/自定义/永久并在加载失败后保存 | 0 永久且 nil 保留原值；旧部署缺省安全，显式后聚合关闭也清理；失败不缩短窗口，dedup 不提前删；仅过期分区和边界旧行删除且 `(tableoid,ctid)` 不误删；单实例执行；加载失败不可保存默认表单，中英文正确，财务/权限/脱敏不变 | Ops retention repo/service/调度集成测试、LogRetentionSelect/Settings specs 和浏览器验证（6582260bc860f6f8e03f20baea687e318941d582） |
| V08-AC98 | R18 | 邮箱、邀请码及邮箱 OAuth/钉钉自助注册可到达默认配额快照；V06 `260_drop_platform_check_constraints.sql` 已删除 `user_platform_quotas_platform_check`；可控制 quota DB 失败 | 在事务中注入 quota DB 错误；验证成功注册、快照失败注册，以及邀请码消费或 OAuth session/主注册自身失败；检查新建 `backend/ent/tx_context.go` 且无新增迁移 | 快照经新建 `backend/ent/tx_context.go` 提供的 `ent.WithoutTx` 在基础连接 autocommit 执行，失败只记日志且不回滚建号、邀请码或 OAuth pending session，不重复发 token；主注册仍原子，主事务失败仍回滚；仅该副作用脱离事务；不新增/重放上游 157，无迁移 | `auth_service_platform_quota_test.go`、邮箱/OAuth/邀请码注册事务集成测试、迁移静态检查（185f9c992000b69dc6441871a8a7c86e1be054a6） |
| V08-AC99 | R13 | 提示词审计开启，同一 Responses WS 多 turn 可控制 Check 返回 allow/flag/unavailable | 同 turn 同 body 调两次；改变阶段、turn 或 body；先失败/flag 后重试同 body；观察送审次数与决定 | 仅同 stage+turn+SHA-256(body) 的成功 allow 复用且只送审一次；阶段/轮次/正文变化均重审；flag、block/unavailable/错误不缓存且重试保守记录/阻断；普通 HTTP 审计不变 | `security_audit_helper_test.go`、WS turn 测试（c418fd522f429e80c5606d90393d7da601ca30d5） |
| V08-AC100 | R14 | WS 首帧审核阻断可产生异步日志 | 先读取 WebSocket 至关闭，再用有界等待读取日志仓储；重复运行竞态测试 | 阻断先返回 policy violation close 和既有 reason，日志在 1 秒内以 10ms 轮询最终恰好一条且 flagged/action/input 正确；无固定 sleep、不删除断言、不延迟产品响应 | `TestOpenAIResponsesWebSocket_ContentModerationBlocksFirstFrame` 及 `-race`（6010c3cca989c8a6b6d68ee0e11c9d56e6976cda） |
| V08-AC109 | R14 | 已有关键词配置；可控制配置加载/刷新、Windows 时钟与并发保存 | 连续 Check，超时/失败刷新，保存新配置并运行旧实现/随机/Unicode/顺序用例及 `-race` | 1 秒缓存生效，5 秒刷新超时；失败保留 stale 并退避，同配置复用 matcher；UpdateConfig 立即生效且胜过在途刷新；关键词语义与旧实现一致 | `content_moderation_runtime_cache_test.go`、matcher parity（8b37ba8828d77ada5d05e90cac665d9ac5532d60） |
| V08-AC110 | R14 | 关键词 pre-block 命中且迁移 306 已应用 | 拦截请求并查询日志存储和管理读取模型 | `matched_keyword` 持久化并返回真实命中词；无命中不写伪值；其他审核字段不变 | content moderation repo/service 测试（815bc6c9b5f99bc9e79e0aaefdbc2a645c720c01） |
| V08-AC101 | R21 | HelpTooltip hover/click 均可用，挂载真实 DOM | hover 时 trigger→tooltip、tooltip→trigger、经过空隙后离开两者并选取文字；再测 click/外点/Esc/卸载 | hover 往返及 8px 空隙保持打开，离开两者关闭，文本可选取；click 与清理行为不变；不重复创建 upstream_request_id DB/index/DTO/账号字段或迁移 | `HelpTooltip.spec.ts` + 浏览器回归（de27905e88aa291acd2a292e2b439bce3de0f118） |
| V08-AC102 | R22 | Ops 账号含敏感凭据/财务字段、多平台/分组及可用性数据；实时请求可取消 | 分别查并发和可用性，按 platform/group 过滤；检查实际 SQL/返回与 fallback；context 取消和 DB user cancel | 两统计复用 selective projection 和相同筛选集合，仅加载 11 个统计字段且不拉全账号；fallback 保留 group 过滤；取消直接结束且不二写 5xx，既有权限和展示不变 | `ListOpsAccountsForStats`/Ops service/repo/handler 集成与取消测试（3f2ef6046844554aca25a85314b2052cbdf43486） |
| V08-AC103 | R22 | 至少两个实例，复用基线已有 `LeaderLockCache`（`service/leader_lock.go` + `repository/leader_lock_cache.go`），Redis 可故障；可观察聚合 watermark、支付 provider 调用与提醒邮件 | 同周期并发触发 `DashboardAggregationService`、`PaymentOrderExpiryService`、`SubscriptionExpiryService`；测 Redis 正常/故障/无后端；模拟锁过期后被其他实例获取及旧 owner 释放 | 每类任务有后端时每轮仅一个实例执行，Redis SetNX owner 正确、compare-delete 不误删新 owner；Redis 故障用 PostgreSQL advisory fallback，无后端保持原行为且每轮释放；running CAS/timeout/watermark/财务与邮件幂等不变，无迁移 | leader lock 及三个周期任务多实例集成测试（362f9e77bf189a17ff12970b6dee6332a4f9fefb） |
| V08-AC104 | R03、R05 | 审计捕获上限 256KiB；嵌套/camelCase 秘密、proxy/custom/provider key 和凭据导入；step-up 覆盖导出和备份 | 发送小/大/非 JSON body 并验证 handler 全文与 Close；检查落库脱敏；验证成功/取消后导出、创建/下载备份 | body 有界捕获但完整回填；敏感键合并权威表且全部遮盖，provider_key 保留，非 JSON/超限/导入仅存占位；取消 sentinel 静默且 loading 复位、成功清 TOTP；预签名 attachment+basename、同页 noopener 下载 | audit_log/redaction/body 回填 + useStepUp/Accounts/Backup 测试（2de6ccb0716d72bb545d86cc31763666246d830d） |
| V08-AC105 | R13 | 可控各协议全角色正文、配置加载/发布版本、DNS 和 Guard 响应；WS 日志可观察 | 比较长历史下的完整/窄阻断/无 user 快照和实际 Guard chunks；注入无 blocking 意图、首次及较高 blocking 版本加载失败并成功关闭；测试公网/localhost/RFC1918/.local 和改 URL 探测；返回 Qwen 辅助行；重复同轮 WS | 完整快照覆盖全角色/system，窄模式只含最新 user+紧邻上一轮输出，无 user 回退；最新 user 块独立优先且不混入分隔符或污染元数据；无可信 blocking 快照 fail-closed 至恢复，无 blocking 意图保持 ModeOff 且成功关闭清降级；私网/DNS 重定向拒绝且旧 Token 不跨 URL；预览 96/32/24 边界；辅助行忽略但必填/重复仍拒绝；WS 实际 Check start/done、allow 命中仅 done(cached=true) | prompt_snapshot/config/outbound/service/helper 测试 + PromptAuditView spec（0f7f8a317、df9d9e2e4、d74e669a23、2d9920ba7d、fc495e087d、7ed4e7e5e、62846bb07、18e698bed） |
| V08-AC106 | R12 | 同 key 正常条件更新；跨 key、改 policy replay、ExpectedUpdatedAt 陈旧；full access 过期/IP/限流/撤销及管理 keys/step-up | 并发保存并检查响应和审计 | adminActorScope 含 keyID+sha256(policy)，正常写成功；跨 key/policy/stale 409 且不覆盖；full access 仍受通用约束但不能管理 admin keys 或绕 JWT/step-up（194d69e63） | scoped conditional-update/auth tests |
| V08-AC107 | R12 | 全量 admin 路由（基线 461 条 + V08 新增）、未知路由及权限目录变更 | 双向比对 catalog/fullAccessOnly 并执行允许/拒绝 | 每条真实路由有明确权限（V06/V07 账号动作按上游 `scope=account` 归类）或 `fullAccessOnlyRoutes`（含 `/backups/*`、`/settings/*`），无隐式放行、无 stale 条目且已删空权限 `subscriptions.restore`；未知默认 403，目录测试进 CI（194d69e63） | admin route catalog coverage tests |
| V08-AC108 | R12 | scoped key 仅授权 parent 或 shadow、双方、无权限；batch 含越权项；并发列表/quota read | 预检、查询容量、比较 ETag/cache 和上游调用 | shadow-parent 双方均须授权，任一越权整批零写拒绝，SQL 不计未授权容量；响应 allowlist 且不与 full access 共享 ETag/cache；quota read 不发模型请求/reset/恢复（194d69e63） | scoped shadow/batch/capacity/cache tests |
| V08-AC111 | R07 | 可控制 DB 数量、Redis、固定时钟和用户配置 | 分别创建自定义/自动生成 Key；改变、删除 Key；配置 0/负数；注入 DB/Redis 故障，并在窗口中继续创建 | 两种用户创建同计且管理员代建不限；0 禁用、负数拒绝；固定一小时 TTL 不随后续创建延长，删除/修改不返还，数量超限先拒绝且不计频；DB 失败不创建，Redis 失败允许且有错误观测（9ecb3408223bbfc6a2fde9f60b7ddd24d622a8ab、017bbcb901c6f030992a84fffad2f309d20bb7a6） | API Key service create-limit + miniredis fixed-window/failure tests |
| V08-AC112 | R14 | 审核配置及代理仓储可控制；保存/测试 API 可分别省略、清零或指定 proxy_id | 检查保存/测试合并和调用链；在 60 秒内外修改代理；注入不存在、解析或 client 构建失败并检查页面与日志 | 省略保留/沿用，0/负数清除或强制直连，正数验证并使用指定代理；解析失败不静默直连；单项缓存 60 秒、保存立即失效；选择器非阻塞，保存/测试同字段；日志无完整代理 URL/凭据（948b63c9cae20508b7846acea2803dc40acb66c9） | content_moderation_proxy tests + RiskControlView spec |

## 3. 回归范围
「必须保住的本地行为」（PRD 第 5 节）对应的回归：
| 本地行为 | 回归用例 |
|---|---|
| 1. 运维角色精确放行 | V08-AC30；`admin_auth_test.go` 现有 `/api/v1/admin/cache/*`、AI 分析反馈、统一错误导出用例全部保留 |
| 2. 本地角色集合 | V08-AC30 |
| 3. 不能停用管理员 | V08-AC39；`admin_service` 现有停用管理员用例 |
| 4. 备份分卷、manifest、租约锁 | V08-AC26；`backup_handler`、`data_management_handler_test.go` 全量 |
| 5. Ops WebSocket JWT 子协议 | `admin_auth_test.go` 现有子协议用例；手工打开 Ops 实时 QPS |
| 6. 管理 key 错误统一 401 | V08-AC51、V08-AC55 |
| 7. SettingsView 注册域名限量区保留 | V08-AC57；`SettingsView.spec.ts` 校验 `registration_domain_limit_*` 保留与保存回显 |
| 8. 注册域名限量与别名查重合并 | V08-AC35；`user_repo_email_alias_test.go` 校验域名限量与别名并发锁序 |
| 9. 内容审核本地能力（`cyber_policy` 与按模型过滤） | V08-AC61；`content_moderation_test.go` |
| 10. Ops 错误日志结构和页面 | V08-AC12；Ops 错误页手工浏览 |

另需回归：登录、2FA 登录、刷新、改密后旧 token 失效（TokenVersion）；所有 OAuth 登录；财务导出全流程；`frontend/src/api/client.ts` 的 401 token 自动刷新 `_retry` 逻辑和 step-up 拦截互不干扰。（注：独立内容中心分支的 e2e 不在 `main` 范围。）

## 4. 上线前检查清单
- [ ] 生产已从 v0.3.20（最大迁移 `282`）升级至 v0.3.23 并完成 V07 迁移 `283–291`（V08 迁移 `300–311` 的前置条件）
- [ ] tech-design 3.9 查重 SQL 已在只读副本运行，结果存档，处理清单经运营确认
- [ ] 迁移 300–311 在已完成 V07 的生产快照演练通过，301 执行时长已记录，308 的两列和再聚合结果已核对，309 触发器/outbox 多实例收敛已验证，310（仅可空 `ops_system_logs.{host,api_key_id}` 与 `ops_error_logs.api_key_prefix`，无 `deleted_api_key_audits`）/311 的日志筛选和索引自愈已验证
- [ ] 确认迁移目录里 300–319 没有被其它分支占用
- [ ] 所有新开关为默认值；`admin_api_key_legacy_enabled=true`
- [ ] 已通知使用 `x-api-key: admin-...` 的脚本维护者（列出使用者：查 Nginx 日志或上线后看审计）
- [ ] 所有管理员已启用 TOTP（开 step-up 前必须）
- [ ] 反代部署确认「信任转发 IP」和 `server.trusted_proxies` 配置
- [ ] 前端构建机、CI 与 Dockerfile 已核验保持 Node 24（满足 ≥ 22）
- [ ] 新 Go 依赖已过 `govulncheck`
- [ ] 审计表磁盘预估：按日均后台写请求数 × 180 天

## 5. 上线后观察项
| 指标 / 日志 | 期望 | 观察期 |
|---|---|---|
| `audit_logs` 每小时写入量、审计队列丢弃日志 | 有写入，丢弃为 0 | 7 天 |
| 审计里 `auth_method=admin_api_key_legacy` 的调用来源 | 逐步降为 0 | 兼容期全程，每周看 |
| `admin.api_key.request` 中 `denial_reason=permission_denied` | 只出现在预期的越权测试 | 14 天 |
| 429 `PANEL_RATE_LIMITED` 数量（开限流后） | 每天个位数，不涉及正常用户 | 开启后 7 天 |
| 401 `SESSION_BINDING_MISMATCH`（开绑定后） | 用户投诉为 0 | 开启后 7 天 |
| 403 `STEP_UP_*` | 只在敏感操作 | 开启后 7 天 |
| 注册失败中「邮箱已注册」占比 | 上升后稳定 | 14 天 |
| 别名重复新增（每周跑查重 SQL） | 0 | 上线后第 1、4 周 |
| 网关 p99 延迟（R13 开启前后） | 关闭时无变化 | 7 天 |
| 前端 console 里 `[intlify]` 告警 | 无新增 | 7 天 |
| outbox 最老延迟/最大 attempts、订阅 connected、lookup rejected、无效鉴权 blocked | 无持续积压；断线可恢复；正常有效请求不过载/误限 | 14 天 |
