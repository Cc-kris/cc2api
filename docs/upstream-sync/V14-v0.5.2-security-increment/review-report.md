# V14 文档审核记录（2026-12-31）

结论：经过对当前 `main` 代码库（`92ae9c292` / `v0.3.32`，V01–V13 均已合入）、全部 11 项需求对应的 23 条上游提交（含台账提交 `be4ab92b2b` 与并行分支合并锚点 `fdfadb2442`）及 `upstream-commit-ledger.tsv` 台账的逐文件代码级核验与重构修订，V14 四份主文档已达到**可进入研发**标准，可直接从最新 `main` 切分支按任务卡 DAG（Wave 0–Wave 3）启动研发。本结论仅代表文档契约、代码基线、拓扑顺序、台账对账、权限、i18n 与验收闭环完成，不代表实现、测试、发布或生产验收完成。

## 审核范围与基线
- 四份主文档：[PRD](prd.md)、[技术方案](tech-design.md)、[任务卡](tasks.md)、[验收标准](acceptance.md)。
- `main` 代码基线：`92ae9c292`（`chore(release): v0.3.32`）。V01–V13 均已合入 `main`；后端工具链 `Go 1.27.4`（`backend/go.mod`）；数据库迁移最新编号已达 `401`（V14 预留区间 `430–439`，本版 **0 迁移**全部留空）；鉴权快照版本 `apiKeyAuthSnapshotVersion = 24`（`backend/internal/service/api_key_auth_cache_impl.go:18`，本版不变）；前端采用平铺 5 语言包（`frontend/src/i18n/locales/{en,zh,de,fr,ru}.ts`，受 `pnpm --dir frontend check:i18n` 门禁校验）。
- 首轮审核判定原稿**不合格**（存在 12 类阻塞级研发缺陷：代码基线严重过时、`V14-R02` 与 `V14-R10` 双套读超时包装架构冲突、`V14-T09` 与 `V14-T03`/`T04` 拓扑依赖倒置、`V14-R04` 孤儿工具输出预检语义写反、台账提交 `be4ab92b2b` 遗漏、15+ 处不存在的上游拆分路径引用、`openai_images_ccai.go` 重定义编译冲突、V11 合成路由双倍扣预算、`V14-R06` 漏前端与邮件转义、`V14-R01`/`R07` 漏 `main` 新增调用点等），已全部在四份主文档中修订闭环，并经 `review-check.py`、`_evidence/check_docs.py`、`_evidence/check_v12_v16.py V01 V14` 及全部 168 处 `main` 源码 `file:line` 非空行锚点核验清零。

## 已解决的研发阻塞

| 主题 | 原稿阻塞问题 | 修订后的最终契约 |
|---|---|---|
| 代码基线严重过时且缺 `main` 逐项对账 | 缺第 0 节基线锚点；仍称实施基线为 `v0.3.14`（`afacb727b`）与 `V04`（`v0.3.15`）、V05 未合入、Grok Voice 待 V11 实现；未核验 11 项需求在 `main`（`v0.3.32`）的落地程度 | 新增 PRD 第 0 节锚定最新 `main`（`92ae9c292` / `v0.3.32`）；逐文件核验全部 11 项：**0 项已落地**、**4 项部分落地（补齐缺口：`R02/R06/R08/R10`）**、**7 项未落地（完整移植：`R01/R03/R04/R05/R07/R09/R11`）**，纳入 V11 `grok_audio.go` 与 `gateway_composite_routing.go` |
| `V14-R02` 与 `V14-R10` 双套请求体读超时包装冲突 | 原稿机械拼接并行分支 `3425ba3663` 与 `457602c8fc`：同时要求新增 `server.request_body_idle_timeout`（60s，`server/request_body_idle_timeout.go`）与 `gateway.request_body_read_timeout_seconds`（120s，`pkg/httputil/read_timeout.go`），两层 wrapper 在同一 `http.Server` 互相覆盖 deadline | 核实上游合并提交 `fdfadb2442` 与冻结锚点 `530c5e3a4`：彻底移除已废止的 `server.request_body_idle_timeout`，统一采用 `gateway.request_body_read_timeout_seconds`（默认 120s，0 关闭，0–3600），并固化 HTTP/1 先判底层读超时 `408` 再判 `ctx.Err()`（防误判 `499`） |
| `V14-T09` 与 `V14-T03`/`T04` 拓扑依赖倒置（编译必挂） | 原稿将实施顺序定为 `T03 -> T04 -> T09`，且 `T03`/`T04` 不依赖 `T09`；实际 `body_budget.go` 与 `sse_transport_limits.go` 均由 `457602c8fc`（`T09`）首次创建，`T03`/`T04` 在其之上修改 | 倒正执行波次与 DAG：`V14-T02` + `V14-T08` → `V14-T09`（拆细为 T09a–T09e 5 个子批次）→ `V14-T03` 与 `V14-T04`（拆细为 T04a–T04d 4 个子批次）；`go.mod` 修改卡按 `T06 -> T07 -> T04` 串行排布消除合并冲突 |
| `V14-R04` 孤儿工具输出预检契约写反（P0 生产中断风险）并漏声明 `moego` 依赖 | 原 PRD 与 `V14-AC06` 误写为“转发前**拒绝**孤儿工具输出”，与 `6c140b8976` 源码及 V13-R24/R26 续写兼容直接相反；且漏写新增依赖 `github.com/MoeForge/moego` | 依据 `openai_responses_orphan_precheck.go` 源码纠正为零分配 no-op 快速跳过预检（疑似项 100% 委托既有 `sanitizeOpenAIResponsesOrphanToolOutputsBody` 清洗，绝不误返 4xx）；显式声明 `github.com/MoeForge/moego v0.1.0-alpha.1` |
| 台账提交 `be4ab92b2b` 被遗漏 | `upstream-commit-ledger.tsv:448` 归属 `V01-R26`（即 `V14-R09`）的 `be4ab92b2b`（Chat 流式关闭 `resp.Body` 前先行取消 detached upstream context）在原四份文档中完全未引用 | 将 `be4ab92b2b`、`openai_gateway_chat_completions.go` 落点与 `openai_gateway_chat_completions_cancellation_test.go` 完整纳入 `V14-R09`、`V14-T08` 与 `V14-AC11`，台账对账 **0 遗漏** |
| 引用 15+ 处 `main` 不存在的上游拆分路径 | 原稿引用 `deploy/EDGE_SECURITY.md`、`service/gateway_usage_billing.go`、`antigravity_gateway_upstream.go`、`gateway_claude_oauth_body.go`、`setting_handler_email.go`、`seedance.go` 等不存在路径且缺 `backend/internal/` 前缀 | 技术方案第 1 节新增「上游拆分文件 → CCAI `main` 合并文件映射表」；全部 62 个既有文件路径与 168 处行号锚点经脚本对 `main` 校验，16 个新建文件统一显式标注 `（新增）` |
| `openai_images_ccai.go` 重定义冲突、本地 413 中文提示冲毁与 V11 合成路由双倍扣预算 | 未发现 `openai_images_ccai.go:177-290` 已含局部 `sseQueueBudget`/`boundedSSELineReader` 桩（移植 `sse_transport_limits.go` 直接重定义报错）；未保护本地 413 中文文案与 multipart 豁免；未处理 `gateway_composite_routing.go` 预读重复扣预算 | 明确在 `V14-T09` 删除 `openai_images_ccai.go:174-290` 重复局部桩；硬断言保护 `RequestBodyTooLargeClientMessage`（`grok_audio_body_test.go:129`）、multipart 豁免、`V03-R11` 与 `ops_request_body_diagnostics`；`gateway_composite_routing.go:77,132` 改用 `NewPrereadBody` |
| `V14-R06` 漏前端 3 视图与邮件转义，违反前后分离 | 原稿把 `V14-T05` 标为纯后端，漏掉 `email_service.go:478,666`、`setting_handler.go:4064` 测试邮件转义及 `AppHeader.vue`/`HomeView.vue`/`KeyUsageView.vue` 的 `sanitizeUrl` | 补齐后端三处邮件 HTML 转义与 `PUT /api/v1/admin/settings` `doc_url` 协议白名单校验（`V14-T05` 后端先行合入冻结），拆出独立前端跟进卡 `V14-T11`（`依赖：V14-T05`）落实前端三视图 `sanitizeUrl` 与 Vitest/浏览器回归 |
| `V14-R01` 漏 2 处新测试桩、`V14-R07` 漏 3 处 `ZRangeByScore`、`V14-R05` 口径含糊 | `main` 新增 2 处 `session_binding_test.go` 测试桩未列；`go-redis v9.22.0` 升级未列 3 处废弃 `ZRangeByScore`（含 V12 新增 `concurrency_cache.go:987`）致 `SA1019` 必挂；`R05` 含糊写“截断或 400” | `V14-T01` 完整锁定全部 7 处测试桩有状态单次消费；`V14-T06` 锁定全部 3 处 `ZRangeByScore -> ZRangeArgs`；`V14-R05` 固化通用入口 `math.MaxInt/limit` 饱和钳制、`prompt_handler` 与 `ops_dashboard_handler` 越界返回 `400` |
| 工程总验门禁与真实 `govulncheck` 执行方案缺失 | 未核验 V08 `adminaccess/catalog.go` 与前端 5 语言包 `pnpm check:i18n`，本机未预装 `govulncheck` 缺固定执行指令 | 逐提交核验确认 **0 新增管理路由**、**0 新增 i18n 键**、**0 迁移（`430–439` 留空）**；明确 `go run golang.org/x/vuln/cmd/govulncheck@latest ./...` 真实扫描准出门禁，新增总验卡 `V14-T12` 与 `V14-AC17` |

## 自动化验证证据

可随时复跑：
```bash
python3 /Users/mac/Documents/Dev/sub2apis/docs/upstream-sync/V14-v0.5.2-security-increment/review-check.py
python3 /Users/mac/Documents/Dev/sub2apis/docs/upstream-sync/_evidence/check_docs.py
python3 /Users/mac/Documents/Dev/sub2apis/docs/upstream-sync/_evidence/check_v12_v16.py V01 V14
```

- `V14/review-check.py`：**0 问题**（11 项需求、12 张任务卡、17 条验收用例、0 迁移、62 个 `main` 既有文件路径全部存在、168 处 `main` 源码 `file:line` 锚点全部存在且非空、28 个引用提交全部经 `git cat-file` 验证存在、台账 V14 归属 `covered`/`missing` 提交 **0 遗漏**、DAG 0 环、拓扑不变量与前后分离依赖 100% 满足、0 表体不一致、0 过时基线与反向契约表述）。
- 全仓 `_evidence/check_docs.py`：**V14 通过（0 问题）**。
- 迁出映射 `_evidence/check_v12_v16.py V01 V14`：**37 对映射（11 R / 10 T / 16 AC）0 问题**。
- 文档哈希快照（本次审核终稿）：
  - `prd.md`：38,837 bytes / `303138b81b2ca81f5756a985bc18db3bd5224c6df021a2db1bb35655e906f1b7`
  - `tech-design.md`：60,287 bytes / `4fda11feb8f37eeed61ae4b1aa86fcea9a5c60f483860b3b9ca63fec1cf32a56`
  - `tasks.md`：29,794 bytes / `ed2255e915b38f672f9b5e42b2268a1cd45c6cf3bf79c32de2841020d033a461`
  - `acceptance.md`：23,309 bytes / `ef7bd9dbb5182819efe0fd3fd874b46b620158f9a01ad8cd20b5bc9300f9b2d7`
