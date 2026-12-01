# V06 T17 / T19 / T29 深度专项复核

> **归档说明**：本文件已从仓库根部迁入 `evidence/` 并纳入版本化证据；机器绝对路径已脱敏为 `<repo>` / `<private-tmp>/...`，其余内容未改。

复核对象：`feat/v06-on-v0317` @ `<repo>`
复核范围：T17（发布演练）、T19（限额只存已配置记录 + 哨兵缓存 + 迁移 266）、T29（配额 journal flusher），对应 AC06、AC09、AC32–AC37、AC70。
约束：只读 `task-evidence.md`；未触碰 frontend；未执行 reset / clean / commit / push。

---

## 0. 结论摘要

- 源码层面 T19/T29 的核心不变量成立：cursor 与绝对值快照同事务、ACK 在 commit 之后、重放跳过已提交前缀、reset fence 按窗口独立、损坏项跳过且不转成 0 用量、关闭 flusher 时无定时器且走旧直写。
- 补了 2 个本地可覆盖的真实缺口（均为既有注释声称的保证但此前无测试）：
  1. **capture 脚本内部重试幂等**：同一 marker key 的第二次脚本调用不再追加 stream、不再重复累加投影；
  2. **journal key 类型错误（脚本返回 -1）的降级路径**：返回 `(false, nil)`、不写 stream、投影不变、告警行出现。
- 新增测试已在本地 PostgreSQL + Redis 上以 `-race` 通过，并回归了整个 Quota/T19/T29/AC70 集成子集。
- 迁移 266 的回滚模板与迁移文件一致（15 列显式列出、过滤已删除用户、跳过同 id 与活跃唯一冲突、序列只向前推进）。
- **不能提升**的仍是生产副本、真实多实例停机/恢复、真实告警投递、正式发布与签字；本地 PG 17.10 / Redis 8.8 也不能替代 PG 18.1 / Redis 8.4 的双版本容器结论。

---

## 1. 运行环境与方法

| 项 | 值 |
|---|---|
| Go | 1.27.4（`go.mod` 要求） |
| PostgreSQL | 17.10，仅 Unix socket（`listen_addresses=`），临时数据目录 `<private-tmp>/v06-t17-deep.<rand>/pgdata` |
| Redis | 8.8，仅 Unix socket |
| 网络 | 无外网、无 Docker pull；integration harness 用仓库外 overlay 指向本地实例 |
| 竞态 | 全部 `-race -count=1` |

overlay 只替换 `backend/internal/repository/integration_harness_test.go` 的 `TestMain`（改为读 `V06_LOCAL_PG_DSN` / `V06_LOCAL_REDIS_SOCK`），仓库内该文件保持 testcontainers 版本不变，CI 行为不受影响。新测试本身是标准的 `//go:build integration` 测试，进入 CI 后会跟其他集成测试一样走 testcontainers。

---

## 2. 条件 → 代码 → 测试 → 执行结果

### 2.1 T19 / AC32–AC37

| 条件 | 代码位置 | 测试 | 本次结果 |
|---|---|---|---|
| AC32 注册只写已配置限额行；无记录累加不建行；快照只更新有效行 | `auth_service.go` / `user_platform_quota_repo.go` 的 `configuredRecords`、`BulkInsertInitial`、`IncrementUsageWithReset`、`BatchSnapshotUsage` | `TestSnapshotPlatformQuotaDefaults_PassesToRepoBulkInsert`、`_AllUnlimitedSkipsInsert`、`_RepoErrorFailsOpen`；`TestRegistrationPersistsExplicitZeroQuotaLimits`、`TestRegistrationWithoutConfiguredLimitsWritesNo…` | 通过（`-race`） |
| AC33 清空全部限额→软删、用量丢弃；重设→新记录新窗口；只清日限额→行保留；全空提交被忽略 | `UpsertForUser`（冲突 COALESCE + 清空软删）、`user_handler.go` 跳过空条目 + `submitted_count` | `TestV06T19AdminQuotaLifecycleRefreshesRedisFromSQL`、`TestV06AC70AdminResetAndUpsertPreservePendingQuotaJournal`；prune 测试中 0 限额行保留断言 | 通过（`-race`）；管理端手工交互未复验 |
| AC34 无限额平台重置按钮置灰（中英文/明暗/窄屏） | `UserPlatformQuotaModal.vue` + i18n | `UserPlatformQuotaModal.spec.ts` + 浏览器截图 | **未复核**（frontend 不在本次范围） |
| AC35 仪表盘平台卡片取用量与限额并集 | `UserDashboardStats.vue` | `UserDashboardStats.spec.ts` + 截图 | **未复核**（同上） |
| AC36 哨兵：两次请求第二次不查库；设限额后立即生效；SET 超时放行并计数；TTL=0 回落 1h | `billing_cache_service.go`、`config.go:1727`（默认 3600） | `TestCheckUserPlatformQuotaEligibility_NoRow_WritesSentinel`、`_SentinelTTLZeroFallsBackToOneHour`、`_NoRow_SentinelSetFailsFailOpen`、`_SentinelCrossDay_NoRefresh`、`_RedisGetError_NoSentinelBackfill`；`TestUserPlatformQuotaCache_SentinelIsNotIncrementedOrRenewed` | 通过（`-race`） |
| AC37 266 只删全空行；备份数=删除数；第二遍无变化；回滚还原；判定结果不变 | `266_prune_unconfigured_user_platform_quotas.sql`（CTE `DELETE … RETURNING` → 同事务 INSERT） | `TestMigration266PrunesAndRestoresOnlyActiveUnconfiguredQuotas`（删除计数、0 限额行保留、回滚插入 1 行、用量 3 还原、最终行数等于初始）、`TestV06MigrationRehearsal`（`backup_266` 行数断言） | 本地通过；**生产副本的耗时/空间不可本地替代** |

### 2.2 T29 / AC70

| AC70 子条件 | 代码证据 | 测试 | 结果 |
|---|---|---|---|
| 关闭时无定时器 + 旧直写 | `Start()` 在 `!enabled` 时直接 `close(done)`；`captureQuotaUsage` 首行返回 false | `user_platform_quota_flusher_t29_remaining_test.go`（disabled 无定时器、无 journal 时告警回落）、`TestQuotaCaptureOnlySuppressesDirectWriteWhenHandledOrUncertain` | 通过 |
| 仅采集已配置限额 | Lua `values[3..5]` 全空 → 返回 2；`has_limit` 守卫 | `TestQuotaJournalCaptureReplayResetAndRecreation`（sentinel 不入队）、`_has-limit guard without projection` | 通过 |
| 每批最多 6000 | `maxQuotaFlushBatch` 在构造时 clamp；`quotaFlushBatches=16` | flusher 单测（batch 与 per-drain 预算） | 通过 |
| 顺序落库、快照与 PG cursor 同事务 | `ApplyQuotaUsage`：`FOR UPDATE` cursor → 跳过已提交前缀 → 行锁 → fold → `BatchSnapshotUsage` → `UPDATE cursor`，同一 `withTx` | journal 集成测试（批次边界、并发 replay vs 直写、批中失败保留后缀） | 通过 |
| 提交后才 ACK | `drain` 顺序 Read → Apply → Ack；ACK 失败只记 `flush_error` | `TestQuotaJournal…`（模拟提交后丢 ACK 再重放）、flusher 单测 `retain until commit and ACK` | 通过 |
| 重放跳过已提交事件 | cursor offset 计算 | 同上（重复 `ApplyQuotaUsage` 无副作用）、`_reset_replay_test` | 通过 |
| 损坏项跳过且告警 | `ReadQuotaUsage` 标 `Invalid` + `ALERT: invalid quota journal entry`，不透传 0 | `TestQuotaJournal…`（NaN 条目 + 后续有效条目）、`v06_t29_ac70_corrupt_alert_flusher_test.go`（告警一次、重启不重复） | 通过 |
| 管理端缓存失效失败告警 | admin reset/upsert 路径 | `v06_t29_ac70_admin_invalidation_crash_integration_test.go`（失效告警 + 崩溃恢复） | 通过 |
| 有界停机排空 | `Stop()`：cancel → 3s 预算内等 goroutine → 最终 drain；超时告警 | `user_platform_quota_flusher_test.go`（final drain、in-flight periodic drain、Stop 约束阻塞 writer） | 通过 |
| 指标 `flush_error/flush_invalid/flush_backlog/capture_uncertain` | `Stats()` | flusher 单测（backlog 日志、uncertain 计数） | 通过 |
| 副本演练：启用/恢复/排空/回滚 | — | task-evidence 记录的本地双版本容器演练 | **未由本次复跑**；真实多实例与告警投递不可本地替代 |

### 2.3 AC06 / AC09

- AC06：注册预填部分本地证据齐全（上述 AC32 的 service 单测 + 注册集成测试，`-race` 通过）；"注册成功"的真机/浏览器确认未做。
- AC09：整条是前端多入口与交互验收，本次未触碰 frontend，**不作复核结论**。

### 2.4 T17

T17 的完成条件是"验收文档第 4 节清单全部打勾"，其中 260–266 生产副本、263/264 计数、266 备份行数等于删除行数、发布与回滚签字。本次只完成了可离线核对的部分：回滚模板与 266 的一致性（见 §3.4）。`release-preflight-and-rollback.md:251` 的 266 备份行数仍为 `TBD`，必须由副本执行填入，**不可提升**。

---

## 3. 源码审查发现

### 3.1 新增测试填补的缺口（已修复）

**缺口 A：capture 脚本的内部重试幂等没有测试。**
`captureQuotaScript` 的注释写明"The marker makes an internal redis.Client retry of this invocation idempotent"，实现是 `EXISTS KEYS[3]` 先返回 1。但既有测试只覆盖了"重新 Read 后重复 Apply"的重放幂等，那是另一种机制（cursor 前缀跳过），不能证明 go-redis 在传输不确定后重发同一脚本时不会重复 `XADD`。
新增 `TestT19QuotaJournalCaptureRetryIsIdempotent`：同一组 keys/ARGV 连续跑两次脚本，断言两次都返回 1、`XLEN` 只 +1、`daily_usage` 仍为单次金额、pending 字段存在。通过。

**缺口 B：journal key 类型错误（返回 -1）的降级路径没有测试。**
这条路径决定"Redis 被误写/被其他程序占用 key 时是否半提交"。新增 `TestT19QuotaJournalCaptureWrongKeyTypeFallsBackWithoutWrites`：把 pending key 临时改成 string，断言 `CaptureQuotaUsageForRow` 返回 `(false, nil)`、`XLEN` 不变、投影 `daily_usage` 为 0、日志出现 `ALERT: invalid Redis quota journal key type`；恢复 hash 后同一调用成功入队 +1。通过。
测试本身会保存/恢复共享 pending hash（`RENAME` 到备份键再还原），并在结束时 `XDEL` 自己写入的条目，避免污染同包其他绝对计数断言。

### 3.2 确认正确、无需改动的点

- **锁顺序**：先锁 singleton cursor 再锁配额行，所有实例共用同一顺序；直写与 reset 无法与 batch 的 stale read 交错。
- **reset fence**：`beforeReset` 只跳过对应窗口，且"清零后窗口起点归一化到日历边界"与旧直写一致；279 不 backfill 用量是有意为之（启动时用量为 0 语义由 fence 表达）。
- **ACK 脚本**：`HDEL` 前比对 pending 里存的 stream ID，只清理"读到的那个版本"；`XDEL` 幂等，重复 ACK 安全。
- **Stop/Start**：`stopOnce` + `once.Do(close(done))` 保证未 Start 直接 Stop 不会拉起定时器；Stop 后 Start 不会复活（`once` 已消费）。
- **配置**：`deploy/config.example.yaml` 与 `config.go` 默认值一致（sentinel 3600、flusher false、batch 1000/上限 6000、interval 2000ms）。

### 3.3 已知限制（记录，不在本次改动）

- `splitQuotaJournalID` 解析失败会让整次 `ReadQuotaUsage` 返回错误，从而阻塞该批所有条目重试。Redis 生成的 ID 恒为 `ms-seq`，只有人为篡改 stream ID 才会触发；"损坏不阻塞后续条目"的保证目前只覆盖字段损坏。建议后续在文档中写明，或改为"畸形 ID 记 Invalid 并继续"。本次不改，避免扩大范围。
- 266 若被手工重复执行（正常 runner 只跑一次），备份表可能重复插入同一 id，使"备份行数 = 删除行数"的前置检查失真。发布文档已把该检查作为 go/no-go，可检出。
- 266 会删除"有用量但无任何限额"的活跃行，用量随之丢弃；这与 AC33/T19 风险条目一致，且原行已归档。上线通知需保留该口径。

### 3.4 回滚文档与 266 的一致性

`release-preflight-and-rollback.md` §3.3 与 `266_prune_unconfigured_user_platform_quotas.sql` 对齐：

- 备份表由 `LIKE … INCLUDING DEFAULTS` 创建、无 `users` 外键 —— 与迁移一致；
- 回滚显式列出 15 列，兼容 279 追加的 3 个 `*_reset_at`；
- 过滤已删除用户、跳过同 `id` 与活跃 `(user_id, platform)` 冲突，避免 FK 与部分唯一索引报错；
- `setval(..., max_id, true)` 仅在 `max_id` 超过序列当前值时执行，表为空时不调用；
- 事后核对用 `to_jsonb(q) @> to_jsonb(b)` 做包含比较，能正确处理 q 多出的 3 列。

未发现与迁移文件矛盾之处。

---

## 4. 新增/修改文件

| 文件 | 变更 |
|---|---|
| `backend/internal/repository/v06_t19_quota_journal_capture_retry_integration_test.go` | 新增 2 个集成测试（见 §3.1） |
| `V06_T17_T19_T29_DEEP_REVIEW.md` | 本文件 |

未修改：`task-evidence.md`、`deploy/QUOTA_JOURNAL.md`（逐条比对未发现错误）、frontend、migrations。`deploy/QUOTA_JOURNAL.md` 在本次复核开始前已是 ` M` 状态（"Back up and restore"小节），非本次改动。

---

## 5. 测试命令与结果

```bash
cd <repo>/backend
. <private-tmp>/v06-t17-deep.<rand>/env.sh   # V06_LOCAL_PG_DSN / V06_LOCAL_REDIS_SOCK
GO=<go-toolchain>/bin/go

# 新增两个测试
$GO test -race -count=1 -overlay <private-tmp>/v06-t17-deep.<rand>/overlay.json \
  -tags integration -run 'TestT19QuotaJournalCapture(RetryIsIdempotent|WrongKeyTypeFallsBackWithoutWrites)$' \
  -v ./internal/repository
# => PASS, ok 2.862s；日志出现 "ALERT: invalid Redis quota journal key type"

# 回归 Quota / T19 / T29 / AC70 集成子集
$GO test -race -count=1 -overlay <private-tmp>/v06-t17-deep.<rand>/overlay.json \
  -tags integration -run 'Quota|T19|T29|AC70' ./internal/repository
# => ok 12.429s
```

此前同一环境已完成：84 个具名集成测试 `-race` 全绿；`internal/service`、`internal/repository` 单测与 `internal/handler` 相关包 `-race` 全绿。

---

## 6. 可提升的状态（建议）

| 条件 | 建议 | 依据 |
|---|---|---|
| AC32 | 本地通过 | 预填单测 + 注册集成测试 |
| AC33 | 本地通过（管理端 UI 手工项单列） | 生命周期集成测试 |
| AC36 | 本地通过 | 5 个哨兵分支单测 + 缓存单测 |
| AC37 | 本地迁移通过；生产副本项保持开放 | prune/restore 集成测试 + 回滚模板一致性 |
| AC70 | 本地可验证子项通过；副本演练/多实例/真实告警保持开放 | §2.2 |
| AC06 | 注册预填本地通过；真机确认单列 | §2.3 |
| AC09 / AC34 / AC35 | 不提升 | 前端，未复核 |
| T17 | 不提升 | 生产副本 + 发布签字 |

---

## 7. 剩余硬边界（本地不可替代的原因）

1. **生产库副本 260–266**：行数、266 备份数是否等于删除数、迁移耗时、锁等待、磁盘增量都由真实数据分布决定；合成库无法给出可用于发布签字的数字。`release-preflight-and-rollback.md:251` 的 `TBD` 只能由副本填入。
2. **PG 18.1 / Redis 8.4 双版本容器联验**：本次本地是 PG 17.10 / Redis 8.8。版本差异（如 PG 18 的 `LIKE` 行为、Redis 脚本/类型语义）不能由 17.10/8.8 的运行结果证明；task-evidence 记录的容器演练本次未复跑（禁止 pull）。
3. **真实多实例停机/恢复**：需要 ≥2 个真实实例共享 Redis + PG，走真实进程信号与滚动发布顺序，才能验证单 cursor、pending 保留、停机排空与重启重放。单进程测试只证明逻辑顺序。
4. **真实告警投递**：本地只能证明 `ALERT: …` 行被打印；告警规则、日志采集、值班触达属于生产链路，无法合成。
5. **T17 发布与回滚签字**：操作与责任动作，不在代码可覆盖范围。

---

## 8. 复核边界声明

- 未使用任何生产数据；本地 PG/Redis 均为临时目录，复核结束后关闭。
- 未重新验证 task-evidence 中已有的双版本容器与副本演练记录，本文件不对其真实性背书，只标注"未由本次复跑"。
- AC34/AC35/AC09 的结论为空缺，不等于通过。
