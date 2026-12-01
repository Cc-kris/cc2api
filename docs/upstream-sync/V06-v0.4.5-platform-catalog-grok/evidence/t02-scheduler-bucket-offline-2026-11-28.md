# V06-T02 调度桶离线证据（2026-11-28）

范围：V06-AC02、V06-AC03 的离线部分。仅记录 T02 相关内容，不改动共享清单、总报告或任务台账。

## 覆盖映射

| 检查项 | 位置 | 结论 |
| --- | --- | --- |
| 网关平台清单由 `domain.PlatformIDsWhere` 派生，8 个平台 | `backend/internal/service/scheduler_snapshot_service.go:1475`、`TestPlatformListGatewayConsumers` | ✓ 派生且通过 |
| 规范桶：每个网关平台 single 与 forced，仅 anthropic/gemini 加 mixed；每组 18 桶 | `schedulerCanonicalBuckets`，`scheduler_snapshot_service.go:1495` | ✓ 断言存在 |
| 实时路径平台门：seedace、ollama、composite、unknown、空平台不产桶 | `TestSchedulerRealtimeBucketsTrackGatewayManifest`，`backend/internal/service/platform_list_test.go:94` | ✓ 单测验证 |
| 实时桶与全量重建 canonical 子集逐项相等 | 同上 | ✓ 单测断言 |
| 同批去重按 (groupID, platform) 隔离，非网关平台不占 `seen` | 同上，`bucketsForPlatform` 在 `scheduler_snapshot_service.go:1510` | ✓ 单测验证 |
| 与 outbox 实时路径联动，Redis 实际索引 | `backend/internal/repository/v06_t02_ac03_outbox_regression_integration_test.go`（integration 标签） | △ 未运行（integration） |
| 网关派生不漂移：调度器仅依赖 `schedulerSnapshotPlatforms()` | 扫描 `internal/service --include='*.go'` 无余下硬编码平台列表 | ✓ 无漂移风险 |

## 本次运行

环境：`sandbox-exec` 配置 `(deny network-outbound)`、`(deny network-inbound)`，仅放行 unix-socket。配置文件 `/tmp/t02-denynet.sb`。

```
cd backend
sandbox-exec -f /tmp/t02-denynet.sb go test -tags unit -race -count=1 \
  -run 'TestPlatformList|TestSchedulerRealtimeBucketsTrackGatewayManifest' \
  ./internal/service/ -v
```

结果：退出码 0，`ok github.com/Wei-Shaw/sub2api/internal/service 2.749s`。通过的顶层用例：

- `TestPlatformListQuotaMatchesLegacy`
- `TestPlatformListDerivedPredicatesMatchLegacy`
- `TestPlatformListGatewayConsumers`
- `TestSchedulerRealtimeBucketsTrackGatewayManifest`

日志 `/tmp/t02-svc-denied.log`。首次尝试因宿主缺少 `timeout` 命令退出 127，未执行任何测试，之后直接运行。

## 未覆盖与边界

### 超时与并发界限

常量定义在 `scheduler_snapshot_service.go:27–31`：

| 常量 | 值 | 用途 |
| --- | --- | --- |
| `outboxEventTimeout` | 2 分钟 | 处理单个 outbox 事件的超时 |
| `schedulerGroupLifecycleTimeout` | 30 秒 | 分组生命周期重建（查询、解析、加载数据）的超时 |
| `schedulerGroupLifecycleReleaseTimeout` | 2 秒 | 分组生命周期完成后资源清理的超时 |
| 回退超时 | 5–30 秒 | `withFallbackTimeout` 在数据库故障时的回退计时 |
| 重建单个桶超时 | 30 秒 | `rebuildBucketWithTokenPolicy` 中的 `rebuildCtx` 计时 |
| 其他内部计时 | 2 分钟/5 秒 | Redis 写入、watermark 查询、延迟检查等 |

这些常量无纯单元断言，只在 integration 测试中被观测到。常量值本身不是 AC02/AC03 的验收项。

### Redis 键数量与延迟

- **键数量**：本地测试观测到 8,172 个键（5,000 合成账号）或 204 个键（20 个账号）。这些是本地合成数据中观测的值，非生产基准。
- **延迟**：本地重建耗时分别约 1.187s 与 1.214s（5000 账号）、42.44ms 与 41.91ms（20 账号）。
- **边界**：无显式上限或 SLA 断言。调度器启动时 Redis 操作是阻塞的，不支持并发。

## 状态与递交

T02 保持”局部”。

**已验证的离线证据：**
- 桶派生：8 个网关平台规范桶的派生与去重
- 实时平台门：seedace、ollama、composite、unknown、空平台不产桶
- 实时桶与规范子集逐项相等

**开放部分：**
- **预发实测** (AC03 后续)：调度快照重建耗时与 Redis 键数量的预发规模测量

**本次范围**：
- 未新增测试。
- 未运行 integration 标签的 outbox 实际 Redis 测试。
- 未进行网络、凭据、生产数据操作。
- 超时与并发界限只有常量定义，无单元断言。

**相关共享证据：**
参见 `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/task-evidence.md` 中的 T02 条目，其中记录了本地合成数据的重建耗时与键数观测值。
