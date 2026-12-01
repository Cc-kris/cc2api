# V06-T02 / AC03 预发证据就绪审计（2026-11-28，只读）

范围：`/Users/mac/Documents/Dev/sub2apis-v06-v0317`，分支 `feat/v06-on-v0317`。
未访问预发、网络、凭据、生产数据、Docker 或镜像仓库。未修改共享清单、最终状态、task-evidence 或其它 worker 文件。

## 结论

AC03 的“预发实测”仍未完成。代码中没有重建耗时或 Redis 键数的运行时埋点，预发数字只能由外部测量得到。
本地已有的数字（1.187 s、1.214 s、8,172 键等）全部来自合成数据的隔离 PG17/Redis，不能当作预发或生产基准。

## 1. 代码中的观测点

- 单桶重建成功：`backend/internal/service/scheduler_snapshot_service.go:765`，`slog.Debug` 输出 bucket、reason、size，无耗时，且为 Debug 级。
- 单桶重建失败：同文件 `:749-762`，`logger.LegacyPrintf`，无耗时。
- 生命周期重建：同文件 `:577`、`:643`，只有超时上下文，没有计时。
- outbox 滞后：同文件 `:1040-1060`，计算 `lag` 并做阈值告警，这是唯一的时间量测。
- 键数与指标：未在 `scheduler_snapshot_service.go`、`repository/scheduler_cache.go` 中发现 `DBSIZE`、`INFO keyspace`、计数器或 prometheus 调用。

启动全量重建的耗时只能外部计时：进程启动到全部 `rebuild ok` 完成的时间，或 Redis 侧时间戳。

## 2. Redis 键命名

来源：`backend/internal/repository/scheduler_cache.go:24-38`（前缀）、`:447`（快照前缀）、`:623`（桶键）、`SchedulerBucket.String()`（`<groupID>:<platform>:<mode>`，`:54`）。

- 快照：`sched:<groupID>:<platform>:<mode>:v<version>`，旧版本带 60 秒宽限 TTL。
- 指针：`sched:active:`、`sched:ready:`、`sched:epoch:`、`sched:retired:`，后接桶标识。
- 桶锁：`sched:lock:<桶标识>`，TTL 30 秒（`scheduler_snapshot_service.go:741`）。
- 账号：`sched:acc:`、`sched:meta:`，修订号 `sched:meta:rev`。
- 集合与水位：`sched:buckets`、`sched:outbox:watermark`。
- 分组生命周期锁：`sched:group:lifecycle-lock:`，TTL 60 秒。

`sched:` 同时覆盖快照与账号键。统计时必须按子前缀分开计数，不能把 `sched:*` 当作一个数。

## 3. 超时与并发参数

| 参数 | 值 | 位置 |
| --- | --- | --- |
| outbox 单事件超时 | 2 分钟 | `scheduler_snapshot_service.go:315` |
| 全量重建启动上下文 | 2 分钟 | `:244`、`:774` |
| 桶锁 TTL | 30 秒 | `:741` |
| 单桶重建上下文 | 30 秒 | `:746` |
| 分组生命周期超时 / 租约 TTL / 释放 | 30 秒 / 60 秒 / 2 秒 | `:577`、`:643` |
| 水位与滞后查询 | 5 秒 | `:328`、`:347`、`:1021` |
| DB 回源超时 | 默认 0（不收紧） | `config.go:2060` |
| outbox 轮询 | 1 秒 | `config.go:2062` |
| 滞后告警 / 强制重建 / 连续失败次数 | 5 秒 / 10 秒 / 3 次 | `config.go:2063-2065` |
| 积压强制重建 | 10000 行 | `config.go:2066` |
| 全量重建间隔 | 300 秒 | `config.go:2067` |

并发：`rebuildPreparedBucketTasks`（`:716-724`）按桶串行，无并发上限。`TryLockBucket` 对同一桶互斥。

待预发确认的推断风险：桶锁 TTL 与单桶重建上下文都是 30 秒。若真实规模下单桶重建超过 30 秒，锁先过期，另一实例可能并发重建同一桶。这是推断，尚未复现。

## 4. 本地已有证据（仅合成，不可外推）

| 数据 | 账号数 | 桶 | 键 | 耗时 | 来源 |
| --- | --- | --- | --- | --- | --- |
| 冷启动两轮 | 5,000 | 36 | 8,172 | 1.187 s / 1.214 s | `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/task-evidence.md:28` |
| 三轮集成 | 5,000 | 36 | 8,172 | 1.096 / 1.104 / 1.509 s | `task-evidence.md:80` |
| 小规模两轮 | 20 | 36 | 204 | 42.44 / 41.91 ms | `task-evidence.md:362` |

这些全部来自隔离 PG17/Redis Unix socket，无生产规模或实时网络。AC03 预发实测仍待完成。

## 5. 本地无法测量的内容

- 真实账号规模下的单次全量重建墙钟时间（启动到最后一个桶完成）。
- 真实预发 Redis 下的键数（按前缀分开统计）。
- 真实网络延迟下的 Redis 读写耗时。
- outbox 实际滞后分布与阈值是否触发。
- 桶锁在真实规模下是否过期。

## 6. 预发执行清单（需要现场操作）

前置：获得专用预发 Redis DB 索引的明确授权，禁止连接生产 Redis。

1. 记录版本：`git rev-parse HEAD`、部署镜像 digest、`gateway.scheduling.*` 生效值。
2. 清空前确认：在专用 DB 上运行 `DBSIZE`，按前缀统计 `sched:*` 键数，记为基线。**只在确认是预发专用 DB 后才清空。**
3. 开启 Debug 日志，记录启动时间戳。
4. 启动实例，记录进程启动时间与首个、最后一个 `[Scheduler] rebuild ok` 的时间戳。耗时 = 最后一个减去第一个时间。
5. 启动完成后统计：`DBSIZE` 增量；按前缀分开统计 `sched:<gid>:` 快照、`sched:acc:`、`sched:meta:`、`sched:lock:`（应为 0）。
6. 确认 `sched:lock:*` 无残留；记录是否出现 `rebuild busy` 或 `rebuild cache failed` 日志。
7. 在稳态观察 outbox 滞后：记录 `outbox_lag` 相关日志分布，确认是否触发强制重建。
8. 重复步骤 2 至 7 至少三轮，报告中间值。
9. 结果以原始日志与命令输出形式记录，不做估算，不把合成数据冒充预发。
10. 测试结束删除键时，只删除按前缀匹配的本次测试键，先列出数量。

## 7. 未做的事

- 本次为只读审计，未运行任何测试，未修改代码或任何共享文件。
- 一次 Bash 分类器超时，未能完成 `grep -rn "DBSIZE|INFO keyspace"` 的最后一轮扫描。上面的"无键数观测"结论基于已读取的 `scheduler_snapshot_service.go` 与 `scheduler_cache.go`，待网络恢复后可补全一遍 grep。
- 未检查 `V06_STAGING_MANIFEST.tsv` 中是否有 AC03 行。搜索结果显示该 TSV 中无 AC03 匹配。
