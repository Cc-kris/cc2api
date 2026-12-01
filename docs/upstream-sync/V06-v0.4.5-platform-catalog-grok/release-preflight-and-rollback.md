# V06 (v0.4.5 Platform Catalog & Grok) 上线前检查、回滚 SQL 与上线后观察发布包

- **当前工作树**：`<repo>`（共享工作树，绝对路径已脱敏），分支 `feat/v06-on-v0317`。
- **最后已提交 HEAD**：`604dea1f1`。工作树另有 211 个已跟踪修改与 317 个未跟踪文件（纳入/排除清单见仓库根部 `V06_STAGING_MANIFEST.tsv`），因此本文的源码证据针对“HEAD + 未提交工作树”，发布时以提交后的 SHA 为准。
- **历史基线**：`9b3fcf1f8`（原分支 `swarm/t16-t17-gate`）仅作为早期门禁记录保留，不再代表当前代码。
- **行号说明**：第 4 节中的行号是 2026-11-28 快照，会随编辑漂移。核对时以文件内的符号名或配置键为准。
- **secret-scan 门禁（2026-11-28 本地复跑）**：`make secret-scan`（即 `python3 tools/secret_scan.py --mode worktree`）退出 0，输出 `Secret scan OK`，扫描 4268 个文件（已跟踪 4078，manifest include 420，exclude 117，非文本证据 0）。此前记录的失败已不再复现，原因是 `tools/secret_scan.py` 的 `ALLOWED_FINDINGS` 现已按「仓库相对路径 + 规则名 + 命中值 SHA-256」精确放行 3 处 Google OAuth 内置客户端 secret：`backend/internal/pkg/antigravity/oauth.go:73`、`backend/internal/pkg/antigravity/oauth_test.go:690`、`backend/internal/pkg/geminicli/constants.go:42`。三处在基线 `146e08aa8` 已存在，并非 V06 新增；`constants.go` 的真实值由 `0fe09f1d4` 有意恢复。**仓库内未找到负责人对该放行的书面批准记录。** 发布前须由负责人确认放行，或改为环境变量注入（需改 `backend/**`，不在本次范围内）。在确认前，发布门禁不得声明 secret-scan 已获批准通过。
- **最新本地门禁（2026-11-28，离线）**：`go build`/`go vet` 默认、`unit`、`integration` 标签全部退出 0；`go test ./...` 默认 43 包、`unit` 标签 48 包全部 ok；`go mod verify` 通过；`TestFrontendBuiltinPlatformCatalogInSync` 与 `TestDeployConfigExampleLoadsWithV06Defaults` 通过；PG17 容器 `--pull never --network=none` 内 272 个迁移从空库应用成功，V06 的 13 个迁移重复两轮幂等。详见 [release-gate-audit-2026-11-28.md](./release-gate-audit-2026-11-28.md)。`tools/test_secret_scan.py`（47 项）与 `tools/test_verify_staging_manifest.py`（9 项）通过；`tools/verify_staging_manifest.py` 通过（include 420、exclude 117）。Redis journal 集成回归依赖 testcontainers，未在离线门禁内执行。
- **前端本地验收**：[local-frontend-acceptance-2026-11-28.md](./local-frontend-acceptance-2026-11-28.md)（OS 级禁网 Chromium 实点，中英 × 桌面/窄屏）。完整前端 Vitest 229 文件／1336 项，全绿无回归。真实供应商、预发与真机可访问性仍未验证，见第 4 节第 14 项。
- **覆盖迁移**：`260`–`268`、`279`–`282`（共 13 个 SQL 文件；`269`–`278` 刻意留空）
- **关联文档**：
  - `deploy/config.example.yaml`（运行时配置示例与默认值）
  - `deploy/README.md`（迁移 `267` Grok 延迟视频计费升级/回滚约束）
  - `deploy/QUOTA_JOURNAL.md`（迁移 `279` 用户平台配额 Redis journal 启用前条件与排空回滚步骤）
- **执行边界说明**：本文档中所有 SQL 均基于 `backend/migrations/` 实际文件逐字核对表名、列名、索引名与约束名；**生产只读巡检、生产副本迁移演练与运营签核必须由运维在目标环境执行，本地离线测试不替代生产环境验证**。

---

## 1. V06 迁移总账（260–282 逐文件核对）

> 下列对象名与 `backend/migrations/260_*.sql`–`282_*.sql` 逐字一致，均支持幂等重入（不需要 `_notx`）。

| 编号 | 文件名 | 涉及表 / 列 / 索引 / 约束 / 配置键 | 回滚策略 |
|---|---|---|---|
| 260 | `260_drop_platform_check_constraints.sql` | `user_platform_quotas`：`DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check`（**保留** 125/128/169/209 的 `channel_monitors` 与 `channel_monitor_request_templates` provider CHECK 约束） | 仅在确有必要时执行第 3.1 节模板重加 9 平台 `CHECK (...) NOT VALID` + `VALIDATE CONSTRAINT` |
| 261 | `261_group_video_model_prices.sql` | `groups`：`ADD COLUMN IF NOT EXISTS video_model_prices JSONB` | 增量列；代码回滚时保留（若强制删列必须先完成 264 回滚） |
| 262 | `262_group_search_price_per_1k.sql` | `groups`：`ADD COLUMN IF NOT EXISTS search_price_per_1k DECIMAL(20,8)` | 增量列；代码回滚时保留 |
| 263 | `263_backfill_group_search_price_from_x_search_setting.sql` | 读 `settings`（`key = 'x_search_price_per_request'`），将 `ROUND(value * 1000, 8)` 回填到 `groups.search_price_per_1k`（条件：`platform = 'grok' AND deleted_at IS NULL AND search_price_per_1k IS NULL`，且旧值符合迁移中的十进制格式、换算后的千次价在 `(0, 1e12)` 范围内） | 原设置键 `x_search_price_per_request` 未被修改或删除；回滚代码即恢复按次定价，列值可留 |
| 264 | `264_clear_non_grok_video_generation_config.sql` | 建备份表 `groups_video_price_backup_264`（列：`group_id`, `platform`, `video_price_480p`, `video_price_720p`, `video_price_1080p`, `video_model_prices`, `backed_up_at`）；清空 `groups` 中 `platform NOT IN ('grok', 'seedace', 'composite')` 的上述 4 列 | 执行第 3.2 节模板从 `groups_video_price_backup_264` 恢复 |
| 265 | `265_grok_cross_client_model_map_default_off.sql` | `settings`：`INSERT INTO settings (key, value, updated_at) VALUES ('grok_cross_client_model_map_enabled', 'false', NOW()) ON CONFLICT (key) DO NOTHING` | 不覆盖管理员已有显式配置；如需回退可按业务决定在管理端或 SQL 调整该 key |
| 266 | `266_prune_unconfigured_user_platform_quotas.sql` | 建归档表 `user_platform_quotas_backup_266 (LIKE user_platform_quotas INCLUDING DEFAULTS)`（无 `users` 外键）；单事务删除并归档 `user_platform_quotas` 中 `deleted_at IS NULL AND daily_limit_usd IS NULL AND weekly_limit_usd IS NULL AND monthly_limit_usd IS NULL` 的全部 15 列 | 执行第 3.3 节模板从 `user_platform_quotas_backup_266` 安全补回（含孤儿用户与唯一索引冲突保护）；代码回滚后旧版遇缺行亦会 fail-open 重建 |
| 267 | `267_grok_video_task_billing_snapshot.sql` | `grok_video_task_bindings`：`ADD COLUMN IF NOT EXISTS billing_snapshot JSONB`（可空、不回填，`NULL` 表示旧版创建时计费） | 保留增量列与去重记录；详见 `deploy/README.md`“Grok video billing upgrade (migration 267)” |
| 268 | `268_grok_video_first_completion.sql` | `grok_video_task_bindings`：`ADD COLUMN IF NOT EXISTS first_completed_at TIMESTAMPTZ`（可空、不回填） | 保留增量列；不改变 267 结算语义 |
| 279 | `279_user_platform_quota_journal.sql` | 新建表 `user_platform_quota_journal_cursor`（`singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton)`, `last_ms BIGINT NOT NULL DEFAULT 0`, `last_seq BIGINT NOT NULL DEFAULT 0`）；`user_platform_quotas` 新增可空列 `daily_reset_at`, `weekly_reset_at`, `monthly_reset_at` (`TIMESTAMPTZ`) | 默认 flusher 关闭仍须执行迁移（新二进制管理端 reset 路径依赖新列）；回滚前若曾开启 flusher 须先停流排空 `billing:upq:journal:v1` 并保留增量表/列，详见 `deploy/QUOTA_JOURNAL.md` |
| 280 | `280_group_models_list_config.sql` | `groups`：`ADD COLUMN IF NOT EXISTS models_list_config JSONB NOT NULL DEFAULT '{}'::jsonb` | 增量列；代码回滚时保留 |
| 281 | `281_group_duplicate_operation_id.sql` | `groups`：`ADD COLUMN IF NOT EXISTS duplicate_operation_id VARCHAR(64)`；唯一索引 `idx_groups_duplicate_operation_id_active ON groups (duplicate_operation_id) WHERE duplicate_operation_id IS NOT NULL AND deleted_at IS NULL` | 增量列与部分唯一索引；代码回滚时保留 |
| 282 | `282_group_web_search_price_per_call.sql` | `groups`：`ADD COLUMN IF NOT EXISTS web_search_price_per_call DECIMAL(20,8)` | 增量列；代码回滚时保留 |

---

## 2. 生产上线前只读巡检 SQL（可直接执行）

> 全部查询为纯 `SELECT` 只读语句，建议在生产从库或只读事务（`BEGIN TRANSACTION READ ONLY;`）中执行，并留存输出作为 T17 变更评审附件。

### 2.1 检查项 #1：`user_platform_quotas_platform_check` 定义与平台分布

```sql
-- 1a. 查看当前 user_platform_quotas_platform_check 约束定义（预期与 214 迁移的 9 个平台一致）
SELECT c.conname,
       pg_get_constraintdef(c.oid) AS constraint_def
FROM pg_constraint c
JOIN pg_class t ON t.oid = c.conrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = 'public'
  AND t.relname = 'user_platform_quotas'
  AND c.conname = 'user_platform_quotas_platform_check';

-- 1b. 确认渠道监控相关 CHECK 约束清单（迁移 260 不得删除这些约束）
SELECT t.relname AS table_name,
       c.conname,
       pg_get_constraintdef(c.oid) AS constraint_def
FROM pg_constraint c
JOIN pg_class t ON t.oid = c.conrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = 'public'
  AND t.relname IN ('channel_monitors', 'channel_monitor_request_templates')
  AND c.contype = 'c'
ORDER BY t.relname, c.conname;

-- 1c. user_platform_quotas 按 platform 分组计数（含总计、活跃、软删）
SELECT platform,
       count(*) AS total_rows,
       count(*) FILTER (WHERE deleted_at IS NULL) AS active_rows,
       count(*) FILTER (WHERE deleted_at IS NOT NULL) AS soft_deleted_rows
FROM user_platform_quotas
GROUP BY 1
ORDER BY 1;
```

### 2.2 检查项 #2：`x_search_price_per_request` 当前值与 Grok 分组清单

```sql
-- 2a. 查看全局 x_search_price_per_request 与 grok_cross_client_model_map_enabled 当前值
SELECT key, value, updated_at
FROM settings
WHERE key IN ('x_search_price_per_request', 'grok_cross_client_model_map_enabled')
ORDER BY key;

-- 2b. 预览迁移 263 实际会回填的分组及千次价。
-- 迁移 262 尚未执行时，读行 JSON 中缺失的键也得到 NULL。
WITH legacy AS (
    SELECT CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
           THEN btrim(value)::numeric * 1000 END AS price
    FROM settings WHERE key = 'x_search_price_per_request'
)
SELECT g.id, g.name, g.platform, g.status, g.rate_multiplier, g.created_at,
       ROUND(legacy.price, 8) AS search_price_per_1k
FROM groups AS g CROSS JOIN legacy
WHERE legacy.price > 0 AND legacy.price < 1000000000000
  AND g.platform = 'grok' AND g.deleted_at IS NULL
  AND to_jsonb(g)->>'search_price_per_1k' IS NULL
ORDER BY g.id;
```

### 2.3 检查项 #3：非 Grok / Seedace / Composite 视频价将被迁移 264 清空的分组名单

执行 3a 前先确认当前库结构。执行迁移 261 后，使用 3b 和 3c 核对包含模型级视频价的实际影响范围。副本演练在执行 264 前记录两份明细。

```sql
-- 3a. 按 platform 统计配置了旧视频价格列的分组数，适用于迁移 261 前
SELECT platform, count(*) AS groups_with_video_price
FROM groups
WHERE video_price_480p IS NOT NULL
   OR video_price_720p IS NOT NULL
   OR video_price_1080p IS NOT NULL
GROUP BY 1
ORDER BY 1;

-- 3b. 明细：将被迁移 264 备份并清空的分组（排除 grok / seedace / composite）
SELECT id AS group_id,
       name,
       platform,
       deleted_at,
       video_price_480p,
       video_price_720p,
       video_price_1080p,
       video_model_prices
FROM groups
WHERE platform NOT IN ('grok', 'seedace', 'composite')
  AND (video_price_480p IS NOT NULL
       OR video_price_720p IS NOT NULL
       OR video_price_1080p IS NOT NULL
       OR video_model_prices IS NOT NULL)
ORDER BY platform, id;

-- 3c. 明细：将被迁移 264 保留的 seedace / composite / grok 视频价分组
SELECT id AS group_id,
       name,
       platform,
       deleted_at,
       video_price_480p,
       video_price_720p,
       video_price_1080p,
       video_model_prices
FROM groups
WHERE platform IN ('grok', 'seedace', 'composite')
  AND (video_price_480p IS NOT NULL
       OR video_price_720p IS NOT NULL
       OR video_price_1080p IS NOT NULL
       OR video_model_prices IS NOT NULL)
ORDER BY platform, id;
```

### 2.4 检查项 #4：`sales_pricing_resolver_enabled` 当前值（确认 Seedance 定价路径）

```sql
SELECT key, value, updated_at
FROM settings
WHERE key = 'sales_pricing_resolver_enabled';
```

- 结果解读：
  - `value = 'true'`：Seedance 走销售定价解析器（按秒/模型规则定价）；
  - 缺失或 `value = 'false'`：Seedance 走旧 `groups.video_price_*` 路径，迁移 `264` 显式保留 `seedace` 价格列，上线后须持续观察 `seedace legacy video pricing is not configured` 与 `seedace per-second pricing is not configured` 日志保持 0 次。

### 2.5 检查项 #5：排查线上依赖 `gpt-*` / `claude-*` 走 Grok 分组的客户

> 注意：`usage_logs` 为按月分区表，务必携带 `u.created_at` 时间窗口过滤以触发分区裁剪。

```sql
-- 5a. 最近 30 天 Grok 分组上所有客户端请求模型分布
SELECT COALESCE(NULLIF(btrim(u.requested_model), ''), u.model) AS client_model,
       count(*) AS req_count,
       count(DISTINCT u.user_id) AS distinct_users,
       count(DISTINCT u.api_key_id) AS distinct_api_keys,
       max(u.created_at) AS last_seen_at
FROM usage_logs u
JOIN groups g ON g.id = u.group_id
WHERE g.platform = 'grok'
  AND u.created_at >= NOW() - INTERVAL '30 days'
GROUP BY 1
ORDER BY req_count DESC;

-- 5b. 仅筛出受迁移 265（默认关闭跨客户端模型映射）影响的模型及受影响用户/API Key
SELECT u.group_id,
       g.name AS group_name,
       u.user_id,
       u.api_key_id,
       COALESCE(NULLIF(btrim(u.requested_model), ''), u.model) AS client_model,
       count(*) AS req_count,
       max(u.created_at) AS last_seen_at
FROM usage_logs u
JOIN groups g ON g.id = u.group_id
WHERE g.platform = 'grok'
  AND u.created_at >= NOW() - INTERVAL '30 days'
  AND lower(COALESCE(NULLIF(btrim(u.requested_model), ''), u.model)) ~ '^(gpt-|codex-|o[134](-|$)|claude-)'
GROUP BY 1, 2, 3, 4, 5
ORDER BY req_count DESC;
```

- 决策规则：若 5b 非空，上线前需通知对应客户改为显式 Grok 模型名，或由管理员在升级前显式将 `settings.grok_cross_client_model_map_enabled` 设为 `'true'`（迁移 `265` 使用 `ON CONFLICT (key) DO NOTHING`，不会覆盖显式配置）。

### 2.6 检查项 #8 & #9：迁移 266 待清理行数、表空间与副本演练记录

```sql
-- 9a. 待清理的活跃全空限额行数（零值 0 是有效限额，不会被删）
SELECT count(*) AS rows_to_prune_266
FROM user_platform_quotas
WHERE deleted_at IS NULL
  AND daily_limit_usd IS NULL
  AND weekly_limit_usd IS NULL
  AND monthly_limit_usd IS NULL;

-- 9b. 按平台细分待清理行数 vs 保留行数
SELECT platform,
       count(*) FILTER (
           WHERE deleted_at IS NULL
             AND daily_limit_usd IS NULL
             AND weekly_limit_usd IS NULL
             AND monthly_limit_usd IS NULL
       ) AS will_prune_266,
       count(*) FILTER (
           WHERE deleted_at IS NULL
             AND (daily_limit_usd IS NOT NULL
                  OR weekly_limit_usd IS NOT NULL
                  OR monthly_limit_usd IS NOT NULL)
       ) AS will_keep_configured,
       count(*) FILTER (WHERE deleted_at IS NOT NULL) AS will_keep_soft_deleted
FROM user_platform_quotas
GROUP BY 1
ORDER BY 1;

-- 8a. 评估表体积与 266 归档表所需空间（至少预留 user_platform_quotas 表体积的 1.5x–2x 空余空间，含 WAL）
SELECT relname,
       pg_size_pretty(pg_relation_size(oid)) AS heap_size,
       pg_size_pretty(pg_indexes_size(oid)) AS index_size,
       pg_size_pretty(pg_total_relation_size(oid)) AS total_size
FROM pg_class
WHERE relnamespace = 'public'::regnamespace
  AND relname IN ('user_platform_quotas', 'groups', 'grok_video_task_bindings')
ORDER BY relname;
```

#### 生产副本演练记录模板（上线前必填）

| 演练项 | 副本记录值 | 校验结论 |
|---|---|---|
| 副本快照时间 / PG 版本 | `TBD` | — |
| `statement_timeout` / `lock_timeout` 设置 | `TBD`（大表建议在迁移会话评估超时，避免 266 中断） | — |
| 迁移 `260`–`268`、`279`–`282` 总耗时 & 266 单步耗时 | `TBD` | — |
| 263 回填 Grok 分组数 & 值核对 | `TBD` | — |
| 264 `groups_video_price_backup_264` 行数 = 被清分组数，`seedace`/`composite` 价格不变 | `TBD` | — |
| 266 `user_platform_quotas_backup_266` 行数 = 待清理行数 | `TBD` | — |
| 剩余磁盘空间（含 WAL 与归档表冗余） | `TBD` | — |

---

## 3. 回滚 SQL 模板与操作前置检查（260、264、266）

> **总体回滚原则**：
> 1. 优先执行**应用二进制回滚**至上一版本（`261`/`262`/`267`/`268`/`279`/`280`/`281`/`282` 均为增量表/列，旧版二进制会忽略）；
> 2. 若曾开启 `billing.user_platform_quota_flusher_enabled=true`，**必须先按 `deploy/QUOTA_JOURNAL.md` 停流排空 `billing:upq:journal:v1`（`XLEN = 0`）并关闭所有实例 flusher**，再做代码回滚；
> 3. `260`、`264`、`266` 数据/约束回滚仅在确有需要时按以下“前置检查 -> 事务回滚 -> 事后核对”三步执行。

### 3.1 迁移 260 回滚：恢复 `user_platform_quotas_platform_check`

#### 前置检查（必须返回 0 行）

```sql
-- 确认 user_platform_quotas 中没有 214 约束 9 平台之外的记录
SELECT platform, count(*) AS unexpected_rows
FROM user_platform_quotas
WHERE platform NOT IN (
    'anthropic', 'openai', 'gemini', 'antigravity', 'grok', 'seedace',
    'kimi', 'zhipu', 'deepseek'
)
GROUP BY 1
ORDER BY 1;
```

#### 回滚执行 SQL

```sql
-- 步骤 1：以 NOT VALID 添加约束（避免全表扫描期间持有长时间 ACCESS EXCLUSIVE 锁）
BEGIN;
SET LOCAL lock_timeout = '5s';

ALTER TABLE user_platform_quotas
    DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check;

ALTER TABLE user_platform_quotas
    ADD CONSTRAINT user_platform_quotas_platform_check
    CHECK (platform::text = ANY (ARRAY[
        'anthropic', 'openai', 'gemini', 'antigravity', 'grok', 'seedace',
        'kimi', 'zhipu', 'deepseek'
    ]::text[])) NOT VALID;
COMMIT;

-- 步骤 2：在线校验已有行（仅需 SHARE UPDATE EXCLUSIVE 锁，不阻塞读写）
ALTER TABLE user_platform_quotas
    VALIDATE CONSTRAINT user_platform_quotas_platform_check;
```

#### 事后核对

```sql
SELECT conname, convalidated, pg_get_constraintdef(oid) AS constraint_def
FROM pg_constraint
WHERE conrelid = 'public.user_platform_quotas'::regclass
  AND conname = 'user_platform_quotas_platform_check';
```

---

### 3.2 迁移 264 回滚：从 `groups_video_price_backup_264` 恢复非 Grok 分组视频价

#### 前置检查

```sql
-- 1. 确认备份表存在及行数
SELECT count(*) AS backup_rows,
       min(backed_up_at) AS first_backup_at,
       max(backed_up_at) AS last_backup_at
FROM groups_video_price_backup_264;

-- 2. 对比备份表与当前 groups 差异（确认是否存在升级后人工新改过的价格）
SELECT b.group_id,
       g.name,
       b.platform,
       b.video_price_480p AS backup_480p, g.video_price_480p AS current_480p,
       b.video_price_720p AS backup_720p, g.video_price_720p AS current_720p,
       b.video_price_1080p AS backup_1080p, g.video_price_1080p AS current_1080p,
       b.video_model_prices AS backup_model_prices, g.video_model_prices AS current_model_prices
FROM groups_video_price_backup_264 b
LEFT JOIN groups g ON g.id = b.group_id
ORDER BY b.group_id;
```

#### 回滚执行 SQL

仅在确认可用归档值覆盖所有现存备份分组后执行。若升级后改过价格，先记录差异并确认哪些值应保留；不要直接运行整表恢复。核对与恢复期间暂停相关价格写入。

```sql
BEGIN;
SET LOCAL lock_timeout = '5s';

UPDATE groups AS g
SET video_price_480p = b.video_price_480p,
    video_price_720p = b.video_price_720p,
    video_price_1080p = b.video_price_1080p,
    video_model_prices = b.video_model_prices,
    updated_at = NOW()
FROM groups_video_price_backup_264 AS b
WHERE g.id = b.group_id;

COMMIT;
```

> 注：若同时回滚代码到旧版本且需使 API Key 认证缓存立刻生效，重启旧版或等待 L1/L2 认证缓存过期（`api_key_auth_cache.l2_ttl_seconds` 默认 300s）。备份表 `groups_video_price_backup_264` 在确认无误后再择期清理。

#### 事后核对

```sql
-- 预期返回 0 行（所有仍存在于 groups 的备份分组均已完全恢复）
SELECT b.group_id
FROM groups_video_price_backup_264 b
JOIN groups g ON g.id = b.group_id
WHERE g.video_price_480p IS DISTINCT FROM b.video_price_480p
   OR g.video_price_720p IS DISTINCT FROM b.video_price_720p
   OR g.video_price_1080p IS DISTINCT FROM b.video_price_1080p
   OR g.video_model_prices IS DISTINCT FROM b.video_model_prices;
```

---

### 3.3 迁移 266 回滚：从 `user_platform_quotas_backup_266` 补回已归档行

> **重要说明**：
> - `user_platform_quotas` 存在 `user_id REFERENCES users(id) ON DELETE CASCADE` 外键以及活跃部分唯一索引 `userplatformquota_user_id_platform_uq (user_id, platform) WHERE deleted_at IS NULL`；
> - `user_platform_quotas_backup_266` 按 `LIKE user_platform_quotas INCLUDING DEFAULTS` 创建（无 `users` 外键），因此在升级后若发生过“用户删除”或“管理员为该用户同平台新建了活跃限额行”，直接盲目 `INSERT` 会触发外键或唯一约束冲突；
> - 下方回滚模板显式过滤已删除用户并跳过已有同 `id` 或同活跃 `(user_id, platform)` 的记录，且显式列出 15 列以兼容迁移 `279` 新增的可空 `*_reset_at` 列。
- 停止配额写入和 journal 消费后，在同一维护窗口执行前置检查、恢复和核对。恢复事务锁住配额表写入；序列只向前调整，不复用已经分配过的 ID。

#### 前置检查

```sql
-- 1. 确认备份表总行数
SELECT count(*) AS backup_rows FROM user_platform_quotas_backup_266;

-- 2. 统计将被跳过的行：用户已删除（外键保护）或已存在冲突行（PK / 活跃唯一索引保护）
SELECT count(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = b.user_id)) AS skipped_deleted_users,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM user_platform_quotas q WHERE q.id = b.id)) AS skipped_same_id,
       count(*) FILTER (
           WHERE b.deleted_at IS NULL
             AND EXISTS (
                 SELECT 1 FROM user_platform_quotas q
                 WHERE q.user_id = b.user_id
                   AND q.platform = b.platform
                   AND q.deleted_at IS NULL
             )
       ) AS skipped_active_unique_conflict
FROM user_platform_quotas_backup_266 b;
```

#### 回滚执行 SQL

```sql
BEGIN;
SET LOCAL lock_timeout = '5s';
-- 大表回滚时请先根据副本演练结果设置合适的 statement_timeout（例如 '5min'）
LOCK TABLE user_platform_quotas IN SHARE ROW EXCLUSIVE MODE;

INSERT INTO user_platform_quotas (
    id, user_id, platform,
    daily_limit_usd, weekly_limit_usd, monthly_limit_usd,
    daily_usage_usd, weekly_usage_usd, monthly_usage_usd,
    daily_window_start, weekly_window_start, monthly_window_start,
    created_at, updated_at, deleted_at
)
SELECT b.id, b.user_id, b.platform,
       b.daily_limit_usd, b.weekly_limit_usd, b.monthly_limit_usd,
       b.daily_usage_usd, b.weekly_usage_usd, b.monthly_usage_usd,
       b.daily_window_start, b.weekly_window_start, b.monthly_window_start,
       b.created_at, b.updated_at, b.deleted_at
FROM user_platform_quotas_backup_266 b
WHERE EXISTS (SELECT 1 FROM users u WHERE u.id = b.user_id)
  AND NOT EXISTS (SELECT 1 FROM user_platform_quotas q WHERE q.id = b.id)
  AND NOT (
      b.deleted_at IS NULL
      AND EXISTS (
          SELECT 1 FROM user_platform_quotas q
          WHERE q.user_id = b.user_id
            AND q.platform = b.platform
            AND q.deleted_at IS NULL
      )
  );

-- 仅在需要时推进序列，保留已分配但不再存在的 ID 上界。
SELECT setval(pg_get_serial_sequence('user_platform_quotas', 'id'), q.max_id, true)
FROM (SELECT MAX(id) AS max_id FROM user_platform_quotas) q
CROSS JOIN user_platform_quotas_id_seq s
WHERE q.max_id > s.last_value OR (q.max_id = s.last_value AND NOT s.is_called);

COMMIT;
```

#### 事后核对与清理提醒

```sql
-- 1. 区分与归档完全相符、同 ID 但内容不同、未补回的记录。
-- 前置检查的各类跳过计数可能重叠，不能直接相加。
SELECT count(*) FILTER (WHERE to_jsonb(q) @> to_jsonb(b)) AS matching_backup_rows,
       count(*) FILTER (WHERE q.id IS NOT NULL AND NOT (to_jsonb(q) @> to_jsonb(b))) AS conflicting_id_rows,
       count(*) FILTER (WHERE q.id IS NULL) AS missing_rows
FROM user_platform_quotas_backup_266 b
LEFT JOIN user_platform_quotas q ON q.id = b.id;

-- 2. 确认序列当前值 >= 表中最大 id
SELECT last_value,
       (SELECT MAX(id) FROM user_platform_quotas) AS max_table_id
FROM user_platform_quotas_id_seq;
```

- **Redis 缓存提醒**：回滚后若仍有 V06 期间写入的 sentinel 缓存（默认 TTL 1 小时），旧版读到全空限额 sentinel 行为等价于不限额；如需立刻清缓存，可按部署前缀清理 `user_platform_quota` 对应 Redis key。
- **备份表清理时机**：仅在升级或回滚稳定观察至少 7 天且财务/配额核对无误后，再择期执行 `DROP TABLE IF EXISTS user_platform_quotas_backup_266;` 与 `DROP TABLE IF EXISTS groups_video_price_backup_264;`。

---

## 4. T17 上线前 15 项检查清单逐项核对（代码证据 + 生产动作）

正式 `Dockerfile.goreleaser` 的 arm64 构建在 `apk add` 阶段失败。继续离线验证所需的输入是两架构的可核验基础镜像及 Alpine 3.21 APK 仓库。Docker CLI 的宿主沙箱不约束 Docker daemon 的镜像解析或取层。离线容器运行须先确认本地镜像并使用 `--pull never`。正式构建失败、镜像探测越界及此前候选双版本联验分别记录在[逐卡台账](task-evidence.md)。

| # | `acceptance.md` 第 4 节检查项 | 本地状态 | 精确源码 / 产物位置 | 生产上线前动作 / 备注 |
|---|---|---|---|---|
| 1 | 生产库查 `user_platform_quotas_platform_check` 定义与按 platform 计数 | 待生产执行 | 迁移 `backend/migrations/214_allow_kimi_zhipu_deepseek_user_platform_quotas.sql`、`260_drop_platform_check_constraints.sql`；SQL 见本文第 2.1 节 | 生产只读执行第 2.1 节 SQL 并归档结果 |
| 2 | 查 `x_search_price_per_request` 当前值，与运营确认 Grok 分组搜索价 | 待生产执行 | 常量 `backend/internal/service/domain_constants.go`；迁移 `263_backfill_group_search_price_from_x_search_setting.sql`；SQL 见本文第 2.2 节 | 生产执行第 2.2 节 SQL，运营签核 `search_price_per_1k` |
| 3 | 查非 Grok 视频价分组，确认被 264 清空的分组名单 | 待生产执行 | 迁移 `264_clear_non_grok_video_generation_config.sql`；SQL 见本文第 2.3 节 | 生产执行第 2.3 节 SQL，核对 `seedace`/`composite` 保留清单与被清名单 |
| 4 | 查 `sales_pricing_resolver_enabled` 当前值，记录 Seedance 定价路径 | 待生产执行 | 常量 `backend/internal/service/domain_constants.go`；`backend/internal/service/seedace_video_service.go`；SQL 见本文第 2.4 节 | 生产执行第 2.4 节 SQL 并记录当前定价路径 |
| 5 | 确认线上无依赖 `gpt-*`/`claude-*` 走 Grok 分组的客户 | 待生产执行 | 常量 `backend/internal/service/domain_constants.go`；迁移 `265_grok_cross_client_model_map_default_off.sql`；SQL 见本文第 2.5 节 | 生产执行第 2.5 节 SQL；若有受影响客户需通知迁移或预先显式设 `true` |
| 6 | V04 阈值模块是否已上线；未上线则确认 T05 子集已审 | 代码已合入 | 基线 `v0.3.15`（`64f81588b`）已含 V04 阈值模块：`backend/internal/service/account_scheduling_threshold_eval.go`、`account_scheduling_threshold_reason.go`、`account_scheduling_threshold_runtime.go`、`setting_scheduling_thresholds.go` | 上线前确认生产当前版本是否已含 `v0.3.15`（V04）；若跳版本升级需将 V04 变更纳入回归范围 |
| 7 | `deploy/config.example.yaml` 已加上游 Grok 新配置项 | **已核验通过** | `deploy/config.example.yaml` 与 `backend/internal/config/config.go` 完全对齐；单测 `backend/internal/config/config_example_v06_test.go` 验证示例文件可被 `config.Load()` 直接加载且默认值一致 | 部署时对照实际生产 `config.yaml` 核对自定义覆盖值 |
| 8 | 回滚 SQL（260、264、266）就绪，记录 266 表空间及副本演练耗时与超时 | 隔离 PostgreSQL 17 已执行三份回滚模板，通过两轮双版本仓储和两份独立库的 Gin 额度演练。隔离 PostgreSQL 18.1 和 Redis 8.4 上，双版本完整服务通过 22 项 HTTP 检查及在线迁移。生产副本演练待验 | 本文第 2.6 节与第 3 节，[逐卡证据](task-evidence.md) 的本地回滚及双版本联验，[容器报告摘要](evidence/external-evidence-index.md) | 在获授权的生产库副本执行 `260`–`282`、重跑及回滚，按第 2.6 节记录行数、锁等待、耗时和空间 |
| 9 | 查 `user_platform_quotas` 活跃全空限额待清理行数 | 待生产执行 | 迁移 `266_prune_unconfigured_user_platform_quotas.sql`；SQL 见本文第 2.6 节 | 生产执行第 2.6 节 SQL，与 266 副本演练删除行数对齐 |
| 10 | 确认用户额度保存、重置、预填路径写库成功后失效缓存（哨兵 TTL 默认 1h） | **已核验通过** | 保存失效：`backend/internal/handler/admin/user_handler.go`；重置失效：`user_handler.go`；预填（注册/OAuth 建号）失效：`backend/internal/repository/user_platform_quota_service_adapter.go`（覆盖 `auth_service.go`、`auth_oauth_email_flow.go`、`auth_email_oauth_auto.go`）；哨兵默认 TTL 3600s 及 `<=0` 兜底 1h：`backend/internal/config/config.go`、`backend/internal/service/billing_cache_service.go` | 上线后持续关注 `ALERT: quota cache invalidation failed` 日志与 `userPlatformQuotaSentinelSetCacheErrorTotal` |
| 11 | 确认 `gateway.grok.password_auth_enabled=false`、密码 UI 隐藏，`gateway.grok_response_header_timeout` 合法，媒体不使用该 profile | **已核验通过**（实现更严格） | 密码能力已完全移除（无运行期开关，**不**在 `config.example.yaml` 补死键）：`backend/internal/server/routes/admin.go` 未注册 `/grok/oauth/password`，`backend/internal/handler/admin/grok_oauth_handler.go` 固定返回 `{"password_enabled": false}`，路由回归 `admin_grok_oauth_capability_routes_test.go`；前端 `frontend/src/composables/useGrokOAuth.ts` 无密码登录入口。超时：`config.go`（默认 120s，合法 0–1800s）、`repository/http_upstream.go`。profile 隔离：`HTTPUpstreamProfileGrok` 仅用于文本路径 `service/openai_gateway_grok.go` 与 `service/openai_gateway_chat_completions_raw.go`，媒体路径 `service/grok_media.go` 不使用该 profile | 生产核对实际 `gateway.grok_response_header_timeout` 在 `0..1800` 之间，并确认部署镜像中 `/api/v1/admin/grok/oauth/capabilities` 返回 `password_enabled: false` |
| 12 | 确认 `billing.user_platform_quota_flusher_enabled=false`；开启前须书面接受风险并演练 | **已核验通过** | 默认值 `false`：`backend/internal/config/config.go`、`deploy/config.example.yaml`；启用前置条件、持久性边界与排空回滚流程见 `deploy/QUOTA_JOURNAL.md` | 生产保持 `billing.user_platform_quota_flusher_enabled: false`。私有 PostgreSQL 与 Redis 已通过配对恢复、排空与停用回归。如需开启，按 `deploy/QUOTA_JOURNAL.md` 完成生产副本和多实例演练，并验证实际告警投递 根部深度复核见 [V06_T17_T19_T29_DEEP_REVIEW.md](evidence/V06_T17_T19_T29_DEEP_REVIEW.md)。 |
| 13 | 核对未知 Grok 文本最终回退 4.6、媒体缺价 fail-closed、独立价卡和 Grok 4.5 客户端 500000 示例 | **已核验通过** | 未知文本回退 `grok-4.6`：`backend/internal/pkg/xai/models.go`、`backend/internal/service/grok_text_pricing.go`；媒体缺价 fail-closed：`backend/internal/service/grok_text_pricing.go`、`backend/internal/service/grok_media_pricing.go`、`backend/internal/service/billing_service.go`；独立价卡（7 张卡含 200k 长上下文 2x）：`backend/internal/service/grok_text_pricing.go`；Grok 4.5 客户端 500000 示例：`frontend/src/utils/grokClientConfig.ts` | 无需额外改动；上线时同步核对 `pricing.override_file` 未误覆盖 Grok 媒体/文本价 |
| 14 | 完成 OAuth/SSO 秘密不落库、视频签名源/级联代理、WS 终态、目录前端竞态与桌面/窄屏可访问性验收 | 前端：本地浏览器已验（Chromium，桌面/窄屏、明暗、200%）；OAuth/SSO、视频代理、WS 终态：仅真实环境待验 | 秘密清洗：`backend/internal/service/account_credentials_redact.go`（`SanitizeStoredCredentials` 全写入口调用：`grok_oauth_handler.go`、`account_repo.go`、`admin_service.go`）；视频签名源限制 `https://vidgen.x.ai` 与重定位重写：`backend/internal/service/grok_media_content_policy.go`、`grok_media.go`；前端目录竞态/可访问性测试：`EditAccountModal.grokDiagnosticsRace.spec.ts`、`GrokModelDiagnosticsPanel.spec.ts`、`CreateAccountModal.grok.render.spec.ts`；本地前端验收 [local-frontend-acceptance-2026-11-28.md](local-frontend-acceptance-2026-11-28.md)，根部 [V06_FRONTEND_ACCESSIBILITY_REPORT.md](evidence/V06_FRONTEND_ACCESSIBILITY_REPORT.md) | 真实预发/灰度环境补跑 OAuth/SSO 实网回环、视频代理、WS 终态；真机、Firefox/WebKit 与读屏检查 |
| 15 | 审计闭环输入仅含 Grok parts 1–3 与 Scheduler B part 4；`02-grok-part-4-audit.tsv` 未纳入本次验收范围 | **范围边界已确认** | 基线 `9b3fcf1f8` 不包含 `_evidence/coverage/`；虽父仓 `_evidence/coverage/parts/02-grok-part-4-audit.tsv` 已落盘，但 V06 既有审计闭环仅覆盖 Grok parts 1–3 与 Scheduler B part 4 | **发布声明与验收签核中不得宣称 `02-grok-part-4-audit.tsv` 已在 V06 内完成验收**，须单独立项审计 |

---

## 5. 上线后观察指标与日志对照（`acceptance.md` 第 5 节）

| 观察项 | 期望基线 | 观察时长 | 精确源码 / 日志键 / 指标名 | 异常处置 |
|---|---|---|---|---|
| Grok 分组请求成功率、P95 延迟 | 不低于上线前 7 天均值 | 72 小时 | 网关指标 & `usage_logs` 按 `groups.platform='grok'` 聚合 | 检查 `gateway.grok_response_header_timeout` 与上游 405/429 分布 |
| Grok 账号 `error` / 临时下线数量 | 无异常上升；Free 账号临时下线后能恢复 | 72 小时 | `accounts` 状态、`grok_free_quota_soft_gate_stats_failed`（`service/grok_free_quota_gate.go`） | 检查 OAuth 刷新失败原因（`grok_oauth_*` reason，见 `service/grok_credential_failure.go`） |
| Grok 视频归属冲突日志 | 无新增异常 | 7 天 | `grok video task binding conflicts with an existing owner`（`ErrGrokVideoTaskBindingConflict`，`service/grok_media.go`）；`grok video request binding ...`（`grok_media.go`） | 检查是否出现跨用户/跨 API Key 复用 `task_id` 或旧新版混跑 |
| Seedance 视频缺价日志 | **0 次** | 7 天 | `seedace legacy video pricing is not configured`（`service/seedace_video_service.go`）；`seedace per-second pricing is not configured`（`seedace_video_service.go`） | 立刻核查迁移 264 是否误清 `seedace` 分组或 `sales_pricing_resolver_enabled` 变更 |
| 搜索免费日志 & 搜索/媒体记账失败日志 | 记账失败 **0 次** | 7 天 | 显式免费：`openai_usage.search_price_per_1k_explicit_free`（`backend/internal/service/openai_gateway_service.go`）；搜索/媒体记账失败请分别查询 `openai_alpha_search.record_usage_failed`（`backend/internal/handler/openai_alpha_search.go`）、`grok_media.record_usage_failed`（`backend/internal/handler/grok_media.go`）、`openai.record_usage_failed`（`backend/internal/handler/openai_gateway_handler.go`）。`acceptance.md` 中的 `gateway.web_search.record_usage_failed` 不是当前源码发出的键；仅查询该旧键得到 0 条不算通过 | 排查 DB 写入错误或计费定价缺失 |
| Grok 分组搜索费收入 vs 上线前 `x_search` 收入 | 运营确认差异可解释 | 7 天 | `usage_logs` 对比 `groups.search_price_per_1k` 与上线前 `x_search_price_per_request` | 核对迁移 263 回填结果与管理端手工调整记录 |
| 平台白名单拒绝 & 注册预填失败日志 | **0 次** | 7 天 | `user_platform_quotas: platform "..." is not allowed`（`repository/user_platform_quota_repo.go`）；`snapshot platform quota failed`（`service/auth_service.go`） | 检查是否存在 `domain/platforms.go` 之外的遗留平台名或 DB 权限异常 |
| 新用户 `user_platform_quotas` 行数 | 每人仅含已配置限额的平台行；全空配置为 0 行 | 3 天 | 查 `user_platform_quotas` 中 `created_at >= <上线时间>` 且三档全 NULL 的行数应为 0 | 检查是否存在未升级的旧实例仍在写全空限额行 |
| 哨兵缓存写失败指标 & 配额读库 QPS | 写失败无持续增长；无限额用户读库 QPS 不高于上线前 | 3 天 | `userPlatformQuotaSentinelSetCacheErrorTotal`（`service/gateway_service.go:166` / `service/billing_cache_service.go:1192`）；日志 `Warning: set sentinel quota cache failed`（`billing_cache_service.go:1193`） | 检查 Redis 连通性、`billing.user_platform_quota_sentinel_ttl_seconds` 配置（必须 >0）及失效告警 `ALERT: quota cache invalidation failed` |
| API Key 认证缓存命中率 | 上线后 1 小时内恢复 | 1 天 | `api_key_auth_cache` 命中率（快照版本升至 v14 后短暂冷启属正常） | 若 1 小时后仍低，检查 Redis 内存/驱逐策略与 `api_key_auth_cache` TTL |
