# V14（v0.5.2）安全与资源防护增量 PRD

## 0. 代码与发布基线锚点

- **当前 `main` 代码基线**：`92ae9c292`（`chore(release): v0.3.32`，V01–V13 均已合入 `main` 并发布）；本版本研发必须从最新 `main` 切独立开发分支实施，不再以历史审计快照 `v0.3.14`（`afacb727b`）、旧 `V04`（`v0.3.15`）或禁止部署的 `v0.3.11` 为代码起点。
- **历史来源与上游冻结边界**：
  - 本版承接 V01 安全审计迁出的 11 项安全、资源防护与图片计费准确性增量（原 `V01-R18`–`V01-R28`，按 `MIGRATION-V12-V16-MAP.tsv` 映射为 `V14-R01`–`V14-R11`；V01 已发布标签 `v0.3.9` 的 `V01-R01`–`V01-R17` 范围保持不变）。
  - 上游审计范围冻结在 `530c5e3a4`（含并行分支合并收敛提交 `fdfadb2442`），在此之后的新提交另建增量。
  - V11（含 Grok Voice `backend/internal/handler/grok_audio.go` 与 Composite 合成路由 `backend/internal/server/routes/gateway_composite_routing.go`）及 V12–V13 协议/调度增量均已合入 `main`，本版请求体读取、预算借用与流式收尾必须完整覆盖这些已在 `main` 运行的真实入口。
- **工具链与工程门禁基线**：
  - 后端：`Go 1.27.4`（`backend/go.mod`）；鉴权快照版本 `apiKeyAuthSnapshotVersion = 24`（`backend/internal/service/api_key_auth_cache_impl.go:18`，本版不变）。
  - 数据库迁移：`main` 最新迁移已至 `401`（`backend/migrations/401_account_auto_pause_partial_index_notx.sql`）；V14 预留区间 `430–439`，本版 **0 新增迁移**，区间全部留空。
  - V08 管理员权限门禁：全部 11 项需求（23 条上游提交，含台账提交 `be4ab92b2b` 与合并锚点 `fdfadb2442`）经逐提交 diff 核验确认 **0 新增 `/api/v1/admin/*` 路由**，不修改 `backend/internal/pkg/adminaccess/catalog.go` 与 `fullAccessOnlyRoutes`。
  - 前端与 i18n 门禁：前端采用平铺 5 语言包 `frontend/src/i18n/locales/{en,zh,de,fr,ru}.ts`，受 `pnpm check:i18n` 门禁校验；`V14-R06` 修改前端 3 个视图组件统一接入 `sanitizeUrl`，**0 新增 i18n 文案键**，仍须通过 `pnpm check:i18n`、Vitest 单测与前端构建门禁。
- **11 项需求 `main`（`v0.3.32` / `92ae9c292`）现状对账汇总**：
  - **已落地（回归核验）0 项**。
  - **部分落地（补齐缺口）4 项**：
    - `V14-R02`：`backend/internal/handler/request_body_read.go:26` 与 9 个网关 Handler（含 V11 `grok_audio.go`）已接入基础错误分类，但仍使用硬编码 30 秒且缺 `server/http.go` 统一单次读超时包装（上游 `fdfadb2442` 已将 `3425ba3663` 的 `server.request_body_idle_timeout` 废止并统一收敛至 `gateway.request_body_read_timeout_seconds`）、6 个网关 Handler 与 `gateway_composite_routing.go` 仍裸调 `ReadRequestBodyWithPrealloc`、缺 Google 408 `DEADLINE_EXCEEDED` 映射、日志缺协议/字节/耗时字段，且 `f10a45c030` 鉴权断连 499 与非法 UTF-8 Key 401 短路完全未落地。
    - `V14-R06`：`backend/internal/web/embed_on.go:294` 已对 `<title>` 执行 `htmlpkg.EscapeString(cfg.SiteName)`，但 `backend/internal/service/email_service.go:478,666` 两类 HTML 邮件模板、`backend/internal/handler/admin/setting_handler.go:4064` 测试邮件 `<h1>`、后端站点设置 `doc_url` 保存期协议白名单校验，以及前端 `AppHeader.vue`、`HomeView.vue`、`KeyUsageView.vue` 三处 `sanitizeUrl(docUrl)` 均未落地。
    - `V14-R08`：`main` 中 `golang.org/x/image` 已达 `v0.45.0`（高于上游 `v0.41.0`，须保高不降级），本地 `backend/internal/service/seedace_video_service.go` 已无大写错误串 lint 问题；但 `imroc/req/v3`（当前 `v3.57.0`）、`quic-go`（当前 `v0.57.1`）、`go.opentelemetry.io/otel*`（当前 `v1.37.0`）、`google.golang.org/grpc`（当前 `v1.75.1`，目标 `>= v1.83.2`）尚未升级，且尚未产出真实 `govulncheck ./...` 扫描报告。
    - `V14-R10`：`backend/internal/service/gateway_request.go:106`（`ReleaseParsedObjectGraph`）、`backend/internal/pkg/httputil/body.go:48`（64 MiB 解压上限基础常量）及 `backend/internal/service/openai_images_ccai.go:177-290`（仅限图片路径的局部无配置 SSE 桩）已部分存在，其余实例级请求体预算、上下游单次读写 deadline、有界取消后 drain、全链路 SSE 三层约束（须清理 `openai_images_ccai.go` 重复类型定义）、流累积器 builder 改造、`sessionMemoryCache`、`billingNotificationWorker`、quota flusher 关闭时 5 秒内联直写与异步 usage 入参防捕获快照均未落地。
  - **未落地（完整移植）7 项**：`V14-R01`、`V14-R03`、`V14-R04`、`V14-R05`、`V14-R07`、`V14-R09`（含台账遗漏提交 `be4ab92b2b`）、`V14-R11`。

## 1. 背景

当前 `main`（`v0.3.32` / `92ae9c292`）在认证、网关入站缓冲、上游流读取与图片计费链路上仍存在 11 项高风险安全与资源边界缺口：例如 `backend/internal/service/auth_service.go:1728-1786` 刷新令牌轮换先 `GetRefreshToken` 再在签发后非原子 `DeleteRefreshToken`（且忽略删除失败），并发重放可换出多套有效会话；`backend/internal/service/bedrock_stream.go:277` 与 `backend/internal/service/antigravity_gateway_service.go:4807` 存在分配前未验长或无界 `io.ReadAll`；`backend/internal/service/gateway_service.go:10134,10176` 在高并发下仍派生无界后台 goroutine；`backend/internal/service/image_output_accounting.go:97-152` 会把非图片 `data[]` 或空 `image_generation.completed` 事件误计为图片输出扣费。

V14 目标版本为 `v0.5.2`，在 `main`（`92ae9c292`）之上一次性收口上述 11 项需求。本版一切内容均为实施计划与研发准入契约，不代表已实现、已发布或已部署，亦不回填已发布的 `v0.3.9` 标签。

## 2. 目标与非目标

目标：
- 在最新 `main`（`v0.3.32` / `92ae9c292`）上闭环刷新令牌原子单次消费、单次请求体读/下游写空闲超时与失败分类、上游 EventStream/SSE 有界读取、实例级请求体内存预算与容器自动 sizing、分页偏移防溢出、站点名称 HTML 转义与 `doc_url` 前后端协议白名单、Go/Redis 依赖安全升级、上游 attempt 取消生命周期，以及网关 SSE/缓存/后台工作资源防护。
- 修复 OpenAI Responses 图片输出计数器，仅凭真实图片载荷（`url`/`b64_json`/`result`）计张数与尺寸，杜绝纯文本或空完成事件被误收图片输出费。
- 严格保留本地协议、计费、任意错误换号、413 中文超限提示、multipart 二进制上传 JSON 规范化豁免、V03-R11 推理强度采集、V11 Grok Voice/Composite 路由、V13 孤儿工具输出清洗、500 MiB 大内联图片兼容、Codex 图片下载扩展与 Seedance 视频业务行为。

非目标：
- 不回填或改写 V01 已发布的 `v0.3.9` 范围。
- 不恢复上游已在合并提交 `fdfadb2442` 废止的 `server.request_body_idle_timeout` 重复配置项。
- 不把 `V14-R04` 孤儿工具输出零分配预检改写成拒绝请求的 4xx 门禁，不破坏 V13-R24/R26 既有续写兼容。
- 不引入上游 `batch_image_*`，不改本地 Seedance 视频任务、计费、路由或财务证据，不新增数据库迁移（`430–439` 留空），不新增 `/api/v1/admin/*` 路由。

## 3. 需求清单

下表严格按 `V14-R01`–`V14-R11` 升序排列：

| 需求 ID | 需求 | 结论 | 优先级 | main 基线状态 | 上游参考 | 说明 |
|---|---|---|---|---|---|---|
| V14-R01 | 刷新令牌轮换原子单次消费 | 补齐 | P0 | 未落地（完整移植） | 7122efee94 | Redis Lua 原子 GET+DEL；失败关闭；同步 `main` 全部 7 处测试桩 |
| V14-R02 | 请求体单次读超时、失败分类及鉴权断连/畸形 Key 口径 | 补齐 | P1 | 部分落地（补齐缺口） | 3425ba3663, f10a45c030, fdfadb2442 | 按上游合并终态统一用 `gateway.request_body_read_timeout_seconds`（默认 120s），补齐全入口与鉴权分类 |
| V14-R03 | Bedrock、Gemini 与 Antigravity 上游有界帧/行/体读取 | 补齐 | P0 | 未落地（完整移植） | a0b058a9e9, d446c4a6bb | 分配前验长；复用 `V14-R10` 有界 SSE 行读取器，超限不转发残段 |
| V14-R04 | 请求体内存预算、按尝试补丁结算、孤儿预检与容器自动 sizing | 补齐 | P1 | 未落地（完整移植） | 6c140b8976, 957a83f32e, 0853d16036, 2273a5d63f, c004c962a7, 03bd718abe | 建立在 `V14-R10` 预算基础上；孤儿预检仅做零分配跳过判定，疑似项交既有清洗器 |
| V14-R05 | 分页数值范围校验与偏移量饱和防溢出 | 补齐 | P1 | 未落地（完整移植） | f965280489, 9aa16c8c66 | 通用分页饱和钳制 `Offset`；严格审计/统计端点返回 400 |
| V14-R06 | 站点名称全出口 HTML 转义与 `doc_url` 前后端协议白名单 | 合并两边 | P0 | 部分落地（补齐缺口） | bfb827b879 | 补齐邮件/测试邮件转义、后端保存校验与前端 3 视图 `sanitizeUrl` |
| V14-R07 | `go-redis` 升级 `v9.22.0` 修复连接池 nil-context panic | 取上游 | P1 | 未落地（完整移植） | 99eba19ffc | 同步将 `main` 全部 3 处 `ZRangeByScore` 迁至 `ZRangeArgs` 防 `SA1019` |
| V14-R08 | `req/v3`、QUIC、OpenTelemetry 与 gRPC 依赖安全升级 | 取上游 | P1 | 部分落地（补齐缺口） | ba5fa6a38f, 611c30f04f, d099c06945 | `x/image v0.45.0` 保高不降级；`grpc >= v1.83.2`；强制产出真实 `govulncheck` 结果 |
| V14-R09 | 上游响应关闭前取消当次 attempt（含 Chat 流式提前取消） | 补齐 | P1 | 未落地（完整移植） | be4ab92b2b, 3fdd54ca12433a53666f1a58de1ae6bcaa886b0f | `Do`/`DoWithTLS` 统一 `cancelOnCloseBody` + Chat 流式收尾先 cancel 再 Close |
| V14-R10 | 网关内存预算基座、解压/读写超时、SSE 三层约束、会话缓存与后台所有权防护 | 合并两边 | P0 | 部分落地（补齐缺口） | 457602c8fc07112fb6e38642adea88a61d7c9759 | `V14-R03`/`R04` 前置基座；清理 `openai_images_ccai.go` 重复符号并保留 500 MiB 大图与本地计费语义 |
| V14-R11 | OpenAI Responses 图片输出只凭真实图片结果计数 | 补齐 | P0 | 未落地（完整移植） | 0da1fe28efd4b539181864692ea02b5320862a20 | `data[]` 须非空 `url`/`b64_json`，`output` 项（含 `image_generation.completed`）须非空 `result`/`b64_json`/`url` |

## 4. 需求说明

下节严格按 `V14-R01`–`V14-R11` 升序定义行为契约、`main`（`92ae9c292`）现状与边界条件：

### V14-R01 刷新令牌轮换原子单次消费
- **来源**：原 `V01-R18`（`7122efee94`；`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`backend/internal/service/auth_service.go:1728-1786` 仍分两步执行 `GetRefreshToken` 与签发后的 `DeleteRefreshToken`，且删除报错仅打日志继续返回新令牌。
- **行为契约**：
  - 同一个旧刷新令牌被并发提交轮换时，必须通过单次原子消费决出唯一胜者：仅第一个成功消费旧令牌的请求可签发新令牌对，其余并发或后续重放请求一律按无效刷新令牌（`401` / `ErrRefreshTokenInvalid`）拒绝，绝不能各自签发独立新会话。
  - Redis 不可用、脚本执行报错或反序列化异常时必须**失败关闭（fail-closed）**，拒绝签发任何新令牌对，不得跳过旧令牌失效步骤。
  - 若消费到的令牌已过 `ExpiresAt`，直接返回 `ErrRefreshTokenExpired`（令牌已在原子消费中移除）；正常单请求登录与刷新续期体验不变。

### V14-R02 请求体单次读超时、失败分类及鉴权断连/畸形 Key 口径
- **来源**：原 `V01-R19`（`3425ba3663`、`f10a45c030` 及上游合并收敛提交 `fdfadb2442`；`v0.3.9` 不含本项）。
- **`main` 现状（部分落地）**：`backend/internal/handler/request_body_read.go:26` 与 9 个网关入口（含 V11 `grok_audio.go`）已有基础分类与本地 `413` 中文提示，但 `gemini_cached_contents_handler.go`、`gemini_v1beta_handler.go`、`grok_media.go`、`image_task_handler.go`、`openai_alpha_search.go`、`openai_embeddings.go` 及 V11 合成路由 `gateway_composite_routing.go:36,102` 尚未接入统一分类；`server/http.go` 未挂载可配单次读超时；Google 错误映射与 `f10a45c030` 鉴权分类均缺失。
- **行为契约**：
  - **统一单次读空闲超时（锚定 `fdfadb2442` 终态，不新增冲突配置键）**：采用 `gateway.request_body_read_timeout_seconds`（默认 `120` 秒，`0` 关闭，合法范围 `0–3600` 秒，非法配置拒绝启动；环境变量 `GATEWAY_REQUEST_BODY_READ_TIMEOUT_SECONDS`）。超时仅度量**单次 `Read` 连续无字节到达**的停滞时长，每次读到字节即重新计时，**不限制持续传输数据的正常大文件/长上传总时长**。
  - **HTTP/1 与 HTTP/2 一致性**：HTTP/1 读 deadline 触发会连带取消请求 context，必须优先判定并上报读超时 **`408 Request Timeout`**，严禁被 `client-gone` 分支误判为空响应 `499`（HTTP/1）或笼统 `400`（HTTP/2）；HTTP/1 提前拒绝未读完请求体时保留 deadline 防止 `net/http` 自动 drain 卡死连接。
  - **全入口统一错误分类与脱敏日志**：Claude、OpenAI（Responses/Chat/Images/Embeddings/AlphaSearch/CountTokens/SystemOne）、Gemini（`v1beta` 与 `cachedContents`）、Grok（Voice/Media）、异步图片任务及预读请求体的中间件（含 V11 Composite 合成路由）统一遵循：停滞超时 `408`（Google 协议映射为 `DEADLINE_EXCEEDED`）、客户端主动断开 `499`（Ops 不计服务端 5xx 故障）、单请求超限 `413`（保留本地提示 `上传的图片太大，请压缩上传的图片`）、截断/不支持编码/解码失败返回明确 `400`。结构化告警日志仅记录 `component`、`error_kind`、`protocol`、`content_length`、`content_encoding`、`chunked`、`bytes_read`、`read_duration_ms`，**严禁包含任何请求体字节、音频载荷或客户端原始 socket IP**。
  - **API Key 鉴权失败精准分类（`f10a45c030`）**：含非法 UTF-8 字节序列的 API Key 在访问 Redis 缓存与 PostgreSQL 之前直接按“不存在”短路返回 `401`（零查库开销、防 PG UTF-8 编码报错变 `500`）；OpenAI/Anthropic 与 Google 两套 API Key 鉴权中间件在查询期间若检测到客户端请求上下文已取消/断开，返回 `499` 而非 `500`；真实服务端仓储故障仍返回 `500` 并在响应前记录具体错误原因日志。

### V14-R03 Bedrock、Gemini 与 Antigravity 上游有界帧/行/体读取
- **来源**：原 `V01-R20`（`a0b058a9e9`、`d446c4a6bb`；`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`backend/internal/service/bedrock_stream.go:265-294` 在校验头部上限与段长一致性前即 `make([]byte, remaining)` 并按 `headersLength` 切片；`backend/internal/service/gemini_messages_compat_service.go:2808,3121,3464` 与 `backend/internal/service/gemini_chat_completions_compat_service.go:661` 使用无上限 `bufio.Reader.ReadString('\n')`；`backend/internal/service/antigravity_gateway_service.go:4807` 非流式 `ForwardUpstream` 使用无上限 `io.ReadAll(resp.Body)`。
- **行为契约**：
  - **Bedrock EventStream 帧长前置硬校验**：在任何内存分配和切片之前，校验 prelude 声明的总帧长、头部长度与载荷长度——头部上限 `128 KiB`、载荷上限 `16 MiB`（总帧长上限 `16 MiB + 128 KiB + 16 B`），且 `headers_length <= total_length - 16`；越界或段长自相矛盾的恶意/损坏帧立即返回明确解码错误，绝不触发 OOM 或 slice bounds panic。
  - **Gemini 全流路径与 Antigravity 非流式有界读取**：Gemini 原生流、Claude Messages 兼容流、Chat Completions 兼容流及 `collectGeminiSSE` 流收集器统一通过 `V14-R10` 建立的有界 SSE 行读取器读取；超长无换行输入按流读取错误终止，**严禁将已读残缺前缀当作合法事件转发给客户端**，正常 `\n`/`\r\n` 与无尾换行 `EOF` 末行语义保持不变。Antigravity `ForwardUpstream` 非流式响应改用统一有界响应体读取器（受 `gateway.upstream_response_read_max_bytes` 约束）。

### V14-R04 请求体内存预算、按尝试补丁结算、孤儿预检与容器自动 sizing
- **来源**：原 `V01-R21`（`6c140b8976`、`957a83f32e`、`0853d16036`、`2273a5d63f`、`c004c962a7`、`03bd718abe`；`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`main` 无 `body_budget.go`、`pkg/sysutil/memory.go`、`moego` 批量 JSON 原地补丁及孤儿工具输出零分配预检，异步图片任务与同步网关亦无内存预留交接。
- **行为契约**：
  - **实例级缓冲预算与 `503` vs `413` 严格区分**：在 `V14-R10` 建立的实例级请求体内存预算基座之上，减少请求 JSON 重复拷贝与反复 `Unmarshal`；实例并发缓冲容量耗尽时按各协议规范返回 **`503 Service Unavailable` 并携带 `Retry-After` 响应头**，单请求体积超过 `max_body_size`/`text_max_body_size` 仍返回 **`413`**，二者绝不混淆。
  - **Responses 孤儿工具输出零分配快速预检（不拒绝合法请求）**：在 OpenAI Responses 转发热路径引入零分配快速扫描预检——当证明 `input` 数组确定无需孤儿工具输出清理（无工具输出项且无 `previous_response_id` 歧义）时，直接跳过整包 JSON 解码；当存在疑似工具输出、转义键、重复键或续写引用时，**保守交由既有清洗逻辑处理**，严格保持 V13-R24（具名无 `call_id` 委托输出保留）与 V13-R26（仅剥离历史孤儿调用）语义不变，**不得将孤儿工具输出直接按 4xx 拒绝**。
  - **按尝试补丁结算与 map 回退可达**：多账号重试/换号过程中，每次请求体补丁尝试独立预留输入尺寸、按实际输出尺寸结算并立即释放上一轮被替换的中间缓冲，多次换号不得累计耗尽预算；当原始字节补丁无法表达复杂结构或触发路径回退时，平滑退回既有已解码 `map[string]any` 改写路径，保证正常请求 100% 可达。
  - **异步图片任务独立可转移预留**：异步图片任务入队时接管（detach）入站请求体已有内存预留（Handler 返回时不再重复释放，亦不双倍扣减），后台任务执行完毕释放；若提交瞬间预算已满则直接 `503` 拒绝创建任务，不得先接收落库再后台统一失败。
  - **容器感知自动 sizing 与 cgroup 挂载点隔离**：当配置文件未设置 `gateway.request_body_memory_budget_bytes` 且环境变量 `GATEWAY_REQUEST_BODY_MEMORY_BUDGET_BYTES` 为空时，自动取 `min(宿主机物理内存, cgroup v1/v2 有效限额, GOMEMLIMIT)` 的 `1/4`，且保底不低于 `1 GiB`；显式配置值（含 `0` 禁用及非空环境变量）始终优先，启动日志输出最终生效预算与检测到的内存上限。读取 cgroup 文件必须通过 `os.Root` 严格限制在挂载点目录内，任何符号链接或 `..` 路径逃逸均无法越界读取宿主机其他文件。

### V14-R05 分页数值范围校验与偏移量饱和防溢出
- **来源**：原 `V01-R22`（`f965280489`、`9aa16c8c66`；`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`backend/internal/pkg/pagination/pagination.go:37-42` 的 `Offset()` 直接计算 `(p.Page - 1) * p.PageSize`，当传入 `page=9223372036854775807` 等极大值时乘法整数溢出为负数，触发 PostgreSQL `OFFSET must not be negative`（HTTP `500`）或内存切片负下标 panic（如 `backend/internal/service/api_key_service.go:705`）。
- **行为契约（消除模糊“或”，按端点类型固化唯一语义）**：
  - **通用分页解析与 `Offset()` 饱和钳制**：`ParsePagination` 使用 `strconv.Atoi` 拒绝超出原生 `int` 范围的数字字面量（非法/超界字面量回退默认页码），并将 `page` 与 `PaginationParams.Offset()` 统一饱和钳制在 `maxPage = math.MaxInt / limit` 以内，确保 `offset >= 0` 且 `offset + limit <= math.MaxInt`；API Key 等内存切片分页统一复用饱和 `Offset()`，极大页码返回空列表与合法分页元数据，绝不 `500`、panic 或因回绕跳到错页。
  - **严格参数校验端点明确返回 `400`**：自带独立严格查询校验的 Prompt 安全审计事件列表（`backend/internal/securityaudit/prompt_handler.go:84`）与运维看板 Token 统计接口（`backend/internal/handler/admin/ops_dashboard_handler.go:298`），在 `page` 或 `page_size` 超出安全算术边界或非法时**明确返回 HTTP `400 Bad Request`**。正常合法分页请求行为零变化。

### V14-R06 站点名称全出口 HTML 转义与 `doc_url` 前后端协议白名单
- **来源**：原 `V01-R23`（`bfb827b879` + 后端保存期纵深校验；`v0.3.9` 不含本项）。
- **`main` 现状（部分落地）**：`backend/internal/web/embed_on.go:294` 已转义首屏 HTML `<title>`，但两类邮件 HTML 正文、管理端测试邮件 HTML 正文、后端设置保存 `doc_url` 校验及前端 3 个页面 `docUrl` 绑定均未防护。
- **行为契约**：
  - **站点名称全 HTML 上下文转义**：首屏嵌入 `<title>`、注册/登录验证码 HTML 邮件正文、密码重置 HTML 邮件正文（含 `siteName` 与 `resetURL`）以及管理后台「发送测试邮件」HTML 正文中的站点名称统一做 HTML 实体转义（`<`、`>`、`&`、`"`、`'`），彻底阻断存储型 HTML/Script 注入；邮件纯文本 `Subject` 保持可读原样，日志不输出未清洗危险 HTML。
  - **`doc_url` 前后端双重协议白名单**：
    1. 后端系统设置保存时，`doc_url` 允许为空字符串（表示隐藏文档入口）或解析后 scheme 为 `http`/`https`（大小写不敏感）且含合法 host 的 URL；`javascript:`、`data:`、`vbscript:`、`file:` 等非 `http/https` 协议一律拒绝保存并返回 `400`。
    2. 前端顶部导航栏（`AppHeader.vue`）、首页（`HomeView.vue`）与 Key 用量查询页（`KeyUsageView.vue`）在渲染 `doc_url` 链接前统一经 `sanitizeUrl` 过滤（存量脏数据非 `http/https` 时回退为空串不渲染链接），正常 HTTPS/HTTP 文档链接保持可点击。

### V14-R07 `go-redis` 升级 `v9.22.0` 修复连接池 nil-context panic
- **来源**：原 `V01-R24`（`99eba19ffc`；承接 `V01-R17` 依赖安全基线，`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`backend/go.mod` 当前为 `github.com/redis/go-redis/v9 v9.17.2`，在高并发连接池饥饿叠加调用方超时风暴下存在上游 `wantConn.ctx == nil` 拨号 panic（`go-redis#3630`）；且 `main` 共有 3 处 `ZRangeByScore` 调用在升级后会被 `golangci-lint` `SA1019` 拦截。
- **行为契约**：
  - 将 `github.com/redis/go-redis/v9` 升级至 `v9.22.0`（或本地若已更高则保高不降），消除连接池 nil-context panic。
  - 同步将 `main` 全部 3 处废弃 `ZRangeByScore` 调用（含 V12 新增的 WS Ingress 并发索引回收）等价迁移为 `ZRangeArgs{..., ByScore: true}`，Redis 线协议参数与 `LIMIT` 行为保持 100% 等价，刷新令牌、并发槽位、用户消息队列、限流与调度语义零变化。

### V14-R08 `req/v3`、QUIC、OpenTelemetry 与 gRPC 依赖安全升级
- **来源**：原 `V01-R25`（`ba5fa6a38f`、`611c30f04f`、`d099c06945`；`v0.3.9` 不含本项）。
- **`main` 现状（部分落地）**：`main` 中 `golang.org/x/image` 已为 `v0.45.0`（高于上游 `v0.41.0`），本地 `seedace_video_service.go` 无上游 `seedance.go` 的大写错误串 lint 违规；但 `imroc/req/v3`、`quic-go`、`otel*` 与 `grpc` 仍停留在旧版本，且本机默认 PATH 未预装 `govulncheck`。
- **行为契约**：
  - 升级 `github.com/imroc/req/v3`（至少 `v3.59.0`）、`github.com/quic-go/quic-go`（至少 `v0.60.0`）、`go.opentelemetry.io/otel` 及 `sdk`/`metric`/`trace`（至少 `v1.44.0` / `otelhttp >= v0.61.0`）与 `google.golang.org/grpc`（至少 `v1.83.2`）；对 `main` 已更高版本的依赖（如 `golang.org/x/image v0.45.0`、`go 1.27.4`）严格保高不降级。
  - 核验本地 `backend/internal/service/seedace_video_service.go` 通过 `go vet` 与 lint 检查，严禁改动 Seedance 视频任务创建/轮询、计费、路由或财务证据。
  - 必须通过固定版本工具执行真实 `govulncheck ./...` 并留存扫描输出作为验收准出证据；若工具执行失败或网络受阻，必须如实标记阻塞，严禁口头宣称“无漏洞”或“公告不可达”。

### V14-R09 上游响应关闭前取消当次 attempt（含 Chat 流式提前取消）
- **来源**：原 `V01-R26`（`3fdd54ca12433a53666f1a58de1ae6bcaa886b0f` 及台账 `upstream-commit-ledger.tsv:448` 归属提交 `be4ab92b2bdcd3e27fbe819546665dd15723912e`；`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`backend/internal/repository/http_upstream.go:199` 的 `Do`/`DoWithTLS` 未派生单次 attempt 独立取消包装，且 `backend/internal/service/openai_gateway_chat_completions.go` 流式转发退出关闭 `resp.Body` 前未先行取消 detached upstream context。
- **行为契约**：
  - `Do` 与 `DoWithTLS` 为每次上游 HTTP attempt 派生独立可取消子上下文；响应 `Body.Close()` 先触发该 attempt 的 `cancel()`，等待并发进行中的 `Read` 观察到取消退出后，再关闭底层响应体或解压器（gzip/deflate/zstd/br 等与非压缩响应同口径）。**严禁取消调用方传入的父上下文**，确保后续错误换号、重试与异步计费不被提前打断。
  - Chat Completions 流式转发（`be4ab92b2b`）在 detached upstream context 生命周期结束关闭 `resp.Body` 前同样先执行 attempt 取消，再与 `V14-R10` 的有界 drain 生命周期无缝衔接。
  - 并发 `Read`/`Close`、重复 `Close`（返回首次关闭错误）及 `Close` 后 `Read`（返回 `http.ErrBodyReadAfterClose`）具备确定性线程安全语义；提前关闭与完整读尽均不遗留 Go `net/http` HTTP/1 EOF waiter，连接池可正常复用；保留既有 tracked body、Grok fallback、Server-Timing 与 inFlight 计数。

### V14-R10 网关内存预算基座、解压/读写超时、SSE 三层约束、会话缓存与后台所有权防护
- **来源**：原 `V01-R27`（`457602c8fc07112fb6e38642adea88a61d7c9759` 混合大提交；`v0.3.9` 不含本项）。
- **`main` 现状（部分落地）**：仅 `ReleaseParsedObjectGraph`、基础 64 MiB 解压常量与 `openai_images_ccai.go` 局部无配置 SSE 桩存在，其余六大防护模块均未落地。本需求是 `V14-R03` 与 `V14-R04` 的前置基础，以下六大子项均须完整落地并独立验收：
  1. **入站请求体与解压预算**：建立实例级 `BodyMemoryBudget`（初始静态默认 `1 GiB`，由 `V14-R04` 进一步升级为容器 `1/4` 自动 sizing，`0` 禁用）；未知长度分块、连续拼接、解压输出与宽松 JSON 规范化均须先预留后分配并及时退还中间缓冲，预读借用（`PrereadBody`，含 V11 Composite 合成路由预读）绝不重复计费；gzip/deflate/zstd 解压输出硬上限 `64 MiB`（读 `上限+1` 字节精确判定溢出拒绝而非静默截断），zstd 限制 `8 MiB` 窗口与单解码 worker（`concurrency=1`）；预算不足返回 `503 + Retry-After`，单请求超限仍返回 `413`。文档如实声明该预算仅约束网关缓冲分配，不等同于整个 Go 进程 heap/RSS 硬上限。
  2. **上下游单次 I/O deadline 与取消后有界 drain**：入站单次 `Read`（与 `V14-R02` 共用 `gateway.request_body_read_timeout_seconds`，默认 `120` 秒）与下游每次 `Write`/`WriteString`/`WriteHeader`/`Flush`（`gateway.downstream_write_timeout_seconds`，默认 `120` 秒，`0` 关闭，范围 `0–3600` 秒）均施加单次 socket 操作 deadline（覆盖 Hijack、FullDuplex 与 HTTP/1 隐式 drain），成功读写后复位，不限制正常长上传或长 SSE 总时长。客户端主动断连后，上游为采集迟到 usage 保留有界总 drain 窗口（普通流默认 `180` 秒，OpenAI 图片 API Key/OAuth 流按图片空闲超时且关闭空闲检查时仍保留 `900` 秒硬上限，心跳 ping 不续期），到期或关闭立即取消 attempt 并释放 body、timer、goroutine 与并发槽。
  3. **SSE 三层约束与 500 MiB 大图片兼容**：新增 `gateway.sse_queue_max_bytes`（默认 `8 MiB`）、`gateway.sse_event_max_lines`（默认 `4096` 个非空行）、`gateway.sse_event_max_bytes`（默认 `0` 表示继承 `gateway.max_line_size`，默认 `500 MiB`）；单项载荷超过 `8 MiB` 但未越过行/事件硬限时允许按队列上限权重**独占队列通过**，绝不破坏本地 `500 MiB` 大内联图片兼容；Grok billing-ping/client-tool 预过滤、Anthropic native pump（含 `gateway_forward_as_*` 与 `gateway_forward_compat_stream`）、Antigravity 流、Responses/Chat/Images 全路径统一接入，取消时立即唤醒不阻塞等待。
  4. **流终态真实性与流累积器零整串复制**：仅当无读取/上游错误且收到上游真实终态事件时才向客户端发出 `completed` 或 `[DONE]`；读错、超限、上游报错或半途截断一律走原协议错误出口，严禁伪造成功终态。原生图片透传在事件分隔符前有界暂存原始行，超限时丢弃未完成残段并走 `response_too_large` 错误而非补 `completed`；客户端断连后仅继续统计 usage，停止累积协议转换输出。旧协议流转换器（`apicompat` 五条转换桥）改用 `streamStringBuffer`/byte accumulator 消除每条 delta 的 `O(N^2)` 整串拷贝，保留既有 seed/replacement（含显式空串）、事件顺序、usage 与快照不可变性，不新建额外翻译器。
  5. **三类会话内存缓存统一有界治理**：`DigestSessionStore`（保持 5 分钟 TTL 与旧 chain 清理）、OpenAI Responses continuation 绑定与 Anthropic digest 绑定统一迁移至共享 `sessionMemoryCache`——每类上限 `16384` 项、`32 MiB`（含每项 `512` 字节 bookkeeping 计费），写入时克隆 key/value 切断对大请求底层 `[]byte` 的引用钉扎，前缀 hash 命中后逐字节复核完整 namespace+key 防碰撞串会话；非空时最多每分钟后台清扫一次过期项，空缓存自动停表，服务优雅关停调用 `Close()`；TTL 过期或 LRU 淘汰仅使会话优化回退普通完整请求路径，不伪造命中或报错。
  6. **异步计费快照隔离、有界通知池与配额内联直写**：所有异步 usage 入队前显式拷贝不可变 model/routing/logging/billing 值快照，严禁异步闭包捕获可复用的 `*gin.Context`、`http.ResponseWriter` 或池化请求对象（防 Gin context 复用导致 `requested_model` 等字段串台）；`BalanceNotifyService` 余额预警与账号配额告警改走共享 `4 worker / 128 队列 / 30 秒超时` 有界执行器，满载时允许 best-effort 丢弃邮件通知并按 5 秒节流日志记录 `dropped_total`，优雅关停 `Stop()` 等待在途通知收尾，**财务扣费与配额账本持久化严禁走该丢弃通道**；当 `billingCacheService` 的 quota flusher 未接管时，用户平台配额 DB 持久化在当前 usage worker 任务内使用 `context.WithoutCancel` + `5` 秒独立超时**内联直写**（消除 `gateway_service.go:10134` 的无界野 goroutine），失败累加 `userPlatformQuotaDBIncrErrorTotal` 并输出 `ALERT` 日志（无后台无限自动重试，主扣费保持幂等）。

### V14-R11 OpenAI Responses 图片输出只凭真实图片结果计数
- **来源**：原 `V01-R28`（`0da1fe28efd4b539181864692ea02b5320862a20`；`v0.3.9` 不含本项）。
- **`main` 现状（未落地）**：`backend/internal/service/image_output_accounting.go:97-115` 的 `addDataArray` 仍直接按 `len(items)` 更新 `maxDataCount`，且第 `147` 行 `addImageOutputItem` 对 `itemType == "image_generation.completed"` 在 `result`/`b64_json`/`url` 全空时仍放行计数，导致含非图片 `data[]` 或空完成帧的纯文本 `/v1/responses` 请求被误按图片张数计费。
- **行为契约**：
  - 顶层 `data[]` 数组仅对 JSON Object 且 `strings.TrimSpace(url) != ""` 或 `strings.TrimSpace(b64_json) != ""` 的元素递增图片计数并采集 `size`；普通文本响应、空 `data: []`、标量元素及不含 `url`/`b64_json` 的对象元素一律计 `0` 张。
  - 所有 `output` / `response.output` 项（**包括 `image_generation.completed`、`image_edit.completed` 与 `image_generation_call`**）必须具备非空 `result`、`b64_json` 或 `url` 之一才允许计入图片张数；仅有 `type`/`id`/`call_id` 而无图片载荷的完成事件一律计 `0` 张。
  - 非流式 JSON、SSE 流与 WebSocket（WS v2 / HTTP bridge）继续共用同一 `openAIImageOutputCounter`：保留 `partial_image` 排除、`id -> call_id -> SHA-256(result)` 去重、尺寸收集优先级、`max(maxDataCount, count)` 合成以及本地 Codex 图片下载/扩展、token 计费与错误换号语义。

## 5. 必须保住的本地行为

- **本地任意错误换号与重试计费完整性**：`V14-R09`/`R10` 取消单次 attempt 时严禁取消调用方父 `ctx`，确保上游失败后的本地换号重试、Grok fallback、tracked body、Server-Timing、`inFlight` 计数与最终计费不受中断。
- **本地请求体读取四项定制契约**：
  1. `413` 单请求超限响应继续保留本地中文客户端文案 `上传的图片太大，请压缩上传的图片`（`backend/internal/pkg/httputil/body.go:59`，受 `grok_audio_body_test.go:129` 保护）；
  2. `multipart/form-data` 二进制音频/图片上传继续跳过宽松 JSON CRLF 规范化（`backend/internal/handler/request_body_read.go:36`）；
  3. 网关请求体改写前继续执行 `V03-R11` `service.CaptureRequestedReasoningEffort(c, body)`（`request_body_read.go:44`）；
  4. Ops 错误诊断上下文 `ops_request_body_diagnostics`（`request_body_read.go:91`）继续保留且绝不写入原始请求体。
- **V11 Grok Voice / Composite 合成路由与 V13 孤儿工具输出兼容**：Grok Voice（`grok_audio.go`）与 Composite 合成路由（`gateway_composite_routing.go`，预读借用不双倍扣减内存预算）保持无损兼容；`V14-R04` 孤儿工具输出预检仅做快速 no-op 跳过，不破坏 V13-R24/R26 既有续写清洗行为。
- **500 MiB 大内联图片与图片计费去重扩展**：`8 MiB` SSE 队列预算允许超 `8 MiB` 的单行大图事件独占通过（仍受 `500 MiB` 行/事件上限保护）；图片输出计数完整保留 `partial_image` 过滤、`id/call_id/result-hash` 去重、尺寸合成及本地 Codex 图片下载扩展。
- **零越界不改既有资产**：不改动本地 Seedance 视频任务/计费/路由/财务证据（`seedace_video_service.go`），不引入上游 `batch_image_*`，不新增或修改已应用数据库迁移，不改动 V08 `adminaccess/catalog.go` 权限路由目录。

## 6. 破坏性变更与上线通知

| 变更 | 影响对象 | 通知内容 |
|---|---|---|
| V14-R01 刷新令牌原子单次消费 | 并发提交同一旧刷新令牌或重放旧令牌的客户端 | 同一旧令牌仅首个原子消费请求可换发新令牌，其余返回 401 无效令牌；Redis 故障时失败关闭暂停续期 |
| V14-R02 / V14-R10 单次读写空闲超时与鉴权分类 | 上传中途停滞 >120s、下游停止读取 >120s、发送非法 UTF-8 API Key 的调用方 | 停滞上传返回 408（Google 为 `DEADLINE_EXCEEDED`），客户端断连记 499，非法 UTF-8 Key 直接 401；持续有字节传输的长上传与长 SSE 不受总时长限制 |
| V14-R04 / V14-R10 实例级请求体内存预算 | 极端高并发大请求突发或大量并发异步图片任务 | 实例缓冲预算耗尽时返回 `503 + Retry-After`（可安全退避重试）；单请求超体积上限仍返回 `413` |
| V14-R05 分页边界防护 | 传入超出 `int` 或算术溢出极大 `page`/`page_size` 的调用方 | 通用分页入口饱和钳制返回空页，安全审计与运维 Token 统计严格入口返回 `400`，不再触发 `500` 或回绕错页 |
| V14-R06 站点名称转义与 `doc_url` 白名单 | 管理端系统设置中的站点名称与文档链接 | HTML 标题与三类邮件正文中的站点名称均按纯文本转义；`doc_url` 仅接受空串或 `http/https` 链接，非法协议保存返回 `400` 且前端不渲染 |
| V14-R07 / V14-R08 Go 与 Redis 依赖安全升级 | 后端编译与运行环境 | 保持 `Go 1.27.4` 及本地更高依赖版本（`x/image v0.45.0`），`go-redis` 升至 `v9.22.0`、`grpc >= v1.83.2`，以真实 `govulncheck` 报告准出 |

## 7. 与路线图的差异

1. **代码基线由 `v0.3.14`/`V04` 更新为最新 `main`（`v0.3.32` / `92ae9c292`）**：V01–V13 均已合入 `main`；原稿关于 V05 尚未合入及 Grok Voice 需待 V11 实现的表述均已过时，V11 的 `grok_audio.go` 与 `gateway_composite_routing.go` 已在 `main` 运行并直接纳入本版 `V14-R02`/`R10` 覆盖与回归范围。
2. **消除 `V14-R02` 与 `V14-R10` 请求体读超时双配置冲突（锚定上游合并提交 `fdfadb2442`）**：上游冻结锚点 `530c5e3a4` 已在合并提交 `fdfadb2442` 中废止 `3425ba3663` 的 `server.request_body_idle_timeout`（60 秒）与 `server/request_body_idle_timeout.go`，统一采用 `457602c8fc` 的 `gateway.request_body_read_timeout_seconds`（默认 120 秒）叠加 `3425ba3663` 的 408/499/413/400 错误分类；本版严格对齐该合并终态，避免挂载两套冲突 deadline 包装。
3. **纠正 `V14-R04` 孤儿工具输出预检语义并补齐 `moego` 依赖与台账提交 `be4ab92b2b`**：核实 `6c140b8976` 源码确认孤儿预检是零分配快速跳过优化（疑似项交既有 `sanitizeOpenAIResponsesOrphanToolOutputsBody` 清洗而非 4xx 拒绝），同步声明其引入的 `github.com/MoeForge/moego v0.1.0-alpha.1`；并将台账 `upstream-commit-ledger.tsv:448` 归属 `V01-R26` 的 `be4ab92b2b` 正式纳入 `V14-R09`。
4. **倒正 `V14-R10` 与 `V14-R03`/`R04` 实施拓扑顺序，并拆分 `V14-R06` 前后端任务**：核实上游祖先链确认 `457602c8fc`（`V14-R10`）先创建 `body_budget.go` 与 `sse_transport_limits.go`，`V14-R03`/`R04` 在其之上演进；同时 `V14-R06` 既含后端邮件转义/保存校验又含前端 3 个 `.vue` 视图改动，按前后分离原则拆为后端先行卡（`V14-T05`）与前端跟进卡（`V14-T11`）。
5. **0 数据库迁移**：`430–439` 为预留给 V14 的迁移编号区间，本版实际不占用任何编号，不新增或修改任何 `backend/migrations/*.sql`。
