# V14（v0.5.2）安全与资源防护增量 验收标准

## 1. 完成定义

- `V14-R01` 至 `V14-R11` 全部需求的正向、边界与安全/计费反向验收用例（`V14-AC01`–`V14-AC17`）100% 通过。
- `backend/migrations/` **0 新增、0 修改**（预留区间 `430–439` 全部留空）；`backend/internal/pkg/adminaccess/catalog.go` **0 新增 `/api/v1/admin/*` 路由**；`apiKeyAuthSnapshotVersion = 24` 不变；前端平铺 5 语言包通过 `pnpm --dir frontend check:i18n`。
- 最新 `main`（`v0.3.32` / `92ae9c292`）之上的后端构建、`go vet`、全量 `-race` 单测、协议回归、前端单测/构建及浏览器验证全部通过；`govulncheck ./...` 必须产出真实扫描报告（工具缺失、离线失败或未完成一律判阻塞，严禁记为通过）。
- 第 4 节上线前检查清单逐项核验闭环。本文档所有条目均为研发准入与验收契约，不代表代码已实现、已发布或已部署。

## 2. 验收用例

攻击与异常请求仅描述输入形态与判定边界，不提供破坏性攻击脚本。

| 用例 ID | 关联需求 | 前置条件 | 步骤 | 预期结果 | 验证方式 |
|---|---|---|---|---|---|
| V14-AC01 | V14-R01 | 有效刷新令牌、可观测/可注入故障的 Redis 及全部 7 处测试桩 | 1. 同一旧刷新令牌发起高并发轮换请求，随后再次重放该旧令牌；2. 注入 Redis 脚本/连接错误后发起轮换；3. 发起正常单请求登录与刷新续期 | 1. 并发请求中仅唯一胜者获得 `200` 新令牌对，其余并发请求与后续重放均返回 `401`（`ErrRefreshTokenInvalid`）；2. Redis 错误时失败关闭，零新令牌签发；3. 正常单次续期不变，7 处测试桩全部编译并遵循单次消费语义 | `refresh_token_cache_test.go`、`auth_service_refresh_race_test.go` 及 `handler`/`service`/`middleware` `-race` 单测 |
| V14-AC02 | V14-R02 | 配置 `gateway.request_body_read_timeout_seconds` 的 HTTP/1 与 h2c 测试服务及可控分块上传客户端 | 1. 发送请求体中途停止发送超过单次读超时阈值；2. 以慢速但每周期持续发送字节的方式上传总时长超过单次读超时阈值；3. 分别测试设为 `0`、负数与 `>3600` | 1. HTTP/1 与 h2c 停滞请求均返回 `408`（HTTP/1 不因 `ctx.Err()` 误报为 `499`），结构化日志含 `component`/`error_kind`/`protocol`/`content_length`/`content_encoding`/`chunked`/`bytes_read`/`read_duration_ms` 且零请求体/零原始 IP；2. 持续传输的长上传完整成功；3. `0` 可关闭，越界配置拒绝启动 | `request_body_read_timeout_test.go`、`read_timeout_test.go`、`config_test.go` |
| V14-AC03 | V14-R02 | 全部 15 个网关 Handler（含 Claude、OpenAI、Gemini `v1beta`/`cachedContents`、V11 Grok Voice/Media、图片任务）、V11 Composite 合成路由及两套 API Key 鉴权中间件 | 1. 在各读取点分别注入客户端中途断开、超出单请求上限、截断/不支持编码/解码失败及 multipart 上传；2. 向 OpenAI/Anthropic 与 Google 鉴权发送非法 UTF-8 API Key；3. 模拟鉴权查库期间客户端断开与真实仓储故障 | 1. 断开记 `499`、超限返 `413`（保留本地提示 `上传的图片太大，请压缩上传的图片`）、Google `408` 映射 `DEADLINE_EXCEEDED`、其他读错返明确 `400`，multipart 二进制不被 JSON 规范化破坏；2. 非法 UTF-8 Key 返 `401` 且零缓存/DB 访问；3. 鉴权期断开返 `499`，真实仓储错误记录具体 cause 后返 `500` | `body_read_error_test.go`、`request_body_read_log_test.go`、`grok_audio_body_test.go`、`request_body_read_multipart_test.go`、`api_key_auth_test.go`、`api_key_service_cache_test.go` |
| V14-AC04 | V14-R03 | 可控 Bedrock EventStream、Gemini（原生/Messages 兼容/Chat 兼容/收集器）及 Antigravity 非流式上游 | 1. 输入 `headers_length > 128 KiB`、`payload > 16 MiB` 或段长大于 `total_length - 16` 的 EventStream 帧；2. 向 Gemini 四条流发送超长无换行 SSE 行，向 Antigravity `ForwardUpstream` 发送超限非流式响应；3. 发送正常帧、CRLF 行及无尾换行 EOF 末行 | 1. Bedrock 在 `make` 分配与切片前拒绝异常帧，零 panic/崩溃；2. Gemini SSE 超限按流读取错误终止且**零残缺前缀转发**，Antigravity 非流式超限明确报错；3. 正常帧、换行与 EOF 语义不变 | `bedrock_stream_test.go`、`gemini_sse_line_limit_test.go`、`gemini_native_response_signal_test.go`、Antigravity 单测与 `-race` |
| V14-AC05 | V14-R04 | 启用缩小的实例级 `gateway.request_body_memory_budget_bytes` | 1. 并发发起多个总和超预算但单请求未超 `max_body_size` 的大请求；2. 执行多策略 JSON 补丁、构造复杂结构触发 map 回退，并触发多账号换号重试；3. 并发提交异步图片任务（覆盖预算充足与预算耗尽） | 1. 预算耗尽返回 `503` + `Retry-After` 头（单请求超限仍为 `413`）；2. 每次尝试按实际输出结算并释放旧缓冲，多次重试不累计耗尽，`map[string]any` 回退路径 100% 可达；3. 异步图片任务经 `DetachRequestBodyMemory` 单次计费、完成后归零，提交期预算不足直接 `503` 拒绝且不留孤儿任务 | `body_budget_test.go`、`openai_request_body_memory_test.go`、`openai_request_patches_test.go`、`gateway_request_reuse_test.go`、`image_task_handler_test.go` 及 `-race` |
| V14-AC06 | V14-R04 | 可模拟物理 RAM、cgroup v1/v2、`GOMEMLIMIT` 的测试环境及含/不含孤儿工具输出的 OpenAI Responses 请求 | 1. 测试未配置预算且环境变量为空、环境变量为空串 `${VAR:-}`、显式配置 `0` 或固定值；2. 在临时挂载目录内构造指向挂载点外的符号链接/`..` 路径读取 cgroup；3. 分别发送常规无工具输出请求、含历史孤儿工具输出请求与 V13-R24 具名无 `call_id` 委托请求 | 1. 未配置时预算自动取 `max(min(RAM, cgroup, GOMEMLIMIT)/4, 1 GiB)` 并打启动日志，显式值（含 `0`）优先且空环境变量不锁死静态值；2. `os.Root` 严格阻断任何挂载点外读取；3. 干净请求零分配跳过清洗，疑似孤儿/委托请求完整回退既有 `sanitizeOpenAIResponsesOrphanToolOutputsBody` 正常转发，**绝不误返 4xx** | `config_test.go`、`pkg/sysutil/memory_test.go`、`openai_responses_orphan_precheck_test.go`（含 `2273a5d63f` 分配隔离测试） |
| V14-AC07 | V14-R05 | 通用分页列表入口（用户/Key/用量/订单）、`api_key_service` 内存分页及 `securityaudit/prompt_handler`、`ops_dashboard_handler` 严格入口 | 分别传入 `page=9223372036854775807`、超出 `int64` 字面量、极大 `page_size`、`0`/负数及正常分页参数 | 通用分页入口与内存切片分页将 `Offset()` 饱和钳制在 `math.MaxInt / limit` 内返回空页与合法元数据，绝不产生负 `OFFSET`、`500`、slice panic 或回绕错页；`prompt_handler` 与 `ops_dashboard_handler` 对越界页码明确返回 `400`；正常分页不变 | `pagination_test.go`、`response_test.go`、`repository/pagination_test.go`、`service/pagination_test.go`、`prompt_handler_test.go`、`admin_helpers_test.go` |
| V14-AC08 | V14-R06 | 管理端系统设置接口、HTML 首屏/邮件渲染器及前端 `AppHeader`/`HomeView`/`KeyUsageView` 页面 | 1. 将 `site_name` 设为 `</title></h1><script>alert(1)</script>` 与 `A&B`，检查首屏 HTML `<title>`、验证码邮件、密码重置邮件与管理端测试邮件 HTML；2. 向设置保存接口提交 `javascript:alert(1)`、`data:text/html,...`、空串及 `https://docs.example.com` 的 `doc_url`；3. 在前端注入脏 `doc_url` 校验三视图渲染与 `pnpm check:i18n` | 1. 四处 HTML 出口全部将站点名称转义为纯文本实体，无 `<script>` 注入；2. 后端拒绝非 `http/https` `doc_url` 并返回 `400`，空串与 `http/https` 保存成功；3. 前端三视图经 `sanitizeUrl` 过滤危险协议不渲染恶链，正常 HTTPS 文档链接可点击，`docUrlSanitization.spec.ts` 与 `pnpm check:i18n` 全绿 | `embed_test.go`、`email_html_escape_test.go`、`setting_handler_email_test.go`、`docUrlSanitization.spec.ts`、`pnpm --dir frontend check:i18n` + 浏览器实测 |
| V14-AC09 | V14-R07 | `backend/go.mod` 升级 `go-redis/v9 v9.22.0` 及真实/模拟 Redis 环境 | 1. 核查 `go.mod` 版本与全仓 `ZRangeByScore` 残留；2. 覆盖连接池超时 nil-context 场景，并跑刷新令牌、普通并发槽、V12 WS Ingress 并发索引回收、用户消息队列、限流与调度测试 | 1. `go-redis/v9` 为 `v9.22.0`（或更高），`concurrency_cache.go:987,1294` 与 `user_msg_queue_cache.go:191` 共 3 处已全部迁至 `ZRangeArgs`，零 `SA1019` 告警；2. 连接池超时无 panic，所有 Redis 业务语义与 `-race` 回归不变 | `go list -m github.com/redis/go-redis/v9`、`git grep ZRangeByScore backend/`、`go test -tags unit -race ./internal/repository/... ./internal/service/...` |
| V14-AC10 | V14-R08 | 完成依赖升级的后端分支与可执行 `govulncheck` 环境 | 1. 检查 `req/v3`、`x/image`、`quic-go`、`otel*`、`grpc` 解析版本；2. 执行后端构建、全量单测、`-race` 与 Seedance 视频成功/失败任务回归；3. 实际运行 `govulncheck ./...` | 1. `req/v3 >= v3.59.0`、`quic-go >= v0.60.0`、`otel* >= v1.44.0`、`grpc >= v1.83.2`，且 `x/image` 保持 `v0.45.0` 未降级；2. Seedance 任务、计费、路由与财务证据零变化；3. `govulncheck ./...` 产出真实完整报告且目标公告清零（未完成严禁判 PASS） | `go list -m`、`seedace_video_service_test.go`、`go run golang.org/x/vuln/cmd/govulncheck@latest ./...` 真实输出归档 |
| V14-AC11 | V14-R09 | 可控 HTTP/1 上游（支持普通与 gzip/zstd/br 压缩响应）及 Chat Completions 流式上游，可观测父 `ctx`、连接复用与 Server-Timing | 1. 通过 `Do` 与 `DoWithTLS` 分别执行完整读取、半途 `Close`、阻塞 `Read` 与 `Close` 并发、重复 `Close`、`Close` 后 `Read`；2. 在上游错误/半途关闭后继续触发调用方换号重试与计费；3. 在 Chat 流式客户端断连/退出时观测 detached upstream 取消与 `Body.Close` 顺序 | 1. `Close` 锁外先取消当次 attempt、待 `Read` 退出后关底层 body/解压器，重复 `Close` 返首错，关后 `Read` 返 `http.ErrBodyReadAfterClose`，无死锁/无 HTTP/1 EOF waiter，连接可复用；2. 调用方父 `ctx` 不被取消，换号重试、tracked body、Grok fallback、Server-Timing、`inFlight` 与计费全部正常；3. Chat 流式退出先 `cancel` 再 `Close` | `http_upstream_body_lifecycle_test.go`、`http_upstream_billing_lifecycle_test.go`、`openai_gateway_chat_completions_cancellation_test.go` 及 `go test -race` |
| V14-AC12 | V14-R10 | 缩小内存预算；可控 gzip/deflate/zstd 与未知长度流式上传；包含 V11 Composite 合成路由的 HTTP/1、h2c、SSE/WS 环境 | 1. 并发执行未知长度读取、拼接、宽松 JSON 规范化、解压与 Composite 预读转发并注入中途取消；2. 注入 `64 MiB + 1` 解压输出、超大窗口 zstd 流及单请求超 `max_body_size`；3. 分别模拟单次读/下游单次 `Write`/`Flush` 阻塞超过 `120s` 与持续活跃长流超过 `120s` | 1. 中间缓冲及时退还，`PrereadBody`（含 Composite 合成路由）零双倍扣费，Handler 返回后账单归零；2. 解压超 `64 MiB` 精确失败不截断，zstd 限制 `8 MiB` 窗口与单 worker，预算耗尽 `503 + Retry-After` 与单请求 `413` 严格区分；3. 单次读写停滞 `120s` 准时中断（支持 `0` 关闭与 `0–3600` 配置），持续活跃长上传/长 SSE 不被总时长误杀 | `body_budget_test.go`、`request_body_memory_test.go`、`write_timeout_test.go`、`read_timeout_test.go`、`-race` 与内存 benchmark |
| V14-AC13 | V14-R10 | Grok、Anthropic native pump（三路调用点）、Antigravity、Responses/Chat/Images 可控流式上游，含 `>8 MiB`（不超过 `500 MiB`）大内联图片单行事件 | 1. 确认 `openai_images_ccai.go` 重复 SSE 类型已去重合并至 `sse_transport_limits.go`；2. 发送超长无换行行、`>4096` 非空行事件、累计排队 `>8 MiB` 的多条小事件，以及单行 `>8 MiB` 的合法大图片事件；3. 分别在正常完成、超限、上游报错、半途截断与客户端取消时检查输出终态 | 1. `service` 包编译零冲突，队列按实际字节限流且取消时立即唤醒不卡 drain；2. 单行大内联图片可独占队列通过（保持 `500 MiB` 兼容），Grok 双预过滤与图片 keepalive 均受同一约束；3. 超限/读错/截断均走原协议错误出口（Images raw passthrough 丢弃未完成超限事件并返 `response_too_large`），**绝不伪造 `completed`/`[DONE]`**；客户端断连后仅采集 usage 停止累积输出 | `sse_transport_limits_test.go`、`sse_large_image_compat_test.go`、`grok_sse_transport_config_test.go`、`openai_images_stream_limit_error_test.go`、全协议流回归与 `-race` |
| V14-AC14 | V14-R10 | 可注入客户端断连、慢 usage 流、慢 SMTP 与 quota DB 故障的测试环境；可观测 timer、goroutine 与 `gin.Context` 池复用 | 1. 客户端取消后分别让普通流越过 `180s`、OpenAI 图片流越过 `900s` 上限并持续发 SSE ping；2. 阻塞异步 usage worker 后高频复用 `gin.Context` 发送不同模型请求；3. 填满 `BalanceNotifyService` 通知队列并触发关停；4. 关闭 quota flusher 后注入用户平台配额 DB 写入失败 | 1. drain 为取消触发的总窗口且 ping 不续期，到期彻底取消 attempt/body/timer/goroutine 并释放并发槽；2. AST 静态检查证明异步 usage 零捕获 `*gin.Context`/`ResponseWriter`，并发复用下 `requested_model` 零串台；3. 通知池严格 `4 worker / 128 队列 / 30s`，溢出节流记录 `dropped_total` 且 `Stop()` 优雅等待，主扣费零丢失；4. quota 直写在当前 usage worker 内以 `5s` 超时内联执行（零野 goroutine），失败累加 `userPlatformQuotaDBIncrErrorTotal` 并打 `ALERT` 日志；`wire_gen.go` 校验通过 | `upstream_drain_test.go`、`http_upstream_drain_test.go`、`usage_record_async_boundary_test.go`、`usage_record_context_reuse_test.go`、`billing_notification_worker_test.go`、`gateway_usage_quota_worker_test.go`、`wire_gen_test.go` 及 `-race` |
| V14-AC15 | V14-R10 | `DigestSessionStore`、Responses continuation 与 Anthropic digest 三类缓存，以及五条 `apicompat` 旧协议流转换桥 | 1. 向每类缓存写入超过 `16384` 项或 `32 MiB`、构造大请求切片子串 key/value、注入 prefix hash 冲突与 TTL 过期，测试空缓存与 `Close()` 后 timer 状态；2. 向 `apicompat` 流转换器输入长多段 delta、seed 及显式空串 replacement，校验借出快照并跑 size-scaling benchmark | 1. 每类严格受 `16384 项 / 32 MiB（512B/项开销）` LRU+TTL 限制，key/value 独立克隆不钉扎大请求内存，hash 冲突完整复核 namespace+key 零误命中，空缓存与 `Close()` 立即停 timer，淘汰安全回退原路径；2. `streamStringBuffer` 保持协议事件、状态机、usage 与空串 replacement 语义 100% 一致，已发布快照不可变；benchmark 证明累计分配随流长显著下降，并与进程 retained heap/RSS 分开记录（工具 JSON 校验 CPU 单独观测） | `session_memory_cache_test.go`、`digest_session_store_test.go`、`gateway_request_scalar_memory_test.go`、`stream_accumulation_memory_test.go`、全协议回归、`-race` 与 benchmark |
| V14-AC16 | V14-R11 | OpenAI `/v1/responses` 非流式 JSON、SSE 与 WS 共用 `openAIImageOutputCounter` 及计费流水线 | 1. 依次输入纯文本响应、`data: []`、含标量或无 `url`/`b64_json` 对象的 `data[]`、仅有 `type`/`id`/`call_id` 而无载荷的 `image_generation.completed`；2. 输入含真实 `url`/`b64_json`/`result` 的多图、不同尺寸、`partial_image` 帧、重复 `id`/`call_id`/相同内容 hash 的响应及 Codex 图片下载扩展流 | 1. 前四类图片输出张数全部为 `0`，纯文本请求严格按 token 计费，零误收图片输出费；2. 真实图片按有效项精准计张数与尺寸，`partial_image` 不计数，重复项幂等去重，JSON/SSE/WS 三协议及本地 Codex 图片下载扩展、usage、错误取消与换号全部零回退 | `image_output_accounting_test.go` 全量单测及 `/v1/responses` JSON/SSE/WS 计费回归 |
| V14-AC17 | V14-R01–V14-R11 | 合入 V14 全部任务卡（`V14-T01`–`V14-T11`）的候选分支 | 1. 执行后端 `go vet`（含 `-tags unit`）、全量 `-race` 单测与真实 `govulncheck ./...`；2. 执行前端 `pnpm --dir frontend check:i18n`、Vitest 单测与构建；3. 核查 `backend/migrations/`、`backend/internal/pkg/adminaccess/catalog.go`、`apiKeyAuthSnapshotVersion` 及本地跨版本保护项 | 1. 后端编译、`vet`、`-race`、`govulncheck` 全绿；2. 前端 5 语言包 `pnpm check:i18n`、单测与构建全绿；3. `backend/migrations/` **0 新增/0 修改**（`430–439` 留空），`adminaccess/catalog.go` **0 新增管理路由**，`apiKeyAuthSnapshotVersion == 24`，本地 413 中文提示、multipart、V03-R11、V11 Grok Voice/Composite、V13-R24/R26 与 Seedance 100% 不回退 | CI/本地全量门禁脚本、`git diff main -- backend/migrations backend/internal/pkg/adminaccess/catalog.go` |

## 3. 回归范围

### 3.1 必须保住的本地行为

| 本地行为 | 代码锚点与保护机制 | 对应回归用例 |
|---|---|---|
| 正常单请求刷新续期与 Redis 故障失败关闭 | `auth_service.go:1728` + 7 处测试桩有状态单次消费 | V14-AC01 |
| 持续有字节到达的正常长上传/长 SSE 不受总时长截断 | `WithBodyReadTimeout` / `WithWriteTimeout` 按单次操作计时并复位 | V14-AC02、V14-AC12 |
| 本地 413 中文提示、multipart 二进制豁免、V03-R11 推理强度采集与 Ops 诊断 | `httputil/body.go:59`、`request_body_read.go:36,44,91`、`grok_audio_body_test.go:129` | V14-AC03、V14-AC17 |
| V11 Grok Voice 与 Composite 合成路由预读不双倍扣减内存预算 | `grok_audio.go`、`gateway_composite_routing.go:77,132` `NewPrereadBody` | V14-AC03、V14-AC12 |
| V13-R24/R26 孤儿工具输出与委托输入续写兼容（预检不误返 4xx） | `openai_responses_orphan_precheck.go` 保守委托 `sanitizeOpenAIResponsesOrphanToolOutputsBody` | V14-AC06、V14-AC17 |
| 正常上游流式 CRLF/EOF 末行与协议原生错误出口不变 | `bedrock_stream.go`、`sse_transport_limits.go`、Gemini/Antigravity 兼容流 | V14-AC04、V14-AC13 |
| 显式内存预算优先、多账号错误换号不累计耗尽预算、`map` 回退可达 | `config.go`、`body_budget.go`、按 attempt 结算 scope | V14-AC05、V14-AC06 |
| 合法分页响应结构与正常 HTTPS/HTTP 站点文档链接不变 | `pagination.go`、`setting_handler.go`、`AppHeader`/`HomeView`/`KeyUsageView` | V14-AC07、V14-AC08 |
| 既有 Redis 并发槽、V12 WS Ingress 索引回收、消息队列与限流语义不变 | `concurrency_cache.go:987,1294`、`user_msg_queue_cache.go:191` `ZRangeArgs` 等价迁移 | V14-AC09 |
| 本地更高依赖（`x/image v0.45.0`）不降级，Seedance 视频任务与财务证据不变 | `backend/go.mod`、`seedace_video_service.go` | V14-AC10、V14-AC17 |
| 调用方父 `ctx`、任意错误换号、tracked body、Grok fallback、Server-Timing 与 `inFlight` 不变 | `http_upstream.go` 仅取消子 attempt ctx | V14-AC11 |
| `500 MiB` 大内联图片通过 `8 MiB` SSE 队列、主扣费与配额不走 best-effort 丢弃 | `sseQueueBudget.weight` 单项上限钳制、`gateway_service.go:10102` 内联直写 | V14-AC13、V14-AC14 |
| 真实图片张数/尺寸/去重及本地 Codex 图片下载扩展不变 | `image_output_accounting.go` 共享计数器 | V14-AC16 |

### 3.2 跨协议与跨版本全链路回归

- Claude Messages、OpenAI（Responses HTTP/SSE/WS、Chat Completions、Images、Embeddings、CountTokens、SystemOne）、Gemini（原生 `v1beta`、`cachedContents`、Messages/Chat 兼容）、Antigravity、Grok（Chat/Media/Voice）及异步图片任务各覆盖成功、超时、断连与上游报错请求，核对响应协议、usage 落库与计费精度。
- 严格验证 **0 数据库迁移**、**0 新增管理路由**（V08 `adminaccess/catalog.go`）、**5 语言包 `pnpm check:i18n` 全绿**、不引入上游 `batch_image_*`。

## 4. 上线前检查清单

- [ ] 已从最新 `main`（`>= v0.3.32` / `92ae9c292`）切出发布候选分支；`backend/migrations/` 无新增或修改文件（`430–439` 留空）。
- [ ] `backend/internal/pkg/adminaccess/catalog.go` 无新增路由差异，`apiKeyAuthSnapshotVersion` 仍为 `24`，`pnpm --dir frontend check:i18n` 通过。
- [ ] 已核对生产/预发配置中的 `gateway.request_body_read_timeout_seconds`（默认 120s）、`gateway.downstream_write_timeout_seconds`（默认 120s）及容器环境下自动计算的 `gateway.request_body_memory_budget_bytes` 启动日志；持续慢速长上传与长 SSE 实测不被误杀。
- [ ] 已归档 `V14-R08` 真实执行的 `govulncheck ./...` 完整扫描报告（非空、非跳过），`x/image v0.45.0` 未降级，`git grep ZRangeByScore backend/` 为 0，Seedance 视频回归通过。
- [ ] `V14-R09`/`R10` 的并发 `Read`/`Close`、HTTP/1 连接复用、`500 MiB` 大内联图片独占队列、异步 usage `gin.Context` 零捕获与优雅关停 `-race` 测试全部通过。
- [ ] `V14-R11` 的 `/v1/responses` JSON/SSE/WS 纯文本零图片计费与真实多图计费回归全部通过。

## 5. 上线后观察项

| 观察项 | 监控指标 / 日志关键词 | 观察时长 | 异常判定阈值与处置 |
|---|---|---|---|
| 刷新令牌原子轮换 | `401` 刷新失败率、Redis Lua 错误日志、正常续期成功率 | 7 天 | Redis 报错期间仍有新令牌签发（P0 立即回滚）或单客户端正常续期成功率异常下跌 |
| 请求体读写超时与鉴权分类 | `"read request body failed"`（核查零 body/零 IP）、`408`/`499`/`413`/`401` 比例 | 7 天 | 持续传输的正常大上传在 120s 被截断，或日志出现任何请求体片段（必要时临时置 `0` 排查） |
| 实例级请求体内存预算 | 启动日志 `"gateway.request_body_memory_budget_bytes auto-sized"`、`503` + `Retry-After` 比例、进程 RSS | 7 天 | 常规流量下 `503` 持续突增，或低峰期已占用预算未随请求结束归零（内存预留泄漏） |
| 上游连接生命周期与 SSE 终态 | Go goroutine 数、HTTP/1 连接复用率、`"response_too_large"`、客户端异常终态率 | 7 天 | goroutine 随断连单向增长（EOF waiter 残留）、`500 MiB` 内大图生图被 `8 MiB` 队列误拒，或错误响应伪造 `[DONE]`/`completed` |
| 异步通知池与平台配额直写 | 通知 `"dropped_total"` 节流日志、`userPlatformQuotaDBIncrErrorTotal` 斜率、`"ALERT: incr user platform quota DB failed"` | 7 天 | `ALERT` 持续触发或主账本扣费受通知队列满载影响 |
| OpenAI Responses 图片计费准确性 | `usage_logs` 中 `/v1/responses` 纯文本请求的图片张数/金额 vs 真实生图请求张数/尺寸 | 7 天 | 任一纯文本或空完成请求出现 `image_count > 0`，或真实多图请求出现漏计 |
