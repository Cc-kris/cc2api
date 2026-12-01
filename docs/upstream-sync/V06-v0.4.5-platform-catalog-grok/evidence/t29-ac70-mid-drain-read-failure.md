# V06-T29 / AC70 journal 失败安全：同轮排空中"已提交前缀 + 临时读失败"

范围：V06-T29（配额 journal flusher）与 AC70 的离线失败安全审计。仅记录 T29 相关内容，
不改动共享清单、`task-evidence.md`、最终状态报告或其他 worker 的文件。

## 审计范围与结论

本轮复核 AC70 在以下四类失败下的失败安全，并只在存在**确定性、窄、离线可复现**的空白时补测：

| 失败面 | 生产路径 | 既有覆盖 | 本轮结论 |
| --- | --- | --- | --- |
| 畸形条目：字段损坏（row/cost/at） | `ReadQuotaUsage` 逐字段校验 → `Invalid=true`，打印 `ALERT: invalid quota journal entry` | `v06_t29_ac70_corrupt_parse_offline_test.go`、`v06_t29_ac70_corrupt_apply_offline_test.go`、`v06_t29_ac70_corrupt_alert_flusher_test.go` | 已覆盖：不按 0 用量应用、不覆盖既有用量、告警一次、重启不重复 |
| 畸形条目：流 ID 非 `<ms>-<seq>` | `splitQuotaJournalID` 在逐字段校验前失败，整次 `ReadQuotaUsage` 返回错误 | `v06_t29_ac70_malformed_id_offline_test.go`（`TestV06AC70ReadQuotaUsageMalformedIDReturnsErrorWithoutPartialEvents`、`TestV06AC70MalformedJournalIDRetainsBatchWithoutPartialApply`） | 已覆盖：无部分切片逸出、不写 PG、不 ACK、保留整批、修复后只提交一次 |
| 临时读失败：**首次**读取失败 | `drain` 在 `ReadQuotaUsage` 返回错误时直接计数并返回 | `user_platform_quota_flusher_read_error_test.go` | 已覆盖：不 apply、不 ACK、保留、恢复后重试一次 |
| 临时读失败：**同轮排空中已提交一批之后**的读取失败 | 同 `drain`；`flush_success` 在 ACK 后计数，循环继续时才发起下一次读取 | **无**（本轮补测） | 新增离线用例（见下） |
| 写失败：批中事务失败 | `ApplyQuotaUsage` 同一事务内 cursor + 快照 | `user_platform_quota_flusher_ordered_retry_test.go`（合成 journal）、`TestQuotaJournalMidBatchApplyFailureRetainsSuffixRealStorage`（集成） | 已覆盖：保留未 ACK 后缀，重试只提交剩余 |
| 丢 ACK | `drain` 在 commit 后 ACK；cursor 前缀跳过重放 | `TestQuotaFlusherRetainsUntilCommitAndAck`、隔离实库重放用例 | 已覆盖：不重复累加 |
| 修复后恢复 | 修复/删除畸形条目后，同一保留批再次排除 | `TestV06AC70MalformedJournalIDRetainsBatchWithoutPartialApply` 后半段 | 已覆盖 |

结论：AC70 的本地可判定子项均有离线断言；唯一未被任何用例钉住的确定性交错是
"同一轮 `drain` 中，第一批已提交并 ACK，随后下一次 `ReadQuotaUsage` 失败"。它不同于
既有的"首读失败"（没有任何已提交前缀）和"写失败"（读成功、写在事务内失败），
直接关系到 AC70 的三条保证：已提交前缀不得回退或被重复 apply/ACK、未读后缀必须保留、
下一轮从保留头部恢复。故补一个离线用例。

## 新增用例

文件：`backend/internal/service/user_platform_quota_flusher_t29_mid_drain_read_failure_test.go`
（`//go:build unit`，进程内有序 journal 替身，无 socket、无数据库、无时钟）

`TestT29AC70MidDrainReadFailureKeepsCommittedPrefixAndRetriesSuffix`：

1. 5 条事件、批大小 2、第 2 次读取注入 `redis: i/o timeout`。
2. 断言第 1 批 `[1-0,2-0]` 只被 apply 一次、只被 ACK 一次；journal 仅剩 `[3-0,4-0,5-0]`
   （证明 ACK 发生在失败读取之前）；`flush_success=1`、`flush_error=1`、
   `flush_batch_size=2`（失败读取不计入已刷批次数）；本地 `ALERT: quota batch retained for retry`
   可见；`drain` 在失败后返回而不是热循环（读取调用数 = 2）。
3. 解除故障后重跑：只 apply/ACK 保留后缀 `[3-0,4-0]`、`[5-0]`，不重现已提交前缀；
   `flush_success=3`、`flush_error` 保持 1、`flush_batch_size=5`、journal 清空。

未修改生产代码。

## 本次运行

环境：macOS `sandbox-exec`，profile `(version 1)(allow default)(deny network*)`；
`GOPROXY=off`、`GOFLAGS=-mod=mod`；Go 1.27.4 darwin/arm64；`-race`。

禁网有效性对照（同一 profile）：对本地监听端口的 `curl` 在沙箱内失败（无法连接），
沙箱外返回响应——证明确为 OS 级网络拒绝，而非"无监听者"。

```bash
cd backend

# 新增用例，重复 3 轮
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  env GOPROXY=off GOFLAGS=-mod=mod \
  go test -tags unit -race -count=3 \
  -run 'TestT29AC70MidDrainReadFailureKeepsCommittedPrefixAndRetriesSuffix$' ./internal/service
# => ok .../internal/service 2.288s, exit 0

# 相邻 T29/AC70 定向回归（service）
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  env GOPROXY=off GOFLAGS=-mod=mod \
  go test -tags unit -race -count=1 \
  -run 'TestT29AC70|TestQuotaFlusher|TestV06AC70|TestQuotaCapture' ./internal/service
# => ok .../internal/service 2.575s, exit 0

# 相邻 AC70 离线夹具（repository，默认构建）
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  env GOPROXY=off GOFLAGS=-mod=mod \
  go test -race -count=1 -run 'TestV06AC70' ./internal/repository
# => ok .../internal/repository 2.307s, exit 0

# 两包 `unit` 构建 vet
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  env GOPROXY=off GOFLAGS=-mod=mod \
  go vet -tags unit ./internal/service ./internal/repository
# => exit 0
```

## 保持开放（本地不可替代）

- **真实多实例停/恢复**：需 ≥2 个真实实例共享 Redis + PG，走真实进程信号与滚动顺序；
  单进程用例只证明逻辑顺序，不证明多实例下单一 cursor、pending 保留与重启重放。
- **生产副本恢复**：行数、cursor/pending 配对、恢复耗时与空间由真实数据分布决定。
- **真实告警投递**：本地只证明 `ALERT: …` 行进入结构化日志 sink；告警规则、采集、值班触达属生产链路。
- 畸形流 ID 仍会使该批持续重试直到人工修复（深度复核 §3.3 已记录），本轮未改变该行为。

## 状态

**T29 维持局部（partial）**：AC70 的上述本地可判定子项通过，但真实多实例停/恢复、
生产副本恢复与外部告警投递仍未验证。未提交、未打标签、未发布、未部署；
未执行 reset/clean；未使用网络、凭据或生产数据。
