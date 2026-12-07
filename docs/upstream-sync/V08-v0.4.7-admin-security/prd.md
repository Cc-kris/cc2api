# V08（v0.4.7）后台安全加固 PRD

## 1. 背景
本文基于 `main` v0.3.23（`c24128c34`，V07 已完成，最大迁移 `291_account_spark_shadow_unique_fix_notx.sql`，详见 `baseline-audit.md`）。生产当前运行 v0.3.20（最大迁移 `282`），上线 V08 前须先完成 V07 迁移 `283–291`。
CCAI 的后台目前只有两种认证：JWT 管理员会话，和一把存在 settings 里的全局明文管理 key。全局 key 用常量时间比较，命中后一律当作「第一个管理员」执行，不能限权、不能撤销到单个调用方、也没有使用记录（`backend/internal/server/middleware/admin_auth.go:121-156`，`backend/internal/service/setting_service.go:4284-4340`，前缀 `admin-` 定义在 `backend/internal/service/domain_constants.go:559-560`）。
后台没有通用操作审计：现有的审计表只覆盖支付订单、财务汇率、上游协议检测等单一业务（`backend/migrations/093_payment_audit_logs.sql`、`203_finance_fx_rate_audit.sql`、`183_upstream_finance_protocol_detection_audits.sql`），谁在什么时候改了账号、分组、设置，查不到。
客户端 IP 的取值不统一：API Key IP 限制走可信代理链或旧开关（`backend/internal/server/middleware/api_key_auth.go:93-95`），Ops 错误日志和 Turnstile 校验直接信任原始转发头（`backend/internal/handler/ops_error_logger.go:916,1113,1240`，`backend/internal/handler/auth_handler.go:177,209,236,599`），非测试代码里一共 35 处调用 `ip.GetClientIP`（另 `api_key_auth.go:93` 调用 `ip.GetTrustedClientIP`）。
注册查重只比对小写后的原样邮箱（`backend/internal/service/auth_service.go:190`、`:298`、`:339`，`backend/internal/service/auth_oauth_email_flow.go:135,217`），一个 Gmail 收件箱可以用点号和 `+后缀` 无限注册刷赠额。
管理员创建用户时角色被写死为普通用户（`backend/internal/service/admin_service.go:856-861`），没有敏感操作二次验证、会话绑定、面板限流。

## 2. 目标与非目标
目标：
- 统一客户端真实 IP 来源，让 IP 限制、审计、限流、会话绑定拿到同一个 IP。
- 给后台补上审计、限流、会话绑定、二次验证。新开关默认关闭，按依赖顺序上线。
- 用按权限授权的管理员 API Key 替换单个全局 key，保留兼容期。CCAI 自研的财务、Ops、支付及 V06/V07 Grok/OpenAI/图片存储/搜索模拟路由全量登记进权限目录或显式 `fullAccessOnlyRoutes`（实测 461 条 `/api/v1/admin/*` 路由）。
- 注册侧补上别名归一查重（与既有注册域名限量合并事务锁序）、精确黑名单、国内可用的人机验证、Passkey。
- 补齐提示词安全审计引擎和内容审核增强（默认关闭，保留本地 `cyber_policy` 动作与 `ModelFilter`）。
- 审计 v0.3.23 已有 vue-i18n v11（`^11.4.18`）基线的兼容配置（含 `vite.config.ts` 与 `vitest.config.ts`），保留已消除的 v9 安全告警。

非目标：
- 不做管理 MCP（V11，依赖本版的权限目录）。
- 不做管理员合规确认门（路线图 DONT 列表）。
- 不重做 Ops 运维中心；R22 只补明确列出的错误归因、日志边界、查询字段和交互修复。除 R22 的 `ttft_sample_count`（迁移 308）及 R25 的有效 Key 8 位前缀列 `ops_error_logs.api_key_prefix`、两项系统日志筛选列 `ops_system_logs.{host,api_key_id}`（迁移 310/311）外，不改 Ops 表结构，不引入另一套日志页面。
- 采纳上游 `b92bbf029` 安全终态：不新建 `deleted_api_key_audits`，不留存已删除明文 Key，不做已删 Key 明文反查；不移植 `ops_ingress_reject_aggregates`（上游 183）及入口拒绝页面。
- 不涉及独立 fork 的内容中心分支（`feat/content-v04`）：`/content/*`、`/bi/analytics/*`、`/api/v1/public/*` 内容路由及 `ContentCenterView.vue`、`locales/contentV04.ts` 等文件均不在 `main` 中，待内容中心分支同步主干时再按本版目录与中间件规范单独对齐。
- 不改本地备份的分卷、manifest 和租约锁（KEEP_LOCAL），只在入口加二次验证。
- 不做插件系统，上游 step-up 挂在 `/plugins` 上的部分不移植。

## 3. 需求清单
| 需求 ID | 需求 | 结论 | 优先级 | 上游参考 | 说明 |
|---|---|---|---|---|---|
| V08-R01 | 客户端真实 IP 解析设置（可信转发开关、自定义 IP 头、请求级统一模式） | 取上游 | P0 | 7c48f9a85, 732aeef88, 6e2ba0e4c, 496005d68, 041db5d82, f72958d53（v0.1.159、v0.1.162） | 本地已有开关（08c8c67df 已移植），缺自定义头和统一取值 |
| V08-R02 | 面板 API 限流（认证接口按用户、公开接口按 IP） | 补齐 | P1 | fead4c7ec | CCAI 默认关闭，见第 7 节 |
| V08-R03 | 操作审计日志（管理面变更、敏感读取、认证事件，保留期清理，清空需 2FA） | 补齐 | P0 | 0ddd58aaf, 2de6ccb0716d72bb545d86cc31763666246d830d, a1af03196, 4158e73b3 | Passkey 登录 actor/auth_method；请求体有界回填和权威敏感表脱敏；和 Ops 划清边界 |
| V08-R04 | 会话 IP/UA 绑定 | 补齐 | P1 | 0ddd58aaf, 7c48f9a85 | 默认关闭 |
| V08-R05 | 敏感操作二次验证（step-up 2FA），本地备份接入 | 补齐 | P0 | 0ddd58aaf, 35748d8c5, c64145312, 2de6ccb0716d72bb545d86cc31763666246d830d, 288d3a1cc | 默认关闭；S3 保存及下载、账号导出均处理验证取消 |
| V08-R06 | 用户角色管理（创建/编辑设角色，最后管理员不能降级，提权需二次验证）及创建用户默认余额 | 补齐（合并本地运维角色） | P1 | 7918b1a9c, 35748d8c5, 0560340bd4c748c436053febd9009674301ecfb2（v0.1.149） | 保住本地 ops 等角色；创建余额留空采用系统默认值 |
| V08-R07 | API Key 创建数量和频率限制 | 补齐 | P2 | 9ecb34082（v0.2.11） | 每人 200 个有效、每小时 60 次 |
| V08-R08 | 注册邮箱别名归一查重 | 补齐 | P0 | b6f927751, bc3acd6e2 | 上线前跑存量查重 |
| V08-R09 | 注册邮箱精确黑名单，保存时可批量禁用已注册用户 | 补齐 | P1 | 721dfb282 | 依赖 R08 |
| V08-R10 | 人机验证：腾讯天御、阿里云验证码 2.0，三家互斥 | 补齐 | P1 | e592c5f9e, 26e0a8932, 8e102b3a0 | Turnstile 在国内不可靠 |
| V08-R11 | Passkey 免密登录及请求体/审计/备份状态安全契约 | 补齐 | P2 | 2e432173f, 4158e73b3, 97f44b21b | 需配置 WebAuthn RPID；finish 上限 64KiB |
| V08-R12 | 按权限授权的管理员 API Key（替换全局 key，兼容期） | 取上游 | P0 | e445cc3e2, 194d69e63, ff0429651, b0db521ce | 破坏性变更，见第 6 节；权限文案兼容 ES2020 |
| V08-R13 | 提示词安全审计引擎、配置恢复和日志防抖 | 补齐 | P2 | d11bdb13f, 0f7f8a317, ac685ccaf, bfbe113f5, f6aa9dc3c, c418fd522f429e80c5606d90393d7da601ca30d5（v0.1.160–v0.1.178） | 默认关闭，进网关热路径；WS 同轮仅去重成功 allow |
| V08-R14 | 内容审核增强（多引擎、关键词匹配器、命中关键词、经代理、白名单、管理员自动封禁豁免、分组删除同步等） | 取上游 | P2 | 815bc6c9b, 783a0a983, c40a74d983, 27de27ac6496e647c59866d9ba57de61ac356771, 6010c3cca989c8a6b6d68ee0e11c9d56e6976cda（v0.1.140–v0.2.16） | 本地是上游早期子集；删除/配置保存统一锁序；异步阻断日志断言有界等待 |
| V08-R15 | 钉钉和 OIDC 认证对齐上游 | 取上游 | P2 | 随 R10 的 e592c5f9e | 实际差异很小，见第 7 节 |
| V08-R16 | 以 v0.3.23 的 vue-i18n 11.4.18+ 为基线审计并补齐兼容配置 | 合并两边 | P1 | d851a3847 | 已有 v11 不降级；清理 vite/vitest JIT 常量，全前端回归 |
| V08-R17 | 管理员保护、JWT 查询错误和跨标签刷新协调 | 补齐 | P0 | 88d9c43b3, 781a02aea, 38081ef72 | 审计新增安全/会话修复 |
| V08-R18 | 注册/邮箱绑定/OAuth 边界与错误传播 | 补齐 | P0 | ecedc7c8d, 260fda19b, aea2950b1, 017cc62e4, 82576e0a3, 185f9c992000b69dc6441871a8a7c86e1be054a6 | 含 Linux DO 完整流程和默认配额快照事务隔离（新建 `backend/ent/tx_context.go`）；无新迁移（260 已删约束） |
| V08-R19 | API Key 数值校验、ACL 提示和分组不可用统计口径 | 补齐 | P1 | f5c108c83, 56c62c59c, 00eb3abbe, bd1e98ec2 | 标准/Google 一致 |
| V08-R20 | 审核最新用户轮与提示词审计即时唤醒 | 补齐 | P0 | 66843cc95, 390ba9905 | 尾部 system 不遮蔽用户输入 |
| V08-R21 | 个人资料/TOTP/通知邮箱/SMTP 与 HelpTooltip 小交互 | 补齐 | P1 | 3f2f66f32, abbe42ac4, 2e2b8f6d5, 636faa695, 3eb4bae9a, 1ca54bcc2, ee9ac3e45, 14636d2f0, 3645ce5f4, 9b6a49b8e, edac19e87, 4c80d160d, c31fe2ed9, 361983cf4, de27905e88aa291acd2a292e2b439bce3de0f118 | 含竞态、卸载、MIME/TLS 和 tooltip 往返保持；不重复上游 ID |
| V08-R22 | Ops 错误详情、诊断载荷、图表 SLA、TTFT 样本数、请求日志独立保留、实时账号统计、多实例周期任务和移动端布局 | 补齐 | P1 | cfecc8d11, e4f869e0c, e8ff2017c, 943f09d35, a8bfdc6f3, 442323928, 0df490961, 09cec311e, 6582260bc860f6f8e03f20baea687e318941d582, 3f2ef6046844554aca25a85314b2052cbdf43486, 362f9e77bf189a17ff12970b6dee6332a4f9fefb | selective projection/group 筛选/取消、复用现有 LeaderLockCache；迁移 308（`ttft_sample_count`） |
| V08-R23 | Passkey/审计/风控/设置小交互、简易模式启动、用户删除原子性、部分设置 PUT、配置日志和 Server-Timing 安全观测 | 补齐 | P2 | 711056f5b, 2d97207d4, e69e46ba0, b0c772339, 58e6e6b32, f6aa9dc3c, 54d228dda, 966afd1b4, 324a49167, 68aa26477, 0b5903d45, 705fe7d880 | 默认关闭；用户删除同事务软删 Key + 写 SHA-256 失效 outbox（不留存明文） |
| V08-R24 | 用户 API Key 鉴权缓存可靠失效、有界回源与入口资源防护 | 补齐 | P0 | b92bbf029 | 采纳 b92bbf029 安全终态：不建 deleted_api_key_audits/ops_ingress_reject*；迁移 309（SHA-256 outbox） |
| V08-R25 | Ops 系统日志筛选、有效 Key 前缀与早退归因 | 补齐 | P1 | 2c2e50ba5, bad87ff53, ddf063352, 0f2ec134b | 仅保存有效 Key 8 位前缀（不留存/反查已删明文 Key）；迁移 310/311 |

## 4. 需求说明

### 4.1 V08-R01 客户端真实 IP
- 系统设置「安全」里有两项：「信任转发的客户端 IP」（已有，键 `api_key_acl_trust_forwarded_ip`）和新增的「自定义客户端 IP 请求头」（如 `CF-Connecting-IP`、`Ali-CDN-Real-IP`，有序列表）。仅在开关开启时显示编辑区（80dd2929a）。
- 请求头以标签编辑：trim 后按 HTTP token 校验，转小写再按连字符做 Title-Case；大小写不敏感去重，最多 16 个。空格/中英文逗号/Enter/Tab 和失焦提交，空草稿 Backspace 删除末项，粘贴按逗号/分号/换行拆分；中文输入法组字不触发按键提交。非法/超限有中英文提示，重复项静默忽略；加载和保存后规范化并清空草稿（80dd2929a、344f30391）。
- 开关关闭时，所有消费方都按 `server.trusted_proxies` 可信代理链取 IP；开启时按自定义头、再按旧的 CF/X-Real-IP/XFF 顺序取。`SERVER_TRUSTED_PROXIES`、`SECURITY_FORWARDED_CLIENT_IP_HEADERS` 均注册 BindEnv，显式 YAML/env 空列表也要保留 configured 语义，不能被默认值覆盖（2518691db、8a147fcc5）。
- 配置结构复制或值拷贝不得复制 atomic Pointer 的内部状态；运行时快照独立初始化、读写安全，不能因测试或复制配置产生 data race/nil panic（dd0cbe91c）。
- 消费方统一为：API Key IP 白名单/黑名单、审计日志、会话绑定、面板限流、Ops 错误日志里的客户端 IP、人机验证的 remoteIP。
- 默认值不变：开关默认关闭，自定义头默认空。已有部署不改设置时，API Key IP 限制的行为不变；Ops 错误日志的 IP 会从「原始转发头」变成「可信代理链」，反代部署要打开开关才看得到真实 IP（上线通知里写明）。
- 会话绑定开启后再切换 IP 模式，已登录会话的指纹会变，所有人要重新登录。设置页切换时弹确认提示。

### 4.2 V08-R02 面板限流
- 设置项：总开关、每用户每分钟请求数（默认 240）、重查询每分钟（usage/dashboard 聚合，默认 60）、管理员豁免（默认是）、公开接口每 IP 每分钟（默认 300）。0 表示该项不限。
- 超限返回 429 和 `Retry-After`。只统计面板 API（`/api/v1/auth`、`/api/v1/user`、`/api/v1/admin`、`/api/v1/payment`），不统计 `/v1` 网关流量。
- CCAI 首次上线总开关默认关闭。（注：独立内容中心 fork 分支的 `/api/v1/public/*` 如后续合入，按其自带限流保持独立，不叠加面板公开 IP 限流。）
- 公开 IP 限流只对公网 IP 生效，内网和回环地址不计数（上游 `isPubliclyRoutableClientIP`）。

### 4.3 V08-R03 操作审计日志
- 新菜单「系统 → 审计日志」（`/admin/audit-logs`），只给管理员。可按时间、操作者、动作、IP、状态码筛选，看单条详情（脱敏后的请求体、凭据首尾片段）。
- 进审计日志的事件：
  - 管理面所有变更请求（POST/PUT/PATCH/DELETE）：`/api/v1/admin/**`、`/api/v1/admin/payment/**`、`/api/v1/user/**` 里的安全操作（改密、TOTP 启停、step-up 验证、Passkey 注册撤销）。
  - 敏感读取（GET）：账号/代理导出、卡密导出、备份下载链接、S3 配置读取、图片存储配置读取、管理 key 读取、用户和分组的 API Key 列表；CCAI 自研的财务导出下载、Ops 统一错误导出。
  - 请求体整块 omit（不落审计表）：含敏感凭据/Token/密钥的写接口与连通测试接口，包含上游默认表及 V06/V07 新增的 `POST /openai/create-from-codex-pat`、`POST /accounts/import/codex-session`、`POST /grok/sso-to-oauth`、`POST /grok/oauth/{exchange-code,refresh-token,create-from-oauth}`、`PUT /backups/image-storage`、`POST /backups/image-storage/test`、`PUT /settings/web-search-emulation`、`POST /settings/web-search-emulation/test`、以及本地 `PUT /ops/ai-analysis/config`、`PUT /ops/email-notification/config`、`POST /upstream-wallets/:id/accounts`。
  - 认证事件：登录、2FA 登录、注册、刷新令牌、会话绑定不匹配、step-up 验证、管理 key 请求（含被拒）。
  - 清空审计日志本身（清空后写一条留痕）。
- 不进审计日志、仍在 Ops 的：网关请求错误和上游错误（`ops_error_logs` 等）、系统运行日志（`ops_system_logs`）、告警事件、指标、缓存清理审计（`ops_cache_clear_audits`）、语义缓存审计、AI 分析反馈审计。业务账本类审计（支付订单、财务汇率、上游协议检测、返利快照）也保留原表，审计日志只记「谁在何时调了哪个接口」，两边用 `request_id` 关联。
- 页面不重复：Ops 页面不新增「操作日志」tab；审计日志页不展示网关错误和系统日志。
- 页面使用本地 `AppLayout`/`TablePageLayout`/`DataTable`：列表同时展示动作、请求方法与路径、状态及耗时；操作者与动作长文本截断并保留完整 title，认证方式显示本地化标签。详情弹窗按状态/动作/路径、操作者/认证/来源、UA、脱敏请求体和 extra 分区，长文本可换行且正文不转为 HTML（35748d8c51bf80eef86df0e874b8c695a9c2d925）。
- 时间筛选与 Ops 同口径：全部、30m、1h、6h、24h、7d、30d 及自定义；预设立即查询，自定义弹窗预填既有值或本地时区最近一小时，支持时分并转 RFC3339，取消不改变原范围。method/auth_method/result 下拉变化即查询，重置同时清自定义时间；清空前先读取 TOTP 状态，未启用时直接提示启用而不打开不可完成的验证码框，状态读取失败不打开清空确认（35748d8c51bf80eef86df0e874b8c695a9c2d925）。
- 保留期设置 `audit_log_retention_days`，默认 180，≤0 表示永久。只能整表清空，不能单条删除；清空要求当场输入 TOTP，没开 2FA 的管理员不能清空。
- 审计写入走异步队列，写失败不影响业务请求。
- 请求体先最多读取 `AuditRequestBodyCaptureLimit+1`（256KiB+1），再把已读前缀和原始流拼接回填；handler 仍收到完整 body 和正确 Close，不因审计截断导入内容。非 JSON 和超限 body 只存有界占位；整块凭据导入路由整体 omit（2de6ccb0716d72bb545d86cc31763666246d830d）。
- JSON 键统一小写并去 `_-. ` 后匹配，内置键、`SensitiveCredentialKeys` 和各支付 provider 秘密字段共同作为权威清单；`proxy_key`、`custom_key` 整体擦除，`provider_key` 等身份字段保留。含口令、私钥或令牌的嵌套/camelCase 请求均须落库前脱敏（2de6ccb0716d72bb545d86cc31763666246d830d）。
- Passkey 登录完成必须设置真实用户的审计 actor（user ID/email）和 `auth_method=passkey`；`POST /api/v1/auth/passkey/login/finish` 映射 canonical `auth.login`，credential 请求体继续完全 omit（4158e73b3）。

### 4.4 V08-R04 会话 IP/UA 绑定
- 设置项「会话绑定 IP 和 User-Agent」，默认关闭。
- 开启后，access token 和 refresh token 记录签发时的 IP+UA 指纹；之后请求指纹不一致时，撤销该会话家族的全部 refresh token，返回 401，写审计安全事件。
- 功能上线前签发的旧 token 没有指纹，放行；下一次刷新时自动获得绑定。
- 移动网络 IP 频繁变化的用户会被频繁登出，设置页写明提示。

### 4.5 V08-R05 敏感操作二次验证
- 设置项「敏感操作要求二次验证」，默认关闭。
- 开启后，下列操作要求当前会话在有效期内通过过 TOTP 验证；没通过时前端弹出验证框，验证后自动重试原请求。多个并发请求共享一个弹窗（c64145312）。
- 管理员 API Key（新旧两种）调这些接口一律被拒，只有真人 JWT 会话能做。
- 没启用 TOTP 的管理员会被提示先启用 2FA。
- BackupView 保存 S3 配置必须经 `backupStepUp.run`；用户取消验证时不报网络错误、不显示保存成功，也不重新加载成看似已保存，按钮 loading 必须复位（288d3a1cc）。账号导出、备份创建/下载同样以取消 sentinel 静默结束；验证成功清空 TOTP 输入。备份下载的预签名响应强制 `attachment` 且文件名仅取对象 basename，前端用带 `rel=noopener` 的同页 anchor，避免 await 后新标签被拦（2de6ccb0716d72bb545d86cc31763666246d830d）。
- 受保护的操作：账号/代理导出、管理 key 生成和删除、管理员 API Key 的创建/修改/轮换/撤销、S3 配置修改、数据管理的 S3 档案和备份任务、本地备份的创建/下载链接/恢复/删除/定时设置、图片存储配置修改（`PUT /backups/image-storage`，测试连通性 `POST /backups/image-storage/test` 为只读测试不挂 step-up 但挂审计 body omit）、把用户提升为管理员、关闭 step-up 开关本身。创建管理员同样进入 step-up，弹窗取消时保留表单且不伪报成功（35748d8c51bf80eef86df0e874b8c695a9c2d925）。CCAI 增加：财务导出创建和下载、财务回填执行和初始化应用、卡密导出、Ops 统一错误导出。
- 管理员启用或停用 TOTP 一律验证账号当前密码，不能因全局开启邮箱验证改用邮箱码；普通用户保持“邮箱验证开启用邮箱码，否则密码”。`GetVerificationMethod` 与实际校验共用同一判定，用户加载失败不得伪造默认方式（35748d8c51bf80eef86df0e874b8c695a9c2d925）。

### 4.6 V08-R06 用户角色管理与创建用户默认余额
- 创建和编辑用户的弹窗出现「角色」下拉。创建时不选默认普通用户，沿用本地角色集合。
- 把用户提升为管理员需要 step-up（R05 开启时）。
- 最后一个管理员不能被降级，返回 `LAST_ADMIN_DEMOTE_FORBIDDEN`；管理员不能把自己降级。
- 角色变更写审计日志。
- CCAI 本地的运维类角色（ops、business、support 等）保持可用，见第 5 节。
- 0560340bd4c748c436053febd9009674301ecfb2：创建用户请求和服务输入的 `balance` 必须能区分省略与显式 0；缺省或表单留空时读取系统默认额度，显式 0 创建零余额账号，显式正数精确保留。编辑接口已有指针字段不能替代创建接口修复。
- 创建弹窗余额初始为空，只有非空时才在 JSON 中发送数值；重复打开仍重置为空。不得把留空静默写成 0，也不得因改字段丢失本地标签、默认订阅或审计行为。

### 4.7 V08-R07 API Key 创建限制
- 每个用户最多 200 个有效 Key，每小时最多新建 60 个。超限分别返回 403 `API_KEY_COUNT_EXCEEDED`（数量上限）和 429 `API_KEY_CREATE_RATE_LIMITED`（频率）。自定义和自动生成的用户 Key 使用同一套限制，管理员代建不受限。
- 配置在 `config.yaml` 的 `api_key_create`，0 表示不限，负数配置在启动校验时拒绝。已经超过 200 的存量用户不受影响，只是不能再新建。
- 频率采用从该用户首次创建计数起算的固定一小时窗口，后续创建不延长 TTL；删除或修改 Key 不返还创建次数。有效数量超限时不得消耗频率计数；数量查询失败必须 fail-closed 且不创建 Key，Redis 计数失败按上游策略 fail-open 并记录可观测错误（9ecb3408223bbfc6a2fde9f60b7ddd24d622a8ab）。

### 4.8 V08-R08 邮箱别名归一查重
- 注册、发送注册验证码、OAuth 邮箱自动注册、换绑邮箱时，按「收件箱身份」查重：所有域名去掉 `+后缀`、去掉域名末尾的根点；Gmail 和 googlemail 再去掉本地部分的点号，域名归为 gmail.com。
- 命中时提示「该邮箱已注册」，和原样重复的提示一致。
- 只影响查重。邮箱的存储、显示、登录、发信都用原样地址。
- 同一收件箱的并发注册和换绑都串行化，不会两个都成功；换绑与注册使用同一收件箱身份和事务守卫（4ca86c52e）。
- 存量里已经存在的别名重复账号不自动合并或删除，按 tech-design 第 4 节的规则处理。

### 4.9 V08-R09 注册邮箱精确黑名单
- 系统设置里新增黑名单编辑器，最多 20000 条，按收件箱身份匹配（`a.b+x@gmail.com` 命中 `ab@gmail.com`）。
- 命中黑名单的地址不能注册、不能收注册验证码、不能通过 OAuth 邮箱自动注册。
- 721dfb282e3bd94b513ad6d2d65dcb27df246369：保存时可勾选「同时禁用已注册的命中用户」，先展示命中列表，确认后按每批最多 1000 个 ID 禁用。管理员和已禁用用户跳过，普通用户禁用后失效其鉴权缓存，并在本地既有 MCP 能力存在时同事务撤销授权。批量禁用写审计；某批失败时弹窗保留尚未提交的 ID，重试从断点继续，不重复处理已成功批次或提前显示全部成功。

### 4.10 V08-R10 人机验证
- 人机验证卡片三选一：Cloudflare Turnstile、腾讯天御、阿里云验证码 2.0，互斥。默认保持现有 Turnstile 配置不变。Turnstile SDK 初始化期间显示可访问的 loading 占位，成功/失败都结束 loading，失败通知表单并禁止提交，无 siteKey 不加载（a16070ccf）。
- 覆盖：注册、登录、发验证码、找回密码、OAuth 登录启动、Passkey 登录。
- 腾讯云 SecretKey 和阿里云 AccessKey 只写不读，读取返回脱敏值。
- 腾讯预加载票据只缓存 4 分钟（提供商有效期 5 分钟，提前 1 分钟放弃）；过期时销毁旧实例并在本次验证中重新取证，绝不重复提交旧票据。正常消费后同步清除票据和已完成 pending 引用，避免并发复用（287a9f386）。
- 腾讯国内站和国际站共享全局构造函数但签名不兼容；同页切换区域必须明确失败并提示刷新页面，不得注入第二份 SDK 或污染全局对象（287a9f386）。
- CSP 白名单按所选厂商自动放行对应脚本域名；腾讯还需追加国内站动态脚本的 `cloudcache.tencentcs.com` 和国际站风控连接的 `rce.tencentrio.com`，不删本地已有来源（287a9f386）。

### 4.11 V08-R11 Passkey
- 用户在个人设置里注册和撤销 Passkey，两个操作都要求输入密码。`38ef8dc06` 使用账号当前密码而不是依赖可选 TOTP 配置；缺失/畸形 body 按 PASSWORD_REQUIRED 拒绝，错误密码不得创建 user handle 或删除凭据。注册表单和删除弹窗空密码不可提交，取消/成功清空密码，后端错误消息可见且删除失败保持弹窗可重试；DELETE 密码仅放请求体并继续受审计 omit 保护。功能禁用时个人资料卡不请求列表、直接清空并隐藏错误；加载失败的字符串 reason 为 `PASSKEY_DISABLED` 时静默，不把数字 HTTP code 当错误码（acad7f1a0）。
- 登录页出现「使用 Passkey 登录」。总开关默认关闭，未配置 WebAuthn RPID 时开关不可打开；公开设置携带 `passkey_enabled`。
- 登录 finish 请求体经 `http.MaxBytesReader` 限制 64KiB，超限或非法 credential 均返回 400 `Invalid passkey response`；审计 actor/auth_method 见 R03。凭据列表的 Backup 字段必须来自 `Credential.Flags.BackupState`，不得误用 BackupEligible（4158e73b3）。该提交不包含前端部署提示，部署提示仍由 R23 对应改动承担。

### 4.12 V08-R12 管理员 API Key
- 设置页「管理员 API 密钥」从单 key 卡片变成列表：名称、说明、前缀、权限摘要、过期时间、IP 白名单、最近使用时间和 IP、状态。
- 新建时选权限：全站权限（按操作，如 `finance.read`）和资源规则（按账户或分组范围）。明文只在创建和轮换时显示一次，库里只存摘要。
- 「全权兼容模式」需要额外勾选确认，等同旧全局 key，但仍不能管理密钥本身。切换界面语言后，尚未保存的全权选择和确认短语必须撤销，要求用当前语言重新阅读并确认；编辑已有全权 key 时只重置确认状态，保留 `full_access=true`。
- 撤销后从列表隐藏，记录保留用于审计。
- 未登记进权限目录的接口，受限 key 一律 403；只有全权 key 能调。
- 权限 ID 的点/下划线转文案 key 使用 ES2020 兼容的全局正则替换（b0db521ce）；已登记权限显示中英文，未知权限标签回退为带 ID 的 unknownPermission，分类回退 other，不显示裸 key。权限目录的每项 ID 都有非空中英文标签和分类；规则摘要的分组、账号类型和平台列表使用当前语言的 listSeparator，不硬编码中文顿号。
- 旧全局 key 进入兼容期，见第 6 节。
- `194d69e63` 补充完整 route/permission catalog 与 scoped SQL 容量约束：shadow-parent 双方都必须被 key 授权，batch 在任何写入前预检，任一越权整批拒绝；scoped capacity 查询不能把未授权账号计入容量。受限 key 的列表/详情响应使用 allowlist，不能共享 full-access ETag/cache；quota read 不触发 model request、quota reset 或 scheduling recovery。
- 条件更新使用 `adminActorScope=admin-key:<keyID>:<sha256(policy)>` 与 `ExpectedUpdatedAt`，跨 key、修改 policy 后 replay 或陈旧 privilege edit 均返回 409，不能覆盖新授权。full access 仍受 expiry、IP ACL、rate limit、revocation 约束，但不能管理 admin keys，也不能绕过 JWT/step-up 等独立边界。

### 4.13 V08-R13 提示词安全审计
- 新菜单「安全审计 → 提示词审计」。默认关闭。
- 开启后，OpenAI 兼容请求按协议提取客户端可控文本异步送审（可配多节点、Qwen3Guard 兼容），命中记事件；只有配置为「拦截」意图时才在审计服务不可用时拒绝请求（fail-closed）。完整快照覆盖 user/system/developer 及客户端提交的 assistant/tool（Gemini 为 model）和 Responses/Anthropic/Gemini system instructions；不能把历史 assistant/tool 当天然可信而绕过扫描（0f7f8a317e14ee4f14dcef3a754c52d26f90ed34、df9d9e2e4032128c994ac6aa09c28a8cb9eef623）。
- 新增默认关闭的 `blocking_latest_turn_only`，仅在 block 模式可选：有用户输入时只审最新用户全部文本块及紧邻的上一轮 assistant/model 输出；无用户输入或关闭时保留完整快照，不能误删最新输入。异步审计仍用完整快照。设置 DTO、持久化、change summary、前端开关与中英文同步（d74e669a23cb6819f3aeacf73e7b471bfe405948）。
- Responses 历史中 assistant 的 `output_text` 必须进入完整快照和最近用户轮附带的上一轮输出；只接受 `text`、`input_text`、`output_text`，不得把 image_url 等对象的 text 当正文（1b04e03cc）。
- 7ed4e7e5e37c579f11d1b714d2945809dea1ea5b：完整快照将最新用户的最后一个文本块作为独立优先分段，再保留其余内容；送审分块不跨越该优先级边界，长历史/harness 文本不能切碎或稀释最新输入。内部优先级分隔符不得进入外部 Guard 文本，也不得污染用于元数据的正文、prompt hash/length 或预览。默认全量与可选窄阻断的范围不能互相替代。
- 18e698bed6bf98e9affda25b3a82314e31e489ed 的配置/事件 tab、节点池响应式及开关交互随 T28 落地；其曾放开私网/回环和重定向的中间态不采用，节点目标继续遵守本条及后续 0f7f8a317/df9d9e2e4 的安全终态。
- 62846bb074e686b51bf6700c8434bccc2e16a31b：只有持久化配置明确要求 blocking 而没有可信可用快照时才 fail-closed；未要求 blocking 的配置不可信或加载失败仍保持 ModeOff，不能让默认关闭/明确关闭审计意外阻断全站。成功保存明确关闭的配置须清除旧降级状态。
- 管理端读取配置要求已有成功加载的快照：启动加载失败且没有旧快照时返回 503 `prompt_audit_config_unavailable`，不得伪造一份 enabled=false 的默认配置；空持久化设置成功加载后仍是合法默认配置，重载失败则保留最后一次成功快照，错误不得回显 Token 或密文（56b5f0df6）。网关在首次加载失败且无可信快照时也必须按不可用阻断；已发布的更高 blocking 版本激活失败或旧快照弱于阻断意图时同样 fail-closed，直到成功重载，不能退化 ModeOff（0f7f8a317e14ee4f14dcef3a754c52d26f90ed34、df9d9e2e4032128c994ac6aa09c28a8cb9eef623）。
- 审计节点的 Key 加密存储。固定 `TOTP_ENCRYPTION_KEY` 未配置时禁止新保存节点 Token，避免重启后全部失效；单个节点密文无法解密时保留其余真实配置及该节点可见性，仅将此节点标 `token_status=invalid`、停用运行时调用，不吞掉整份配置或造成无法保存的死锁（bfbe113f5）。管理员重新输入或清除该 Token 后恢复；异常节点按变化记录 warning，不每 5 秒刷屏。
- 事件里保存完整提示词，只有管理员可见，支持按条件批量删除；简易模式侧栏仍显示「安全审计」入口，不设置 hideInSimpleMode（0d7b6ae64）。
- c418fd522f429e80c5606d90393d7da601ca30d5：Responses WebSocket 为每个 turn 写入递增序号，同一 WS 请求内以审计阶段 + turn + 原始 body SHA-256 去重成功 `DecisionAllow`；重复调用返回同一 allow，不重复送审。不同阶段、不同 turn 或不同正文必须重新送审；flag、block/unavailable/错误不缓存，重试仍保守记录/阻断。不得复用整个 WS 生命周期的一次性完成标记，也不在请求外共享 prompt/hash。jobs/events 的 `stage` 随上游 181 最终结构落库，不另加迁移。
- 每次 WS 实际送审各写 `security_audit.gateway_check_start/done`，同轮 allow 缓存命中只写 done 且 `cached=true`，不得静默无日志；日志只含既有安全元数据（2d9920ba7dfe516ceec4c2c6d51c2e055619160e）。Qwen3Guard 响应忽略 Refusal 等辅助行且不写入结果；Safety/Categories 仍必须各恰好一次，缺失、重复或未知 safety 仍拒绝（fc495e087d8d68a4b76f5ea9df22c1b1a159b602）。
- 事件预览先脱敏并最多考虑 96 rune，短于 32 rune 全部遮盖；较长文本只保留至多四分之一且不超过 24 rune，附 `***…`，完整正文只进受控 `full_prompt` 字段（0f7f8a317e14ee4f14dcef3a754c52d26f90ed34）。
- 审计节点仅允许公网 HTTPS 或显式 localhost/loopback；拒绝 RFC1918 字面量、`.local`、链路本地/元数据地址，DNS/hosts 把 localhost 重定向到非公网回环也必须拒绝，且不继承环境代理。探测复用已存 Token 仅限同节点 ID 且规范化 base URL 完全一致；改目标不得携带旧 Token（0f7f8a317e14ee4f14dcef3a754c52d26f90ed34、df9d9e2e4032128c994ac6aa09c28a8cb9eef623）。

### 4.14 V08-R14 内容审核增强
- 风控中心增加：多引擎配置、命中关键词记录、经代理调用审核服务、提醒标签防绕过、用户白名单、残留分组清理。
- 关键词热路径使用独立运行时快照（8b37ba882）：配置成功保存立即替换，普通读取使用 1 秒缓存；后台刷新最多 5 秒，失败保留旧快照并退避重试，配置未变时复用 matcher。匹配顺序、Unicode 与大小写不敏感语义须与旧实现逐项及随机 parity；`matched_keyword` 持久化并在日志接口暴露（815bc6c9b）。该行为是计划项，不表示当前工作区已实现。
- 948b63c9cae20508b7846acea2803dc40acb66c9：审核代理使用「IP 管理 → 代理服务器」的 `proxy_id`，默认不配置时保持直连；保存时 `null`/省略表示保留，`0`/负数清除，`>0` 必须选择仍存在的代理。测试 Key 时省略沿用已保存代理，`0` 强制本次直连，`>0` 使用指定代理，输入 Key 与已保存 Key 走同一审核调用链。
- 代理解析和客户端构建失败必须作为审核错误处理，绝不静默回退直连；proxy_id→URL 使用单项 60 秒缓存，保存配置立即使其失效，不在热路径逐次查库。代理列表在前台非阻塞加载，保存和测试都携带 `proxy_id`；`proxy_enabled`/`proxy_not_active` 日志只能记录 ID、名称、状态和无凭据地址，不能输出完整代理 URL 或密钥。
- 关键词检查在语义审核和 hash 检查前执行，并把客户端提交的 reminder 标签及其内容当普通用户文本检查；prefix/suffix/separate/inside 和超长 reminder 都不能藏住违规词。语义 API 输入仍按原规则剔除 reminder，二者都限定最近用户轮，不扩扫旧轮、assistant、tool 或 function 输出；API-only、observe/off、采样、模型和分组范围策略保持原义（7b4de8b6a）。
- 切换草稿审核引擎时，Key 状态面板显示草稿引擎的配置/状态而不是仍在运行的引擎；刷新状态也不串引擎，未配置草稿引擎显示空状态。各引擎默认阈值从同一默认值独立复制，重置不覆盖已加载保存值；不得伪造一套 TypeSafe 校准分数（1bfe0d372，仍不启用该平台）。
- 不接 TypeSafe 平台，TypeSafe 引擎档不开放。
- 已有配置升级后行为不变。
- 内容审核自动封禁达到阈值时豁免管理员（c40a74d983）：仍写违规审计和计数，但不修改管理员状态、不清其用户鉴权缓存、不把该日志标为 AutoBanned，并记录 `content_moderation.autoban_skipped_admin`（含 user_id/role/count/threshold）。普通用户仍按阈值禁用并失效缓存；上游仅留下“以后可禁用触发 Key”的 TODO，本需求不虚构该行为。
- 删除分组时在同一事务中同步删除审核配置 `group_ids` 的对应 ID，保持其他 ID 顺序及全部既有字段（27de27ac6496e647c59866d9ba57de61ac356771）。非法旧 JSON 不阻塞删除，也不得被静默覆盖；未知分组、非空分组或删除失败时配置不变。保存配置前重验所有目标分组仍存活，删除/保存使用同一事务锁序，竞态下返回 `INVALID_CONTENT_MODERATION_GROUP`，不留下失效范围引用。
- 6010c3cca989c8a6b6d68ee0e11c9d56e6976cda：WebSocket 首帧审核阻断测试必须先读到对客 policy violation close，再以 1 秒上限/10ms 轮询等待异步日志最终落库并断言 flagged/action/input。不能用固定 sleep 或删除断言掩盖时序竞态，产品阻断响应本身不延迟。

### 4.15 V08-R15 钉钉和 OIDC 对齐
- OAuth 登录启动先过人机验证（R10 开启时）；启动接口按请求类型返回跳转或 JSON（上游 `respondOAuthStart`）。
- 优惠码透传（`captureOAuthPromoCode`）只在 CCAI 已有 OAuth 优惠码能力时移植，否则跳过，见第 7 节。

### 4.16 V08-R16 vue-i18n v11
- v0.3.23 已是 `vue-i18n ^11.4.18`，不从旧基线 9.14.5 重做升级，也不降到 11.4.16；核对 `vue-i18n` 与 `@intlify/message-compiler` 版本一致，清理 `vite.config.ts` 与 `vitest.config.ts` 残留的 `__INTLIFY_JIT_COMPILATION__: true`，并保留本地安全 overrides（已有 `follow-redirects@<1.16.2`，补齐 `decode-uri-component@<0.5.1`）。
- 用户看不到功能变化。所有页面的文案、复数、插值、`{'@'}` 字面量显示和升级前一致。
- CI 与 Dockerfile 均已运行 Node 24（`backend-ci.yml`、`release.yml`、`security-scan.yml`、`Dockerfile`），本版仅核验不倒退。

### 4.17 V08-R17 管理员与会话边界
- 停用/删除管理员的保护规则返回 400 和明确错误码而非 500；用户查询的非 NotFound 故障返回 5xx，不误发 401 登出。
- 多标签通过 Web Lock 串行刷新，等待其他标签结果并传失败旧 access token；V01 原子轮换语义不变。

### 4.18 V08-R18 注册和 OAuth 边界
- 换绑邮箱同样执行后缀白名单；注册确认密码不一致不提交；邮箱身份创建错误必须向上返回。
- Linux DO 按邮箱验证配置分别进入补全或直连登录；需补全响应不携带邮箱，github/google complete-registration 加入后端模式守卫白名单并规范化 API Base URL。
- 185f9c992000b69dc6441871a8a7c86e1be054a6：邮箱注册、邀请码注册及邮箱/OAuth（含钉钉）建号的默认平台配额快照是 best-effort 副作用，调用前用新建的 `backend/ent/tx_context.go` 提供的 `ent.WithoutTx` 脱离外层事务，在基础连接 autocommit 执行。快照失败只记录日志，不把 Postgres 注册事务标为 aborted；不得回滚用户、邀请码消费或消费 OAuth pending session，也不得因重复成功请求发放 token。主注册事务仍原子，只有该快照脱离事务。
- V06 迁移 `260_drop_platform_check_constraints.sql` 已删除 `user_platform_quotas_platform_check` 约束，不新增或重放上游 157；现有鉴权、邀请返利、订阅和其他注册后初始化语义保持。

### 4.19 V08-R19 API Key 小修复
- NaN、Inf、负数额度/限额/过期值返回 `API_KEY_LIMIT_INVALID`；ACL 拒绝显示调用者自己的 IP 或 unknown。
- 分组停用/删除导致的拒绝在 Google 和标准入口都标业务限制，不计上游错误率。

### 4.20 V08-R20 审核与审计时序
- 尾部 system 不遮蔽最新用户轮；assistant/tool 结尾沿用原规则。
- 提示词审计入队后立即唤醒本进程 worker，不必等轮询；过滤批量删除见 R23。

### 4.21 V08-R21 资料、验证码和邮件
- 保存/刷新不覆盖仍在编辑的资料或邮箱草稿；过期响应被忽略；组件卸载后冷却计时器停止。
- 钉钉来源正确显示已绑定；删除已验证通知邮箱按身份定位；TOTP 数字/位数和可读错误统一。
- SMTP 发信与测试共用 TLS/连接实现，MIME 头、编码和边界合法，运维定时报告用专用主题模板。
- de27905e88aa291acd2a292e2b439bce3de0f118 在本地只补 HelpTooltip：hover 模式下 trigger→tooltip、tooltip→trigger 往返及二者之间 8px 空隙均保持打开，离开两者才关闭，提示文本可选取；click 模式、Esc/外点/卸载清理不变。生产已有 upstream_request_id 的 DB/index/DTO/账号 header 配置和用量字段，严禁重复移植或新建迁移。

### 4.22 V08-R22 Ops 呈现与移动端
- 错误详情可返回列表并恢复筛选；诊断载荷和上游状态独立分区；分布图例显示分类和数量。
- 错误图采用 SLA 口径（不含 business_limited_count）；内存以合适单位显示，不再出现“3.2万 MB”。
- 新增“单次输出 TPS”卡片（1817a8428a）：按窗口内每条有效用量记录计算 P5/P10/P50/Avg 和样本数，而不是平均小时分位数；沿用现有时间、平台和分组筛选，无样本或统计暂不可用时显示破折号，并解释总耗时含首字等待、排除图片/Live/无效样本，不与系统聚合 TPS 混淆。
- 现有 OpenAI Token 请求统计接口路径保持不变，但默认覆盖全平台模型（1035a4daf0），仍按 platform/group_id 缩小范围；卡片标题、空状态、错误和设置提示不再误写为仅 OpenAI，默认隐藏设置不变。
- 预聚合 TTFT 按真正含 first_token_ms 的流式样本数加权（69b4654510），不再用全部成功请求数稀释；小时/日表各新增一个 `ttft_sample_count`，历史行由再聚合回填，非流式请求不计入权重。除这两个指标列外保留现有 Ops 数据结构。
- 768px 以下五个指定表格改卡片；Header、趋势图、骨架屏窄屏不溢出，监控趋势卡高度固定而非无限增长（9707dedca）。
- 自定义时间按浏览器本地时区预填最近一小时，提交只换算一次 UTC（2bfc49477）；无 SLA 请求样本显示中性而非红色失败（0d5e3ca9b）；不足 1 字节的速率仍用 Bytes（3a1a37b7b），Output TPS 提示缩进在中英文一致（18182f112）。
- 告警 sustained/cooldown 必须是整数分钟，指标阈值仍可小数（b07b1fb5d）；设置未全部加载或加载失败禁止保存默认值（81bd85ec5）；筛选改变/卸载后，过期首页和下一页的成功、失败、loading 均不得覆盖新状态（b47204251）。
- 请求详情 TTFT 排序及显示用 raw `usage_logs.first_token_ms`、预聚合 `time_to_first_token_ms`，不是总耗时（e9f5add97）；账号名由当前页 account_id 批量映射，未知回退 #ID，不虚构查询列（ba280b3d5）。错误详情时间和响应列优先（266ac9c11）；自定义起止时间在详情/列表间保留（82ccc187c），清理拒绝显示后端原因（61a80114e），管理端错误请求补齐模型/账号/分组过滤及独立用户、Key、账号列（fe8952733）。
- Google 本地错误通过上下文携带 type/code 分类，4xx 与平台配置、请求引用和透传上游错误不能混算（3abd64658）；count_tokens 错误查询排除现有 `is_count_tokens` 样本（03ae510c6）；本地平台门槛、策略拒绝、模型配置错误标为业务限制并排出 SLA，理由通过已有 context/JSON 扩展，不伪装上游故障（c3e747699、c782c2d9c、5c4101ac5、6b0ec50f2）。OpenAI Fast 策略的本地拒绝统一标 `OpsClientBusinessLimitedReasonLocalPolicyDenied`，Chat、raw Chat、Messages、WS 和 WSv2 passthrough 均记业务限制并排出 SLA，不记上游失败（9c56fe0b0bd72c7d3630830deda1412e341fe6b2）。
- 已固化 200 的 SSE 流中发生限流/二次计费等带内错误，也进入 Ops 错误看板；保留首次根因，intended status 只用于分类，线上状态仍是 200（5aba53d54）。opsCaptureWriter 释放后所有委托方法 nil 安全，Hijack 等不支持操作返回明确错误，不能 panic（89a551b96、bc3cb2902）。
- 上游错误事件在失败时保存 proxy_id/proxy_name 快照，不含代理 URL 或凭据；direct/no_proxy 与 unknown 不可混淆，WS 无托管代理也按 unknown，历史 JSON 只补 attribution 键不丢其他字段（e9e3c46cb、4c1f920d5）。单请求上游事件最多 256 个且序列化最多 512KiB，最新 16 个保留正文，旧事件仅保留裁剪元数据，最旧保留项记录 dropped_earlier_attempts，最新根因事件始终保留。
- 数据库系统日志 access 默认不入库，warning/error/audit 保留；系统日志及清理审计有独立保留期，部署默认 30 天，运行覆盖须为正且重载同步生效（163eb7ffa）。内存三项指标只能同取 cgroup 或 host，cgroup 无具体上限时全部回退 host（cd05772e9）；明确 0 的时长/并发指标保留 0，缺失仍为 null（9ddf69698）；告警新增当前临时不可调度账号数（f20e6bf76）。
- 请求日志新增独立 `request_retention_days`，合法 0–3650，0 永久保留，旧客户端 nil 不改变原值（6582260bc860f6f8e03f20baea687e318941d582）。未显式配置时沿用 `dashboard_aggregation.retention.usage_logs_days`（通常 90 天）；聚合关闭的旧部署缺省为 0，避免升级突然删数据。显式保存后即使聚合关闭也执行滚动清理；读取失败或非法配置跳过清理，不得缩短窗口。`usage_billing_dedup` 保留不得短于请求日志，请求日志永久时也不清 dedup。
- 3f2ef6046844554aca25a85314b2052cbdf43486：Ops 实时并发和账号可用性统计使用专用 selective projection，只读 ID/name/platform/concurrency/load_factor/status/error_message/schedulable/rate_limit_reset_at/overload_until/temp_unschedulable_until；并发与可用性均复用相同账号集合并在仓储按 platform/group 过滤，不加载全账号凭据/财务字段。保留 fallback 分页接口的 group 过滤；请求取消（context.Canceled 或 PostgreSQL user cancel）不再写二次 5xx 响应。
- 362f9e77bf189a17ff12970b6dee6332a4f9fefb：复用基线已有的 `LeaderLockCache`（`service/leader_lock.go` + `repository/leader_lock_cache.go`，已接入 `wire`）和 PostgreSQL advisory lock 降级，为尚未接入的三项周期任务（`DashboardAggregationService`、`PaymentOrderExpiryService`、`SubscriptionExpiryService`）补齐跨实例 leader lock。Redis `SetNX` 保存每实例 owner token，释放用 compare-and-delete，Redis 故障退化 PostgreSQL advisory lock，均无后端时保持现有单实例行为。每轮结束释放，TTL 超过任务最坏运行时间，旧 owner 不能删除新 owner 锁；聚合 watermark、财务对账和邮件幂等语义不变，无迁移。
- 按月分区优先删除整月过期分区，同时删除截止日边界分区的旧行；删除键使用 `(tableoid,ctid)` 防止跨分区同 ctid 误删，rollup invalidation 同口径。聚合、对账及提醒任务的多实例调度保留 running CAS、后台超时和 leader lock。设置页支持 1/3/7/14/30/60/90/180/365 天、自定义天数和永久保留；加载失败禁止保存默认表单，中英文提示完整，财务对账和 Ops 权限、脱敏不变。
- 批量错误入库失败不再逐条重放放大写量，清理成功以 info 记录（5f1943310、0353cdadf）。联网搜索设置不存在返回空禁用配置而非报错，BaseDialog 重开滚回顶部（2526a0422）。首屏由服务端/开发构建注入安全站点名和 favicon，异步设置未到时法律页显示骨架，禁止 javascript 等 URL 并转义 HTML（500f24169）。

### 4.23 V08-R23 管理端小交互
- Passkey 未配置时设置页显示部署提示；审计保留天数清空回退 180 而非 400。
- prompt-audit 支持按当前筛选批量删除并确认；风控 worker 状态中英文改为异步已处理；设置标签暗色模式可读。批量删除用户时 `userRepo.Delete` 复用调用方事务，任一步失败用户和审计整体回滚，不得提前提交子事务（bba86f97d）。
- 删除单个用户还须先按 id 稳定分页取得其全部 API Key，在同一外层 Ent 事务中逐 Key 执行 `deleteWithTombstone` 软删并写 SHA-256 鉴权失效 outbox、再删除用户（705fe7d880 结合 b92bbf029 安全终态，不创建 `deleted_api_key_audits`，不留存明文 Key）；事务内全部操作复用外层事务，不得提前 commit。任一步失败全部回滚，成功提交后逐 Key 及按 user ID 失效鉴权缓存。
- 管理设置 PUT 支持真正的部分字段调用（0b5903d45）：未发送的 value-typed 顶层字段保持原值，显式 `""`、false、0 仍是主动清除/写零；指针字段继续各自 merge 和 fail-closed 重规范化，`smtp_from_email` 正确映射 SMTPFrom。部分写后必须从存储回源刷新缓存，回源失败记录 warning，不能把请求 struct 的零值当作已保存状态；旧整文档调用、step-up、秘密字段和专门守卫保持原行为。
- 新增 `simple_mode.auto_create_default_groups` / `SIMPLE_MODE_AUTO_CREATE_DEFAULT_GROUPS`，默认 true（68aa26477）。未设置或空 env 不覆盖 YAML，显式 env true/false 覆盖，Load 和 LoadForBootstrap 一致；false 只跳过启动时默认分组补齐，不删已有分组、不改变运行时自动绑定。管理员初始化独立执行，不随分组 seeding 跳过；seeding 失败时不得继续管理员初始化，standard 模式不执行 simple 启动流程。四个 compose、`.env.example`、`config.example.yaml` 和部署说明同步，compose 空值回退保留 YAML 语义。
- prompt-audit 配置每 5 秒重载不再重复写 `config_loaded`（f6aa9dc3c）：首次成功、配置版本变化、全局风控开关变化和失败恢复各记录一次；未变刷新和失败请求不伪报加载成功。
- 新增 `server.enable_server_timing`/`ENABLE_SERVER_TIMING`，默认关闭（54d228dda、966afd1b4、324a49167）。开启后，仅已认证管理员可在管理 UI/共享 API 获得含 total/app/db/redis/cache/deps 的 Server-Timing；普通已登录用户仅可在明确 allowlist 的用户 Web API 获得，公开/登录/webhook/网关及未认证请求始终无该头，UI marker 不是授权依据。
- 指标只含聚合计时、调用次数和安全模块名，不含 SQL、Redis 命令内容、URL、凭据、邮箱或用户数据；响应头有长度/采样上限，流式/提前写头和 Ops WebSocket 升级不破坏原契约。

### 4.24 V08-R24 用户 API Key 鉴权可靠性及入口防护
- 认证快照的失效不能依赖“管理接口恰好调用清缓存”或单次 Redis Pub/Sub：Key、用户、分组和专属分组授权在数据库事务中同步写 SHA-256 cache_key 的持久 outbox。worker 每批最多 100、租约 30 秒、单批并发 16；首次清本机 L1/负缓存、清 Redis 并发布，30 秒后再做安全 pass 后确认删除；失败指数退避并保留 last_error，进程死亡后由其他实例接管。正缓存关闭时负缓存仍可独立失效，订阅断线须自动重连且退出可等待。
- 新增管理员只读的鉴权缓存健康摘要，含 outbox 待处理/最老延迟/最大尝试/错误、订阅连接、lookup 并发和无效鉴权限制计数；加入现有 Ops 健康视图与 `ops.read` 权限，不引入上游 ingress-rejections 页面或新日志表。
- 不存在的 Key 只进入独立、有界的进程内负缓存，不向每个实例 Redis 写随机高基负项；正/负缓存失效都同步。数据库回源默认最多 64 并发，无空闲槽立即返回 503 `API_KEY_AUTH_OVERLOADED`，不把数据库/Redis 故障计为用户滥用；单 Key 凭据最多 128 字节，Authorization 最多该值加 128。
- 无效鉴权限制按统一安全 IP（IPv6 按 /64）分片计数，默认 60 秒内 120 次、阻断 60 秒、每进程 16384 身份；只统计缺失/格式错误/废弃 query/确认无效凭据，正常请求、停用但存在的 Key、DB/Redis 故障和过载不消耗预算。容量满后过期清理和独立有界 overflow 仍需限制继续失效，超限 429 `INVALID_AUTH_RATE_LIMITED` + Retry-After，标准和 Google 均适配。
- HTTP 服务增加 `server.max_header_bytes=65536` 和 read-header/idle/H2C 合法范围校验；保留生产 `read_header_timeout=30` 而非上游 10。纯文本 embeddings/alpha/search 请求体默认 32MiB 且不得超过通用 body 上限，其他含图片/视频入口不变。
- 请求/关联 ID 去除非法 UTF-8、trim、空值重建，超过 64 字节换 UUID；UA 进入持久化和会话指纹前统一合法 UTF-8、最多 512 字节。日志和 outbox 不保存明文 Key。
- 采纳上游 `b92bbf029` 安全终态：删除 Key 改为事务内 `deleteWithTombstone` 软删 + 写 SHA-256 `auth_cache_invalidation_outbox`（迁移 309），**不创建 `deleted_api_key_audits`，不留存已删明文 Key，不做已删 Key 明文反查**；入口拒绝仍使用现有 Ops 错误日志/系统日志采样，不建 `ops_ingress_reject*` 表和清理命令。

### 4.25 V08-R25 Ops 系统日志筛选与有效 Key 归因
- 系统日志记录有界 host（trim、空/错误为 unknown、最多 255 个 Unicode 字符）及可选 api_key_id，可按 host 和 Key ID 精确筛选/清理；不记录完整 Key，沿用现有 Ops 列表与权限（2c2e50ba5、bad87ff53、0f2ec134b）。
- 有效 Key 发生错误时在 Ops 详情保存最多 8 字符的可空前缀 `ops_error_logs.api_key_prefix`（上游 147）；鉴权在正式 Key 写入 context 前因分组/Key 状态、额度、用户或 IP 拒绝时，用专用 `ContextKeyOpsFallbackAPIKey` 快照补齐用户、分组和平台归因，不改变鉴权结果（ddf063352 有效 Key 归因部分）。
- 按 `b92bbf029` 安全终态，**不新增 `deleted_api_key_audits` 表，不新增 `ops_error_logs.{attempted_key_prefix,deleted_key_owner_user_id,deleted_key_name}`，也不做已删除明文 Key 反查**；任何日志或前端绝不保存完整 Key。
- 本地迁移 310 普通事务增加 `ops_system_logs.{host,api_key_id}` 和 `ops_error_logs.api_key_prefix`；311 `_notx` 并发增加 `host+created_at`、`api_key_id+created_at` 索引并清理/重建 INVALID 索引。

## 5. 必须保住的本地行为
1. 运维角色精确放行（R03、R06、R12 都会改 `admin_auth.go`）：`allowOpsRoleForAdminPath`（`backend/internal/server/middleware/admin_auth.go:194`、`:209-249`）让 ops 等角色的 JWT 只能访问 Ops 统一错误导出、AI 分析任务、缓存统计等少数接口。上线后这些角色仍按原清单放行，其它后台接口仍 403。
2. 本地角色集合（R06）：`backend/internal/service/field_permissions.go:20-35` 识别 ops、business、support 等角色。上游 `normalizeUserRole` 只接受 admin 和 user。上线后：已有这些角色的用户编辑其它字段时角色保持不变；角色下拉里能选到 CCAI 支持的运维角色。
3. 不能停用管理员（R06）：`backend/internal/service/admin_service.go:930-932` 拒绝把管理员设为 disabled。上线后仍成立，黑名单批量禁用也跳过管理员。
4. 备份分卷、manifest、租约锁（R05）：只在路由上挂 step-up，不替换 `backup_handler.go` 和 `data_management_handler.go` 的实现，备份幂等键（`backend/internal/handler/admin/data_management_handler.go:539`）照旧。
5. Ops WebSocket 的 JWT 子协议认证（R12）：`admin_auth.go` 里 `Sec-WebSocket-Protocol: jwt.<token>` 的入口保留，`/ops/ws/qps` 仍可用。
6. 管理 key 的未配置/错误返回同一个 401 `INVALID_ADMIN_KEY`（R12），不泄露是否存在。
7. R12 设置页改造保护（`frontend/src/views/admin/SettingsView.vue:79-91`）：旧 Admin API Key 卡片内部嵌有「注册域名限量」开关与数量输入，替换为多密钥列表组件 `AdminAccessKeysSettings.vue` 时必须完整保留该区域，不得误删。
8. 注册域名限量与别名查重合并（R08）：`backend/internal/repository/user_repo.go:47` 已有 `CreateWithRegistrationDomainLimit`，合并别名查重时须固定事务锁序（`registration-domain` → `email-alias` → `normalized-email`），不得丢弃域名限量。
9. 内容审核本地能力保护（R14）：保留 `content_moderation.go:42` 的 `ContentModerationActionCyberPolicy`（`cyber_policy` 动作）和 `:50-52,166,275` 的 `ContentModerationModelFilter`（按模型 include/exclude 过滤），取上游后配置项和行为不变。
10. Ops 错误日志的数据结构和页面（R01、R03、R22、R25）：除 R22（迁移 308 `ttft_sample_count`）与 R25（迁移 310/311 `ops_system_logs.{host,api_key_id}` 与 `ops_error_logs.api_key_prefix`）明确列出的行为及迁移外保持原实现；不改成上游另一套页面，不留存已删明文 Key。
11. 独立内容中心分支（`feat/content-v04`）说明：当前 `main`（v0.3.23）不含内容中心路由与前端文件，待内容中心分支同步 `main` 时再单独补齐其权限目录、审计动作与公开站限流边界。

## 6. 破坏性变更与上线通知
- 生产发布前置（必读）：生产当前运行 v0.3.20（最大迁移 `282`），部署 V08（迁移 `300–311`）前**必须先完成 V07（v0.3.23，迁移 `283–291`）发布与迁移**，且上线前须执行存量邮箱别名只读查重 SQL（见 `tech-design.md` §3.9）。
- 旧全局管理 key：上线当天继续可用（全权，不能管理密钥），每次使用写审计。兼容期内必须迁移到新密钥。V09 发布时兼容开关默认关闭，届时还在用旧 key 的脚本会收到 401。通知对象：所有用 `x-api-key: admin-...` 调后台的脚本维护者。
- step-up 开启后，所有管理 key 调受保护接口（备份、导出等）返回 403。用 key 跑备份的自动化要改成 JWT 或保持 step-up 关闭。
- 管理员 API Key 归属创建者：创建者被降级、停用后，他建的 key 立即失效。
- 新管理员 API Key 只能调 `/api/v1/admin/**`。`GET /api/v1/pages`（`backend/internal/handler/page_handler.go:322-326`，挂了 adminAuth 但不在 admin 前缀下）新 key 调不了，旧全局 key 兼容期内仍可调。
- 别名归一：同一收件箱的别名不能再注册新号；存量里别名重复的用户，换绑邮箱到同一收件箱的其它别名会被拒绝。
- 客户端 IP：Ops 错误日志的 IP 改用统一来源，反代部署需要打开「信任转发 IP」才能看到真实 IP。
- 会话绑定开启时切换 IP 模式，全部用户需要重新登录。
- API Key 创建：已有超过 200 个有效 Key 的用户不能再新建。
- 前端构建环境：Node ≥ 22。

## 7. 与路线图的差异
1. 别名「唯一索引」不存在。上游 190 号迁移是普通表达式索引 `idx_users_email_dot_stripped`（`CREATE INDEX CONCURRENTLY ... text_pattern_ops`），用来让别名探测走索引；并发安全靠事务级 advisory lock（上游 `backend/internal/repository/user_repo.go` 的 `emailAliasUniquenessLockKey`）。存量重复数据不会让建索引失败。路线图和 BREAKING 里「唯一索引前先清洗」的说法要改成「上线前查重，按规则处理，不阻塞迁移」。CCAI 也不应自己加唯一索引：归一规则对所有域名去 `+后缀`，非 Gmail 域名的点号有意义，SQL 表达式唯一索引会误伤。查重 SQL 和处理规则仍然给出（tech-design 3.9）。
2. 「用户角色管理，API Key 创建数量限制」拆成 R06、R07；「注册邮箱别名归一查重，注册邮箱精确黑名单」拆成 R08、R09；「敏感操作二次验证，会话 IP/UA 绑定」拆成 R04、R05。它们依赖关系不同，分开排期。
3. 钉钉和 OIDC 工作量从 M 降到 S。逐行比对：`backend/internal/handler/auth_dingtalk_client.go`、两个测试文件、`backend/internal/service/setting_service_oidc_config_test.go` 和上游完全一致；`backend/internal/handler/auth_dingtalk_oauth.go` 差 17 行、`backend/internal/handler/auth_oidc_oauth.go` 差 29 行，内容只有三类：人机验证启动门（R10 带来）、`respondOAuthStart`、OAuth 优惠码透传。优惠码透传属于另一功能，不在本版范围，CCAI 已有的话在别的版本带入（未核实 CCAI 其它版本是否计划）。并入 R10 的任务一起做。
4. 面板限流上游默认开启（`DefaultPanelRateLimitSettings` 的 `Enabled: true`），CCAI 首次上线改为默认关闭，观察一周再开，和本版「新开关默认关闭」的原则一致。
5. Seedance 没有管理路由。核对 `backend/internal/server/routes/gateway.go:167-189`（API Key 认证的网关路由）和 `backend/internal/server/routes/user.go:25`、`:52-54`（用户 JWT 路由），后台没有 Seedance 接口，不需要登记权限目录。
6. 缓存统计接口未注册。`backend/internal/server/middleware/admin_auth.go:217-243` 给 `/api/v1/admin/cache/*` 写了运维角色放行，`backend/internal/handler/admin/cache_stats_handler.go`、`backend/internal/handler/admin/cache_config_handler.go` 也存在，但 `routes/` 和 `server/` 下搜不到这些路由的注册。权限目录暂不登记；如果后续版本注册了，要同步补目录。
7. 路线图把「管理员启用或停用 2FA 改用密码验证」（对比表 F12）放在别处，本版只带入 35748d8c5 里和 step-up 一起改的「加固管理员 TOTP 验证」部分。
