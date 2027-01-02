# V14（v0.5.2）安全与资源防护增量 技术方案

## 1. 实施方式

- **代码基线与分支规范**：以当前最新 `main`（`92ae9c292` / `chore(release): v0.3.32`，V01–V13 均已合入）为唯一权威代码起点，从 `main` 切独立开发分支实施；严禁基于历史 `v0.3.14`（`afacb727b`）、旧 `hotfix/v0.3.9` 或禁止部署的 `v0.3.11` 切分支。
- **手工精确移植与本地定制保护（严禁整文件盲覆盖）**：
  - 全部按上游冻结范围 `530c5e3a4`（含并行分支合并收敛提交 `fdfadb2442`）与 CCAI `main` 真实合并文件对应关系手工移植，提交信息附带对应上游 commit 哈希；不复制 CCAI `main` 不存在的上游拆分目录或文件。
  - **4 项部分落地需求（`V14-R02`、`V14-R06`、`V14-R08`、`V14-R10`）**：在 `main` 既有实现上做最小增量补缺与符号去重（如清理 `openai_images_ccai.go:177-290` 的局部 SSE 重复类型桩，保留 `httputil/body.go:59` 本地 413 中文提示、`request_body_read.go:36-45,91` multipart 豁免 / `V03-R11` 推理强度采集 / `ops_request_body_diagnostics`，以及 `golang.org/x/image v0.45.0` 更高版本）。
  - **7 项未落地需求（`V14-R01`、`V14-R03`、`V14-R04`、`V14-R05`、`V14-R07`、`V14-R09`、`V14-R11`）**：完整移植生产逻辑与上游单测/竞态/基准测试，同时补齐 `main` 在 V05–V13 演进中新增的调用点（如 `RefreshTokenCache` 新增的 2 处会话绑定测试桩、V12 新增的第 3 处 `ZRangeByScore` 调用点、V11 新增的 `grok_audio.go` 与 `gateway_composite_routing.go`）。
- **严格遵循上游真实拓扑与前后分离的执行波次（内部 DAG 0 环）**：
  1. **Wave 0（独立安全、计费与依赖底座，可并行）**：
     - `V14-T01`（`V14-R01` 刷新令牌 Lua 原子消费 + 7 处测试桩）
     - `V14-T02`（`V14-R02` 统一 `gateway.request_body_read_timeout_seconds`、`WithBodyReadTimeout`、`body_read_error` 全入口与鉴权 499/401 分类，锚定 `fdfadb2442`）
     - `V14-T05`（`V14-R05` 分页防溢出 + `V14-R06` **后端**邮件/测试邮件 HTML 转义与 `doc_url` 保存期协议校验，先行冻结后端契约）
     - `V14-T06`（`V14-R07` `go-redis v9.22.0` + 全部 3 处 `ZRangeByScore` 迁移）
     - `V14-T08`（`V14-R09` `http_upstream.go` `cancelOnCloseBody` + `be4ab92b2b` Chat 流式关闭前取消）
     - `V14-T10`（`V14-R11` OpenAI Responses 图片真实结果计数）
  2. **Wave 1（依赖安全升级 + 前端 `doc_url` 防护 + 网关资源防护基座）**：
     - `V14-T07`（依赖 `V14-T06` 避免 `go.mod`/`go.sum` 并发冲突：完成 `V14-R08` `req/v3`、`quic-go`、`otel*`、`grpc >= v1.83.2` 升级与真实 `govulncheck ./...`）
     - `V14-T11`（**前端跟进卡**，严格在 `V14-T05` 后端 Review 合入冻结后启动：完成 `V14-R06` 前端 3 视图 `sanitizeUrl(docUrl)`、Vitest 单测与浏览器正反向验证）
     - `V14-T09`（依赖 `V14-T02`、`V14-T08`：按 T09a–T09e 子批次落地 `V14-R10` `457602c8fc`，创建 `body_budget.go`、`sse_transport_limits.go`、`write_timeout.go`、`upstream_drain.go`、`stream_string_buffer.go`、`session_memory_cache.go`、`billing_notification_worker.go` 基座）
  3. **Wave 2（建立在 `V14-T09` 基座之上的上游有界读取与请求体预算增强）**：
     - `V14-T03`（依赖 `V14-T09`：落地 `V14-R03` Bedrock 帧长前置校验 + Gemini 全流接入 `sse_transport_limits.go` 的 `boundedSSELineReader` + Antigravity 非流式有界读取）
     - `V14-T04`（依赖 `V14-T09`：按 T04a–T04d 顺序落地 `V14-R04` `moego` JSON 复用与孤儿零分配预检 → 按尝试补丁结算与 map 回退 → 异步图片任务 `DetachRequestBodyMemory` → 容器 cgroup `os.Root` 自动 sizing）
  4. **Wave 3（全量回归、压测与门禁总验）**：
     - `V14-T12`（依赖 `V14-T01`–`V14-T11`：全量 `-race`、`govulncheck`、`pnpm check:i18n`、前端构建/几何视觉回归、size-scaling benchmark、0 迁移与 0 新增管理路由核验）。

### 上游拆分文件 → CCAI `main` 合并文件映射表

上游在 `530c5e3a4` 前拆分或淘汰了若干文件，CCAI `main`（`92ae9c292`）采用合并文件或本地专属路径；研发移植代码与单测时必须严格按下表映射落位：

| 上游路径（`main` 不存在） | CCAI `main` 真实落点 / 处置方式 |
|---|---|
| `backend/internal/server/request_body_idle_timeout.go`、`backend/internal/server/request_body_idle_timeout_test.go` | **上游合并提交 `fdfadb2442` 已废止删除**；统一收敛至 `backend/internal/pkg/httputil/read_timeout.go`（新增）与 `backend/internal/server/request_body_read_timeout_test.go`（新增） |
| `backend/internal/server/middleware/group_model_allowlist.go` | `backend/internal/handler/group_model_allowlist_gate.go:13`（在 Handler 读取 body 后消费 `reqModel`，不预读 body）；网关路由层唯一预读请求体的中间件为 V11 `backend/internal/server/routes/gateway_composite_routing.go:28,83` |
| `backend/internal/service/antigravity_gateway_upstream.go` | `backend/internal/service/antigravity_gateway_service.go:4695`（`ForwardUpstream`，第 `4807` 行 `io.ReadAll`） |
| `backend/internal/service/antigravity_gateway_streaming.go` | `backend/internal/service/antigravity_gateway_service.go:3325,3535`（`handleGeminiStreamingResponse`、`handleGeminiStreamToNonStreaming`） |
| `backend/internal/service/gateway_claude_oauth_body.go` | `backend/internal/service/gateway_service.go:4943`（`collectCacheControlPaths` 与 Claude OAuth 请求体补丁逻辑） |
| `backend/internal/service/gateway_anthropic_passthrough.go` | `backend/internal/service/gateway_service.go:6350`（`handleStreamingResponseAnthropicAPIKeyPassthrough`） |
| `backend/internal/service/gateway_upstream_response.go` | `backend/internal/service/gateway_service.go:8797`（`handleStreamingResponse`） |
| `backend/internal/service/gateway_usage_billing.go` | `backend/internal/service/gateway_service.go:10102`（`finalizePostUsageBilling`、`syncBalanceCacheAfterDeduction`、`queueAccountQuotaNotification`） |
| `backend/internal/service/openai_gateway_forward.go` | `backend/internal/service/openai_gateway_service.go:3216,11076`（`Forward` 主流程） |
| `backend/internal/service/openai_gateway_passthrough.go` | `backend/internal/service/openai_gateway_service.go:4553,5956`（`forwardOpenAIPassthrough`、`handleStreamingResponsePassthrough`） |
| `backend/internal/service/openai_gateway_response_handling.go` | `backend/internal/service/openai_gateway_service.go:7368`（`handleStreamingResponse`） |
| `backend/internal/service/openai_gateway_chat_completions_anthropic_native.go`、`openai_gateway_messages_anthropic_native.go`、`openai_gateway_responses_anthropic_native.go` | `backend/internal/service/gateway_forward_as_chat_completions.go:253`、`backend/internal/service/gateway_forward_as_responses.go:367`、`backend/internal/service/gateway_forward_compat_stream.go:75`、`backend/internal/service/openai_gateway_anthropic_native_pump.go:40` |
| `backend/internal/handler/admin/setting_handler_email.go` | `backend/internal/handler/admin/setting_handler.go:3990`（`SendTestEmail`，第 `4064` 行 `<h1>`） |
| `backend/internal/service/seedance.go` | 本地独立实现 `backend/internal/service/seedace_video_service.go`（无上游 `ForwardSeedance` 大写错误串，仅做 `go vet`/lint 校验，严禁改动业务语义） |
| `deploy/EDGE_SECURITY.md`、`docs/agent-resource-safety.md`、`docs/moego-json-batching.md` | 本版按需新建运维与资源边界说明文档：`deploy/EDGE_SECURITY.md`（新增）、`docs/agent-resource-safety.md`（新增）、`docs/moego-json-batching.md`（新增），并同步更新既有 `deploy/config.example.yaml` |

## 2. 代码落点

下表严格按 `V14-R01`–`V14-R11` 升序覆盖全部 11 项需求；所有不带 `（新增）` 标记的非测试文件均已核验存在于 `main`（`92ae9c292`）：

| 需求 ID | main 基线状态 | CCAI 真实代码落点 | 上游参考提交 | 移植/核验要点 |
|---|---|---|---|---|
| V14-R01 | 未落地（完整移植） | `backend/internal/repository/refresh_token_cache.go`、`backend/internal/service/refresh_token_cache.go`、`backend/internal/service/auth_service.go`；测试桩：`backend/internal/handler/auth_oauth_pending_flow_test.go`、`backend/internal/handler/auth_wechat_oauth_test.go`、`backend/internal/handler/user_handler_test.go`、`backend/internal/service/auth_service_email_bind_test.go`、`backend/internal/service/auth_service_register_test.go`、`backend/internal/server/middleware/session_binding_test.go`、`backend/internal/service/session_binding_test.go` | 7122efee94 | Redis Lua 原子 `GET+DEL` 实现 `ConsumeRefreshToken`；失败关闭；7 处测试桩全量补齐真实单次消费语义 |
| V14-R02 | 部分落地（补齐缺口） | `backend/internal/config/config.go`、`backend/internal/server/http.go`、`backend/internal/pkg/httputil/read_timeout.go`（新增）、`backend/internal/pkg/httputil/body.go`、`backend/internal/pkg/httputil/body_read_error.go`（新增）、`backend/internal/server/middleware/request_body_read_failure.go`（新增）、`backend/internal/server/routes/gateway.go`、`backend/internal/server/routes/gateway_composite_routing.go`、`backend/internal/pkg/googleapi/status.go`、`backend/internal/handler/request_body_read.go`、`backend/internal/handler/request_body_read_log.go`、`backend/internal/handler/request_body_limit.go`、`backend/internal/handler/{gateway_handler,gateway_handler_chat_completions,gateway_handler_responses,gateway_systemone,gemini_cached_contents_handler,gemini_v1beta_handler,grok_audio,grok_media,image_task_handler,openai_alpha_search,openai_chat_completions,openai_embeddings,openai_gateway_count_tokens,openai_gateway_handler,openai_images}.go`、`backend/internal/server/middleware/{api_key_auth,api_key_auth_google}.go`、`backend/internal/service/api_key_service.go`、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`（新增） | 3425ba3663, f10a45c030, fdfadb2442 | 锚定 `fdfadb2442` 统一用 `gateway.request_body_read_timeout_seconds`（120s）；HTTP/1 读超时优先于 `ctx.Err()` 判 408；补齐 6 个未接 Handler、V11 合成路由、Google `DEADLINE_EXCEEDED`、非法 UTF-8 Key 401 短路与鉴权断连 499；保留本地 413 中文提示与 multipart 豁免 |
| V14-R03 | 未落地（完整移植） | `backend/internal/service/bedrock_stream.go`、`backend/internal/service/sse_transport_limits.go`（由 `V14-R10` 新增）、`backend/internal/service/gemini_chat_completions_compat_service.go`、`backend/internal/service/gemini_messages_compat_service.go`、`backend/internal/service/antigravity_gateway_service.go` | a0b058a9e9, d446c4a6bb | Bedrock 分配前校验 `128 KiB` 头与 `16 MiB` 载荷；Gemini 四条流路径共用 `boundedSSELineReader`；Antigravity `ForwardUpstream` 非流式改用有界响应体读取 |
| V14-R04 | 未落地（完整移植） | `backend/go.mod`、`backend/go.sum`、`.gitignore`、`backend/internal/pkg/httputil/body_budget.go`（由 `V14-R10` 新增并扩展）、`backend/internal/pkg/sysutil/memory.go`（新增）、`backend/internal/config/config.go`、`backend/internal/handler/openai_gateway_handler.go`、`backend/internal/handler/image_task_handler.go`、`backend/internal/service/gateway_request.go`、`backend/internal/service/gateway_service.go`、`backend/internal/service/openai_gateway_request_body.go`、`backend/internal/service/openai_gateway_service.go`、`backend/internal/service/openai_responses_orphan_precheck.go`（新增）、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`（新增）、`docs/moego-json-batching.md`（新增） | 6c140b8976, 957a83f32e, 0853d16036, 2273a5d63f, c004c962a7, 03bd718abe | 引入 `moego v0.1.0-alpha.1`；按尝试补丁预算结算并保持 map 回退可达；孤儿预检仅做零分配跳过判定；异步图片任务 `DetachRequestBodyMemory`；`os.Root` 隔离读取 cgroup 自动计算 `1/4` 内存预算 |
| V14-R05 | 未落地（完整移植） | `backend/internal/pkg/pagination/pagination.go`、`backend/internal/pkg/response/response.go`、`backend/internal/service/api_key_service.go`、`backend/internal/handler/admin/ops_dashboard_handler.go`、`backend/internal/securityaudit/prompt_handler.go` | f965280489, 9aa16c8c66 | `PaginationParams.Offset` 与 `ParsePagination` 饱和钳制；`api_key_service.go` 复用安全 `Offset()`；`prompt_handler.go` 与 `ops_dashboard_handler.go` 越界返回 `400` |
| V14-R06 | 部分落地（补齐缺口） | `backend/internal/web/embed_on.go`、`backend/internal/service/email_service.go`、`backend/internal/handler/admin/setting_handler.go`、`frontend/src/components/layout/AppHeader.vue`、`frontend/src/views/HomeView.vue`、`frontend/src/views/KeyUsageView.vue` | bfb827b879 | `embed_on.go:294` 补单测；`email_service.go` 两类模板与 `setting_handler.go:4064` 测试邮件补 `html.EscapeString`；后端设置保存校验 `doc_url` 仅允许空或 `http/https`；前端三视图统一包裹 `sanitizeUrl` |
| V14-R07 | 未落地（完整移植） | `backend/go.mod`、`backend/go.sum`、`backend/internal/repository/concurrency_cache.go`、`backend/internal/repository/user_msg_queue_cache.go` | 99eba19ffc | `go-redis/v9` 升至 `v9.22.0`；将 `concurrency_cache.go:987,1294` 与 `user_msg_queue_cache.go:191` 共 3 处 `ZRangeByScore` 迁至 `ZRangeArgs` |
| V14-R08 | 部分落地（补齐缺口） | `backend/go.mod`、`backend/go.sum`、`backend/internal/service/seedace_video_service.go` | ba5fa6a38f, 611c30f04f, d099c06945 | 升级 `req/v3 >= v3.59.0`、`quic-go >= v0.60.0`、`otel* >= v1.44.0`、`grpc >= v1.83.2`；保留 `x/image v0.45.0`；`seedace_video_service.go` 仅核验 lint 不改业务；跑真实 `govulncheck` |
| V14-R09 | 未落地（完整移植） | `backend/internal/repository/http_upstream.go`、`backend/internal/service/openai_gateway_chat_completions.go` | be4ab92b2b, 3fdd54ca12433a53666f1a58de1ae6bcaa886b0f | `Do`/`DoWithTLS` 共用 `doUpstreamRequest` + `cancelOnCloseBody`（`Close` 锁外先 `cancel` 再持 `readMu` 关底层 body）；Chat 流式收尾先 `cancelUpstream` 再 `Close` |
| V14-R10 | 部分落地（补齐缺口） | `.gitignore`、`backend/cmd/server/{wire,wire_gen}.go`、`backend/internal/config/config.go`、`backend/internal/pkg/httputil/body.go`、`backend/internal/pkg/httputil/{body_budget,read_timeout,write_timeout,upstream_drain}.go`（均新增）、`backend/internal/pkg/apicompat/stream_string_buffer.go`（新增）、`backend/internal/pkg/apicompat/{anthropic_to_responses_response,chatcompletions_anthropic_bridge,chatcompletions_responses_bridge,responses_to_anthropic,responses_to_chatcompletions}.go`、`backend/internal/repository/http_upstream.go`、`backend/internal/server/http.go`、`backend/internal/server/middleware/request_body_limit.go`、`backend/internal/server/middleware/request_body_memory.go`（新增）、`backend/internal/server/routes/{gateway,gateway_composite_routing}.go`、`backend/internal/handler/{gateway_handler,gateway_handler_chat_completions,gateway_handler_responses,gateway_systemone,gemini_cached_contents_handler,gemini_v1beta_handler,grok_audio,grok_media,image_task_handler,openai_alpha_search,openai_chat_completions,openai_embeddings,openai_gateway_count_tokens,openai_gateway_handler,openai_images,request_body_limit,request_body_read}.go`、`backend/internal/service/{sse_transport_limits,session_memory_cache,billing_notification_worker}.go`（均新增）、`backend/internal/service/{openai_images_ccai,antigravity_gateway_compat_stream,antigravity_gateway_service,balance_notify_service,bedrock_stream,billing_cache_service,digest_session_store,gateway_forward_as_chat_completions,gateway_forward_as_responses,gateway_forward_compat_stream,gateway_request,gateway_service,openai_gateway_anthropic_native_pump,openai_gateway_cc_pipeline,openai_gateway_chat_completions,openai_gateway_grok,openai_gateway_grok_sse_filter,openai_gateway_grok_tool_protocol,openai_gateway_messages,openai_gateway_service,openai_images,openai_images_responses,openai_messages_continuation,openai_messages_digest_session,openai_sse_data,openai_ws_http_bridge}.go`、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`（新增）、`docs/agent-resource-safety.md`（新增） | 457602c8fc07112fb6e38642adea88a61d7c9759 | 六大子模块逐项手工移植；删除 `openai_images_ccai.go:177-290` 重复 SSE 桩；`gateway_composite_routing.go` 改用 `NewPrereadBody` 防双倍扣预算；重生成 `wire_gen.go` 注册 `DigestSessionStore.Close` 与 `BalanceNotifyService.Stop` |
| V14-R11 | 未落地（完整移植） | `backend/internal/service/image_output_accounting.go`、`backend/internal/service/image_output_accounting_test.go` | 0da1fe28efd4b539181864692ea02b5320862a20 | `addDataArray`（`L97-115`）校验对象与非空 `url`/`b64_json`；`addImageOutputItem`（`L147`）删除 `itemType != "image_generation.completed"` 豁免；全量移植单测与三协议回归 |

## 3. 逐项设计

### 3.1 V14-R01 刷新令牌轮换原子单次消费
- **`main` 现状**：`backend/internal/repository/refresh_token_cache.go:52-72` 仅提供独立的 `GetRefreshToken` 与 `DeleteRefreshToken`；`backend/internal/service/auth_service.go:1728-1786` 先读取校验旧令牌、签发新令牌后才调用 `DeleteRefreshToken`，且第 `1783-1786` 行在 Redis 删除报错时仅打印日志继续返回新令牌。
- **落地方案（`7122efee94`）**：
  - 在 `backend/internal/service/refresh_token_cache.go:35` 的 `RefreshTokenCache` 接口新增 `ConsumeRefreshToken(ctx context.Context, tokenHash string) (*RefreshTokenData, error)`。
  - 在 `backend/internal/repository/refresh_token_cache.go` 使用 Redis Lua 脚本（`local val = redis.call('GET', KEYS[1]); if not val then return false end; redis.call('DEL', KEYS[1]); return val`）单次原子读取并删除 `refresh_token:<hash>`，同步清理或维护关联集合引用；`redis.Nil` 映射为 `service.ErrRefreshTokenNotFound`，其他 Redis/JSON 错误原样上抛。
  - 在 `backend/internal/service/auth_service.go:1728` 改为先调用 `ConsumeRefreshToken`：未命中返回 `ErrRefreshTokenInvalid`，Redis 报错直接失败关闭返回服务不可用错误（绝不签发新对），已过 `ExpiresAt` 返回 `ErrRefreshTokenExpired`；删除原第 `1782-1786` 行事后非原子 `DeleteRefreshToken`。
  - **全量 7 处测试桩同步（防编译断裂）**：除上游涉及的 `backend/internal/handler/auth_oauth_pending_flow_test.go:2646`、`backend/internal/handler/auth_wechat_oauth_test.go:1502`、`backend/internal/handler/user_handler_test.go:427`、`backend/internal/service/auth_service_email_bind_test.go:943`、`backend/internal/service/auth_service_register_test.go:128` 共 5 处桩外，**必须同步更新 `main` 新增的 `backend/internal/server/middleware/session_binding_test.go:144`（`sessionBindingRefreshCacheStub`）与 `backend/internal/service/session_binding_test.go:29`（`sessionBindingTestRefreshCache`）**，桩内使用互斥锁实现真实的“首次读取并删除、二次返回 `ErrRefreshTokenNotFound`、可注入错误”语义，严禁空实现绕过失败关闭。
  - 移植 `backend/internal/repository/refresh_token_cache_test.go` 与 `backend/internal/service/auth_service_refresh_race_test.go`。

### 3.2 V14-R02 请求体读取单次超时、失败分类和鉴权错误口径
- **`main` 现状与上游合并终态（`3425ba3663` + `f10a45c030` + `fdfadb2442`）**：
  - 上游合并提交 `fdfadb2442` 已将 `3425ba3663` 的 `server.request_body_idle_timeout`（60s）废止，统一采用 `gateway.request_body_read_timeout_seconds`（默认 `120` 秒，`0` 关闭，`0–3600` 校验）与 `backend/internal/pkg/httputil/read_timeout.go`（新增 `WithBodyReadTimeout`），挂载在 `backend/internal/server/http.go:161` 的 `ProvideHTTPServer` 入口。
  - HTTP/2 仅在单次 `Read` 调用期间设置 stream read deadline 并在返回后清除；HTTP/1 在 body 未读到 `EOF` 前保持 read deadline（每次成功 `Read` 续期），使 handler 提前拒绝请求时 `net/http` 自动 drain 未读 body（最多 256 KiB）不会因慢客户端永久挂起，超时后保留已过期 deadline 让连接立即关闭不复用。
- **落地方案与本地定制融合**：
  - 新增 `backend/internal/pkg/httputil/read_timeout.go`、`backend/internal/pkg/httputil/body_read_error.go`、`backend/internal/server/middleware/request_body_read_failure.go`：在分块读取器中**必须先检查底层 `Read` 返回的超时错误（`os.ErrDeadlineExceeded` / `net.Error.Timeout()`）再检查 `ctx.Err()`**，解决 HTTP/1 读 deadline 触发请求 `ctx` 取消导致 `408` 被误判为 `499` 的竞态；在 handler 与 middleware 的 client-gone 拦截分支跳过读超时错误，确保 HTTP/1 与 HTTP/2 停滞上传一致返回 `408`。
  - **严格保留 `main` 四项本地契约**：
    1. `backend/internal/pkg/httputil/body.go:59` 保留 `RequestBodyTooLargeClientMessage = "上传的图片太大，请压缩上传的图片"` 及 `request_body_read.go:141` `buildBodyTooLargeMessage`（保障 `grok_audio_body_test.go:129` 等 413 断言不回退）；
    2. `backend/internal/handler/request_body_read.go:36` 保留 `requestHasJSONContentType` 守卫（`multipart/form-data` 原样保留，防音频/图片二进制 CRLF 损坏）；
    3. `backend/internal/handler/request_body_read.go:44` 保留 `service.CaptureRequestedReasoningEffort(c, body)`（V03-R11）；
    4. `backend/internal/handler/request_body_read.go:91` 保留 `setOpsRequestBodyDiagnostics` 写入 `ops_request_body_diagnostics`，同时升级 `backend/internal/handler/request_body_read_log.go:19` 输出完整的无 payload 诊断字段（`component`、`error_kind`、`protocol`、`content_length`、`content_encoding`、`chunked`、`bytes_read`、`read_duration_ms`）。
  - **全量补齐未接入入口**：将 `backend/internal/handler/{gemini_cached_contents_handler,gemini_v1beta_handler,grok_media,image_task_handler,openai_alpha_search,openai_embeddings}.go` 共 6 个裸调 `ReadRequestBodyWithPrealloc` 的入口，以及 V11 合成路由预读入口 `backend/internal/server/routes/gateway_composite_routing.go:36,102` 全部接入统一错误分类与无 payload 告警日志；在 `backend/internal/pkg/googleapi/status.go` 增加 `http.StatusRequestTimeout (408) -> "DEADLINE_EXCEEDED"` 映射。
  - **鉴权错误分类（`f10a45c030`）**：
    - `backend/internal/service/api_key_service.go:800` 的 `GetByKey` 在任何缓存/数据库查询前校验 `if !utf8.ValidString(key) { return nil, ErrAPIKeyNotFound }`。
    - `backend/internal/server/middleware/api_key_auth.go:91` 与 `backend/internal/server/middleware/api_key_auth_google.go:51` 在 `GetByKey` 返回非 `ErrAPIKeyNotFound`（及非过载）错误时，若 `c.Request.Context().Err() != nil` 则以状态码 `499` 结束请求（Ops 错误日志按客户端主动断开跳过），否则先记录带 error cause 的服务端日志再返回 `500`。

### 3.3 V14-R03 Bedrock、Gemini 与 Antigravity 上游有界读取
- **前置依赖**：依赖 `V14-T09`（`V14-R10`）先落地 `backend/internal/service/sse_transport_limits.go`。
- **Bedrock EventStream 分配前校验（`a0b058a9e9`）**：
  - 在 `backend/internal/service/bedrock_stream.go:251-294` 定义 AWS EventStream 协议硬常量：`maxEventStreamHeadersLen = 128 << 10`（128 KiB）、`maxEventStreamPayloadLen = 16 << 20`（16 MiB）、`minEventStreamFrameLen = 16`、`maxEventStreamFrameLen = minEventStreamFrameLen + maxEventStreamHeadersLen + maxEventStreamPayloadLen`。
  - 在第 `277` 行 `make([]byte, remaining)` 之前校验：`totalLength >= 16 && totalLength <= maxEventStreamFrameLen`、`headersLength <= maxEventStreamHeadersLen`、`headersLength <= totalLength - 16`、`payloadLength := totalLength - 16 - headersLength <= maxEventStreamPayloadLen`；任一不满足立即返回明确格式错误，不执行 `make` 或越界切片。
- **Gemini 全流有界行读取与 Antigravity 非流式有界体读取（`d446c4a6bb`）**：
  - 将 `backend/internal/service/gemini_messages_compat_service.go:2808,3101,3121,3464`（Messages 兼容流、`collectGeminiSSE`/`collectGeminiSSEObserved`、Gemini 原生流）及 `backend/internal/service/gemini_chat_completions_compat_service.go:661`（Chat Completions 兼容流）中的 `bufio.Reader.ReadString('\n')` 统一替换为 `newBoundedSSELineReader(resp.Body, s.cfg)`（向 `collectGeminiSSE` 透传 `s.cfg`）；超限返回流读取错误且绝不向客户端写出残缺半行，保留 CRLF 与 EOF 末行语义。
  - 将 `backend/internal/service/antigravity_gateway_service.go:4807`（`ForwardUpstream` 非流式分支）的无上限 `io.ReadAll(resp.Body)` 替换为统一有界读取 `httputil.ReadUpstreamResponseBody(resp.Body, s.cfg, c, ...)`。

### 3.4 V14-R04 请求体内存预算、按尝试补丁结算、孤儿预检与自动 sizing
- **前置依赖与移植顺序**：必须在 `V14-T09`（`V14-R10` 创建 `body_budget.go` 基座）完成后，严格按以下四步顺序实施：
  1. **`6c140b8976`（JSON 零冗余拷贝、批量原地补丁与孤儿零分配预检）**：
     - `backend/go.mod` 引入 `github.com/MoeForge/moego v0.1.0-alpha.1` 并同步 `go.sum`。
     - 在 `backend/internal/service/gateway_request.go:81`、`backend/internal/service/gateway_service.go:4943`（`collectCacheControlPaths`）、`backend/internal/service/openai_gateway_request_body.go` 与 `backend/internal/service/openai_gateway_service.go` 引入请求体引用与批量字节补丁（`requestView.ApplyPatches(ctx)`），减少热路径全量 `map[string]any` 反序列化与重复拷贝。
     - 新增 `backend/internal/service/openai_responses_orphan_precheck.go`（`openAIResponsesInputMayNeedOrphanCleanup(body []byte) bool`）并含 `2273a5d63f` 分配隔离测试：**该函数仅证明清理是 no-op**（使用 `gjson.Get` 直接扫描 `input` 数组且检测转义键/重复键/`previous_response_id`）；返回 `false` 时直接跳过 `sanitizeOpenAIResponsesOrphanToolOutputsBody` 省去解码，返回 `true` 时**完整委托既有 `sanitizeOpenAIResponsesOrphanToolOutputsBody`**（`openai_gateway_service.go:3216,11076`），100% 保持 V13-R24/R26 续写与委托工具兼容，**严禁将孤儿工具输出改写为 4xx 拒绝**。
  2. **`957a83f32e`（按尝试补丁结算与 map 回退可达）**：
     - 每次上游账号尝试使用独立预算 scope：补丁前按输入预留，补丁生成后按实际输出尺寸结算并立即释放上一轮尝试被替换的中间结果，确保多账号 failover 重试不会累计耗尽预算。
     - 若字节级补丁无法表达目标路径（非回退为 `ErrRequestBodyMemoryBudget` 容量耗尽），必须平滑回退至既有 `map[string]any` 改写路径；仅当真实触发 `httputil.ErrRequestBodyMemoryBudget` 时才中止并返回 `503 + Retry-After`。
  3. **`0853d16036`（异步图片任务独立可转移预留）**：
     - 在 `backend/internal/pkg/httputil/body_budget.go` 实现 `DetachRequestBodyMemory(c.Request)`，供 `backend/internal/handler/image_task_handler.go` 在校验通过准备入队异步任务时接管当前请求的已有内存账单（Handler `defer` 不再重复释放，任务也不双倍扣费）；任务在 worker 执行结束或入队失败时 `Release()`；预算不足无法预留时在提交入口直接返回 `503 + Retry-After`，不创建孤儿失败任务。
  4. **`c004c962a7` + `03bd718abe`（容器感知自动 sizing 与 `os.Root` cgroup 隔离）**：
     - 新增 `backend/internal/pkg/sysutil/memory.go`：检测宿主机物理 RAM、沿进程真实 cgroup 路径读取的 cgroup v1/v2 内存限额与 `debug.SetMemoryLimit(-1)`（`GOMEMLIMIT`）三者最小值；**所有 cgroup 文件读取必须通过 Go 1.24+ `os.Root` 锚定在挂载点根目录（如 `/sys/fs/cgroup`）内执行**，阻止符号链接或相对路径穿越读取挂载点外文件。
     - 在 `backend/internal/config/config.go` 的 `load()` 中：仅当 `!viper.InConfig("gateway.request_body_memory_budget_bytes") && os.Getenv("GATEWAY_REQUEST_BODY_MEMORY_BUDGET_BYTES") == ""` 时，调用 `autoRequestBodyMemoryBudget(limit) = max(int64(limit/4), 1<<30)`（最低 `1 GiB`）并以 `slog.Info` 记录 `budget_bytes` 与 `memory_limit_bytes`；任何显式配置（含 `0` 关闭或非空环境变量，且空环境变量如 Docker Compose `${VAR:-}` 不锁死静态值）原样优先。更新 `deploy/config.example.yaml` 注释默认自动 sizing 规则。

### 3.5 V14-R05 分页偏移溢出防护
- **`main` 现状**：`backend/internal/pkg/pagination/pagination.go:37`、`backend/internal/pkg/response/response.go:170`、`backend/internal/service/api_key_service.go:705`、`backend/internal/securityaudit/prompt_handler.go:84` 与 `backend/internal/handler/admin/ops_dashboard_handler.go:298` 均未防护极大页码乘法溢出。
- **落地方案（按上游先后顺序 `f965280489` → `9aa16c8c66`）**：
  - `backend/internal/pkg/pagination/pagination.go:37`：`Offset()` 先用 `limit := p.Limit()`（范围 `1..1000`，默认 `20`），计算 `maxPage := math.MaxInt / limit`；若 `p.Page < 1` 取 `1`，若 `p.Page > maxPage` 饱和钳制为 `maxPage`，保证 `(page-1)*limit` 与 `offset+limit` 永不溢出 `int`。
  - `backend/internal/pkg/response/response.go:124,170`：`ParsePagination` 使用 `strconv.Atoi` 校验原生 `int` 范围，超出 `int` 或 `< 1` 回退默认值，并按 `maxPage = math.MaxInt / pageSize` 同步钳制返回的 `page`（覆盖自行计算 `(page-1)*pageSize` 的仓储层）；`Paginated` 计算 `pages` 时同样避免浮点转 `int` 溢出。
  - `backend/internal/service/api_key_service.go:702-708`：删除手写 `(page - 1) * limit`，统一调用 `pagination.PaginationParams{Page: page, PageSize: limit}.Offset()`。
  - `backend/internal/securityaudit/prompt_handler.go:84` 与 `backend/internal/handler/admin/ops_dashboard_handler.go:298`：在这两处严格参数校验入口校验 `page > math.MaxInt / pageSize`（或超出 `strconv.Atoi` 范围），违者明确返回 HTTP `400 Bad Request`。
  - 移植/更新 `pagination_test.go`、`response_test.go`、`admin_helpers_test.go`、`prompt_handler_test.go`、`repository/pagination_test.go` 与 `service/pagination_test.go`（边界常量从 `math.MaxInt` 动态推导，兼容 64 位架构）。

### 3.6 V14-R06 站点名称转义与文档 URL 协议白名单
- **`main` 现状**：`backend/internal/web/embed_on.go:294` 已含 `htmlpkg.EscapeString(cfg.SiteName)`（缺 `embed_test.go` 的 `<script>` 与 `&` 专项断言）；其余后端邮件、设置保存及前端 3 视图仍裸用。
- **落地方案（`bfb827b879` + 保存期纵深防御，严格遵循先后端后前端顺序）**：
  - **后端部分（归属 `V14-T05` 先行合入）**：
    1. `backend/internal/web/embed_test.go`：补齐 `escapes_html_in_site_name`（`</title><script>alert(1)</script><title>`）与 `escapes_ampersand_in_site_name`（`A&B`）回归用例。
    2. `backend/internal/service/email_service.go:478,666`：`buildVerifyCodeEmailBody` 对 `siteName` 执行 `html.EscapeString(siteName)`；`buildPasswordResetEmailBody` 对 `siteName` 及两处 `resetURL` 均执行 `html.EscapeString(...)`；新增 `backend/internal/service/email_html_escape_test.go`。
    3. `backend/internal/handler/admin/setting_handler.go:4064`（`SendTestEmail`）：将 `<h1>` + `siteName` + `</h1>` 改为 `<h1>` + `html.EscapeString(siteName)` + `</h1>`。
    4. `backend/internal/handler/admin/setting_handler.go`（`UpdateSettings`，第 `3392` 行附近请求校验层）：对非空 `strings.TrimSpace(req.DocURL)` 解析 `url.Parse`，仅允许 `http` 或 `https` scheme（大小写不敏感）且 `Host != ""`，其他协议（如 `javascript:`、`data:`、`vbscript:`、`file:`）直接拒绝保存并返回 HTTP `400 Bad Request`（空字符串允许保存用于清空文档链接）。
  - **前端部分（归属 `V14-T11`，待 `V14-T05` 合入后执行）**：
    1. `frontend/src/components/layout/AppHeader.vue:249`：`const docUrl = computed(() => sanitizeUrl(appStore.docUrl))`。
    2. `frontend/src/views/HomeView.vue:555`：`const docUrl = computed(() => sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl || ''))`。
    3. `frontend/src/views/KeyUsageView.vue:434`：`const docUrl = computed(() => sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl || ''))`。
    4. 新增 `frontend/src/components/layout/__tests__/docUrlSanitization.spec.ts` 覆盖 `https://`、`http://`、`javascript:`、`data:`、空白与大小写混合协议。本项复用既有 `@/utils/url` 的 `sanitizeUrl`，**0 新增 i18n 文案键**。

### 3.7 V14-R07 `go-redis` nil-context 修复与废弃 API 全量对齐
- **`main` 现状**：`backend/go.mod` 为 `github.com/redis/go-redis/v9 v9.17.2`；`main` 共有 **3 处** `ZRangeByScore` 调用（比上游多出 V12 新增的第 1 处）。
- **落地方案（`99eba19ffc`）**：
  - 将 `backend/go.mod` 中 `github.com/redis/go-redis/v9` 升级至 `v9.22.0` 并执行 `go mod tidy`。
  - 将以下 **3 处** `ZRangeByScore` 全部等价迁移为 `ZRangeArgs{Key: ..., Start: "-inf", Stop: ..., ByScore: true, Count: ...}`，消除 `golangci-lint` `staticcheck (SA1019)` 阻塞：
    1. `backend/internal/repository/concurrency_cache.go:987`（`wsIngressActiveIndexKey`，V12 新增调用点）；
    2. `backend/internal/repository/concurrency_cache.go:1294`（`spec.indexKey`）；
    3. `backend/internal/repository/user_msg_queue_cache.go:191`（`umqLockIndexKey`）。
  - 跑刷新令牌、并发槽位（含 WS Ingress）、用户消息队列、限流与调度 Redis `-race` 回归测试。

### 3.8 V14-R08 Go 依赖安全升级与真实漏洞扫描门禁
- **`main` 现状**：`backend/go.mod` 工具链为 `go 1.27.4`，`golang.org/x/image` 已达 `v0.45.0`；`imroc/req/v3` 为 `v3.57.0`、`quic-go` 为 `v0.57.1`、`otel*` 为 `v1.37.0`、`grpc` 为 `v1.75.1`；本机环境 `which govulncheck` 未安装。
- **落地方案（`ba5fa6a38f` → `611c30f04f` → `d099c06945`，依赖 `V14-T06` 串行修改 `go.mod`）**：
  - 在 `backend/` 下对比并升级：
    - `github.com/imroc/req/v3` → `>= v3.59.0`
    - `github.com/quic-go/quic-go` → `>= v0.60.0`
    - `go.opentelemetry.io/otel`、`otel/metric`、`otel/sdk`、`otel/trace` → `>= v1.44.0`（`otel/sdk` 至少 `v1.41.0`），`go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` → `>= v0.61.0`，`go.opentelemetry.io/auto/sdk` → `>= v1.2.1`
    - `google.golang.org/grpc` → `>= v1.83.2`
    - **`golang.org/x/image` 保持 `v0.45.0`（或更高），严禁回退至上游 `v0.41.0`**；`go` 指令保持 `1.27.4`，不重生成 `ent`。
  - 对本地 `backend/internal/service/seedace_video_service.go` 运行 `go vet` 与 lint 复核（已核实当前 0 处大写 `"Seedance..."` 错误串），不改动任何 Seedance 视频任务、计费、路由或财务证据逻辑。
  - **真实 `govulncheck` 门禁**：在 `backend/` 目录下使用 `go run golang.org/x/vuln/cmd/govulncheck@latest ./...`（或先 `go install` 固定版本至隔离 `GOBIN`）执行真实漏洞扫描并保存原始输出；若因离线禁网或工具故障未能跑完，必须标记任务未完成并上报阻塞，严禁跳过或伪造“无漏洞”结论。

### 3.9 V14-R09 上游响应关闭与 attempt 取消生命周期
- **`main` 现状**：`backend/internal/repository/http_upstream.go:199` 的 `Do` 与 `DoWithTLS` 直接用调用方 `req.Context()` 发请求且各自调用 `decompressResponseBody(resp)`，提前 `resp.Body.Close()` 时若并发 `Read` 阻塞或底层未读尽，会在 Go 1.27 `net/http` HTTP/1 transport 留下 EOF waiter 或卡住连接复用；`backend/internal/service/openai_gateway_chat_completions.go` 流式转发退出时亦未先取消 detached upstream context。
- **落地方案（`3fdd54ca12433a53666f1a58de1ae6bcaa886b0f` + 台账提交 `be4ab92b2bdcd3e27fbe819546665dd15723912e`）**：
  - 在 `backend/internal/repository/http_upstream.go` 新增统一内部入口 `doUpstreamRequest(client *http.Client, req *http.Request) (*http.Response, error)`：
    1. 使用 `attemptCtx, cancel := context.WithCancel(req.Context())` 派生单次 attempt 独立上下文并 `req = req.Clone(attemptCtx)`（或 `WithContext`），经 `servertiming.Do` 发送；发送失败立即 `cancel()` 并返回错误。
    2. 发送成功后先调用 `decompressResponseBody(resp)`，再用 `cancelOnCloseBody` 包装最终 `resp.Body`（使普通响应与 gzip/deflate/zstd/br 解压响应拥有完全一致的关闭语义）。
    3. `Do` 与 `DoWithTLS` 统一收敛调用 `doUpstreamRequest`，消除重复解压分支；完整保留调用方父 `ctx`、tracked body、Grok fallback、Server-Timing 与 `inFlight` 计数。
  - **`cancelOnCloseBody` 严格锁序（防死锁铁律）**：
    - 字段含 `body io.ReadCloser`、`cancel context.CancelFunc`、`closeOnce sync.Once`、`closeErr error`、`readMu sync.Mutex`、`closed bool`。
    - `Read(p)` 持 `readMu`：若 `closed` 为真立即返回 `0, http.ErrBodyReadAfterClose`，否则执行 `b.body.Read(p)`。
    - `Close()` 在 `closeOnce.Do` 内：**第一步在不持有 `readMu` 的状态下先调用 `b.cancel()`**，让正在阻塞的 `Read` 观察到 attempt context 取消并退出释放 `readMu`；**第二步再获取 `readMu` 设置 `b.closed = true` 并调用 `b.closeErr = b.body.Close()`**。重复 `Close()` 幂等返回首次 `closeErr`。
  - **Chat 流式关闭前取消（`be4ab92b2b`）**：在 `backend/internal/service/openai_gateway_chat_completions.go` 流式转发路径中，对 detached upstream context 派生可取消上下文，并在 `defer` 关闭 `resp.Body` 前先调用 `cancelUpstream()`，随后在 `V14-T09` 中平滑对接 `NewUpstreamAttemptContext`。
  - 移植 `http_upstream_body_lifecycle_test.go`、`http_upstream_billing_lifecycle_test.go` 与 `openai_gateway_chat_completions_cancellation_test.go`。

### 3.10 V14-R10 网关资源与后台工作防护
- **前置依赖**：依赖 `V14-T02`（`read_timeout.go` 与入站读错误分类）和 `V14-T08`（`http_upstream.go` `cancelOnCloseBody` 生命周期）；同时本项为 `V14-T03` 与 `V14-T04` 提供基础文件，必须在它们之前合入。
- **六大子模块精确落地设计（`457602c8fc07112fb6e38642adea88a61d7c9759`）**：
  1. **入站缓冲预算与解压边界（T09a）**：
     - 新增 `backend/internal/pkg/httputil/body_budget.go` 与 `backend/internal/server/middleware/request_body_memory.go`；在 `backend/internal/server/routes/gateway.go:28` 初始化实例级 `bodyMemoryBudget := pkghttputil.NewBodyMemoryBudget(cfg.Gateway.RequestBodyMemoryBudgetBytes)` 并注入 `RequestBodyLimit`。
     - 改造 `backend/internal/pkg/httputil/body.go`：未知长度分块扩容、连续拼接、解压输出和宽松 JSON 规范化均按需 `Reserve`/`Release`；在 V11 合成路由 `backend/internal/server/routes/gateway_composite_routing.go:77,132` 将 `io.NopCloser(bytes.NewReader(data))` 改为 `pkghttputil.NewPrereadBody(data)`，确保预读后的下游 Handler 借用已有缓冲**不二次扣减预算**。
     - 解压统一采用 `io.LimitReader(decoder, max+1)` 检测溢出（默认上限 `64 MiB`），zstd 解码器强制 `WithDecoderMaxWindow(8 << 20)` 与 `WithDecoderConcurrency(1)`；溢出直接拒绝（`413`），预算容量耗尽返回 `503 + Retry-After`。
  2. **下游单次写超时与取消后有界上游 drain（T09b）**：
     - 新增 `backend/internal/pkg/httputil/write_timeout.go`（`WithWriteTimeout`），在 `backend/internal/server/http.go:161` 与 `WithBodyReadTimeout` 组合包装 `server.Handler`；包装底层 `gin.ResponseWriter` 的每次 `Write`/`WriteString`/`WriteHeader`/`Flush`（兼容 `Hijack`、`EnableFullDuplex` 与 HTTP/1 隐式 drain），单次写默认 `120` 秒（`gateway.downstream_write_timeout_seconds`，`0` 关闭，`0–3600` 校验），成功后清除 deadline。
     - 新增 `backend/internal/pkg/httputil/upstream_drain.go`（`DetachUpstreamContext`、`NewUpstreamAttemptContext`）：正常活跃长流不启动总时长倒计时；仅当客户端上下文取消后才启动总 drain timer（普通流默认 `180` 秒；OpenAI 图片流 `backend/internal/service/openai_images.go:801` 与 `openai_images_responses.go:1907` 复用/对齐该机制，遵循图片空闲超时且关闭空闲检查时保留 `900` 秒硬上限，SSE ping 不续期），到期或 `release()` 幂等停 timer 并触发 `V14-R09` attempt cancel 释放连接与并发槽。
  3. **SSE 三层约束与 `openai_images_ccai.go` 符号去重（T09c）**：
     - 新增 `backend/internal/service/sse_transport_limits.go`（实现带真实 `cfg.Gateway.SSEQueueMaxBytes` / `SSEEventMaxBytes` / `SSEEventMaxLines` 配置的 `sseQueueBudget`、`sseEventLimits`、`newBoundedSSESplit`、`boundedSSELineReader`、`antigravitySSEConfig`）。
     - **编译防冲突必做动作**：同步删除 `backend/internal/service/openai_images_ccai.go:174-290` 中早先局部拷贝的无配置桩 `sseQueueBudget`、`newSSEQueueBudget`、`sseEventLimits`、`newSSEEventLimits`、`boundedSSELineReader`、`newBoundedSSELineReader`，让同文件第 `292` 行起的 `normalizeCodexImagesResponse` 直接无缝复用 `sse_transport_limits.go` 中的正式定义！
     - 单项权重 `weight(size) = min(int64(size), b.limit)`，使超过 `8 MiB` 但不超过 `500 MiB`（`gateway.max_line_size`）的单行大内联图片可独占队列通过而不被死锁或误拒；dequeue 与 context 取消立即唤醒并释放额度。
     - 将 Grok 预过滤（`openai_gateway_grok_sse_filter.go`、`openai_gateway_grok_tool_protocol.go`、`openai_gateway_grok.go`）、Anthropic native pump（`openai_gateway_anthropic_native_pump.go:40` 及三路调用点 `gateway_forward_as_chat_completions.go:253`、`gateway_forward_as_responses.go:367`、`gateway_forward_compat_stream.go:75`）、Antigravity 流（`antigravity_gateway_service.go:3325,3535`、`antigravity_gateway_compat_stream.go`）、Anthropic/OpenAI 网关流（`gateway_service.go:6350,8797`、`openai_gateway_service.go:5956,7368`、`openai_gateway_chat_completions.go`、`openai_gateway_messages.go`、`openai_gateway_cc_pipeline.go`、`openai_images.go`、`openai_images_responses.go`、`openai_sse_data.go`、`openai_ws_http_bridge.go`）全部接入统一行/事件/队列约束。
  4. **流真实终态收尾与 `apicompat` 累积器改造（T09d）**：
     - `gateway_forward_compat_stream.go` 等兼容流显式跟踪 `readErr`/`upstreamErr`，仅在无错误且收到上游真实终态时发出 `completed`/`[DONE]`；Images raw passthrough 在事件空行分隔符前有界缓冲当前事件，越界丢弃该未完成事件并写 `response_too_large` 错误，绝不补发 `completed`；客户端断连后只继续解析 usage，停止累积转换文本/工具输出。
     - 新增 `backend/internal/pkg/apicompat/stream_string_buffer.go`（`appendStreamString`/indexed/bytes accumulator），改造 `anthropic_to_responses_response.go`、`chatcompletions_anthropic_bridge.go`、`chatcompletions_responses_bridge.go`、`responses_to_anthropic.go`、`responses_to_chatcompletions.go` 消除每 delta 整串分配；保留 seed/replacement（含显式空串）覆盖语义，不池化或浅拷贝 `strings.Builder`，已借出快照字符串不被后续 delta 篡改。
  5. **三类会话缓存统一 `sessionMemoryCache`（T09e-1）**：
     - 新增 `backend/internal/service/session_memory_cache.go`：统一 map + 双向链表 LRU + prefix hash 索引，每类默认上限 `16384` 条、`32 MiB`（每条固定计 `512` 字节结构开销 + `len(key)+len(val)`），写入克隆 `strings.Clone` 切断大请求底层数组引用，hash 命中后完整比对 namespace 与 key；Load 与最长前缀查询均校验 TTL；非空时最多每分钟后台 sweep 一次，空缓存停止 timer，`Close()` 幂等停 timer。
     - 将 `backend/internal/service/digest_session_store.go:22`（5 分钟 TTL）、`backend/internal/service/openai_messages_continuation.go:16,161,192` 与 `backend/internal/service/openai_messages_digest_session.go:12,47,75` 统一迁入该缓存。
  6. **异步 usage 快照隔离、有界通知池、quota 内联直写与 Wire 关停（T09e-2）**：
     - 排查所有网关 handler 的异步 usage 入队调用，入队前提取不可变值快照（model/routing/logging/billing），新增 AST 静态边界单测 `usage_record_async_boundary_test.go` 与 `gin.Engine.HandleContext` 复用单测 `usage_record_context_reuse_test.go` 禁止异步闭包捕获 `*gin.Context` 或 `ResponseWriter`。
     - 新增 `backend/internal/service/billing_notification_worker.go`（`4` workers / `128` 队列 / `30s` 任务超时），改造 `backend/internal/service/balance_notify_service.go:64` 与 `backend/internal/service/gateway_service.go:10173`（消除 `go notifyAccountQuota` 野 goroutine）：过载 `TrySubmit` 失败累加 `dropped_total` 并按 5 秒节流打日志；财务扣费主链路不经过此丢弃执行器。
     - 改造 `backend/internal/service/gateway_service.go:10126-10150`：当 `!deps.billingCacheService.captureQuotaUsage(...)`（quota flusher 关闭）时，删除第 `10134` 行 `go func()` 野 goroutine，直接在当前 usage worker 任务内以 `context.WithoutCancel(ctx)` + `5 * time.Second` timeout 同步调用 `IncrementUsageWithReset`，失败累加 `userPlatformQuotaDBIncrErrorTotal` 并记录 `ALERT` 日志。
     - 更新 `backend/cmd/server/wire.go` 的 `provideCleanup` 注入 `DigestSessionStore.Close()` 与 `BalanceNotifyService.Stop()`，重新生成 `backend/cmd/server/wire_gen.go` 并通过 `wire_gen_test.go`；同步更新 `deploy/config.example.yaml`、新建 `deploy/EDGE_SECURITY.md` 与 `docs/agent-resource-safety.md`。

### 3.11 V14-R11 OpenAI Responses 图片输出真实结果计数
- **`main` 现状**：`backend/internal/service/image_output_accounting.go:97-115`（`addDataArray`）未过滤非对象或无 `url`/`b64_json` 项；第 `147` 行（`addImageOutputItem`）写有 `if result == "" && itemType != "image_generation.completed" { return }`，放行了无载荷的 `image_generation.completed`。
- **落地方案（`0da1fe28efd4b539181864692ea02b5320862a20`）**：
  - 在 `backend/internal/service/image_output_accounting.go:97-115` 的 `addDataArray` 中：遍历 `items`，仅当 `item.IsObject()` 且 `strings.TrimSpace(item.Get("url").String()) != "" || strings.TrimSpace(item.Get("b64_json").String()) != ""` 时才执行 `imageCount++` 并收集非空 `size`，最后以 `imageCount` 更新 `c.maxDataCount`（若 `len(sizes) > 0` 更新 `c.dataSizes`）。
  - 在第 `147` 行 `addImageOutputItem` 中：将 `if result == "" && itemType != "image_generation.completed"` 改为 `if result == "" { return }`，使所有无真实 `result`/`b64_json`/`url` 的 output 项一律跳过计数；保留 `partial_image` 过滤、`id -> call_id -> SHA-256(result)` 去重键、`seenSizes`/`seenOrder`/`dataSizes` 合成与本地 Codex 图片下载扩展。
  - 全量移植 `backend/internal/service/image_output_accounting_test.go`，并跑非流式 JSON、SSE、WS 及纯文本 token 计费回归测试。

## 4. 数据库迁移

**无迁移。** 本版全部 11 项需求均为后端代码、前端视图安全过滤、配置项、Go 依赖与测试改动，不新增、不修改任何 `backend/migrations/*.sql` 文件，亦不触碰已上线迁移 SHA256 校验记录。本版预留迁移区间（四百三十号段）保持全部留空。

## 5. 配置与开关

| 配置键（YAML / 环境变量） | `main` 现状 | V14 默认值与合法范围 | 归属需求与说明 |
|---|---|---|---|
| `gateway.request_body_read_timeout_seconds` / `GATEWAY_REQUEST_BODY_READ_TIMEOUT_SECONDS` | 无（局部硬编码 30s） | 默认 `120` 秒，`0` 关闭，校验 `0–3600` | `V14-R02` + `V14-R10`（锚定上游合并提交 `fdfadb2442`，取代废弃的 `server.request_body_idle_timeout`）；约束单次 socket `Read` 无字节停滞时长，不限长上传总时长 |
| `gateway.downstream_write_timeout_seconds` / `GATEWAY_DOWNSTREAM_WRITE_TIMEOUT_SECONDS` | 无 | 默认 `120` 秒，`0` 关闭，校验 `0–3600` | `V14-R10`；约束下游单次 `Write`/`Flush` 阻塞时长，不限长 SSE 总时长 |
| `gateway.request_body_memory_budget_bytes` / `GATEWAY_REQUEST_BODY_MEMORY_BUDGET_BYTES` | 无 | 未配置且环境变量为空时取 `max(内存上限/4, 1 GiB)`；显式值（含 `0` 关闭）优先，校验 `>= 0` | `V14-R10`（建立配置与预算器）+ `V14-R04`（升级为物理 RAM / cgroup v1&v2 / `GOMEMLIMIT` 自动 sizing） |
| `gateway.sse_queue_max_bytes` / `GATEWAY_SSE_QUEUE_MAX_BYTES` | 无 | 默认 `8 MiB`（`8388608`），校验 `>= 0` | `V14-R10`；按队列实际 payload 字节限流，超 `8 MiB` 的大内联图片单行允许独占队列通过 |
| `gateway.sse_event_max_bytes` / `GATEWAY_SSE_EVENT_MAX_BYTES` | 无 | 默认 `0`（继承 `gateway.max_line_size`），校验 `>= 0` | `V14-R10`；单个完整 SSE 事件累计字节上限 |
| `gateway.sse_event_max_lines` / `GATEWAY_SSE_EVENT_MAX_LINES` | 无 | 默认 `4096` 行，校验 `>= 0` | `V14-R10`；单个完整 SSE 事件最多允许的非空行数，空行复位 |
| `gateway.max_line_size` / `GATEWAY_MAX_LINE_SIZE` | `500 MiB` | 保持 `500 MiB` 不变 | `V14-R03` + `V14-R10`；大内联图片兼容硬上限，严禁因 `8 MiB` 队列被隐式降标 |

## 6. 接口契约、权限与 i18n 门禁

| 维度 / 接口 | 契约变化与门禁要求 |
|---|---|
| 刷新令牌轮换接口 | 并发提交同一旧刷新令牌仅 1 个请求返回 `200` 新令牌对，其余返回 `401` 无效刷新令牌；Redis 故障返回服务端不可用错误且零签发 |
| 全网关请求体读取入口（含 V11 Grok Voice 与 Composite 合成路由） | 单次读停滞超时返回 `408`（Google `v1beta`/`cachedContents` 返回 `{"error":{"code":408,"status":"DEADLINE_EXCEEDED",...}}`）；客户端断开记 `499`；单请求超限返回 `413`（保留本地文案 `上传的图片太大，请压缩上传的图片`）；实例缓冲预算耗尽返回 `503` + `Retry-After` 头；截断/编码错误返回 `400` |
| OpenAI/Anthropic 与 Google API Key 鉴权中间件 | 非法 UTF-8 API Key 零查库直接返回 `401`；查询期间客户端断开返回 `499`；真实仓储故障记录错误原因日志后返回 `500` |
| 分页列表接口 | 通用 `ParsePagination`/`Offset()` 入口对极大页码饱和钳制返回空页与合法元数据（不 `500`）；`securityaudit/prompt_handler.go` 与 `ops_dashboard_handler.go` 越界明确返回 `400` |
| 管理端系统设置与前端站点展示 | `PUT /api/v1/admin/settings` 对非空且非 `http/https` 的 `doc_url` 返回 `400`；HTML `<title>`、验证码邮件、重置密码邮件与测试邮件中的 `site_name` 均做 HTML 转义；前端 `AppHeader`/`HomeView`/`KeyUsageView` 对 `doc_url` 统一应用 `sanitizeUrl` |
| 上游流式与非流式响应出口 | Bedrock 异常帧、Gemini/Antigravity/OpenAI/Anthropic/Grok 超长 SSE 行或中途截断一律走原协议错误出口，严禁伪造 `completed` 或 `[DONE]` |
| OpenAI Responses 计费口径 | `/v1/responses`（JSON/SSE/WS）仅在 `data[]` 含非空 `url`/`b64_json` 或 `output` 项含非空 `result`/`b64_json`/`url` 时计图片张数，纯文本或空完成事件按 token 计费 |
| V08 管理员权限与前端 5 语言包门禁 | **0 新增 `/api/v1/admin/*` 路由**，`backend/internal/pkg/adminaccess/catalog.go` 与 `apiKeyAuthSnapshotVersion = 24` 均保持不变；前端 **0 新增 i18n 键**，合入前后必须通过 `pnpm --dir frontend check:i18n` |

## 7. 测试方案

- **刷新令牌原子轮换（`V14-R01`）**：移植 `refresh_token_cache_test.go`、`auth_service_refresh_race_test.go`，跑 `go test -tags unit -race ./internal/repository/... ./internal/service/... ./internal/handler/... ./internal/server/middleware/...` 覆盖并发轮换、旧令牌重放、Redis 故障失败关闭与 7 处测试桩编译/行为校验。
- **请求体读取与鉴权分类（`V14-R02`）**：移植 `request_body_read_timeout_test.go`、`body_read_error_test.go`、`request_body_read_log_test.go`、`api_key_auth_test.go`、`api_key_service_cache_test.go`，覆盖 HTTP/1（验证读超时不被 `ctx.Err()` 误判为 499）、HTTP/2（h2c）、持续慢速有字节上传 > 超时阈值不被误杀、Google `DEADLINE_EXCEEDED`、V11 Grok Voice（`grok_audio_body_test.go` 413 中文提示不回退）、V11 Composite 合成路由、multipart 上传（`request_body_read_multipart_test.go`）、非法 UTF-8 Key 零查库 `401` 与鉴权期断连 `499`。
- **上游有界读取（`V14-R03`）**：移植/更新 `bedrock_stream_test.go`、`gemini_sse_line_limit_test.go`、`gemini_native_response_signal_test.go`，覆盖 Bedrock 超限/段长矛盾帧、Gemini 四条流超长无换行 SSE 行（断言零残段下发）、正常 CRLF/EOF 末行与 Antigravity `ForwardUpstream` 超限非流式响应。
- **请求体预算、孤儿预检与自动 sizing（`V14-R04`）**：移植 `openai_request_body_memory_test.go`、`gateway_cache_control_paths_test.go`、`gateway_request_reuse_test.go`、`openai_request_patches_test.go`、`openai_request_patches_benchmark_test.go`、`openai_responses_orphan_precheck_test.go`（含 `2273a5d63f` 零分配隔离用例，验证疑似孤儿输出回退清洗而非 4xx 拒绝）及 `pkg/sysutil/memory_test.go`（覆盖 RAM/cgroup v1&v2/`GOMEMLIMIT`、显式 `0`/空环境变量优先级及 `os.Root` 符号链接逃逸阻断）。
- **分页与站点配置 XSS（`V14-R05`、`V14-R06`）**：跑 `pagination_test.go`、`response_test.go`、`repository/pagination_test.go`、`service/pagination_test.go`、`prompt_handler_test.go`、`admin_helpers_test.go`；跑 `embed_test.go`、`email_html_escape_test.go`、设置保存 `doc_url` 协议白名单单测、前端 `pnpm --dir frontend test:unit`（`docUrlSanitization.spec.ts`）、`pnpm --dir frontend check:i18n` 与浏览器渲染验证。
- **依赖升级与漏洞扫描（`V14-R07`、`V14-R08`）**：跑 Redis 连接池/并发/WS Ingress/消息队列 `-race` 回归、Seedance 回归（`seedace_video_service_test.go`）、全量后端构建与单测，并实际执行 `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` 留存真实扫描报告。
- **上游生命周期与网关资源防护（`V14-R09`、`V14-R10`）**：移植 `http_upstream_body_lifecycle_test.go`、`http_upstream_billing_lifecycle_test.go`、`http_upstream_drain_test.go`、`openai_gateway_chat_completions_cancellation_test.go`、`read_timeout_test.go`、`write_timeout_test.go`、`upstream_drain_test.go`、`request_body_memory_test.go`、`sse_transport_limits_test.go`、`sse_large_image_compat_test.go`（500 MiB 大图独占 8 MiB 队列）、`openai_images_stream_limit_error_test.go`、`grok_sse_transport_config_test.go`、`stream_accumulation_memory_test.go`、`session_memory_cache_test.go`、`billing_notification_worker_test.go`、`gateway_usage_quota_worker_test.go`、`gateway_request_scalar_memory_test.go`、`usage_record_async_boundary_test.go`（AST 禁捕获 `*gin.Context`）与 `usage_record_context_reuse_test.go`，跑 `-race` 与 size-scaling benchmark（区分总分配量下降与进程 retained heap/RSS）。
- **图片真实结果计数（`V14-R11`）**：全量移植 `image_output_accounting_test.go`，覆盖纯文本、空 `data`、标量/无 URL 对象 `data`、无载荷 `image_generation.completed`、真实多图/尺寸、`partial_image` 过滤、ID/hash 去重及 JSON/SSE/WS 三协议与本地 Codex 图片下载扩展回归。

## 8. 发布与回滚

- **发布准备**：从最新 `main` 切分支按 Wave 0 → Wave 3 合入并全部通过第 7 节门禁与真实 `govulncheck` 后，按仓库标准发布流水线发布；预发与灰度阶段重点核查默认自动 sizing 计算出的 `gateway.request_body_memory_budget_bytes` 启动日志、长上传/长 SSE 稳定性与 `503` 比例。
- **快速配置降级开关（无需回滚二进制）**：若线上突发非预期超时或内存预算过紧，可通过配置热调整/重启将 `gateway.request_body_read_timeout_seconds: 0`、`gateway.downstream_write_timeout_seconds: 0` 或 `gateway.request_body_memory_budget_bytes: 0` 临时关闭对应门禁定位问题。
- **版本回滚**：本版 **0 数据库迁移**，二进制可随时直接切回上一发布版本并同步回退新增配置键；`V14-R01` 回滚仅影响回滚瞬间的在途刷新请求；若单独回滚 `V14-R08` 依赖升级提交，必须按提交粒度独立回退，严禁连带回退 `V14-R01`–`R07`、`R09`–`R11` 的代码安全修复。

## 9. 风险与缓解

| 风险 | 影响 | 缓解措施 |
|---|---|---|
| Redis 故障或测试桩空实现掩盖失败关闭 | 旧刷新令牌在 Redis 异常时仍被换出新会话 | Lua 原子消费报错一律失败关闭拒绝签发；7 处测试桩均实现有状态单次消费与错误注入校验 |
| HTTP/1 读 deadline 触发请求 `ctx` 取消导致 `408` 被误报为 `499` | 慢攻击/停滞上传在日志与监控中被当成客户端正常断连 | 严格按 `fdfadb2442` 先判底层读超时错误再判 `ctx.Err()`，并在 HTTP/1 与 h2c 双协议实测断言 `408` |
| 盲目移植上游文件导致 `openai_images_ccai.go` 重定义编译失败或冲掉本地 413 中文提示/multipart 豁免 | 编译断裂或破坏现有 Grok Voice / 图片上传业务 | 在 `V14-T09` 显式清理 `openai_images_ccai.go:177-290` 局部桩；在 `V14-T02`/`T09` 硬断言保留 `RequestBodyTooLargeClientMessage`、multipart JSON 豁免、`V03-R11` 与 `ops_request_body_diagnostics` |
| V11 Composite 合成路由预读后下游二次扣减内存预算 | Composite 分组请求实际占用双倍内存预算，大请求易误报 `503` | `gateway_composite_routing.go:77,132` 统一改用 `pkghttputil.NewPrereadBody(data)` 借用已扣费缓冲 |
| 将孤儿工具输出预检误实现为 4xx 拒绝 | 直接打断 Codex CLI 续写及 V13-R24/R26 委托工具流 | 明确锁定 `openAIResponsesInputMayNeedOrphanCleanup` 仅做零分配 no-op 快速跳过，疑似项 100% 委托既有 `sanitizeOpenAIResponsesOrphanToolOutputsBody` |
| 多账号换号重试或异步图片任务泄漏内存预算 | 实例预算随运行时间单向枯竭，后续请求大面积 `503` | 每次补丁尝试独立 scope 结算释放，异步图片任务 `DetachRequestBodyMemory` 唯一所有权并在 `defer` 释放，跑高并发 `-race` 验证归零 |
| `go-redis v9.22.0` 升级漏改 V12 新增 `ZRangeByScore` 或本机缺 `govulncheck` 假绿灯 | CI `staticcheck (SA1019)` 失败或带未扫描漏洞上线 | 锁定全部 3 处 `ZRangeByScore` 迁移；强制使用 `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` 产出真实扫描报告方可准出 |
| `Close()` 持 `readMu` 调 `cancel()` 造成死锁，或取消父 `ctx` 打断换号与计费 | 连接池挂死或上游报错后无法 failover/落账 | `cancelOnCloseBody.Close` 严格锁外先 `cancel()`、等待 `Read` 退出后再持 `readMu` 关闭底层 body，且仅派生子 attempt ctx |
| `8 MiB` SSE 队列误拒 `500 MiB` 大内联图片，或异常断流伪造 `[DONE]`/`completed` | 大图生图失败，或客户端把截断响应当完整结果缓存 | 单项权重上限钳制为队列上限允许大图独占通过；所有非真实终态严格走原协议错误出口 |
| 图片输出按 `len(data)` 或无载荷 `completed` 计数 | 纯文本 `/v1/responses` 请求被误扣高额图片费 | `data[]` 强制校验对象及非空 `url`/`b64_json`，所有 `output` 项强制校验非空 `result`/`b64_json`/`url` |
