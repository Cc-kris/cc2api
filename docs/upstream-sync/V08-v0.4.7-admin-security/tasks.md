# V08（v0.4.7）后台安全加固 任务卡

> 基线：`main` v0.3.23（`c24128c34`，最大迁移 `291_account_spark_shadow_unique_fix_notx.sql`，详见 `baseline-audit.md`）。独立内容中心分支（`feat/content-v04`）不在 `main` V08 范围；`deleted_api_key_audits` 采纳上游 `b92bbf029` 安全终态（不新建该表、不留存/反查已删明文 Key）。

## 依赖总表
依赖主线：真实 IP（V08-T01–V08-T02）→ 审计日志（V08-T03–V08-T05）、会话绑定（V08-T06）、面板限流（V08-T07）→ 二次验证（V08-T08–V08-T09）→ 角色管理（V08-T10）、管理员 API Key 与 461 条路由权限目录（V08-T12–V08-T16）；别名查重（V08-T17–V08-T18）→ 黑名单（V08-T19–V08-T20）；所有新增管理路由卡（V08-T19、V08-T28、V08-T50）均在 `V08-T13` 之后同步 `adminaccess/catalog.go` 并通过覆盖测试；用户/Key 事务 tombstone 删除（V08-T49）依赖 `V08-T04` 与 outbox 迁移 309（V08-T48）；`V08-T52`（vue-i18n v11 收口）依赖全部 24 张前端/i18n 卡；`V08-T53` 为最终发布卡。

| 任务 | 标题 | 需求 | 类型 | 依赖 | 工作量 |
|---|---|---|---|---|---|
| V08-T01 | 统一客户端 IP 解析核心 | R01 | 后端 | 无 | M |
| V08-T02 | IP 消费方切换（35 处调用点）和设置页 | R01 | 后端/前端 | V08-T01 | M |
| V08-T03 | 审计日志存储、服务与迁移 300 | R03 | 后端/迁移 | V08-T02 | M |
| V08-T04 | 审计中间件、CCAI/V06/V07 动作表与路由挂载 | R03 | 后端 | V08-T03 | M |
| V08-T05 | 审计日志管理接口、页面和清空 | R03 | 前端/后端 | V08-T04 | M |
| V08-T06 | 会话 IP/UA 绑定 | R04 | 后端/前端/i18n | V08-T02、V08-T04 | M |
| V08-T07 | 面板 API 限流 | R02 | 后端/前端 | V08-T02 | M |
| V08-T08 | step-up 后端：中间件、TOTP 授权与管理员密码验证 | R05 | 后端 | V08-T04、V08-T06 | M |
| V08-T09 | step-up 路由挂载（含图片存储）、预签名下载与前端弹窗 | R05 | 后端/前端 | V08-T08 | M |
| V08-T10 | 用户角色管理与创建用户默认余额 | R06 | 后端/前端 | V08-T04、V08-T08 | M |
| V08-T11 | API Key 创建数量和频率限制 | R07 | 后端 | 无 | S |
| V08-T12 | 管理员 API Key 存储、鉴权与迁移 302 | R12 | 后端/迁移 | V08-T04、V08-T08 | M |
| V08-T13 | 权限目录登记全量管理路由（含 V06/V07）与覆盖测试 | R12 | 后端/测试 | V08-T05、V08-T12 | M |
| V08-T14 | 账户、分组范围的资源过滤与容量约束 | R12 | 后端 | V08-T12 | M |
| V08-T15 | 旧全局 key 兼容开关 | R12 | 后端 | V08-T12 | S |
| V08-T16 | 管理员 API Key 前端与注册域名限量区保留 | R12 | 前端 | V08-T13、V08-T15 | M |
| V08-T17 | 存量别名查重和处理（上线前） | R08 | 部署 | 无 | S |
| V08-T18 | 别名归一查重（合并域名限量）与迁移 301 | R08 | 后端/迁移 | 无 | M |
| V08-T19 | 注册邮箱精确黑名单后端与目录同步 | R09 | 后端 | V08-T18、V08-T04、V08-T13 | M |
| V08-T20 | 黑名单编辑器前端 | R09 | 前端 | V08-T19 | M |
| V08-T21 | 腾讯天御验证码与 Turnstile 加载态 | R10 | 后端/前端 | V08-T02 | M |
| V08-T22 | 阿里云验证码 2.0、三家互斥与 CSP | R10 | 后端/前端 | V08-T21 | M |
| V08-T23 | OAuth 启动验证门与钉钉/OIDC 对齐 | R10、R15 | 后端/前端 | V08-T22 | S |
| V08-T24 | Passkey 后端、安全契约与迁移 303 | R03、R11 | 后端/迁移 | V08-T04、V08-T22 | M |
| V08-T25 | Passkey 前端 | R11 | 前端 | V08-T24 | M |
| V08-T26 | 提示词审计存储、引擎、配置恢复与迁移 304/305 | R13 | 后端/迁移 | V08-T04 | M |
| V08-T27 | 提示词审计网关挂点与 WS 同轮 allow 去重 | R13 | 后端 | V08-T26 | M |
| V08-T28 | 提示词审计管理页、路由与目录同步 | R13 | 前端/后端 | V08-T26、V08-T09、V08-T13 | M |
| V08-T29 | 内容审核：多引擎、关键词匹配器与迁移 306/307 | R14 | 后端/迁移 | 无 | M |
| V08-T30 | 内容审核：经代理、提醒标签、白名单、管理员豁免、分组同步与页面 | R14 | 后端/前端 | V08-T29 | M |
| V08-T31 | 内容审核运行时快照缓存与 WS 阻断异步日志测试 | R14 | 后端/测试 | V08-T29、V08-T30 | M |
| V08-T32 | 管理员保护、JWT 错误和跨标签刷新 | R17 | 后端/前端 | V08-T06 | M |
| V08-T33 | 注册、邮箱绑定、OAuth 边界与默认配额快照事务隔离 | R18 | 后端/前端/i18n | V08-T18、V08-T23 | M |
| V08-T34 | API Key 数值校验、ACL 提示与分组不可用统计 | R19 | 后端/前端 | V08-T02、V08-T11 | M |
| V08-T35 | 审核尾部 system 边界与提示词审计即时唤醒 | R20 | 后端 | V08-T26、V08-T27、V08-T29 | S |
| V08-T36 | 资料/TOTP/通知邮箱交互修复与 HelpTooltip 回归 | R21 | 前端/i18n | V08-T22、V08-T25 | M |
| V08-T37 | SMTP TLS/MIME 统一与运维定时报告邮件模板 | R21 | 后端 | 无 | S |
| V08-T38 | Ops 指标聚合、Output TPS、全平台 Token 与迁移 308 | R22 | 后端/迁移 | V08-T02 | M |
| V08-T39 | Ops 错误归因、OpenAI Fast 本地策略拒单、SSE 状态采集与上游事件有界 JSON | R22 | 后端 | V08-T02、V08-T38 | M |
| V08-T40 | Ops 系统日志与请求日志独立保留期及月分区清理任务 | R22 | 后端 | V08-T38、V08-T39 | M |
| V08-T41 | Ops 实时账号 selective 统计与现有 LeaderLock 周期任务接入 | R22 | 后端/测试 | V08-T38、V08-T40 | M |
| V08-T42 | Ops 看板图表、错误与请求详情弹窗、告警与窄屏卡片响应式 | R22 | 前端/i18n | V08-T38、V08-T39、V08-T40 | M |
| V08-T43 | BaseDialog 复位、首屏品牌注入、法律页骨架与侧栏导航细节 | R22 | 后端/前端/i18n | V08-T42 | S |
| V08-T44 | Server-Timing 跨栈观测子系统 | R23 | 后端/前端/配置 | V08-T04 | M |
| V08-T45 | 设置部分 PUT 与敏感/指针字段保留 | R23 | 后端 | V08-T04 | S |
| V08-T46 | 简易模式启动自检与 4 份 Docker Compose 配置对齐 | R23 | 后端/配置 | 无 | S |
| V08-T47 | Passkey 部署提示、审计保留回退、提示词批量删除与风控状态小修 | R23 | 后端/前端/i18n | V08-T05、V08-T25、V08-T28、V08-T30 | S |
| V08-T48 | API Key 鉴权失效 outbox、触发器、worker、负缓存与迁移 309 | R24 | 后端/迁移 | V08-T02、V08-T04 | M |
| V08-T49 | 单用户/API Key 事务内 tombstone 软删与外层事务复用 | R23 | 后端 | V08-T04、V08-T48 | S |
| V08-T50 | 无效鉴权 16 分片限流、HTTP/Body 上限、UTF-8 清洗与 Ops 健康视图 | R24 | 后端/前端/配置 | V08-T02、V08-T13、V08-T48 | M |
| V08-T51 | Ops 系统日志筛选、有效 Key 前缀/早退归因与迁移 310/311 | R25 | 后端/前端/迁移/i18n | V08-T02、V08-T40、V08-T48 | M |
| V08-T52 | vue-i18n v11 基线兼容审计与测试收口 | R16 | 前端 | V08-T02、V08-T05、V08-T06、V08-T07、V08-T09、V08-T10、V08-T16、V08-T20、V08-T21、V08-T22、V08-T23、V08-T25、V08-T28、V08-T30、V08-T32、V08-T33、V08-T34、V08-T36、V08-T42、V08-T43、V08-T44、V08-T47、V08-T50、V08-T51 | M |
| V08-T53 | 发布、灰度、迁移顺序核对与兼容期跟进 | 全部 | 部署 | V08-T01–V08-T52 | S |

---

## V08-T01 统一客户端 IP 解析核心
- 关联需求：V08-R01
- 类型：后端
- 依赖：无
- 工作量：M
- 上游参考：7c48f9a85、732aeef88、6e2ba0e4c、496005d68、041db5d82、f72958d53、2518691db、dd0cbe91c、8a147fcc5；上游 `backend/internal/pkg/ip/ip.go:20-175`、`backend/internal/config/config.go:781-828`、`backend/internal/server/middleware/session_binding.go:18-53`
- 改动文件：
  - `backend/internal/pkg/ip/ip.go`：加 `SetForwardedIPSettings`、`requestForwardedIPSettings`、`resolveCustomForwardedClientIP`、`GetSecurityClientIP`、`normalizeValidIP`；`GetClientIP` 改读请求级设置
  - `backend/internal/config/config.go:654-676`：`trustForwardedIPForAPIKeyACLLive` 换成 `forwardedClientIPSettingsLive`，加 `ForwardedClientIPHeaders`、`NormalizeForwardedClientIPHeaders`，保留 `TrustForwardedIPForAPIKeyACL()` getter
  - `backend/internal/service/domain_constants.go:174`：加 `SettingKeyForwardedClientIPHeaders`
  - 新增 `backend/internal/server/middleware/session_binding.go`：只先放 `SessionBindingContext` 和 `SecurityClientIP`（绑定校验在 T06）
  - `backend/internal/server/router.go`：`Recovery` 之后挂 `SessionBindingContext(cfg)`
- 实施步骤：
  1. 拷贝上游 ip 包函数和 `ip_test.go` 新用例。
  2. 改 config 的热更新结构，设置保存时同时写 settings 和 live 指针；注册两个 BindEnv、保留显式空列表 configured，复制配置不共享 atomic 状态。
  3. 新增中间件并挂到全局。
- 完成条件：
  - 通过用例 V08-AC01、V08-AC03、V08-AC04、V08-AC84
  - 现有 `api_key_auth_test.go` 全部通过
- 风险与注意：默认值必须保持关闭和空列表；`GetClientIP` 行为改变会影响 T02 的所有调用点，T02 合入前不要发布。

## V08-T02 IP 消费方切换（35 处调用点）和设置页
- 关联需求：V08-R01
- 类型：后端/前端
- 依赖：V08-T01
- 工作量：M
- 上游参考：7c48f9a85、f72958d53、80dd2929a、344f30391
- 改动文件：
  - `backend/internal/server/middleware/api_key_auth.go:93-95`、`api_key_auth_google.go`、`backend/internal/server/middleware/logger.go:35`：改用 `ip.GetSecurityClientIP` / `middleware.SecurityClientIP`
  - `backend/internal/handler/ops_error_logger.go:916,1113,1240`：仅替换 3 处取值为 `middleware.SecurityClientIP`
  - `backend/internal/handler/auth_handler.go:177,209,236,599`、`backend/internal/handler/auth_oauth_pending_flow.go:513`：验证码 remoteIP
  - 网关写 usage IP 的调用点（`gateway_handler.go`、`gateway_handler_chat_completions.go`、`gateway_handler_responses.go`、`openai_gateway_service.go:1291`、`openai_gateway_handler.go`、`openai_chat_completions.go`、`openai_embeddings.go`、`openai_alpha_search.go`、`openai_images.go`、`openai_cyber_handler.go`、`gemini_v1beta_handler.go`、`grok_media.go`，全量 35 处清单见 `baseline-audit.md` §3）
  - `backend/internal/handler/admin/setting_handler*.go`、`backend/internal/handler/dto/settings.go`：读写 `forwarded_client_ip_headers`
  - `frontend/src/views/admin/SettingsView.vue`、`frontend/src/api/admin/settings.ts`、`frontend/src/i18n/locales/{zh,en}.ts`：自定义 IP 头编辑，会话绑定开启时切换弹确认
- 实施步骤：
  1. 对照 `baseline-audit.md` §3 逐个替换全部 35 处非测试 `ip.GetClientIP`，列表写进 PR 描述。
  2. 设置接口和前端；按 80dd2929a/344f30391 实现标签规范化、去重、16 上限、IME/键盘/失焦/粘贴及加载保存清理，不能只加 API 字段。
  3. 加「同一请求 API Key ACL 和 Ops 错误日志取到同一 IP」测试及编辑器组件用例。
- 完成条件：
  - 通过用例 V08-AC02、V08-AC03（前端部分）、V08-AC12（IP 字段部分）
  - 非测试代码里不再有直接信任原始转发头的调用
- 风险与注意：Ops 自研文件只改 3 处取值；反代部署的 IP 语义变化写进上线通知。

## V08-T03 审计日志存储、服务与迁移 300
- 关联需求：V08-R03
- 类型：后端/迁移
- 依赖：V08-T02
- 工作量：M
- 上游参考：0ddd58aaf、a1af03196；上游 `backend/migrations/180_audit_logs.sql`、`backend/internal/service/audit_log.go`、`backend/internal/service/audit_log_service.go`、`backend/internal/repository/audit_log_repo.go`
- 改动文件：
  - 新增 `backend/migrations/300_audit_logs.sql`：内容照抄上游 180
  - 新增 `backend/internal/service/audit_log.go`、`audit_log_service.go`、`audit_log_test.go`
  - 新增 `backend/internal/repository/audit_log_repo.go`，改 `backend/internal/repository/wire.go`
  - `backend/internal/service/domain_constants.go`、`setting_*`：`audit_log_retention_days`（默认 180）
  - `backend/cmd/server/wire.go`、`backend/cmd/server/wire_gen.go`：注入，`Start/Stop` 生命周期
- 实施步骤：
  1. 写迁移，本地空库和生产快照各跑一次。
  2. 拷贝服务和仓储，异步队列、批量写、保留期循环。
  3. 重新生成 wire。
- 完成条件：
  - 通过用例 V08-AC15、V08-AC16
  - 迁移测试通过，`schema_migrations` 记录 `300_audit_logs.sql`
- 风险与注意：文件上线后不能再改；队列满时丢弃并打错误日志，不能阻塞请求。

## V08-T04 审计中间件、CCAI/V06/V07 动作表与路由挂载
- 关联需求：V08-R03
- 类型：后端
- 依赖：V08-T03
- 工作量：M
- 上游参考：0ddd58aaf、2de6ccb0716d72bb545d86cc31763666246d830d；上游 `backend/internal/server/middleware/audit_log.go:113-162,332`
- 改动文件：
  - 新增 `backend/internal/server/middleware/audit_log.go`、`audit_log_test.go`、`audit_log_ccai_test.go`
  - `auditSensitiveReads`、`auditBodyOmittedRoutes`、`auditActionOverrides` 追加 CCAI 及 V06/V07 条目（tech-design 3.3 清单，含 Codex PAT/session、Grok OAuth/SSO、image-storage、web-search-emulation）
  - `backend/internal/server/routes/{admin,auth,user,payment}.go`：挂 `auditLog`
  - `backend/internal/server/router.go`、`backend/internal/server/http.go`：传参
  - `backend/internal/server/middleware/admin_auth.go`、`jwt_auth.go`：设置 `auth_method`、`ContextKeyAuthEmail`
- 实施步骤：
  1. 拷贝中间件，删掉 `main` 不存在的路由条目（prompt-audit 的等 T28 再加回）。
  2. 加 CCAI 与 V06/V07 敏感读取/omit/动作条目，写 `audit_log_ccai_test.go` 逐条断言。
  3. 挂载到各路由组；确认 `request_id` 和 `client_request_id.go` 一致。
  4. 按 2de6ccb0716d72bb545d86cc31763666246d830d 使用 LimitReader+MultiReader 有界捕获并完整回填/Close；非 JSON、超限和凭据导入 omit。JSON 键归一化后合并内置、账号 credentials 和支付 provider 权威敏感表，proxy_key/custom_key 擦除而 provider_key 保留。
- 完成条件：
  - 通过用例 V08-AC09、V08-AC10、V08-AC11、V08-AC12、V08-AC104（审计 body 回填与脱敏部分）
- 风险与注意：Ops 不新增任何日志表或页面；`POST /ops/system-logs/cleanup` 的两边记录是允许的唯一重叠。

## V08-T05 审计日志管理接口、页面和清空
- 关联需求：V08-R03
- 类型：前端/后端
- 依赖：V08-T04
- 工作量：M
- 上游参考：0ddd58aaf、35748d8c51bf80eef86df0e874b8c695a9c2d925；上游 `backend/internal/handler/admin/audit_log_handler.go`、`frontend/src/views/admin/AuditLogView.vue`、`frontend/src/api/admin/audit.ts`
- 改动文件：
  - 新增 `backend/internal/handler/admin/audit_log_handler.go`，`backend/internal/server/routes/admin.go` 加 `registerAuditLogRoutes`（list、get、clear；由 T13 纳入 `adminaccess/catalog.go`）
  - `backend/internal/service/totp_service.go`：清空时现场校验 TOTP
  - 新增 `frontend/src/views/admin/AuditLogView.vue`、`frontend/src/api/admin/audit.ts`
  - `frontend/src/router/index.ts`：`/admin/audit-logs`，`requiresAdmin`
  - `frontend/src/components/layout/AppSidebar.vue`：系统分组下加菜单
  - `frontend/src/i18n/locales/{zh,en}.ts`：并入上游 `admin/audit.ts` 文案
  - 设置页加保留天数
- 实施步骤：
  1. 后端 handler 和路由。
  2. 页面按 CCAI 现有表格组件改写，不引入上游多文件 i18n 结构；35748d8c51bf80eef86df0e874b8c695a9c2d925 的 DataTable 列、长文本 title、本地化认证方式、耗时列和详情分区必须保留，正文仍以纯文本展示。
  3. 时间筛选复用 Ops 预设和自定义弹窗：预设立即查询，自定义支持本地时分、RFC3339、取消不改原值，重置清空；method/auth_method/result 变更立即查询。
  4. 清空流程：先异步读取 TOTP 状态并防重复，未启用或读取失败直接提示且不打开确认；已启用才进入确认及现场 TOTP。
- 完成条件：
  - 通过用例 V08-AC09、V08-AC13、V08-AC14、V08-AC17
- 风险与注意：不要把审计入口放进 Ops 菜单。

## V08-T06 会话 IP/UA 绑定
- 关联需求：V08-R04
- 类型：后端/前端/i18n
- 依赖：V08-T02、V08-T04
- 工作量：M
- 上游参考：0ddd58aaf、7c48f9a85；上游 `backend/internal/service/auth_service.go:60-68,1714,1804,1884`、`backend/internal/server/middleware/session_binding.go`
- 改动文件：
  - `backend/internal/service/auth_service.go:56-62`：`JWTClaims` 加 `SessionID`(`sid`)、`BindingHash`(`bnd`)；`GenerateTokenPair`（`backend/internal/service/auth_service.go:1479`）和 refresh 写入、校验；`RevokeSessionFamily`
  - `backend/internal/server/middleware/session_binding.go`：加 `enforceSessionBinding`
  - `backend/internal/server/middleware/jwt_auth.go`、`backend/internal/server/middleware/admin_auth.go:157-205`：TokenVersion 之后、角色判断之前调用
  - `backend/internal/service/domain_constants.go`、`backend/internal/handler/admin/setting_handler.go`、`backend/internal/handler/dto/settings.go`：`session_binding_enabled`（默认 false）
  - `frontend/src/views/admin/SettingsView.vue`、`frontend/src/api/admin/settings.ts`、`frontend/src/i18n/locales/{zh,en}.ts`：设置页会话绑定开关与提示文案
- 实施步骤：
  1. claim 加字段（omitempty），旧 token 兼容。
  2. 校验和撤销；失配写审计 `auth.session_binding_mismatch`。
  3. 移植 `session_binding_test.go`，补运维角色 JWT 的回归。
- 完成条件：
  - 通过用例 V08-AC18、V08-AC19、V08-AC20
  - `admin_auth_test.go` 运维角色放行用例全部通过
- 风险与注意：`allowOpsRoleForAdminPath` 的判断顺序不能变。

## V08-T07 面板 API 限流
- 关联需求：V08-R02
- 类型：后端/前端
- 依赖：V08-T02
- 工作量：M
- 上游参考：fead4c7ec
- 改动文件：
  - 新增 `backend/internal/server/middleware/panel_rate_limit.go`、`_test.go`，`backend/internal/service/setting_panel_rate_limit.go`、`_test.go`
  - `backend/internal/middleware/rate_limiter.go`：合入 fead4c7ec 的改动，保持 `LimitWithOptions`、`LimitGlobal` 签名
  - `backend/internal/server/routes/{admin,auth,user,payment}.go`、`backend/internal/server/router.go`：挂 `Global`、`Heavy`、`PublicIP`（清单见 tech-design 3.2）
  - `backend/internal/handler/admin/setting_handler.go`、`backend/internal/handler/dto/settings.go`
  - `frontend/src/views/admin/SettingsView.vue`、`frontend/src/api/admin/settings.ts`、i18n
- 实施步骤：
  1. 拷贝文件，`DefaultPanelRateLimitSettings().Enabled` 改为 false，测试同步改。
  2. 挂载到 admin/auth/user/payment 及公开设置路由。
  3. 前端设置卡片。
- 完成条件：
  - 通过用例 V08-AC05、V08-AC06、V08-AC07、V08-AC08
- 风险与注意：Redis 不可用时面板限流的失败模式按上游（fail-open），不要影响登录。

## V08-T08 step-up 后端：中间件、TOTP 授权与管理员密码验证
- 关联需求：V08-R05
- 类型：后端
- 依赖：V08-T04、V08-T06
- 工作量：M
- 上游参考：0ddd58aaf、35748d8c51bf80eef86df0e874b8c695a9c2d925；上游 `backend/internal/server/middleware/step_up.go`、`backend/internal/handler/totp_handler.go:193-230`
- 改动文件：
  - 新增 `backend/internal/server/middleware/step_up.go`、`step_up_test.go`，`backend/internal/server/middleware/wire.go`
  - `backend/internal/handler/totp_handler.go`：加 `StepUp`
  - `backend/internal/service/totp_service.go`：`VerifyStepUp`，加固管理员 TOTP 验证（35748d8c5）
  - `backend/internal/repository/totp_cache.go`：grant 存 Redis
  - `backend/internal/server/routes/user.go`：`POST /user/totp/step-up`
  - settings：`step_up_enabled`（默认 false）
- 实施步骤：
  1. 拷贝中间件和 `EnforceStepUp`、`EnforceStepUpAlways`、`MachineCredentialReason`。
  2. 实现 grant，key 用 `StepUpSessionKey`（基于 sid）。
  3. 移植 `step_up_test.go`、`totp_verification_method_test.go`；35748d8c51bf80eef86df0e874b8c695a9c2d925 要求管理员启停 TOTP 固定密码，普通用户沿用邮箱开关，查询方式与实际校验同源。
- 完成条件：
  - 通过用例 V08-AC24、V08-AC25
- 风险与注意：settings 为 nil 时 fail-closed。

## V08-T09 step-up 路由挂载（含图片存储）、预签名下载与前端弹窗
- 关联需求：V08-R05
- 类型：后端/前端
- 依赖：V08-T08
- 工作量：M
- 上游参考：0ddd58aaf、c64145312、288d3a1cc、2de6ccb0716d72bb545d86cc31763666246d830d；上游 `backend/internal/server/routes/admin.go:421,529,587-673`、`frontend/src/composables/useStepUp.ts`、`frontend/src/components/auth/TotpStepUpDialog.vue`
- 改动文件：
  - `backend/internal/server/routes/admin.go`：按 tech-design 3.5 清单挂载，包括 `PUT /backups/image-storage`（`admin.go:662`）、备份删除和定时、财务导出/回填/初始化、卡密导出、Ops 统一错误导出；`PUT /settings` 关闭 step-up 时调 `EnforceStepUpAlways`
  - 新增 `frontend/src/composables/useStepUp.ts`（含 pending promise 共享）、`frontend/src/components/auth/TotpStepUpDialog.vue`、`frontend/src/api/totp.ts`
  - `frontend/src/api/client.ts`：按扁平错误对象识别 `STEP_UP_*`，与现有 401 token 刷新 `_retry` 逻辑互不干扰
  - `frontend/src/views/admin/{BackupView,AccountsView,FinanceStatsView}.vue`：受保护按钮的提示；BackupView 的 `saveS3Config` 经 `backupStepUp.run`，取消时静默退出并复位 loading
- 实施步骤：
  1. 逐条挂路由，不改 `backup_handler.go`、`data_management_handler.go`。
  2. 前端拦截器和弹窗；移植 `useStepUp.spec.ts`。
  3. 回归备份幂等键；按 2de6ccb0716d72bb545d86cc31763666246d830d 统一 StepUpCancelledError、成功清 TOTP、账号导出/备份创建取消静默，S3 预签名 attachment+basename 并以同页 noopener anchor 下载；补 BackupView/AccountsView 组件用例。
- 完成条件：
  - 通过用例 V08-AC21、V08-AC22、V08-AC23、V08-AC26、V08-AC74、V08-AC104（step-up 取消与预签名下载部分）
- 风险与注意：运维角色也要过 step-up；上线通知里写明运维账号需启用 TOTP。

## V08-T10 用户角色管理与创建用户默认余额
- 关联需求：V08-R06
- 类型：后端/前端
- 依赖：V08-T04、V08-T08
- 工作量：M
- 上游参考：7918b1a9c、35748d8c5、0560340bd4c748c436053febd9009674301ecfb2；上游 `backend/internal/service/admin_user.go:108-180`、`backend/internal/handler/admin/user_handler.go:62-82,289-367`、`backend/internal/handler/admin/user_handler_role_stepup_test.go`
- 改动文件：
  - `backend/internal/service/admin_service.go:856-861`：`normalizeUserRole`，接受 admin、user、ops、business、support
  - `backend/internal/service/admin_service.go:915-935`：未传 role 不改；`ensureNotLastAdmin`；保留 `:930-932` 停用管理员守卫
  - `backend/internal/handler/admin/user_handler.go`：DTO 加 role（oneof 同步），自降级拒绝，提权调 `EnforceStepUp`
  - `frontend/src/components/admin/user/UserCreateModal.vue`、`UserEditModal.vue`：角色下拉与余额可空输入
  - 新增 `backend/internal/service/admin_user_role_test.go`
- 实施步骤：
  1. 合并角色集合，规范名取 `backend/internal/service/field_permissions.go:20-35`。
  2. 守卫和 step-up。
  3. 前端下拉，别名角色的老用户显示原值。
  4. 创建请求/输入余额使用可空指针：nil 读取系统默认额度，显式 0 保留；创建弹窗留空时省略 `balance`，重开表单仍为空。
- 完成条件：
  - 通过用例 V08-AC27、V08-AC28、V08-AC29、V08-AC30
- 风险与注意：创建与编辑的指针字段必须独立处理，不能用更新接口代替创建修复。

## V08-T11 API Key 创建数量和频率限制
- 关联需求：V08-R07
- 类型：后端
- 依赖：无
- 工作量：S
- 上游参考：9ecb3408223bbfc6a2fde9f60b7ddd24d622a8ab、017bbcb901c6f030992a84fffad2f309d20bb7a6；上游 `backend/internal/service/api_key_service.go:34,447-466`、`backend/internal/config/config.go:1811-1816,2869-2873`
- 改动文件：
  - `backend/internal/config/config.go`：`APIKeyCreateConfig` 和默认值
  - `backend/internal/service/api_key_service.go:330`：`Create` 前检查；`CountByUserID`（`:62`）改为只数有效 Key
  - `backend/internal/repository/api_key_cache.go`：每小时计数
  - `deploy/config.example.yaml`
- 实施步骤：
  1. 照搬 9ecb3408223bbfc6a2fde9f60b7ddd24d622a8ab，移植 `api_key_service_create_limit_test.go`、`api_key_create_count_test.go`。
  2. 确认管理员代建路径不走限制。
  3. 两项配置负数启动拒绝，0 跳过检查；自定义和自动生成同限。先查有效数量再计频，数量失败 fail-closed；Redis 失败 fail-open 并记录错误。INCR+ExpireNX 形成不续期的一小时固定窗口，删除/修改不清计数，数量超限不消耗频率次数。
- 完成条件：
  - 通过用例 V08-AC31、V08-AC32、V08-AC111
- 风险与注意：前端提示文案用两个错误码区分。

## V08-T12 管理员 API Key 存储、鉴权与迁移 302
- 关联需求：V08-R12
- 类型：后端/迁移
- 依赖：V08-T04、V08-T08
- 工作量：M
- 上游参考：e445cc3e2、194d69e63；上游 `backend/migrations/247_scoped_admin_api_keys.sql`、`backend/internal/service/custom_admin_keys.go`、`backend/internal/repository/custom_admin_keys.go`、`backend/internal/server/middleware/admin_auth.go:50-58,234-280`、`backend/internal/pkg/adminaccess/policy.go`
- 改动文件：
  - 新增 `backend/migrations/302_scoped_admin_api_keys.sql`
  - 新增 `backend/internal/pkg/adminaccess/policy.go`、`catalog.go`（先拷上游并剔除 `main` 不存在的 7 条）及测试
  - 新增 `backend/internal/service/custom_admin_keys.go`、`backend/internal/repository/custom_admin_keys.go`
  - 新增 `backend/internal/server/routes/custom_admin_keys.go`：`/settings/admin-api-keys` 的 list/create/update/rotate/delete，写操作挂 step-up
  - `backend/internal/server/middleware/admin_auth.go:49-58,121-156`：`adm_sc_` 分支 `authenticateScopedAdminRequest`，旧 key 分支禁止 `/settings/admin-api-key*`
- 实施步骤：
  1. 迁移和存储，只存 SHA-256 摘要。
  2. 鉴权：启用、过期、撤销、IP 白名单（用 `SecurityClientIP`）、创建者仍为活跃管理员；写审计 `admin.api_key.request` 并 `SkipAudit`。
  3. 全权模式要求 `confirm_full_access`。
  4. 保留 WebSocket 子协议分支。
  5. 以 adminActorScope=keyID+policy SHA-256 和 ExpectedUpdatedAt 做条件写，跨 key/policy replay 与陈旧 privilege edit 返回 409；full access 仍过 expiry/IP/rate-limit/revocation 且不管理 keys/绕 step-up。
- 完成条件：
  - 通过用例 V08-AC50、V08-AC51、V08-AC52、V08-AC53、V08-AC106
- 风险与注意：所有失败返回同一个 401，不区分原因。

## V08-T13 权限目录登记全量管理路由（含 V06/V07）与覆盖测试
- 关联需求：V08-R12
- 类型：后端/测试
- 依赖：V08-T05、V08-T12
- 工作量：M
- 上游参考：194d69e63；上游 `backend/internal/pkg/adminaccess/catalog.go`、`backend/internal/pkg/adminaccess/catalog_permissions_test.go`
- 改动文件：
  - `backend/internal/pkg/adminaccess/catalog.go`：按 tech-design 3.13 表扩充上游 `scope=account` 权限（`accounts.create`/`accounts.usage.read`/`accounts.refresh`/`accounts.recover`）与 `scope=global` 权限（`ops.read`/`ops.errors.read`），追加 CCAI 新增全局权限（`finance.*`、`upstreams.*`、`upstream_finance_protocols.*`、`accounts.finance.*`、`grok.read/write`、`channel_monitors.read/write`、`affiliates.*`、`ops.errors.export`、`ops.ai_analysis.*`、`ops.settings.*`、`ops.system_logs.*`、`audit_logs.*`）；删掉 `main` 不存在的 7 条上游路由并同步删除已变空的 `subscriptions.restore` 权限条目
  - 新增 `backend/internal/server/routes/admin_access_catalog_coverage_test.go`：遍历 `/api/v1/admin/` 全部路由（基线 461 条 + V08 新增），与目录 + 显式 `fullAccessOnlyRoutes`（含全部 `/backups/*`、`/settings/*` 及 `/openai/{generate-auth-url,exchange-code,create-from-oauth}`）双向比对，断言无 stale 路由且无空路由权限定义
  - 新增 CCAI 目录用例（`finance.read`、`grok.read`、`channel_monitors.read`、`ops.read` 与 `scope=account` 扩展路由的允许和拒绝）
- 实施步骤：
  1. 从 `backend/internal/server/routes/admin.go`（444 条）与 `backend/internal/server/routes/payment.go`（17 条）加 T05 审计路由导出全部 `/api/v1/admin/*` 路由。
  2. 逐条登记进目录（保持上游 `scope=account` 隔离模型，不新建 `accounts.write`、`backups.*`、`settings.*`）或显式 `fullAccessOnlyRoutes`（`/backups/*`、`/settings/*`、`ws/qps`、`payment/config`、`payment/providers*`、`admin-api-key*` 等），清理 7 条不存在的上游 stale 路由并同步删除变空的 `subscriptions.restore` 权限条目。
  3. 覆盖测试接入 CI（后续 V08-T19、V08-T28、V08-T50 新增路由时同步更新目录并跑通本测试）。
- 完成条件：
  - 通过用例 V08-AC47、V08-AC48、V08-AC49、V08-AC56、V08-AC57（后端目录与覆盖测试部分）、V08-AC107
- 风险与注意：目录按 FullPath 精确匹配，路由改名必须同步改目录。

## V08-T14 账户、分组范围的资源过滤与容量约束
- 关联需求：V08-R12
- 类型：后端
- 依赖：V08-T12
- 工作量：M
- 上游参考：e445cc3e2、194d69e63；上游 `backend/internal/handler/admin/custom_admin_key_accounts.go`、`backend/internal/handler/admin/custom_admin_key_group_models.go`、`backend/internal/repository/custom_admin_key_scope.go`、`backend/internal/server/routes/admin.go:34,333`
- 改动文件：
  - 新增 `backend/internal/handler/admin/custom_admin_key_*.go`、`backend/internal/repository/custom_admin_key_scope.go`、`custom_admin_key_group_*.go`、`backend/internal/service/custom_admin_key_accounts.go` 等
  - `backend/internal/server/routes/admin.go`：`admin.Use(ScopedAdminKeyAccounts)`、`groups.Use(ScopedAdminKeyGroupModels)`
- 实施步骤：
  1. 拷贝过滤中间件和仓储。
  2. 对照 CCAI 账号 handler 的本地字段（finance profile、team workspace、V07 Codex/Grok 账号字段），确认响应裁剪不漏字段。
  3. 移植 `custom_admin_key_accounts_test.go`、`custom_admin_key_scope_test.go`。
  4. shadow-parent 双方授权、batch 全量预检和 SQL scoped capacity；响应 allowlist 与 full-access ETag/cache 隔离，quota read 保持纯读。
- 完成条件：
  - 通过用例 V08-AC57、V08-AC108
- 风险与注意：仅接入 `main` 已存在的 Codex/OpenAI/Grok 路由，不引入不存在的上游路由。

## V08-T15 旧全局 key 兼容开关
- 关联需求：V08-R12
- 类型：后端
- 依赖：V08-T12
- 工作量：S
- 上游参考：无（CCAI 新增）；旧实现 `backend/internal/server/middleware/admin_auth.go:121-156`
- 改动文件：
  - `backend/internal/service/domain_constants.go`、`setting_*`：`admin_api_key_legacy_enabled`，默认 true
  - `backend/internal/server/middleware/admin_auth.go`：开关关闭时返回 401 `INVALID_ADMIN_KEY`；开启时 `auth_method=admin_api_key_legacy` 并写审计
  - `backend/internal/handler/admin/setting_handler.go`：旧 key 状态接口返回最近使用时间（查审计）
  - 新增 `backend/internal/server/middleware/admin_auth_legacy_switch_test.go`
- 实施步骤：
  1. 开关和审计。
  2. step-up 开启时旧 key 被 `MachineCredentialReason` 拒绝，加测试。
- 完成条件：
  - 通过用例 V08-AC54、V08-AC55
- 风险与注意：V09 把默认值改 false、V10 删除旧代码，写进 V09/V10 的待办。

## V08-T16 管理员 API Key 前端与注册域名限量区保留
- 关联需求：V08-R12
- 类型：前端
- 依赖：V08-T13、V08-T15
- 工作量：M
- 上游参考：e445cc3e2、ff0429651、b0db521ce；上游 `frontend/src/components/admin/settings/AdminAccessKeysSettings.vue`、`frontend/src/composables/useAdminAccessKeyPermissions.ts`、`frontend/src/i18n/locales/{zh,en}/adminAccessKeys.ts`
- 改动文件：
  - 新增 `frontend/src/components/admin/settings/AdminAccessKeysSettings.vue`、`frontend/src/composables/useAdminAccessKeyPermissions.ts` 及 spec（含 b0db521ce 全局正则 `replace(/_/g, '_u').replace(/\./g, '_d')` 与未知权限 label/category 双回退）
  - `frontend/src/views/admin/SettingsView.vue:50-215`：旧 Admin API Key 卡片换成新列表，顶部显示旧 key 使用提示和「生成全权兼容密钥」；**必须将嵌在 `:79-91` 的「注册域名限量」（`registration_domain_limit_enabled` / `registration_domain_limit_per_domain`）完整移出到独立的注册设置卡片并回归保存/回显**
  - `frontend/src/api/admin/settings.ts`：保留旧接口，加新接口
  - `frontend/src/i18n/locales/{zh,en}.ts`：权限文案，CCAI/V06/V07 新增权限补中英文，同步移除已删除的 `subscriptions.restore` 键
- 实施步骤：
  1. 拷贝组件与 `useAdminAccessKeyPermissions.ts`（含 b0db521ce 正则替换与 ES2020 兼容），改为单文件 locale；按 CCAI catalog 验证全部 ID 的中英文标签/分类完整性，未知项保留双回退。
  2. 移出并保留 `SettingsView.vue:79-91` 注册域名限量区域，补组件测试防误删。
  3. 明文只显示一次；全权模式二次确认。切换语言清除未保存扩权选择、确认短语和弹窗，但不清除已有全权 key 的 `full_access`；重新按当前语言确认后才能提交。
  4. 规则摘要的列表分隔符使用 `listSeparator`，覆盖分组、账号类型和平台；移植并适配 `AdminAccessKeysSettings*.spec.ts` 与权限 composable spec，不使用 `replaceAll`。
- 完成条件：
  - 通过用例 V08-AC47、V08-AC52、V08-AC57（含前端提交路径、目录完整性、语言切换及注册域名限量区保留）
  - 手工：新建、轮换、撤销全流程
- 风险与注意：不要在这张卡里改 vue-i18n；`main` v0.3.23 已有 `follow-redirects@<1.16.2` override，本卡不重复处理。

## V08-T17 存量别名查重和处理（上线前）
- 关联需求：V08-R08
- 类型：部署
- 依赖：无
- 工作量：S
- 上游参考：b6f927751 的归一规则
- 改动文件：无代码；产出查重结果和处理清单，存档到发布记录
- 实施步骤：
  1. 在生产只读副本跑 tech-design 3.9 的两段 SQL（已核实 `payment_orders.user_id` 为 `BIGINT NOT NULL`）。
  2. 按 3.9 处理规则分类：管理员/运维组只打标签；有付费的保留；刷号经运营确认后用 `POST /admin/users/batch` 禁用。
  3. 记录结果；上线后第 1、4 周复查。
- 完成条件：
  - 通过用例 V08-AC37（SQL 和函数一致，在 T18 的集成测试里验证）
  - 处理清单经运营签字
- 风险与注意：不删除、不合并、不改邮箱。批量禁用要在审计日志（T04）上线后做，才能留痕。

## V08-T18 别名归一查重（合并域名限量）与迁移 301
- 关联需求：V08-R08
- 类型：后端/迁移
- 依赖：无
- 工作量：M
- 上游参考：b6f927751、bc3acd6e2、4ca86c52e；上游 `backend/internal/service/registration_email_alias.go`、`backend/internal/repository/user_repo.go:51-66,1156-1260,1391`、`backend/internal/service/auth_email_binding.go`、`backend/migrations/190_add_users_email_alias_dedup_index_notx.sql`
- 改动文件：
  - 新增 `backend/migrations/301_add_users_email_alias_dedup_index_notx.sql`
  - 新增 `backend/internal/service/registration_email_alias.go`、`_test.go`
  - `backend/internal/repository/user_repo.go:47`：合并既有 `CreateWithRegistrationDomainLimit` 为 `CreateWithEmailAliasGuardAndDomainLimit`（固定锁序 `registration-domain` → `email-alias` → `normalized-email`，保持外层事务复用）；新增 `ExistsByEmailAlias`、`UpdateEmailWithAliasGuard`、`emailAliasUniquenessLockKey`
  - `backend/internal/service/auth_service.go:190,298,339,1090`、`backend/internal/service/auth_oauth_email_flow.go:135,217`、`backend/internal/service/user_service.go:428`、`backend/internal/service/auth_email_binding.go`：换调用
  - 新增 `backend/internal/repository/user_repo_email_alias_test.go`，加查重 SQL 及域名限量+别名并发集成测试
- 实施步骤：
  1. 迁移用 CONCURRENTLY，文件名 `_notx`。
  2. 拷贝归一函数并与既有 `CreateWithRegistrationDomainLimit` 合并锁序。
  3. 替换各调用点；换绑服务与仓储必须同样做别名检查和事务 advisory lock，不能只替换注册。
- 完成条件：
  - 通过用例 V08-AC33、V08-AC34、V08-AC35、V08-AC36、V08-AC37、V08-AC81（并发换绑部分）
- 风险与注意：这是普通表达式索引，不是唯一索引，不要改成 UNIQUE；不得破坏既有注册域名限量语义。

## V08-T19 注册邮箱精确黑名单后端与目录同步
- 关联需求：V08-R09
- 类型：后端
- 依赖：V08-T18、V08-T04、V08-T13
- 工作量：M
- 上游参考：721dfb282e3bd94b513ad6d2d65dcb27df246369
- 改动文件：
  - 新增 `backend/internal/service/registration_email_blacklist.go`、`admin_user_email_blacklist.go` 及测试
  - 新增 `backend/internal/repository/user_repo_email_blacklist.go` 及集成测试
  - 新增 `backend/internal/handler/admin/setting_handler_email_blacklist.go`、`user_handler_email_blacklist.go`
  - `backend/internal/server/routes/admin.go`：5 条路由；同步更新 `backend/internal/pkg/adminaccess/catalog.go` 并通过 `admin_access_catalog_coverage_test.go`
  - `backend/internal/service/auth_service.go`、`auth_email_oauth_auto.go`：注册、发码、OAuth 自动注册拦截
- 实施步骤：
  1. 拷贝文件，批量禁用复用 `backend/internal/service/admin_service.go:930-932` 守卫，禁用后失效鉴权缓存，已有 MCP grant 同事务撤销。
  2. 批量禁用写审计 `admin.users.email_blacklist.disable`。
  3. 将新增 5 条管理路由登记进 `adminaccess/catalog.go` 并运行覆盖测试。
- 完成条件：
  - 通过用例 V08-AC38、V08-AC39、V08-AC40
  - `admin_access_catalog_coverage_test.go` 通过
- 风险与注意：设置值不进 SystemSettings，避免 `GET /admin/settings` 返回 2 万条。

## V08-T20 黑名单编辑器前端
- 关联需求：V08-R09
- 类型：前端
- 依赖：V08-T19
- 工作量：M
- 上游参考：721dfb282e3bd94b513ad6d2d65dcb27df246369；上游 `frontend/src/components/admin/settings/RegistrationEmailBlacklistEditor.vue`、`frontend/src/utils/registrationEmailBlacklist.ts`
- 改动文件：
  - 新增 `frontend/src/components/admin/settings/RegistrationEmailBlacklistEditor.vue`、`frontend/src/utils/registrationEmailBlacklist.ts` 及 spec
  - `frontend/src/views/admin/SettingsView.vue`、`frontend/src/api/admin/{settings,users}.ts`
  - `frontend/src/views/auth/{RegisterView,EmailVerifyView}.vue`：错误提示
  - i18n 单文件
- 实施步骤：
  1. 拷贝组件和工具函数。
  2. 命中预览和确认禁用；每批 1000，失败保留未提交队列并可断点重试，不提前报全部成功。
- 完成条件：
  - 通过用例 V08-AC39（前端流程）、V08-AC40（前端校验）
- 风险与注意：2 万条的输入框要防卡顿，沿用上游虚拟化实现。

## V08-T21 腾讯天御验证码与 Turnstile 加载态
- 关联需求：V08-R10
- 类型：后端/前端
- 依赖：V08-T02
- 工作量：M
- 上游参考：e592c5f9e、8e102b3a0、a16070ccf、287a9f386；上游 `backend/internal/repository/tencent_captcha_service.go`、`backend/internal/service/auth_service.go`、`backend/internal/service/setting_features.go`、`frontend/src/components/TurnstileWidget.vue`、`frontend/src/components/TencentCaptchaGate.vue`、`frontend/src/utils/tencentCaptcha.ts`
- 改动文件：
  - `backend/go.mod`：`github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/captcha v1.3.52`
  - 新增 `backend/internal/repository/tencent_captcha_service.go` 及测试
  - `backend/internal/service/auth_service.go`、`backend/internal/service/setting_*`、`backend/internal/handler/dto/settings.go`、`backend/internal/handler/admin/setting_handler*.go`
  - 前端腾讯验证码组件、`frontend/src/components/TurnstileWidget.vue` 与 spec、`frontend/src/api/auth.ts`、登录注册页
- 实施步骤：
  1. 依赖和校验服务。
  2. 设置项（SecretKey 只写）。
  3. 前端组件；Turnstile 初始化显示 loading，成功/失败 finally 结束，失败事件让表单提示且不可提交，无 siteKey 不加载。
  4. 腾讯票据按创建时间缓存 4 分钟，过期销毁并立即重新验证，消费后清 pending；同页切换国内/国际区域时拒绝第二份 SDK，并提示刷新。
- 完成条件：
  - 通过用例 V08-AC41、V08-AC44、V08-AC81（Turnstile 部分）、V08-AC82
- 风险与注意：区域端点按 8e102b3a0。

## V08-T22 阿里云验证码 2.0、三家互斥与 CSP
- 关联需求：V08-R10
- 类型：后端/前端
- 依赖：V08-T21
- 工作量：M
- 上游参考：26e0a8932、8e102b3a0、287a9f386
- 改动文件：
  - `backend/go.mod`：`github.com/alibabacloud-go/captcha-20230305 v1.1.3`
  - 新增 `backend/internal/repository/aliyun_captcha_verifier.go`、`backend/internal/service/aliyun_captcha_service.go` 及测试
  - `backend/internal/server/middleware/security_headers.go`：按 provider 追加来源，不删 `main` 已有来源
  - `captcha_provider` 设置，升级时由 Turnstile 推导
  - 新增 `frontend/src/components/AliyunCaptchaWidget.vue`，设置页三选一卡片
- 实施步骤：
  1. 阿里云校验。
  2. 互斥设置和迁移推导逻辑（不建表）。
  3. CSP 追加和测试，包括腾讯国内站动态 jQuery CDN 与国际站风控连接域名。
- 完成条件：
  - 通过用例 V08-AC42、V08-AC43、V08-AC82（CSP 部分）
- 风险与注意：新依赖过 `govulncheck`。

## V08-T23 OAuth 启动验证门与钉钉/OIDC 对齐
- 关联需求：V08-R10、V08-R15
- 类型：后端/前端
- 依赖：V08-T22
- 工作量：S
- 上游参考：e592c5f9e、26e0a8932；上游 `backend/internal/handler/auth_oauth_captcha_start.go`、`backend/internal/handler/auth_dingtalk_oauth.go`、`backend/internal/handler/auth_oidc_oauth.go`
- 改动文件：
  - 新增 `backend/internal/handler/auth_oauth_captcha_start.go` 及测试
  - `backend/internal/handler/auth_{dingtalk,oidc,linuxdo,wechat,email}_oauth.go`：启动入口加 `requireActionCaptchaForOAuthLoginStart`，跳转改 `respondOAuthStart`；OIDC 加两处 `//nolint`
  - `backend/internal/server/routes/auth.go`
  - `frontend/src/api/auth.ts`、`frontend/src/components/auth/{DingTalkOAuthSection,OidcOAuthSection,LinuxDoOAuthSection,WechatOAuthSection}.vue`、`frontend/src/components/auth/EmailOAuthButtons.vue` 及对应 spec：OAuth 启动请求携带 `Accept: application/json` 与验证码票据，兼容 `{auth_url}` JSON 响应跳转
- 实施步骤：
  1. 按 diff 逐行合入，跳过 OAuth 优惠码透传（`captureOAuthPromoCode` 等），保留 CCAI 原 `LoginOrRegisterOAuthWithTokenPair` 调用。
  2. 更新 `frontend/src/api/auth.ts` 与五个 OAuth 登录按钮组件，兼容 `{auth_url}` JSON 响应并补 spec。
- 完成条件：
  - 通过用例 V08-AC64
  - `auth_dingtalk_oauth_test.go`、`auth_oidc_oauth_test.go` 通过
- 风险与注意：合并后再 diff 一次，差异只剩优惠码透传。

## V08-T24 Passkey 后端、安全契约与迁移 303
- 关联需求：V08-R03、V08-R11
- 类型：后端/迁移
- 依赖：V08-T04、V08-T22
- 工作量：M
- 上游参考：2e432173f、38ef8dc06、4158e73b3、97f44b21b；上游 `backend/migrations/191_passkey_credentials.sql`、`backend/internal/service/passkey.go`、`backend/internal/handler/passkey_handler.go`、`backend/internal/repository/passkey_repo.go`、`backend/internal/repository/passkey_session_store.go`
- 改动文件：
  - 新增 `backend/migrations/303_passkey_credentials.sql`
  - 新增上述 service、handler、repository 文件及测试
  - `backend/go.mod`：`github.com/go-webauthn/webauthn v0.17.4`
  - `backend/internal/config/config.go`：webauthn 配置和校验
  - `backend/internal/server/routes/{auth,user}.go`、`backend/internal/server/middleware/backend_mode_guard.go`
  - `backend/internal/server/middleware/audit_log.go`：Passkey 登录和注册的 override、omit 条目；finish 设置真实 actor/email 与 auth_method=passkey
  - 公开设置响应增加 passkey_enabled；finish 64KiB MaxBytesReader；凭据列表 Backup 使用 BackupState
- 实施步骤：
  1. 迁移和存储。
  2. 登录、注册、撤销（按 38ef8dc06 在副作用前验账号密码；空/畸形/错误分别拒绝，不依赖 TOTP），登录过人机验证。
  3. 4158e73b3 同卡落地：finish body 64KiB/400 契约，真实审计 actor 与 auth_method/canonical action，BackupState 字段和公开 passkey_enabled。
  4. 97f44b21b 同卡落地：WebAuthn 配置缺失时旧 passkey_enabled=true 失效，设置读取与更新均可恢复；覆盖 repository rows Close 错误检查。
- 完成条件：
  - 通过用例 V08-AC46、V08-AC92，V08-AC45 后端部分
- 风险与注意：未配置 RPID 时开关不可开。

## V08-T25 Passkey 前端
- 关联需求：V08-R11
- 类型：前端
- 依赖：V08-T24
- 工作量：M
- 上游参考：2e432173f、38ef8dc06、acad7f1a0；上游 `frontend/src/api/passkey.ts`、`frontend/src/components/user/profile/ProfilePasskeyCard.vue` 及个人设置、登录页改动
- 改动文件：
  - 新增 `frontend/src/api/passkey.ts` 及 spec
  - 个人设置页 Passkey 管理、登录页「使用 Passkey 登录」、设置页开关
  - i18n 单文件
- 实施步骤：
  1. 拷贝 API 和组件；功能禁用时直接清空列表且不请求，加载错误按字符串 reason 判断 PASSKEY_DISABLED 并静默，不看数字 code。
  2. 浏览器不支持 WebAuthn 时隐藏入口；按 38ef8dc06 为注册/撤销接密码 body、空值禁用、取消/成功清空和删除失败保持弹窗，补当前密码/删除标题中英文。
- 完成条件：
  - 通过用例 V08-AC45、V08-AC81（Passkey 禁用态部分）
- 风险与注意：在 HTTPS 域名上手工验证，localhost 之外的 http 环境不可用。

## V08-T26 提示词审计存储、引擎、配置恢复与迁移 304/305
- 关联需求：V08-R13
- 类型：后端/迁移
- 依赖：V08-T04
- 工作量：M
- 上游参考：d11bdb13f、0f7f8a317、df9d9e2e4032128c994ac6aa09c28a8cb9eef623、d74e669a23cb6819f3aeacf73e7b471bfe405948、fc495e087d8d68a4b76f5ea9df22c1b1a159b602、ac685ccaf、bfbe113f5、1b04e03cc、56b5f0df6、7ed4e7e5e37c579f11d1b714d2945809dea1ea5b、62846bb074e686b51bf6700c8434bccc2e16a31b；上游 `backend/internal/securityaudit/`、`backend/migrations/181_prompt_audit.sql`、`backend/migrations/182_prompt_audit_full_prompt.sql`
- 改动文件：
  - 新增 `backend/migrations/304_prompt_audit.sql`、`305_prompt_audit_full_prompt.sql`
  - 新增 `backend/internal/securityaudit/` 整包，wire 注入
- 实施步骤：
  1. 拷贝迁移，`REFERENCES` 的表名在 CCAI 核对存在（users、api_keys、groups）。
  2. 拷贝包和测试，节点 Key 加密存储；未配置固定 TOTP encryption key 时禁止新增 Token，单个密文不可解时保留配置并只停用该节点，invalid 状态与 warning 按变化去抖。
  3. contentTexts 接受 Responses output_text 但忽略图片等其他类型；ConfigStore.Public/GetConfig 返回 error，无成功快照时 503 且不伪造默认配置，空配置成功加载和重载失败保留旧快照分开处理。
  4. 按终态提交实现全角色+system instructions 完整快照、默认关闭的 `blocking_latest_turn_only`、无快照/新 blocking 版本失败 fail-closed；预览 96/32/24 rune 边界，节点 URL/DNS/localhost 和探测 Token 复用限制，Qwen 辅助字段忽略。
  5. 7ed4e7e5e37c579f11d1b714d2945809dea1ea5b：最新用户最后一个文本块独立优先送审，分隔符不进入 Guard/hash/length/preview，历史分段不跨界；62846bb074e686b51bf6700c8434bccc2e16a31b：无 blocking 意图保持 ModeOff，成功保存关闭配置清除旧降级。
- 完成条件：
  - 通过用例 V08-AC59、V08-AC60（`blocking_latest_turn_only=true` 引擎层单测）、V08-AC80、V08-AC83、V08-AC105
- 风险与注意：总开关默认关闭；不采纳 `18e698bed` 放开私网/回环的中间态。

## V08-T27 提示词审计网关挂点与 WS 同轮 allow 去重
- 关联需求：V08-R13
- 类型：后端
- 依赖：V08-T26
- 工作量：M
- 上游参考：d11bdb13f、0f7f8a317、c418fd522f429e80c5606d90393d7da601ca30d5、2d9920ba7dfe516ceec4c2c6d51c2e055619160e
- 改动文件：
  - OpenAI 兼容入口 handler（`backend/internal/handler/openai_gateway_handler.go`、`backend/internal/handler/openai_chat_completions.go`、Responses WS handler 与 `security_audit_helper`）挂审计钩子及测试
- 实施步骤：
  1. 关闭时只有一次 atomic 读。
  2. WS `BeforeRequest` 写入递增 turn 序号，`runSecurityAudit` 仅对 `first_turn/subsequent_turn` 以 `{stage,turn,sha256(body)}` 缓存最近成功 `DecisionAllow`；stage/turn/body 变化重审，Flag/Block/Unavailable/错误不缓存；HTTP completion 不跨 WS 复用。
  3. 实际 Check 记录 `security_audit.gateway_check_start/done`，同轮 allow 命中仅记录 `done(cached=true)`；`block` 意图 fail-closed，窄阻断（显式开启 `blocking_latest_turn_only=true`）只取最新用户+上一轮输出。
  4. 压测对比 V07。
- 完成条件：
  - 通过用例 V08-AC58、V08-AC59、V08-AC99
- 风险与注意：进热路径，以 `main` v0.3.23 网关文件为准；不能用整 WS 生命周期去重或缓存拒绝。

## V08-T28 提示词审计管理页、路由与目录同步
- 关联需求：V08-R13
- 类型：前端/后端
- 依赖：V08-T26、V08-T09、V08-T13
- 工作量：M
- 上游参考：d11bdb13f、ac685ccaf、bfbe113f5、18e698bed6bf98e9affda25b3a82314e31e489ed（仅前端 tab/响应式/开关交互）
- 改动文件：
  - `backend/internal/server/routes/admin.go`：`/admin/prompt-audit/*`，删除类挂 step-up
  - `backend/internal/server/middleware/audit_log.go`：加回上游 prompt-audit 的 omit 条目
  - `backend/internal/pkg/adminaccess/catalog.go`：登记 `/admin/prompt-audit/*` 或放进 `fullAccessOnlyRoutes` 并通过 `admin_access_catalog_coverage_test.go`
  - 前端提示词审计页、EndpointPool、侧边栏「安全审计」分组（不设 `hideInSimpleMode`）
- 实施步骤：
  1. 路由、审计 omit 和权限目录同步，跑通覆盖测试。
  2. 页面，完整提示词仅管理员可见；EndpointPool 对 `token_status=invalid` 显示红色失效和重新输入提示，恢复后可保存；提供 `blocking_latest_turn_only` 开关（仅 block 模式可选）。
- 完成条件：
  - 通过用例 V08-AC56（覆盖测试含新路由）、V08-AC60（页面可查事件）、V08-AC80
- 风险与注意：页面不放进 Ops。

## V08-T29 内容审核：多引擎、关键词匹配器与迁移 306/307
- 关联需求：V08-R14
- 类型：后端/迁移
- 依赖：无
- 工作量：M
- 上游参考：815bc6c9b5f99bc9e79e0aaefdbc2a645c720c01、783a0a983（只取 engine_meta 部分）；上游 `backend/internal/service/content_moderation_engines.go`、`backend/internal/service/content_moderation_keyword_matcher.go`、`backend/migrations/156_*`、`backend/migrations/238b_*`
- 改动文件：
  - 新增 `backend/migrations/306_content_moderation_matched_keyword.sql`、`307_content_moderation_engine_meta.sql`
  - `backend/internal/service/content_moderation*.go`、日志存储与读取 DTO：补 engines、keyword_matcher 及 `matched_keyword` 持久化/暴露
- 实施步骤：
  1. 迁移 306/307。
  2. 合入多引擎、关键词匹配器与 `matched_keyword` 持久化/DTO（815bc6c9b），**完整保留本地 `ContentModerationActionCyberPolicy`（`content_moderation.go:42`）和 `ContentModerationModelFilter`（按模型 include/exclude）**。
  3. 旧 settings JSON 解析回归。
- 完成条件：
  - 通过用例 V08-AC61、V08-AC62（关键词命中部分）、V08-AC110
- 风险与注意：跳过 `typesafe` 平台，严禁删除或破坏既有 `cyber_policy` 动作与模型过滤。

## V08-T30 内容审核：经代理、提醒标签、白名单、管理员豁免、分组同步与页面
- 关联需求：V08-R14
- 类型：后端/前端
- 依赖：V08-T29
- 工作量：M
- 上游参考：948b63c9cae20508b7846acea2803dc40acb66c9、7b4de8b6a、1bfe0d372、c40a74d983、27de27ac6496e647c59866d9ba57de61ac356771；上游 `backend/internal/service/content_moderation_proxy*.go`、`backend/internal/service/content_moderation_reminder*.go`、`backend/internal/service/risk_control_allowlist*`
- 改动文件：
  - `backend/internal/service/content_moderation*.go`
  - `frontend/src/views/admin/RiskControlView.vue`
- 实施步骤：
  1. 合入后端；关键词抽取保留 reminder 并先于语义/hash 执行，语义抽取维持过滤，最近用户轮和其他开关边界不变；自动封禁对管理员只记审计/计数和跳过日志，不禁用或失效缓存，普通用户对照不变。
  2. 风控页面新增配置区；草稿引擎 Key 状态不串 active 引擎，默认阈值独立复制且重置不覆盖加载值。
  3. 分组删除事务清理审核 group_ids；配置保存前锁存活分组，统一 groups→settings 锁序；非法旧 JSON 保留，缺失分组返回稳定错误。
  4. 审核配置和测试接入 proxy_id 的保留/清除/指定语义；代理选择器异步加载。审核经共享 HTTP client 池走代理，解析失败不直连；单项解析缓存 60 秒且保存即失效，日志不含完整代理 URL 或凭据。
- 完成条件：
  - 通过用例 V08-AC62（白名单）、V08-AC63、V08-AC85、V08-AC95、V08-AC96、V08-AC112
- 风险与注意：settings 新字段都给默认值；保留 `cyber_policy` 与模型过滤。

## V08-T31 内容审核运行时快照缓存与 WS 阻断异步日志测试
- 关联需求：V08-R14
- 类型：后端/测试
- 依赖：V08-T29、V08-T30
- 工作量：M
- 上游参考：8b37ba8828d77ada5d05e90cac665d9ac5532d60、6010c3cca989c8a6b6d68ee0e11c9d56e6976cda
- 改动文件：
  - 新增 `backend/internal/service/content_moderation_runtime_cache.go` 及 `-race` / parity 测试
  - 更新 `TestOpenAIResponsesWebSocket_ContentModerationBlocksFirstFrame`
- 实施步骤：
  1. 实现 atomic 快照、1 秒 TTL、5 秒刷新 timeout、失败退避与 matcher 复用；UpdateConfig 即时替换并压住旧首载/在途刷新；逐项和随机验证与旧关键词匹配语义一致（含 Unicode 与顺序）。
  2. WS 首帧审核阻断测试先断言 policy violation close，再以 1 秒/10ms `require.Eventually` 等待恰好一条异步日志落库并校验内容，不用固定 sleep、不改生产阻断响应。
- 完成条件：
  - 通过用例 V08-AC100、V08-AC109，并运行内容审核 `-race`；Windows TTL 用例重复 Check 到过期而非固定 sleep
- 风险与注意：刷新失败不丢旧配置；不与 T29 重复修改 `matched_keyword` 持久化逻辑。

## V08-T32 管理员保护、JWT 错误和跨标签刷新
- 关联需求：V08-R17
- 类型：后端/前端
- 依赖：V08-T06
- 工作量：M
- 上游参考：88d9c43b3、781a02aea、38081ef72
- 改动文件：admin user service/handler、jwt_auth、前端 `tokenRefresh.ts`/client 及测试
- 实施步骤：稳定管理员保护 400 契约；区分 NotFound 和临时错误；Web Lock 串行多标签刷新并等待对等结果。
- 完成条件：通过用例 V08-AC67 和 V01 原子刷新回归。
- 风险与注意：浏览器回退不能绕过服务端一次性消费。

## V08-T33 注册、邮箱绑定、OAuth 边界与默认配额快照事务隔离
- 关联需求：V08-R18
- 类型：后端/前端/i18n
- 依赖：V08-T18、V08-T23
- 工作量：M
- 上游参考：ecedc7c8d、260fda19b、aea2950b1、017cc62e4、82576e0a3、185f9c992000b69dc6441871a8a7c86e1be054a6
- 改动文件：邮箱绑定/后缀策略、Linux DO 回调、OAuth 补全页和路由守卫、注册表单、auth service、**新建 `backend/ent/tx_context.go`**（提供 `WithoutTx`）及注册配额测试
- 实施步骤：绑定复用后缀限制；实现 Linux DO 两种流程；补守卫和 Base URL 规范化；确认密码和 err 传播。新建 `backend/ent/tx_context.go` 实现 `WithoutTx`，仅让 `snapshotPlatformQuotaDefaults` 离开外层注册事务，覆盖邮箱、邀请码、邮箱 OAuth/钉钉注册失败隔离与主事务原子性。
- 完成条件：通过用例 V08-AC68、V08-AC98；快照失败不回滚建号、邀请码和 OAuth session；主注册失败仍全部回滚。
- 风险与注意：待验证邮箱不得随回调泄露；V06 迁移 `260_drop_platform_check_constraints.sql` 已删除 `user_platform_quotas_platform_check`，不新增迁移。

## V08-T34 API Key 数值校验、ACL 提示与分组不可用统计
- 关联需求：V08-R19
- 类型：后端/前端
- 依赖：V08-T02、V08-T11
- 工作量：M
- 上游参考：f5c108c83、56c62c59c、00eb3abbe、bd1e98ec2
- 改动文件：API Key 输入校验/界面、ACL 错误、Google/标准鉴权和 Ops 标记
- 实施步骤：统一有限非负校验；拒绝显示自身 IP；两入口共享业务限制口径。
- 完成条件：通过用例 V08-AC69。
- 风险与注意：0 的既有合法语义不因负数校验改变。

## V08-T35 审核尾部 system 边界与提示词审计即时唤醒
- 关联需求：V08-R20
- 类型：后端
- 依赖：V08-T26、V08-T27、V08-T29
- 工作量：S
- 上游参考：66843cc95、390ba9905
- 改动文件：`backend/internal/service/content_moderation_input.go`、`backend/internal/securityaudit/{prompt_enqueue,prompt_service,prompt_worker}.go` 及测试
- 实施步骤：跳过尾部 system 选择最新用户轮；入队成功非阻塞唤醒 worker，轮询兜底保留。
- 完成条件：通过用例 V08-AC70。
- 风险与注意：不得把 assistant/tool 结尾规则一并改掉。

## V08-T36 资料/TOTP/通知邮箱交互修复与 HelpTooltip 回归
- 关联需求：V08-R21
- 类型：前端/i18n
- 依赖：V08-T22、V08-T25
- 工作量：M
- 上游参考：3f2f66f32、abbe42ac4、2e2b8f6d5、636faa695、3eb4bae9a、1ca54bcc2、ee9ac3e45、14636d2f0、3645ce5f4、9b6a49b8e、de27905e88aa291acd2a292e2b439bce3de0f118（仅 HelpTooltip）
- 改动文件：资料/TOTP/通知邮箱前端组件、`frontend/src/components/common/HelpTooltip.vue` 及对应 specs、i18n 单文件
- 实施步骤：
  1. 表单 revision 与请求序号防覆盖、组件卸载清理冷却计时器、钉钉来源绑定状态、按身份删已验证通知邮箱、TOTP 数字位数与错误文案统一。
  2. HelpTooltip 按 `relatedTarget` 在 trigger/tooltip 间保持，补 8px 桥接和 selection 样式/真实 DOM 回归；严禁重复移植本地已有 `upstream_request_id` 功能。
- 完成条件：通过用例 V08-AC71（前端部分）、V08-AC101。
- 风险与注意：所有新增文案进中英文单文件；tooltip click/外点/Esc/卸载不回归。

## V08-T37 SMTP TLS/MIME 统一与运维定时报告邮件模板
- 关联需求：V08-R21
- 类型：后端
- 依赖：无
- 工作量：S
- 上游参考：edac19e87、4c80d160d、c31fe2ed9、361983cf4
- 改动文件：邮件服务、邮件模板和 SMTP 测试接口及解析测试
- 实施步骤：统一 SMTP 发信与测试的 TLS/连接构造器，规范 MIME 头/编码/边界，运维定时报告改用专用主题模板并以标准邮件解析测试验证。
- 完成条件：通过用例 V08-AC71（后端 SMTP/MIME/报告模板部分）。
- 风险与注意：不改变现有邮件发送触发时机与凭据加密存储方式。

## V08-T38 Ops 指标聚合、Output TPS、全平台 Token 与迁移 308
- 关联需求：V08-R22
- 类型：后端/迁移
- 依赖：V08-T02
- 工作量：M
- 上游参考：1817a8428a、1035a4daf0、69b4654510、e9f5add97、cd05772e9、9ddf69698、f20e6bf76
- 改动文件：
  - 新增 `backend/migrations/308_ops_metrics_ttft_sample_count.sql`（`ops_metrics_hourly`/`ops_metrics_daily` 各增 `ttft_sample_count BIGINT NOT NULL DEFAULT 0`）
  - `backend/internal/repository/ops_repo_dashboard.go`、`ops_repo_openai_token_stats.go`、`ops_repo_preagg.go`、`backend/internal/service/ops_dashboard_models.go`、内存/时长/告警指标查询及测试
- 实施步骤：
  1. 迁移 308 普通事务建两列并验证可重跑；预聚合 TTFT 改用真实 `COUNT(first_token_ms)` 加权。
  2. 实现 `queryOutputTPS`（独立超时不拖垮总览，排除图片/Live/无效耗时）；移除 `GetOpenAITokenStats` 隐式 `model LIKE 'gpt%'` 覆盖全平台模型。
  3. 请求详情 TTFT 排序/返回改用 `first_token_ms`/`time_to_first_token_ms`；内存三项指标同源（cgroup/host）、明确 0 与 null 分离、告警新增临时不可调度账号数。
- 完成条件：通过用例 V08-AC113、V08-AC86（后端 TTFT 部分）、V08-AC88（内存/零值/告警指标部分）。
- 风险与注意：除 308 两列外不改 Ops 表结构。

## V08-T39 Ops 错误归因、OpenAI Fast 本地策略拒单、SSE 状态采集与上游事件有界 JSON
- 关联需求：V08-R22
- 类型：后端
- 依赖：V08-T02、V08-T38
- 工作量：M
- 上游参考：3abd64658、03ae510c6、c3e747699、c782c2d9c、5c4101ac5、6b0ec50f2、9c56fe0b0bd72c7d3630830deda1412e341fe6b2、5aba53d54、89a551b96、bc3cb2902、e9e3c46cb、4c1f920d5
- 改动文件：
  - OpenAI Fast 6 处尚未接入的本地拒绝路径（`backend/internal/service/openai_gateway_service.go:3507,4246`、`backend/internal/service/openai_gateway_chat_completions.go:306`、`backend/internal/service/openai_gateway_chat_completions_raw.go:123`、`backend/internal/service/openai_gateway_responses_chat_fallback.go:166`、`backend/internal/service/openai_ws_forwarder.go:3314`、`backend/internal/service/openai_ws_v2_passthrough_adapter.go:289,494,518`）补齐 `OpsClientBusinessLimitedReasonLocalPolicyDenied`（常量已存在于 `backend/internal/service/ops_upstream_context.go:48`）
  - Google 本地错误分类、count_tokens 排除、业务限制理由、SSE `MarkOpsStreamError`、opsCaptureWriter nil 安全、上游错误代理快照（仅 `proxy_id`/`proxy_name` 无凭据）与 256/512KiB/16 有界 JSON 及测试
- 实施步骤：
  1. 补齐 Google 分类、count_tokens 排除、6 处 OpenAI Fast 本地策略拒绝标记与 SSE 带内错误/opsCaptureWriter 防护。
  2. 上游错误事件仅存 `proxy_id`/`proxy_name` 无凭据快照与有界 JSON；历史 JSON 用定点 sjson 保留未知字段。
- 完成条件：通过用例 V08-AC87。
- 风险与注意：绝不保存代理 URL/凭据或完整 Key；SSE 带内错误不得改变对客 200 状态码。

## V08-T40 Ops 系统日志与请求日志独立保留期及月分区清理任务
- 关联需求：V08-R22
- 类型：后端
- 依赖：V08-T38、V08-T39
- 工作量：M
- 上游参考：163eb7ffa、5f1943310、0353cdadf、6582260bc860f6f8e03f20baea687e318941d582
- 改动文件：
  - `backend/internal/service/ops_system_log_sink.go`、`backend/internal/service/ops_cleanup_service.go`、`backend/internal/service/ops_log_runtime.go`、`backend/internal/service/ops_service.go`、`backend/internal/service/ops_settings.go`、`backend/internal/service/ops_settings_models.go`、`backend/internal/config/config.go` 及对应单测/集成测试
- 实施步骤：
  1. 系统日志 access 默认不入库（warning/error/audit 保持），独立 `SystemLogRetentionDays`（1–3650，默认 30 天）与 runtime 重载同步；`RecordErrorBatch` 失败直接返回不单条重放，清理成功记 info 日志。
  2. 落地请求日志独立 `OpsRuntimeLogConfig.RequestRetentionDays *int`（0–3650，0 永久，nil 保持原值）、`usage_billing_dedup` 截止下限、按月分区先删过期分区再按 `(tableoid,ctid)` 清理边界旧行与 rollup invalidation，聚合关闭时仍注册清理任务。
- 完成条件：通过用例 V08-AC88（日志保留/批量失败部分）、V08-AC97（后端保留与分区清理部分）。
- 风险与注意：旧部署聚合关闭时 `request_retention_days` 缺省为 0 防止升级误删数据；读取配置失败跳过本轮清理。

## V08-T41 Ops 实时账号 selective 统计与现有 LeaderLock 周期任务接入
- 关联需求：V08-R22
- 类型：后端/测试
- 依赖：V08-T38、V08-T40
- 工作量：M
- 上游参考：3f2ef6046844554aca25a85314b2052cbdf43486、362f9e77bf189a17ff12970b6dee6332a4f9fefb
- 改动文件：
  - `backend/internal/repository/account_repo.go`、`backend/internal/service/ops_concurrency.go`、`backend/internal/service/ops_account_availability.go`、`backend/internal/handler/admin/ops_realtime_handler.go`
  - 复用基线已有 `backend/internal/service/leader_lock.go`（`LeaderLockCache`）、`backend/internal/repository/leader_lock_cache.go`（`NewLeaderLockCache`，已 wired）和 `backend/internal/service/ops_advisory_lock.go:16`，新增共用 `tryAcquireSingletonLeaderLock` 接入 `DashboardAggregationService`、`PaymentOrderExpiryService`、`SubscriptionExpiryService`
- 实施步骤：
  1. 新增仅 11 个统计字段的 `ListOpsAccountsForStats`，DB 按 platform/group 过滤并稳定 id 排序，并发/可用性共用；fallback 分页也传 group，请求取消直接结束不写二次 5xx。
  2. 基于已有 `LeaderLockCache`（Redis `SET NX` + Lua compare-delete）与 PostgreSQL advisory lock 降级，接入三项尚未加锁的周期任务（TTL 5/3/5 分钟，release 独立 2 秒 timeout，无后端保持原单实例行为）。
  3. 补两实例/Redis 故障/锁过期接管集成测试，保留 running CAS、后台 timeout、watermark、支付对账与邮件幂等。
- 完成条件：通过用例 V08-AC102、V08-AC103。
- 风险与注意：复用现有 `LeaderLockCache` 接口与实现，不重复新建锁组件，无迁移。

## V08-T42 Ops 看板图表、错误与请求详情弹窗、告警与窄屏卡片响应式
- 关联需求：V08-R22
- 类型：前端/i18n
- 依赖：V08-T38、V08-T39、V08-T40
- 工作量：M
- 上游参考：cfecc8d11、e4f869e0c、e8ff2017c、943f09d35、a8bfdc6f3、442323928、0df490961、09cec311e、2bfc49477、18182f112、3a1a37b7b、0d5e3ca9b、9707dedca、b07b1fb5d、81bd85ec5、b47204251、ba280b3d5、266ac9c11、82ccc187c、61a80114e、fe8952733、6582260bc860f6f8e03f20baea687e318941d582（前端保留 UI）
- 改动文件：Ops Dashboard/ErrorDetailModal/RequestDetails/Alert/Settings/SystemLog/OpenAITokenStats/LogRetentionSelect 组件、`frontend/src/api/admin/ops.ts` 及中英文单文件 `frontend/src/i18n/locales/{zh,en}.ts`
- 实施步骤：
  1. 恢复列表状态；补诊断分区、SLA 图例/口径、Output TPS 卡片、全平台 Token 文案、时间/响应优先、筛选透传、独立列与账号名批量映射；本地时区、空 SLA 中性、亚字节 Bytes、固定趋势图高度、768px 以下五表格卡片化。
  2. 告警整数分钟校验、设置加载门、分页竞态取消、清理错误原因展示与 LogRetentionSelect 预设/自定义/永久选择器（加载失败禁止保存）。
- 完成条件：通过用例 V08-AC72、V08-AC86、V08-AC97（前端保留选择部分）。
- 风险与注意：所有文案并入中英文单文件，375px/768px 视口无横向溢出。

## V08-T43 BaseDialog 复位、首屏品牌注入、法律页骨架与侧栏导航细节
- 关联需求：V08-R22
- 类型：后端/前端/i18n
- 依赖：V08-T42
- 工作量：S
- 上游参考：2526a0422、500f24169、0d7b6ae64
- 改动文件：
  - `backend/internal/service/websearch_config.go`、`backend/internal/web/embed_on.go` 及测试
  - 新增 `frontend/src/utils/branding.ts` 及 spec；改 `frontend/src/components/common/BaseDialog.vue`、`frontend/src/App.vue`、`frontend/src/main.ts`、`frontend/src/views/public/LegalDocumentView.vue`、`frontend/src/components/layout/AppSidebar.vue`、`frontend/vite.config.ts` 及对应 spec
- 实施步骤：
  1. `websearch` 遇到 `ErrSettingNotFound` 缓存空禁用配置（其他错误不伪装首次启动）；`BaseDialog` 由 `show=false→true` 重置 `.modal-body` 滚动条回顶。
  2. 首屏服务端（`embed_on.go`）与 Vite 开发构建共用安全 URL 校验（仅单斜杠相对路径、`data:image`、`http(s)`）与 HTML 属性转义注入站点名/favicon；法律页公开设置到达前展示骨架防闪烁；`AppSidebar` 安全审计项移除 `hideInSimpleMode`。
- 完成条件：通过用例 V08-AC88（websearch 空配置、弹窗回顶、首屏品牌与侧栏部分）。
- 风险与注意：严禁 `javascript:` 等非安全 URL 注入。

## V08-T44 Server-Timing 跨栈观测子系统
- 关联需求：V08-R23
- 类型：后端/前端/配置
- 依赖：V08-T04
- 工作量：M
- 上游参考：54d228dda、966afd1b4、324a49167
- 改动文件：新增 `backend/internal/pkg/servertiming/`、`backend/internal/server/middleware/server_timing.go`、`backend/internal/repository/server_timing_{sql,redis}.go`；改 config、CORS、router、上游 HTTP client（Antigravity 用 `servertiming.Do`）、Ops WS、前端 API marker 与 `deploy/config.example.yaml`
- 实施步骤：
  1. 实现默认关闭的 `server.enable_server_timing`、`Server-Timing` collector（并发安全、区间并集、2048/48/4096 上限）、CORS expose 与 response writer finalize。
  2. 按 966afd1b4 保持 Antigravity Transport 类型与旧 SQL driver `Begin/Exec/Query` fallback 契约。
  3. 按 324a49167 实现普通用户精确 allowlist（排除公开/登录/webhook/网关），角色校验放在输出端，UI marker 不作为授权依据。
- 完成条件：通过用例 V08-AC76。
- 风险与注意：默认关闭时零包装开销；header 绝不含 SQL、Redis 命令、URL、凭据或个人数据。

## V08-T45 设置部分 PUT 与敏感/指针字段保留
- 关联需求：V08-R23
- 类型：后端
- 依赖：V08-T04
- 工作量：S
- 上游参考：0b5903d45
- 改动文件：
  - `backend/internal/handler/admin/setting_handler.go`、`backend/internal/service/setting_service.go` 及 `setting_handler_partial_payload_test.go`
- 实施步骤：
  1. `PUT /api/v1/admin/settings` 同一 body 先解原始字段 map 再解 `UpdateSettingsRequest`，通过反射 value-typed 顶层字段 JSON tag 收集未传键到 `OmittedSettingKeys`，在 `SetMultiple` 前剔除；显式空串/false/0 不属于 omission。
  2. 指针字段不走通用过滤，`forwarded_client_ip_headers`、`api_key_acl_trust_forwarded_ip` 继续专门 merge/fail-closed 规范化，`smtp_from_email` 特映射 `SettingKeySMTPFrom`。
  3. 部分写完成后从存储重读刷新缓存（失败仅 warning，禁止用带零值的请求 struct 覆盖缓存）；保留 nil/empty omitted set 整文档兼容语义及 step-up/敏感字段守卫。
- 完成条件：通过用例 V08-AC93。
- 风险与注意：严禁绕过 step-up 或覆盖未传的敏感密钥字段。

## V08-T46 简易模式启动自检与 4 份 Docker Compose 配置对齐
- 关联需求：V08-R23
- 类型：后端/配置
- 依赖：无
- 工作量：S
- 上游参考：68aa26477
- 改动文件：
  - `backend/internal/config/config.go`、`backend/internal/repository/ent.go`（及启动编排测试）
  - 4 份 compose（`deploy/docker-compose.yml`、`deploy/docker-compose.local.yml`、`deploy/docker-compose.standalone.yml`、`deploy/docker-compose.dev.yml`）与 `deploy/.env.example`、`deploy/config.example.yaml`
- 实施步骤：
  1. 实现 `SimpleModeConfig.AutoCreateDefaultGroups`（默认 `true`），`SIMPLE_MODE_AUTO_CREATE_DEFAULT_GROUPS` 仅显式非空 `true`/`false` 覆盖 YAML，空值不覆盖，且 `Load` 与 `LoadForBootstrap` 共用解析逻辑。
  2. 启动编排中 `false` 仅跳过 `ensureSimpleModeDefaultGroups`，不删已有分组、不改运行时绑定，管理员初始化独立继续；分组 seeding 失败整体中止且不得继续管理员初始化；`standard` 模式不进入该流程。
  3. 对齐 4 份 compose、`.env.example`、`config.example.yaml` 与部署说明，确保 shell 空变量不会将 YAML `false` 覆盖回 `true`。
- 完成条件：通过用例 V08-AC94。
- 风险与注意：严禁在 compose 中使用 `${VAR:-true}` 导致空 env 覆盖 YAML `false`。

## V08-T47 Passkey 部署提示、审计保留回退、提示词批量删除与风控状态小修
- 关联需求：V08-R23
- 类型：后端/前端/i18n
- 依赖：V08-T05、V08-T25、V08-T28、V08-T30
- 工作量：S
- 上游参考：711056f5b、2d97207d4、e69e46ba0、b0c772339、58e6e6b32、f6aa9dc3c
- 改动文件：SettingsView、审计保留天数输入、prompt-audit 配置重载日志与按筛选批量删除 API/页面、风控 worker 状态中英文案
- 实施步骤：
  1. Passkey 未配置时显示部署提示；审计保留天数清空回退 180 而非 400；清理设置页暗色覆盖；风控 worker 状态改为异步已处理。
  2. prompt-audit 按当前筛选条件批量删除（带确认、延续 step-up 与审计）；`ConfigManager.Reload` 仅在首次成功、版本变化、全局风控开关变化或失败恢复时记一次 `config_loaded`（f6aa9dc3c）。
- 完成条件：通过用例 V08-AC73、V08-AC75。
- 风险与注意：批量删除延续 step-up 和审计要求。

## V08-T48 API Key 鉴权失效 outbox、触发器、worker、负缓存与迁移 309
- 关联需求：V08-R24
- 类型：后端/迁移
- 依赖：V08-T02、V08-T04
- 工作量：M
- 上游参考：b92bbf029；上游 `backend/migrations/184_auth_cache_invalidation_outbox.sql`、`auth_cache_invalidation_outbox*.go`、`api_key_auth_cache_impl.go`
- 改动文件：
  - 新增 `backend/migrations/309_auth_cache_invalidation_outbox.sql`（仅存 SHA-256 `cache_key` 与四表触发器）
  - 新增 outbox repo/worker 及测试；改 API Key service/cache/repository（`deleteWithTombstone` 软删，不建 `deleted_api_key_audits`）、user allowed-group 差量同步
- 实施步骤：
  1. 建 outbox 表、4 个索引与 api_keys/users/groups/user_allowed_groups 触发器，事务内仅写 SHA-256 hex。
  2. 实现 100 批/30 秒租约/16 并发 worker、指数退避重试、30 秒二阶段安全 pass 与 worker ownership ack；订阅断线 1–30s 退避重连且 Stop 可等待；正/负 L1 独立可失效。
  3. 不存在的 Key 仅写独立有界进程内负缓存（上限 min(l1_size,16384)），不写 Redis；新增默认 64 非阻塞 DB lookup semaphore（满载 503 `API_KEY_AUTH_OVERLOADED`）；allowed-group 改为差量删插并覆盖触发器 OLD/NEW 两侧。
- 完成条件：通过用例 V08-AC77、V08-AC78（负缓存与 DB lookup 并发部分）；多实例集成测试验证 Pub/Sub 丢失、Redis 故障和进程退出后的最终收敛。
- 风险与注意：严格采纳 `b92bbf029` 安全终态，不建 `deleted_api_key_audits` 或 `ops_ingress_reject*`；回滚前先停 worker。

## V08-T49 单用户/API Key 事务内 tombstone 软删与外层事务复用
- 关联需求：V08-R23
- 类型：后端
- 依赖：V08-T04、V08-T48
- 工作量：S
- 上游参考：bba86f97d、705fe7d880（结合 b92bbf029 `deleteWithTombstone`）
- 改动文件：
  - `backend/internal/repository/user_repo.go`、`backend/internal/repository/api_key_repo.go`、`backend/internal/service/admin_service.go` 及事务原子性/缓存失效集成测试
- 实施步骤：
  1. `userRepo.Delete` 先取 `dbent.TxFromContext`，存在外层事务时复用当前 executor 且不提前 commit；无外层事务才自建并提交事务，失败回滚用户与审计。
  2. 基于 `V08-T48` 落地的 `deleteWithTombstone` 与迁移 309 触发器，`apiKeyRepo.Delete`/`deleteWithTombstone` 同样复用外层 Ent 事务写入 SHA-256 鉴权失效 outbox（不建/不写 `deleted_api_key_audits`）；`DeleteUser` 按 1000/页、id 升序枚举全部 Key，在同一事务逐 Key 软删后再删用户，commit 后逐 Key 与按 user ID 失效鉴权缓存，任一步失败整体回滚。
- 完成条件：通过用例 V08-AC89。
- 风险与注意：不留存已删明文 Key；必须在 `V08-T48`（迁移 309 与 `deleteWithTombstone`）之后实施以避免与 `api_key_repo.go` 写入冲突。

## V08-T50 无效鉴权 16 分片限流、HTTP/Body 上限、UTF-8 清洗与 Ops 健康视图
- 关联需求：V08-R24
- 类型：后端/前端/配置
- 依赖：V08-T02、V08-T13、V08-T48
- 工作量：M
- 上游参考：b92bbf029（`invalid_auth_abuse_limiter.go`、标准/Google 鉴权、request_metadata、HTTP/gateway 配置、Ops 健康摘要）
- 改动文件：新增 `invalid_auth_abuse_limiter.go` 与 `request_metadata`；改标准/Google 鉴权中间件、HTTP server、RequestLogger/ClientRequestID/session binding/Ops 持久化、gateway routes、`deploy/config.example.yaml`、Ops 健康 handler、`adminaccess/catalog.go`（`GET /ops/auth-cache-invalidation/health` 归 `ops.read`）及现有 Ops 健康视图组件
- 实施步骤：
  1. 按统一安全 IP（IPv6 /64）实现 16 分片、16384 容量、有界 overflow 的无效鉴权限流，标准/Google 均返回 429 `INVALID_AUTH_RATE_LIMITED` + `Retry-After`；有效请求、停用 Key 与基础设施故障不计数；单 Key 128 字节、Authorization 上限校验。
  2. 增加 `server.max_header_bytes=65536`、`gateway.text_max_body_size=32MiB` 及配置校验，保留本地 `read_header_timeout=30`；统一请求 ID（64B）/UA（512B）UTF-8 清洗。
  3. 暴露 `GET /api/v1/admin/ops/auth-cache-invalidation/health` 并通过 `admin_access_catalog_coverage_test.go`，接入现有 Ops 健康视图；不引入上游 ingress-rejections 页面或表。
- 完成条件：通过用例 V08-AC78（16 分片限流部分）、V08-AC79；`admin_access_catalog_coverage_test.go` 通过。
- 风险与注意：所有限流/上限在真实查库前生效；多媒体入口 body 上限不变。

## V08-T51 Ops 系统日志筛选、有效 Key 前缀/早退归因与迁移 310/311
- 关联需求：V08-R25
- 类型：后端/前端/迁移/i18n
- 依赖：V08-T02、V08-T40、V08-T48
- 工作量：M
- 上游参考：2c2e50ba5、bad87ff53、ddf063352（仅有效 Key 8 位前缀与早退归因部分）、0f2ec134b；上游迁移 147/154/155/175/175a
- 改动文件：
  - 新增 `backend/migrations/310_ops_log_filters_and_key_attribution.sql`（`ops_system_logs.{host,api_key_id}` + `ops_error_logs.api_key_prefix`）、`311_ops_system_log_filter_indexes_notx.sql`（并发索引 + INVALID 自愈）
  - `backend/internal/service/ops_system_log_sink.go`、`backend/internal/repository/ops_repo.go`、`backend/internal/handler/admin/ops_system_log_handler.go`、`backend/internal/handler/ops_error_logger.go`、`backend/internal/server/middleware/{api_key_auth,api_key_auth_google}.go`（`ContextKeyOpsFallbackAPIKey`）、Ops 系统日志筛选和错误详情前端及中英文案
- 实施步骤：
  1. 310 普通事务仅加可空 `ops_system_logs.{host,api_key_id}` 与 `ops_error_logs.api_key_prefix`（采纳 `b92bbf029` 安全终态，不建 `deleted_api_key_audits`，不加已删明文反查列）；311 `_notx` 先清理同名 INVALID 索引再并发建两个组合索引。
  2. host trim/unknown/255 rune；系统日志按 host 和正整数 `api_key_id` 精确筛选与清理。
  3. 有效 Key 报错保存最多 8 字符前缀 `api_key_prefix`；鉴权早退通过 `ContextKeyOpsFallbackAPIKey` 补齐用户/分组/平台归因；前端仅展示脱敏前缀。
- 完成条件：通过用例 V08-AC90、V08-AC91；迁移集成测试验证重跑、索引有效、权限和脱敏。
- 风险与注意：任何日志、响应体或前端绝不保存完整 Key；筛选拒绝不得改变鉴权结果；不改已应用迁移。

## V08-T52 vue-i18n v11 基线兼容审计与测试收口
- 关联需求：V08-R16
- 类型：前端
- 依赖：V08-T02、V08-T05、V08-T06、V08-T07、V08-T09、V08-T10、V08-T16、V08-T20、V08-T21、V08-T22、V08-T23、V08-T25、V08-T28、V08-T30、V08-T32、V08-T33、V08-T34、V08-T36、V08-T42、V08-T43、V08-T44、V08-T47、V08-T50、V08-T51
- 工作量：M
- 上游参考：d851a3847；上游 `frontend/package.json`、`frontend/vite.config.ts`、`frontend/src/components/payment/__tests__/SubscriptionPlanCard.spec.ts`
- 改动文件：
  - `frontend/package.json`：保留 `vue-i18n ^11.4.18`（不降到 11.4.16），对齐 `@intlify/message-compiler`；保留 `follow-redirects@<1.16.2: >=1.16.2`，补加 `decode-uri-component@<0.5.1: >=0.5.1`
  - `frontend/pnpm-lock.yaml`
  - `frontend/vite.config.ts:61` 与 `frontend/vitest.config.ts:9`：两处均删除残留的 `__INTLIFY_JIT_COMPILATION__: true`；保留两处 runtime 别名（`vite.config.ts:55`、`vitest.config.ts:14`）
  - `frontend/src/utils/apiError.ts:59,111`、`frontend/src/views/auth/DingTalkCallbackView.vue:775`：`te` 只查当前 locale，评估并统一回落策略
  - 31 个含 `createI18n` 的 `.spec.ts` 测试文件：逐一核查并更新按 key 断言的测试
  - 核验 `.github/workflows/{security-scan,release,backend-ci}.yml` 与 `Dockerfile:9` 均保持 Node 24（已满足，防倒退）
- 实施步骤：
  1. 核对依赖并清理 `vite.config.ts` 与 `vitest.config.ts` 的 `__INTLIFY_JIT_COMPILATION__`。
  2. 跑全量单测，修 31 个 `createI18n` 相关 spec 断言。
  3. 处理 `te` 回落。
  4. 五种语言逐页手工回归。
  5. 构建产物 grep `new Function`、`eval`。
- 完成条件：
  - 通过用例 V08-AC65、V08-AC66
  - `pnpm test`、`pnpm typecheck`、`pnpm build` 全部通过
- 风险与注意：放在全部前端改动合入之后单独一个 PR。

## V08-T53 发布、灰度、迁移顺序核对与兼容期跟进
- 关联需求：V08-R01–V08-R25
- 类型：部署
- 依赖：V08-T01–V08-T52
- 工作量：S
- 上游参考：无
- 改动文件：无代码
- 实施步骤：
  1. 确认生产已从 v0.3.20 升级至 v0.3.23 并完成 V07 迁移 `283–291`（V08 迁移 `300–311` 的硬前置）。
  2. 完成 acceptance 第 4 节检查清单（含 V08-T17 的存量邮箱别名只读查重与处理清单）。
  3. 发布 V08，确认迁移 300–311 自动执行（301/311 非事务，308–310 普通事务，309 触发器/outbox 与 310/311 筛选索引已验证）。
  4. 灰度：第 1 天看审计写入 → 第 3 天开面板限流 → 管理员全部启用 TOTP 后开 step-up → 视情况开会话绑定。
  5. 每周看审计里旧 key 使用来源，推动替换；给 V09 记录待办（`admin_api_key_legacy_enabled` 默认改 false），给 V10 记录待办（删除旧 key 代码和设置行）。
- 完成条件：
  - acceptance 第 5 节观察项在观察期内无异常
- 风险与注意：回滚前先关闭 step-up、会话绑定、面板限流；兼容期内不要删除旧全局 key。
