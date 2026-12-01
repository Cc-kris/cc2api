# v0.4.5 发布说明（V06 候选）

**分支**：`feat/v06-on-v0317` @ `604dea1f1`
**基线**：`v0.3.17`（`146e08aa8`）
**版本来源**：仅由 git tag 决定（CI 写入 `backend/cmd/server/VERSION`）；本候选内该文件仍为 `0.3.17`，未手改。
**证据台账**：`docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/task-evidence.md`（2026-11-28 复核：60 已验 / 8 局部 / 1 发布边界）

---

## 1. 概览

本版把 Grok 作为一等平台接入：平台目录、模型目录刷新、配额与花费保护、粘性亲和、图片/视频计费快照，以及围绕它们的设置契约、分组价格模型和运维视图。同时补齐「用户平台额度」的 Redis journal + PostgreSQL 游标异步写回路径（默认关闭）。

本版**不新增迁移文件**——260–268、279–282 已在此前历史中落地，本次只携带依赖它们的代码与文档。若目标库仍停在 v0.3.17，升级时这些迁移会按序执行，请务必先读第 3 节与第 7 节。

---

## 2. 新增能力

### 2.1 Grok 平台

- **平台目录**：Grok 进入内置平台目录，前端选择器与后端 `MarshalPlatformCatalogJSON()` 字节一致（`TestFrontendBuiltinPlatformCatalogInSync` 守门）。
- **模型目录刷新**：`grok_catalog_refresh.go` 按账号上游拉取模型清单并回填，失败时保留上次结果。
- **默认上游模式**：新增 `grok_default_base_url_mode`，取值 CLI 聊天代理 / 公共 API / 区域 API（us-east-1、us-west-2、eu-west-1）。仅作用于**未显式配置 base URL 的 Grok 账号的文本请求**；媒体与语音仍走官方 API 主机。
- **容量与限流**：AC63 容量判定、团队级限流、流首包前空闲换号（沿用 V04-T55 策略）。
- **花费保护**：`grok_spending_reauth.go` 在额度/花费异常时标记需重授权；`grok_model_quota_block.go` 做模型级额度阻断；前端账号表显示 `needs-reauth` 状态。
- **粘性亲和**：`grok_sticky_affinity.go` 在同会话内保持上游账号。
- **跨客户端模型映射**：默认**关闭**（迁移 265 以 `ON CONFLICT DO NOTHING` 播种，不覆盖管理员已选值）。
- **媒体计费**：视频任务写入 `billing_snapshot`（迁移 267）与 `first_completed_at`（迁移 268），用于按任务结算。

### 2.2 额度与计费

- **用户平台额度 journal**：Redis Stream `billing:upq:journal:v1` 捕获 + 后台 worker 回放至 PostgreSQL，单条序列化游标（迁移 279）。默认**关闭**。
- **额度生命周期**：日/周/月窗口重置时间入库，备用表与游标支撑重放正确性。
- **搜索计价**：新增 `groups.search_price_per_1k`（迁移 262）与 `groups.web_search_price_per_call`（迁移 282），迁移 263 按 `x_search_price_per_request × 1000` 回填。
- **视频计价**：`groups.video_model_prices`（迁移 261）支持分模型定价。

### 2.3 分组与运维

- **模型清单配置**：`groups.models_list_config`（迁移 280）。
- **操作幂等**：`groups.duplicate_operation_id` + 部分唯一索引（迁移 281），防止重复复制。
- **统一错误视图**：Ops 侧统一错误列表/详情，可筛选、可查看摘要与结果。
- **账号过滤**：分组可要求「仅 OAuth 账号」「隐私已设置账号」。

### 2.4 前端

- 账号创建/编辑弹窗接入 Grok 上游模式、诊断面板与 OAuth 默认值；取消文件选择等边界有 Chromium 证据。
- 对话框焦点陷阱、向导步骤焦点两处缺陷修复。
- 无障碍与重排：390×844 / 1280 双宽度，中英双语；标签页与平台选择器覆盖。
- i18n：新增 28 条英文 / 27 条中文文案，补充缺失回退与管道字面量处理的测试。
- 令牌刷新后台参数可调（见第 4 节）。

### 2.5 协议与流式边界

- 流式：首包前 idle 换号、流中断分类、SSE 错误帧边界（AC102、AC103–110、AC152–153）。
- 协议边角：chat/image 工具桥接、模型输入改写、usage 计费请求 ID 识别等（T40/T51/T52/T65/T66/T68/T69）。

---

## 3. 数据库迁移

应用启动时执行，**单向**，校验和记录在 `schema_migrations`。269–278 有意留空（预留给后续轮次），不会执行任何操作。

| # | 迁移 | 作用 | 回滚影响 |
|---|---|---|---|
| 260 | `drop_platform_check_constraints` | 删除 `user_platform_quotas` 的 platform CHECK（保留 `channel_monitors` 的 CHECK）；平台合法性改由应用层校验 | 不可「干净」回滚：若已写入新平台值，重加约束会失败。需先清洗数据 |
| 261 | `group_video_model_prices` | `groups.video_model_prices` 列 | 保留列无害，旧二进制忽略 |
| 262 | `group_search_price_per_1k` | `groups.search_price_per_1k` 列 | 同上 |
| 263 | `backfill_group_search_price_from_x_search_setting` | 由 `x_search_price_per_request × 1000` 回填每千次价 | 数据性回填，回滚需从备份恢复 |
| 264 | `clear_non_grok_video_generation_config` | **清空**非 grok/seedace/composite 分组的视频价格；先落 `groups_video_price_backup_264` | 从备份表恢复；表保留 |
| 265 | `grok_cross_client_model_map_default_off` | 播种 `grok_cross_client_model_map_enabled='false'`，`ON CONFLICT DO NOTHING` | 改回 `true` 即可 |
| 266 | `prune_unconfigured_user_platform_quotas` | **删除**三项额度均为 NULL 的活跃行；先落 `user_platform_quotas_backup_266`；单事务，备份失败即整体回滚 | 从备份表恢复；删除的历史行原地保留 |
| 267 | `grok_video_task_billing_snapshot` | `grok_video_task_bindings.billing_snapshot` | 附加列，忽略即可 |
| 268 | `grok_video_first_completion` | `first_completed_at` | 同上 |
| 279 | `user_platform_quota_journal` | 新建 `user_platform_quota_journal_cursor`，加 `daily/weekly/monthly_reset_at` | 回滚期间**保留**该表与 Redis stream 元数据；有积压时删除游标会破坏重放 |
| 280 | `group_models_list_config` | `groups.models_list_config` | 附加列 |
| 281 | `group_duplicate_operation_id` | `groups.duplicate_operation_id` + 部分唯一索引 | 索引可单独删除 |
| 282 | `group_web_search_price_per_call` | `groups.web_search_price_per_call` | 附加列 |

**260 / 264 / 266 是唯一三个会改变既有数据的迁移。** 264 与 266 都有备份表，260 没有。演练请按 `release-preflight-and-rollback.md` 逐条记录耗时与空间。

---

## 4. 配置项与默认值

均可在 `deploy/config.example.yaml` 找到对应注释。

| 配置 | 默认 | 说明 |
|---|---|---|
| `billing.user_platform_quota_flusher_enabled` | `false` | journal 回放开关；**本版默认关闭，走同步直写** |
| `billing.user_platform_quota_flush_interval_ms` | `2000` | 回放间隔 |
| `billing.user_platform_quota_flush_batch_size` | `1000` | 单批上限，实际封顶 6000 |
| `billing.user_platform_quota_cache_ttl_seconds` | `86400` | 额度投影缓存 |
| `token_refresh.candidate_page_size` | `200` | 每页候选账号数（上限 1000） |
| `token_refresh.provider_concurrency` | `4` | 每平台并发刷新（上限 32） |
| `token_refresh.provider_qps` | `2` | 每平台每进程速率（上限 100） |
| `token_refresh.provider_failure_threshold` | `3` | 周期内连续失败熔断阈值（上限 100） |
| `token_refresh.attempt_timeout_seconds` | `15` | 单次上游刷新超时（上限 300） |
| `token_refresh.cycle_timeout_seconds` | `240` | 后台周期超时（上限 3600） |
| `settings.grok_cross_client_model_map_enabled` | `false`（DB 播种） | 跨客户端模型映射 |

`TestDeployConfigExampleLoadsWithV06Defaults` 保证示例文件可被真实配置结构解析且默认值符合预期。

---

## 5. 破坏性与行为变化

1. **额度约束下移（260）**：数据库不再拒绝未知 platform；写错平台不会在 SQL 层报错，改为应用层校验。依赖数据库约束做兜底的运维脚本会失去这层保护。
2. **非 Grok 分组视频价格被清空（264）**：grok / seedace / composite 之外的分组，其 `video_price_*` 与 `video_model_prices` 会被置空，值保存在 `groups_video_price_backup_264`。若此前靠这些字段定价，升级后视频价格会变为未配置。
3. **空额度行被删除（266）**：三项额度均 NULL 的活跃行会被删除并归档。注意 `0` 是「已配置的限额」，不会被删。
4. **搜索价语义变更（262/263）**：从「每次请求」改为「每千次」。回填按 ×1000 换算，但**未做四舍五入以外的取整假设**，价格表如有非标准配置需人工核对。
5. **跨客户端模型映射默认关闭（265）**：新建库与未显式设置过的库都为 `false`；已显式设为 `true` 的不受影响。
6. **额度回放默认关闭**：升级后仍走同步直写。启用 flusher 是独立动作，需按 `deploy/QUOTA_JOURNAL.md` 的「启用 / 备份恢复 / 停用回滚」三节执行。
7. **仓储方法重命名**：`ResetQuotaUsed` → `ResetQuotaUsedAndClearRateLimitCooldown`。仅影响进程内接口实现，无外部 API 变更，但 fork 自有插件若实现该接口需同步。
8. **`validator/v10` 变为直接依赖**：`go.mod` 变更，`go mod tidy` 不再把它降回 indirect。
9. **VERSION 仍为 `0.3.17`**：本地构建出的二进制会自报 0.3.17，正式版本号只在打 tag 后由 CI 写入。

---

## 6. 升级步骤

1. **备份**：PostgreSQL 全量 + Redis 快照（`billing:upq:journal:v1` 若曾启用，连同游标一起）。
2. **预检**：核对 `schema_migrations` 当前最大版本，确认 260–268、279–282 里已执行的部分（历史迁移可能已跑过）。
3. **演练**：在生产副本上跑一遍迁移，记录 260/264/266 的耗时与空间；核对 264/266 备份表行数。
4. **部署**：滚动更新；迁移在启动时执行，**保持 flusher 关闭**。
5. **验证**：
   - 分组视频/搜索价格页可读；
   - Grok 账号创建、诊断、模型目录刷新；
   - 额度页显示与写入；
   - `XLEN billing:upq:journal:v1` 为 0（未启用时应为 0 或不存在）。
6. **观察**：至少覆盖一个计费周期再考虑开启 flusher。

---

## 7. 回滚

- **代码回滚**：旧二进制忽略 261/262/267/268/280/281/282 的附加列，可安全回退。
- **不可静默回退的三项**：
  - 260：重加 platform CHECK 前必须确认库内不存在历史集合外的平台值；
  - 264：从 `groups_video_price_backup_264` 恢复；
  - 266：从 `user_platform_quotas_backup_266` 恢复，删除的历史行不会自动回来。
- **flusher 回滚顺序**（详见 `deploy/QUOTA_JOURNAL.md`）：停新流量 → 等 worker 排空 → `XLEN billing:upq:journal:v1` 为 0 → 各实例关闭 `billing.user_platform_quota_flusher_enabled` → 在恢复流量**之前**做一次受控直写，同时核对额度视图与 PostgreSQL 落库 → 确认 journal 仍空、游标未前进。
- **回滚时保留**：迁移 279 的表、Redis stream 元数据与游标。有积压时删除游标会同时破坏重放与重置保护。

---

## 8. 已知边界（未在真实环境验证）

以下项目本地证据充分，但**不能当作生产已验证**：

1. **生产副本迁移演练未做**：T17/T19 台账明确待办，含 260/264/266 的耗时、空间与回滚。
2. **真实供应商联验未做**：Grok 四模式（AC41）、真实 OAuth/SSO（AC38）、视频代理、WebSocket 长连接。
3. **flusher 多实例与故障切换未验**：本地为单进程合成场景；多实例停用、配对恢复、实际告警投递均待预发。
4. **arm64 正式镜像未通过**：T16 因 Alpine 3.21 APK 索引缺失未构建出正式 arm64 镜像，不计为通过；GoReleaser 的 amd64+arm64 需在 CI 复验。
5. **无障碍 200% 缩放未真机验证**：390×844 的 200% 缩放在 jsdom 下无法证伪。
6. **调度快照重建耗时与 Redis 键数（AC03）未在预发测量**。
7. **密钥扫描放行待审批**：3 条 Google OAuth `client_secret` 的 allowlist 需书面批准。

按台账口径：60 卡已验、8 卡局部、1 卡仅剩发布边界。局部与边界项即上表。

---

## 9. 本地验证快照（2026-11-28）

| 门禁 | 结果 |
|---|---|
| `make secret-scan`（worktree，4287 文件） | PASS |
| `make verify-staging-manifest` | PASS（443 include / 115 exclude，0 未分类） |
| `git diff --check` | PASS |
| 后端 `go build ./...` | PASS |
| 后端 `go vet`（default / unit / integration） | PASS |
| 后端测试（`-race`，离线） | default tag 43 包 / unit tag 48 包，全部 PASS |
| 前端 `pnpm typecheck` | PASS |
| 前端 `pnpm test:run` | 229 文件 / 1336 项 PASS |
| `TestDeployConfigExampleLoadsWithV06Defaults` | PASS |
| `TestFrontendBuiltinPlatformCatalogInSync` | PASS |

这些是**本地离线**结果（`GOPROXY=off`）。它们证明代码自洽，不证明真实环境可用。
