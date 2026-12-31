# V14（v0.5.2）安全与资源防护增量 任务卡

所有任务卡均以当前最新 `main`（`92ae9c292` / `chore(release): v0.3.32`，V01–V13 均已合入）为唯一代码起点，从 `main` 切独立开发分支与隔离工作树实施。严格遵守：
1. **0 数据库迁移**：严禁新增或修改 `backend/migrations/` 下任何文件（`430–439` 留空）。
2. **上游真实拓扑与串行依赖防冲突**：`V14-T09`（`457602c8fc`）率先创建 `body_budget.go` 与 `sse_transport_limits.go` 基座，`V14-T03` 与 `V14-T04` 必须在 `V14-T09` 完成后实施；涉及 `backend/go.mod` 的三张卡按 `V14-T06` → `V14-T07` → `V14-T04` 串行依赖，杜绝 `go.mod`/`go.sum` 合并冲突。
3. **前后分离严格顺序**：`V14-R06` 拆为后端卡 `V14-T05` 与前端卡 `V14-T11`，必须先完成 `V14-T05` 并经独立 Code Review 合入冻结契约后，再派发 `V14-T11` 前端任务。

## 依赖总表

| 任务 | 标题 | 关联需求 | 类型 | 依赖 | 工作量 |
|---|---|---|---|---|---|
| V14-T01 | 刷新令牌 Lua 原子消费与全量测试桩同步 | V14-R01 | 后端 + 测试 | 无 | S |
| V14-T02 | 请求体单次读超时、全入口错误分类与鉴权错误口径 | V14-R02 | 后端 + 配置 + 测试 | 无 | M |
| V14-T03 | Bedrock 帧前置验长与 Gemini/Antigravity 有界读取 | V14-R03 | 后端 + 测试 | V14-T09 | M |
| V14-T04 | 请求体内存预算增强、孤儿零分配预检与容器自动 sizing | V14-R04 | 后端 + 依赖 + 配置 + 测试 | V14-T07, V14-T09 | L |
| V14-T05 | 分页防溢出、后端站点名称 HTML 转义与 `doc_url` 保存校验 | V14-R05, V14-R06 | 后端 + 测试 | 无 | M |
| V14-T06 | `go-redis v9.22.0` 升级与 3 处 `ZRangeByScore` 迁移 | V14-R07 | 后端 + 依赖 + 测试 | 无 | S |
| V14-T07 | Go 依赖安全升级、Seedance lint 核验与真实 `govulncheck` | V14-R08 | 后端 + 依赖 + 测试 | V14-T06 | M |
| V14-T08 | 上游响应关闭前取消 attempt 与 Chat 流式取消生命周期 | V14-R09 | 后端 + 测试 | 无 | M |
| V14-T09 | 网关内存预算基座、写超时/drain、SSE 约束、缓存与后台所有权 | V14-R10 | 后端 + 配置 + 部署说明 + 测试 | V14-T02, V14-T08 | L |
| V14-T10 | OpenAI Responses 图片输出真实结果计数修复 | V14-R11 | 后端 + 测试 | 无 | S |
| V14-T11 | 前端三视图 `doc_url` 统一 `sanitizeUrl` 与 XSS 回归 | V14-R06 | 前端 + 测试 | V14-T05 | S |
| V14-T12 | 全量竞态、漏洞扫描、5 语言包 i18n 与跨版本工程门禁总验 | V14-R01–V14-R11 | 测试 + 工程门禁 | V14-T01–V14-T11 | M |

## V14-T01 刷新令牌 Lua 原子消费与全量测试桩同步
- 关联需求：V14-R01
- 类型：后端 + 测试
- 依赖：无
- 工作量：S
- 上游参考：`7122efee94`
- 改动文件：
  - `backend/internal/service/refresh_token_cache.go:35`：接口新增 `ConsumeRefreshToken(ctx context.Context, tokenHash string) (*RefreshTokenData, error)`。
  - `backend/internal/repository/refresh_token_cache.go:52-72`：使用 Redis Lua 脚本单次原子 `GET+DEL` 实现 `ConsumeRefreshToken`。
  - `backend/internal/service/auth_service.go:1728-1786`：签发新令牌前必须先赢得 `ConsumeRefreshToken`，未命中返回 `ErrRefreshTokenInvalid`，Redis 报错失败关闭，删除事后非原子 `DeleteRefreshToken`。
  - 全量 7 处测试桩：`backend/internal/handler/auth_oauth_pending_flow_test.go:2646`、`backend/internal/handler/auth_wechat_oauth_test.go:1502`、`backend/internal/handler/user_handler_test.go:427`、`backend/internal/service/auth_service_email_bind_test.go:943`、`backend/internal/service/auth_service_register_test.go:128`、`backend/internal/server/middleware/session_binding_test.go:144`、`backend/internal/service/session_binding_test.go:29`；新增 `backend/internal/repository/refresh_token_cache_test.go`、`backend/internal/service/auth_service_refresh_race_test.go`。
- 实施步骤：
  1. 扩展 `RefreshTokenCache` 接口并以 Redis Lua 脚本实现原子读取与删除，处理 `redis.Nil` → `ErrRefreshTokenNotFound` 与 JSON 反序列化错误。
  2. 修改 `AuthService` 刷新轮换流程为先原子消费再签发，确保 Redis 故障直接失败关闭。
  3. 同步更新 `main` 全部 7 处测试桩（含 V08/V10 新增的两处 `session_binding_test.go`），在桩内用互斥锁实现真实单次消费与错误注入，移植并发竞态与重放单测。
- 完成条件：通过 V14-AC01；`go test -tags unit -race ./internal/repository/... ./internal/service/... ./internal/handler/... ./internal/server/middleware/...` 全绿。
- 风险与注意：严禁在测试桩中写 `return nil, nil` 空实现掩盖失败关闭；0 迁移；不回填 `v0.3.9`。

## V14-T02 请求体单次读超时、全入口错误分类与鉴权错误口径
- 关联需求：V14-R02
- 类型：后端 + 配置 + 测试
- 依赖：无
- 工作量：M
- 上游参考：`3425ba3663`、`f10a45c030`、`fdfadb2442`（并行分支合并终态）
- 改动文件：
  - `backend/internal/config/config.go:1026`、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`（新增）：新增 `gateway.request_body_read_timeout_seconds`（默认 `120` 秒，`0` 关闭，校验 `0–3600`；不引入已废止的 `server.request_body_idle_timeout`）。
  - `backend/internal/pkg/httputil/read_timeout.go`（新增）、`backend/internal/pkg/httputil/body_read_error.go`（新增）、`backend/internal/pkg/httputil/body.go:59,108`、`backend/internal/server/http.go:114`、`backend/internal/server/middleware/request_body_read_failure.go`（新增）。
  - `backend/internal/pkg/googleapi/status.go`、`backend/internal/handler/request_body_read.go:26`、`backend/internal/handler/request_body_read_log.go:19`、`backend/internal/handler/request_body_limit.go`。
  - 全部 15 个网关读取 Handler：`backend/internal/handler/{gateway_handler,gateway_handler_chat_completions,gateway_handler_responses,gateway_systemone,gemini_cached_contents_handler,gemini_v1beta_handler,grok_audio,grok_media,image_task_handler,openai_alpha_search,openai_chat_completions,openai_embeddings,openai_gateway_count_tokens,openai_gateway_handler,openai_images}.go` 及 V11 合成路由 `backend/internal/server/routes/gateway_composite_routing.go:36,102`。
  - 鉴权链路：`backend/internal/service/api_key_service.go:800`、`backend/internal/server/middleware/api_key_auth.go:91`、`backend/internal/server/middleware/api_key_auth_google.go:51`。
  - 新增/更新单测：`backend/internal/server/request_body_read_timeout_test.go`、`backend/internal/pkg/httputil/body_read_error_test.go`、`backend/internal/pkg/httputil/read_timeout_test.go`、`backend/internal/handler/request_body_read_log_test.go`、`backend/internal/server/middleware/api_key_auth_test.go`、`backend/internal/service/api_key_service_cache_test.go`。
- 实施步骤：
  1. 按 `fdfadb2442` 合并终态实现 `WithBodyReadTimeout`（HTTP/2 仅 `Read` 期间设 deadline，HTTP/1 未读尽前保持 deadline 防自动 drain 挂死）与 `DescribeRequestBodyReadFailure`（**先判底层读超时 `408` 再判 `ctx.Err()`**，并在 client-gone 分支放行读超时）。
  2. 补齐 6 个未接入 Handler 与 `gateway_composite_routing.go` 的统一错误分类及无 payload 8 字段告警日志；在 `googleapi/status.go` 映射 `408 -> DEADLINE_EXCEEDED`。
  3. 严格保留本地 `RequestBodyTooLargeClientMessage`（`上传的图片太大，请压缩上传的图片`）、`requestHasJSONContentType` multipart 豁免、`CaptureRequestedReasoningEffort` 与 `ops_request_body_diagnostics`。
  4. 在 `APIKeyService.GetByKey` 前置拦截非法 UTF-8 Key 返回 `ErrAPIKeyNotFound`（`401`）；两套鉴权中间件在请求上下文已断开时返回 `499`，真实仓储错误记录原因后返回 `500`。
- 完成条件：通过 V14-AC02、V14-AC03；`grok_audio_body_test.go` 与 `request_body_read_multipart_test.go` 零回退通过。
- 风险与注意：严禁把 `120` 秒单次读超时实现为整个上传的总 deadline；日志与响应中严禁泄露请求体内容或原始 socket IP。

## V14-T03 Bedrock 帧前置验长与 Gemini/Antigravity 有界读取
- 关联需求：V14-R03
- 类型：后端 + 测试
- 依赖：V14-T09
- 工作量：M
- 上游参考：`a0b058a9e9`、`d446c4a6bb`
- 改动文件：
  - `backend/internal/service/bedrock_stream.go:251-294`、`backend/internal/service/bedrock_stream_test.go`。
  - `backend/internal/service/sse_transport_limits.go`（在 `V14-T09` 新增基础上补齐 Gemini/Antigravity 辅助接线）。
  - `backend/internal/service/gemini_messages_compat_service.go:2808,3101,3121,3464`、`backend/internal/service/gemini_chat_completions_compat_service.go:661`、`backend/internal/service/gemini_native_response_signal_test.go`、`backend/internal/service/gemini_sse_line_limit_test.go`。
  - `backend/internal/service/antigravity_gateway_service.go:4695,4807`（`ForwardUpstream` 非流式读取）。
- 实施步骤：
  1. 在 `bedrockEventStreamDecoder.Decode` 的 `make([]byte, remaining)` 前校验总长、头部上限 `128 KiB`、载荷上限 `16 MiB` 及 `headersLength <= totalLength - 16`。
  2. 将 Gemini 原生流、Messages 兼容流、Chat Completions 兼容流与 `collectGeminiSSE` 全部切换至 `newBoundedSSELineReader`，超长行直接报错终止且不写出残段。
  3. 将 `AntigravityGatewayService.ForwardUpstream` 非流式 `io.ReadAll(resp.Body)` 替换为 `ReadUpstreamResponseBody` 有界读取，并移植全部边界与正常 EOF 单测。
- 完成条件：通过 V14-AC04；Bedrock/Gemini/Antigravity 单元测试与 `-race` 回归全绿。
- 风险与注意：必须在 `V14-T09` 落地 `sse_transport_limits.go` 后实施；不能依赖 Gin panic recovery 掩盖解码器越界切片。

## V14-T04 请求体内存预算增强、孤儿零分配预检与容器自动 sizing
- 关联需求：V14-R04
- 类型：后端 + 依赖 + 配置 + 测试
- 依赖：V14-T07, V14-T09
- 工作量：L
- 上游参考：`6c140b8976`、`957a83f32e`、`0853d16036`、`2273a5d63f`、`c004c962a7`、`03bd718abe`
- 改动文件：
  - `backend/go.mod`、`backend/go.sum`、`.gitignore`（引入 `github.com/MoeForge/moego v0.1.0-alpha.1`）。
  - `backend/internal/pkg/httputil/body_budget.go`（在 `V14-T09` 基座上扩展补丁 scope 与 `DetachRequestBodyMemory`）、`backend/internal/pkg/sysutil/memory.go`（新增）。
  - `backend/internal/config/config.go`、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`（在 `V14-T02`/`T09` 新增文档上补自动 sizing 章节）、`docs/moego-json-batching.md`（新增）。
  - `backend/internal/service/gateway_request.go:81`、`backend/internal/service/gateway_service.go:4943`、`backend/internal/service/openai_gateway_request_body.go`、`backend/internal/service/openai_gateway_service.go:3216,11076`、`backend/internal/service/openai_responses_orphan_precheck.go`（新增）。
  - `backend/internal/handler/openai_gateway_handler.go`、`backend/internal/handler/image_task_handler.go`。
  - 测试与基准：`backend/internal/handler/openai_request_body_memory_test.go`、`backend/internal/pkg/httputil/body_budget_test.go`、`backend/internal/pkg/sysutil/memory_test.go`、`backend/internal/service/{gateway_cache_control_paths_test,gateway_request_reuse_test,gateway_service_benchmark_test,openai_gateway_service_hotpath_test,openai_request_patches_test,openai_request_patches_benchmark_test,openai_responses_orphan_precheck_test,openai_responses_orphan_precheck_benchmark_test}.go`、`backend/internal/handler/image_task_handler_test.go`。
- 实施步骤：按 4 个可独立验证子批次顺序推进：
  1. **子批次 T04a（`6c140b8976` + `2273a5d63f`）**：引入 `moego` 批量原地 JSON 补丁与请求体重用，新增 `openAIResponsesInputMayNeedOrphanCleanup` 零分配快速跳过预检（返回 `true` 时完整委托既有 `sanitizeOpenAIResponsesOrphanToolOutputsBody`，绝不按 4xx 拒绝）及零分配隔离单测。
  2. **子批次 T04b（`957a83f32e`）**：为每次账号尝试补丁建立独立预留与按输出尺寸结算 scope，失败/换号立即释放上一轮缓冲，并确保复杂路径可回退至 `map[string]any`。
  3. **子批次 T04c（`0853d16036`）**：为异步图片任务接入 `DetachRequestBodyMemory` 唯一所有权转移与任务结束释放，提交期预算不足直接返回 `503 + Retry-After`。
  4. **子批次 T04d（`c004c962a7` + `03bd718abe`）**：实现 `os.Root` 挂载点隔离的 cgroup v1/v2 + 物理内存 + `GOMEMLIMIT` 检测，在未显式配置且环境变量为空时自动按 `max(limit/4, 1 GiB)` 计算预算并打印启动日志。
- 完成条件：通过 V14-AC05、V14-AC06；后端全量构建、`-tags unit -race` 单测、V13-R24/R26 续写回归与补丁/预检 benchmark 通过。
- 风险与注意：严禁将孤儿工具输出预检写成拒绝请求；串行排在 `V14-T07` 与 `V14-T09` 之后执行，避免 `go.mod` 与 `body_budget.go` 冲突。

## V14-T05 分页防溢出、后端站点名称 HTML 转义与 `doc_url` 保存校验
- 关联需求：V14-R05, V14-R06
- 类型：后端 + 测试
- 依赖：无
- 工作量：M
- 上游参考：`f965280489`、`9aa16c8c66`、`bfb827b879`（后端部分 + 保存期纵深校验）
- 改动文件：
  - 分页链路：`backend/internal/pkg/pagination/pagination.go:37`、`backend/internal/pkg/response/response.go:124,170`、`backend/internal/service/api_key_service.go:702-708`、`backend/internal/securityaudit/prompt_handler.go:84`、`backend/internal/handler/admin/ops_dashboard_handler.go:298`。
  - 站点名称转义与 `doc_url` 后端校验：`backend/internal/web/embed_on.go:294`（核验）与 `backend/internal/web/embed_test.go`、`backend/internal/service/email_service.go:478,666`、`backend/internal/handler/admin/setting_handler.go:3392,4064`。
  - 单测：`backend/internal/pkg/pagination/pagination_test.go`、`backend/internal/pkg/response/response_test.go`、`backend/internal/repository/pagination_test.go`、`backend/internal/service/pagination_test.go`、`backend/internal/securityaudit/prompt_handler_test.go`、`backend/internal/handler/admin/admin_helpers_test.go`、`backend/internal/service/email_html_escape_test.go`、`backend/internal/handler/admin/setting_handler_email_test.go`。
- 实施步骤：
  1. 按 `f965280489` → `9aa16c8c66` 实现 `PaginationParams.Offset()` 与 `ParsePagination` 的 `strconv.Atoi` 校验及 `math.MaxInt / limit` 饱和钳制，`api_key_service.go` 复用 `Offset()`；`prompt_handler.go` 与 `ops_dashboard_handler.go` 对溢出页码明确返回 `400`。
  2. 为 `email_service.go`（验证码邮件 `siteName`、重置密码邮件 `siteName`/`resetURL`）与 `setting_handler.go:4064`（`SendTestEmail` `<h1>`）补齐 `html.EscapeString`，并补齐 `embed_test.go` 与 `email_html_escape_test.go`。
  3. 在 `setting_handler.go` 系统设置保存入口校验非空 `doc_url` 必须为合法 `http`/`https` URL（含非空 Host），非法协议（`javascript:`/`data:` 等）返回 `400`，空串允许保存。
- 完成条件：通过 V14-AC07 及 V14-AC08 的后端部分；经独立 Code Review 合入后冻结设置接口契约，解锁前端卡 `V14-T11`。
- 风险与注意：邮件纯文本 `Subject` 不做 HTML 实体转义以免出现 `&amp;` 乱码；0 新增 `/api/v1/admin/*` 路由，不改 `adminaccess/catalog.go`。

## V14-T06 `go-redis v9.22.0` 升级与 3 处 `ZRangeByScore` 迁移
- 关联需求：V14-R07
- 类型：后端 + 依赖 + 测试
- 依赖：无
- 工作量：S
- 上游参考：`99eba19ffc`
- 改动文件：
  - `backend/go.mod`、`backend/go.sum`（`github.com/redis/go-redis/v9` 由 `v9.17.2` 升至 `v9.22.0`）。
  - `backend/internal/repository/concurrency_cache.go:987,1294`（含 V12 新增的 `wsIngressActiveIndexKey` 与 `spec.indexKey` 两处）。
  - `backend/internal/repository/user_msg_queue_cache.go:191`（`umqLockIndexKey`）。
- 实施步骤：
  1. 升级 `github.com/redis/go-redis/v9` 至 `v9.22.0` 并执行 `go mod tidy`。
  2. 将 `main` 全部 3 处 `ZRangeByScore` 统一迁移为参数完全等价的 `ZRangeArgs{Key: ..., Start: "-inf", Stop: ..., ByScore: true, Count: ...}`，确保 `staticcheck (SA1019)` 零告警。
  3. 运行刷新令牌、并发槽位（含 WS Ingress）、消息队列、限流与调度 Redis `-race` 回归测试。
- 完成条件：通过 V14-AC09；`git grep ZRangeByScore backend/` 结果为 0 处；相关包 `-race` 测试全绿。
- 风险与注意：严禁漏改 `concurrency_cache.go:987`（V12 新增点）；不改变任何 Redis 键名、TTL 或 Lua 脚本协议。

## V14-T07 Go 依赖安全升级、Seedance lint 核验与真实 `govulncheck`
- 关联需求：V14-R08
- 类型：后端 + 依赖 + 测试
- 依赖：V14-T06
- 工作量：M
- 上游参考：`ba5fa6a38f`、`611c30f04f`、`d099c06945`
- 改动文件：
  - `backend/go.mod`、`backend/go.sum`。
  - `backend/internal/service/seedace_video_service.go`（仅做 `go vet`/lint 静态校验，0 业务逻辑变更）。
- 实施步骤：
  1. 在 `V14-T06` 合入后升级 `github.com/imroc/req/v3`（`>= v3.59.0`）、`github.com/quic-go/quic-go`（`>= v0.60.0`）、`go.opentelemetry.io/otel*`（`>= v1.44.0`，`otelhttp >= v0.61.0`）与 `google.golang.org/grpc`（`>= v1.83.2`）；显式核对 `golang.org/x/image` 保持 `v0.45.0` 不降级，`go` 版本保持 `1.27.4`，执行 `go mod tidy`（不重生成 `ent`）。
  2. 执行 `go vet ./...` 与 `seedace_video_service_test.go` 回归，验证本地 Seedance 视频任务、计费、路由与财务证据完全不变。
  3. 使用 `go run golang.org/x/vuln/cmd/govulncheck@latest ./...`（或固定版本安装至隔离 `GOBIN`）在 `backend/` 下执行真实漏洞扫描并归档完整输出。
- 完成条件：通过 V14-AC10；`go list -m` 版本核验达标、后端全量单测与 `-race` 通过，且拥有真实 `govulncheck` 完成证据。
- 风险与注意：若 `govulncheck` 因环境/网络原因未执行完成，必须如实标记阻塞，严禁跳过扫描直接宣称通过。

## V14-T08 上游响应关闭前取消 attempt 与 Chat 流式取消生命周期
- 关联需求：V14-R09
- 类型：后端 + 测试
- 依赖：无
- 工作量：M
- 上游参考：`3fdd54ca12433a53666f1a58de1ae6bcaa886b0f`、`be4ab92b2bdcd3e27fbe819546665dd15723912e`（台账 `V01-R26` 归属提交）
- 改动文件：
  - `backend/internal/repository/http_upstream.go:199`（`Do`、`DoWithTLS`、`doUpstreamRequest`、`cancelOnCloseBody`）。
  - `backend/internal/service/openai_gateway_chat_completions.go`（`forwardAsChatCompletions` 流式 detached upstream 关闭前取消）。
  - 新增测试：`backend/internal/repository/http_upstream_body_lifecycle_test.go`、`backend/internal/repository/http_upstream_billing_lifecycle_test.go`、`backend/internal/service/openai_gateway_chat_completions_cancellation_test.go`。
- 实施步骤：
  1. 在 `http_upstream.go` 实现 `doUpstreamRequest`：每次 attempt 派生独立 `context.WithCancel(req.Context())`，发送失败立即 `cancel()`，发送成功先 `decompressResponseBody` 再包入 `cancelOnCloseBody`，让 `Do` 与 `DoWithTLS` 共用同一生命周期。
  2. 严格按“锁外先 `cancel()` 等 `Read` 退出 → 再持 `readMu` 置 `closed=true` 并关底层 body、`sync.Once` 保存首错、关后 `Read` 返回 `http.ErrBodyReadAfterClose`”实现 `cancelOnCloseBody`。
  3. 同步在 `openai_gateway_chat_completions.go` 流式转发路径落实关闭 `resp.Body` 前先行取消 detached upstream context（`be4ab92b2b`），并移植三套并发/连接复用/计费不中断测试。
- 完成条件：通过 V14-AC11；普通与压缩响应在提前关闭、并发 `Read`/`Close`、完整消费下均可复用 HTTP/1 连接且不取消调用方父 `ctx`。
- 风险与注意：`Close()` 调用 `cancel()` 时严禁持有 `readMu`（否则与阻塞 `Read` 死锁）；严禁取消父 `ctx` 破坏换号重试与计费。

## V14-T09 网关内存预算基座、写超时/drain、SSE 约束、缓存与后台所有权
- 关联需求：V14-R10
- 类型：后端 + 配置 + 部署说明 + 测试
- 依赖：V14-T02, V14-T08
- 工作量：L
- 上游参考：`457602c8fc07112fb6e38642adea88a61d7c9759`
- 改动文件：
  - 配置、路由与 DI：`.gitignore`、`backend/cmd/server/{wire,wire_gen,wire_gen_test}.go`、`backend/internal/config/{config,config_test}.go`、`backend/internal/server/http.go:114`、`backend/internal/server/middleware/request_body_limit.go:33`、`backend/internal/server/middleware/request_body_memory.go`（新增）、`backend/internal/server/routes/{gateway,gateway_composite_routing}.go`、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`（更新）、`docs/agent-resource-safety.md`（新增）。
  - `httputil` 与 `http_upstream`：`backend/internal/pkg/httputil/body.go:23,48,59`、`backend/internal/pkg/httputil/{body_budget,write_timeout,upstream_drain}.go`（均新增，复用 `V14-T02` 的 `read_timeout.go`）、`backend/internal/repository/http_upstream.go`。
  - `apicompat` 累积器：`backend/internal/pkg/apicompat/stream_string_buffer.go`（新增）、`backend/internal/pkg/apicompat/{anthropic_to_responses_response,chatcompletions_anthropic_bridge,chatcompletions_responses_bridge,responses_to_anthropic,responses_to_chatcompletions}.go`。
  - SSE、流收尾、缓存与后台任务：`backend/internal/service/{sse_transport_limits,session_memory_cache,billing_notification_worker}.go`（均新增）、`backend/internal/service/openai_images_ccai.go:177-290`（删除重复 SSE 局部桩）、`backend/internal/service/{antigravity_gateway_compat_stream,antigravity_gateway_service,balance_notify_service,bedrock_stream,billing_cache_service,digest_session_store,gateway_forward_as_chat_completions,gateway_forward_as_responses,gateway_forward_compat_stream,gateway_request,gateway_service,openai_gateway_anthropic_native_pump,openai_gateway_cc_pipeline,openai_gateway_chat_completions,openai_gateway_grok,openai_gateway_grok_sse_filter,openai_gateway_grok_tool_protocol,openai_gateway_messages,openai_gateway_service,openai_images,openai_images_responses,openai_messages_continuation,openai_messages_digest_session,openai_sse_data,openai_ws_http_bridge}.go` 及全部网关 Handler usage 入队快照点。
  - 随附测试：`body_budget_test.go`、`write_timeout_test.go`、`upstream_drain_test.go`、`http_upstream_drain_test.go`、`request_body_memory_test.go`、`stream_accumulation_memory_test.go`、`sse_transport_limits_test.go`、`sse_large_image_compat_test.go`、`openai_images_stream_limit_error_test.go`、`grok_sse_transport_config_test.go`、`session_memory_cache_test.go`、`billing_notification_worker_test.go`、`gateway_usage_quota_worker_test.go`、`gateway_request_scalar_memory_test.go`、`usage_record_async_boundary_test.go`、`usage_record_context_reuse_test.go`。
- 实施步骤：按 5 个可独立编译与单测的子批次有序实施：
  1. **子批次 T09a（入站预算基座与解压硬限）**：落地 `body_budget.go`、`request_body_memory.go` 与 `gateway.request_body_memory_budget_bytes`；改造 `httputil/body.go` 分块/拼接/宽松 JSON 预留与 `64 MiB + 1` 解压溢出检测（zstd `8 MiB` 窗口/单 worker）；`gateway_composite_routing.go:77,132` 改用 `NewPrereadBody` 防双倍扣预算；严格区分 `503 + Retry-After` 与 `413`（保留本地 413 中文提示）。
  2. **子批次 T09b（下游写超时与取消后有界 drain）**：落地 `write_timeout.go`（默认 `120s` 单次写/flush deadline）与 `upstream_drain.go`（仅客户端取消后启动普通流 `180s` / 图片流上限 `900s` 总窗口，ping 不续期，收尾联动 `V14-T08` attempt cancel）。
  3. **子批次 T09c（SSE 三层约束与 `openai_images_ccai.go` 去重）**：落地 `sse_transport_limits.go`（`8 MiB` 队列 / `4096` 行 / `max_line_size=500 MiB` 大图独占权重），**同步移除 `openai_images_ccai.go:174-290` 重复局部桩**，并接入 Grok、Anthropic native pump 三路径、Antigravity、Responses/Chat/Images 全流。
  4. **子批次 T09d（真实流终态与 `apicompat` 累积器）**：禁止读错/超限/截断伪造 `completed`/`[DONE]`，Images raw passthrough 超限丢弃未完成帧写 `response_too_large`，断连停止累积转换输出；以 `stream_string_buffer.go` 消除五条 `apicompat` 桥每 delta 整串拷贝。
  5. **子批次 T09e（`sessionMemoryCache`、异步 usage 防捕获、通知池与 quota 内联直写）**：三类会话缓存统一迁入 `16384 项 / 32 MiB` `sessionMemoryCache`；usage 入队前提取不可变值快照并通过 AST 禁捕获 `*gin.Context` 单测；`BalanceNotifyService` 接 `4/128/30s` `billingNotificationWorker`；`gateway_service.go:10134` 在 quota flusher 关闭时改为当前 usage worker 内 `5s` 内联直写；重生成 `wire_gen.go` 接入优雅关停并补齐文档说明。
- 完成条件：通过 V14-AC12、V14-AC13、V14-AC14、V14-AC15；全套单测、`-race` 与 size-scaling benchmark 通过（分开记录分配量下降与进程 retained heap/RSS）。
- 风险与注意：严禁漏删 `openai_images_ccai.go` 局部重复类型；财务主扣费与配额账本严禁走 best-effort 丢弃通道；不引入 `batch_image_*`，不改 Seedance。

## V14-T10 OpenAI Responses 图片输出真实结果计数修复
- 关联需求：V14-R11
- 类型：后端 + 测试
- 依赖：无
- 工作量：S
- 上游参考：`0da1fe28efd4b539181864692ea02b5320862a20`
- 改动文件：
  - `backend/internal/service/image_output_accounting.go:97-115,147`（`addDataArray`、`addImageOutputItem`）。
  - `backend/internal/service/image_output_accounting_test.go`。
- 实施步骤：
  1. 修改 `addDataArray` 仅对 JSON Object 且 `trim(url) != ""` 或 `trim(b64_json) != ""` 的元素累加 `imageCount` 与 `sizes`，再更新 `maxDataCount`。
  2. 修改 `addImageOutputItem` 第 `147` 行为 `if result == "" { return }`，使无真实载荷的 `image_generation.completed` 等完成项不再被计入图片张数。
  3. 全量移植 `image_output_accounting_test.go`，并运行 JSON、SSE、WS 三协议图片计费、纯文本 token 计费及本地 Codex 图片下载扩展回归。
- 完成条件：通过 V14-AC16；纯文本/空 `data`/非图片 `data`/无载荷 `completed` 计数全部为 `0`，真实多图去重与尺寸计费零回退。
- 风险与注意：保留 `partial_image` 过滤与 `id -> call_id -> SHA-256(result)` 去重优先级；0 迁移，不涉及 `batch_image_*`。

## V14-T11 前端三视图 `doc_url` 统一 `sanitizeUrl` 与 XSS 回归
- 关联需求：V14-R06
- 类型：前端 + 测试
- 依赖：V14-T05
- 工作量：S
- 上游参考：`bfb827b879`（前端部分）
- 改动文件：
  - `frontend/src/components/layout/AppHeader.vue:249`。
  - `frontend/src/views/HomeView.vue:555`。
  - `frontend/src/views/KeyUsageView.vue:434`。
  - `frontend/src/components/layout/__tests__/docUrlSanitization.spec.ts`。
- 实施步骤：
  1. **确认前置条件**：核验 `V14-T05` 后端代码已通过 Review 并合入，后端 `doc_url` 字段与设置公开接口契约已冻结。
  2. 在 `AppHeader.vue`、`HomeView.vue`、`KeyUsageView.vue` 中统一引入 `@/utils/url` 的 `sanitizeUrl` 包裹 `docUrl` 计算属性，阻断存量或缓存中非 `http/https` 协议渲染到 `:href`。
  3. 移植 `docUrlSanitization.spec.ts` 覆盖合法 `https`/`http`、危险 `javascript:`/`data:`/`vbscript:`、空串及大小写混合输入；执行 `pnpm --dir frontend check:i18n`、`pnpm --dir frontend test:unit`、`pnpm --dir frontend build` 及浏览器实测截图核验。
- 完成条件：通过 V14-AC08 的前端与浏览器验收部分；`console.error = 0`、5 语言包 `pnpm check:i18n` 通过、前端构建全绿。
- 风险与注意：严格遵循先后端（`V14-T05`）后前端（`V14-T11`）顺序；复用既有 `sanitizeUrl`，不新增未翻译硬编码文案。

## V14-T12 全量竞态、漏洞扫描、5 语言包 i18n 与跨版本工程门禁总验
- 关联需求：V14-R01–V14-R11
- 类型：测试 + 工程门禁
- 依赖：V14-T01–V14-T11
- 工作量：M
- 上游参考：`530c5e3a4`（V14 冻结基线全集对账）
- 改动文件：
  - 无新增生产业务逻辑改动；核验 `backend/`、`frontend/`、`deploy/config.example.yaml`、`deploy/EDGE_SECURITY.md`、`docs/agent-resource-safety.md`、`docs/moego-json-batching.md` 全仓一致性与测试报告归档。
- 实施步骤：
  1. 执行后端全量静态与竞态门禁：`go vet ./...`、`go vet -tags unit ./...`、`go test -race ./...`、`go test -tags unit -race ./...` 及流累积器/补丁/预检 benchmark。
  2. 复核 `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` 真实扫描报告，确认目标依赖漏洞清零且 `x/image v0.45.0` 等高版本未降级、`git grep ZRangeByScore backend/` 为 0。
  3. 执行前端门禁：`pnpm --dir frontend check:i18n`、`pnpm --dir frontend typecheck`（或 `build`）与 Vitest 单测。
  4. 执行结构与跨版本不变量硬核验：`git status`/`git diff` 确认 `backend/migrations/` **0 新增/0 修改**（`430–439` 留空）、`backend/internal/pkg/adminaccess/catalog.go` **0 新增管理路由**、`apiKeyAuthSnapshotVersion == 24`，且本地 413 中文提示、multipart 上传、V03-R11、V11 Grok Voice/Composite、V13-R24/R26 与 Seedance 回归全绿。
- 完成条件：通过 V14-AC17，且 V14-AC01–V14-AC16 全量汇总零失败、零跳过伪绿灯。
- 风险与注意：开发、独立 Code Review、独立 QA 必须严格三权分立，严禁自审自验或跳过 `govulncheck`。
