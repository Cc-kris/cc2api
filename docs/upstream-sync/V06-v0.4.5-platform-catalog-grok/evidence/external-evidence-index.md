# 外部证据索引（未入库的临时运行目录）

`task-evidence.md` 与 `release-preflight-and-rollback.md` 中有部分证据指向本机临时运行目录
（原为临时目录绝对路径）。这些目录体积大、含二进制/截图/浏览器 profile，
**不入库**，也不应被当作可长期复核的对象。本文件把它们登记为“用途 + 复核要点 + 复现方式”，
绝对路径已脱敏为 `<private-tmp>/<目录名>`。

> 复核原则：临时目录不可依赖。凡结论关键者，以本目录内的归档报告、仓库内测试与
> `task-evidence.md` 的命令/结果为准；临时目录只用于当时的一次性观察。

## 1. 被文档直接引用的临时证据

| 原路径（脱敏） | 用途 | 复核要点 | 复现 |
| --- | --- | --- | --- |
| `<private-tmp>/v06-t17-full.<rand>/REPORT.md` | T17 双版本容器/私有库回滚演练报告 | 260/264/266 回滚模板两轮、双版本仓储与 Gin 额度演练、隔离 PG18.1 + Redis 8.4 的 22 项 HTTP 检查 | 见 [V06_T17_T19_T29_DEEP_REVIEW.md](./V06_T17_T19_T29_DEEP_REVIEW.md)；容器/私有库步骤见 [release-preflight-and-rollback.md](../release-preflight-and-rollback.md) 第 2–3 节 |
| `<private-tmp>/v06-t17-full.<rand>/evidence/cross.json` | 跨版本读回断言 | 新二进制写入、旧二进制读回 | 同上 |
| `<private-tmp>/v06-t17-http.<rand>/runs.json`、`EVIDENCE.md` | T17 HTTP 演练原始结果 | 22 项 HTTP 检查逐项状态 | 同上 |
| `<private-tmp>/v06-t17-readback.<rand>/*.log` | T17 新旧二进制读回顺序证据 | `2-old-reads` → `2-before-new-write` 顺序与内容 | 同上 |
| `<private-tmp>/v06-t17-dual.<rand>/EVIDENCE.md` | T17 双实例对照 | 两实例并发/切换行为 | 同上 |
| `<private-tmp>/v06-t16-pg.<rand>/pg-isolated/repository.log` | T16 隔离 PG 仓储回归 | 仓储层迁移兼容 | 见 [V06_T17_T19_T29_DEEP_REVIEW.md](./V06_T17_T19_T29_DEEP_REVIEW.md) T16 节 |
| `<private-tmp>/v06-ac95-pg.<rand>/integration.log` | AC95 媒体归属集成回归 | inbound id 归属与计费 | 仓库内 `grok_media_*_ac95_integration_test.go` |
| `<private-tmp>/v06-ac86-current.<rand>/results-v2.json` | AC86 结果对照 | 修复前后差异 | 仓库内对应单测 |
| `<private-tmp>/t33-ac88/<arch>-rerun.log` | AC88 双架构重跑 | amd64/arm64 一致性 | 仓库内单测 + 构建日志 |
| `<private-tmp>/v06-ac84-*` | AC84 协调器红/绿与浏览器证据 | 协调器红→绿、Chromium 结果 | 仓库内协调器单测 |
| `<private-tmp>/v06-ac03-cold.<rand>/summary.md` | AC03 冷启动补证 | 冷启动两轮 | 仓库内对应测试 |
| `<private-tmp>/t16-v06-logs/*.log` | T16 消息过滤/协调器日志 | 过滤前红、过滤后绿 | 仓库内单测 |
| `<private-tmp>/v06-replay-gate.<rand>/source.sha256` | 复放门禁的源码指纹 | 确认复放所用源码树 | 见各轮 `execution.md` 记录 |
| `<private-tmp>/v06-final-gate.<rand>/source.sha256`、`scheduler.log` | 最终门禁指纹与调度器日志 | 门禁所用树与调度行为 | `execution.md` 第“固定树门禁”节 |
| `<private-tmp>/v06-container-verify.<rand>/REPORT.md` | 容器内验证 | 与本地门禁的一致性 | 同上 |
| `<private-tmp>/v06-t29-*` | T29 journal 恢复/切换/故障注入 | 备份恢复、切流、损坏告警 | 见 [V06_T17_T19_T29_DEEP_REVIEW.md](./V06_T17_T19_T29_DEEP_REVIEW.md) T29 节 |
| `<private-tmp>/v06-ac70-*` | AC70 配额 journal 演练 | 双版本配对恢复、排空 | `deploy/QUOTA_JOURNAL.md` |
| `<private-tmp>/v06-ac11-gin.<rand>/` | AC11 Gin 层证据 | 路由级行为 | 仓库内 handler 单测 |
| `<private-tmp>/v06-ac84-*`、`<private-tmp>/v06-t52-*`、`<private-tmp>/v06-t69-*` 等 | 各轮 fix/复验日志 | 以 `task-evidence.md` 记录的退出码与计数为准 | 仓库内对应测试 |

## 2. 仅作为“当时观察”的日志集合

`task-evidence.md` 还引用了大量 `<private-tmp>/.../…​.log`（各轮 red/green、race、browser 日志）。
这些日志的共同特征：一次性生成、易被系统清理、内容与仓库内测试一一对应。复核时请按
`task-evidence.md` 中该条记录的**命令 + 退出码 + 计数**复跑，而不是寻找旧日志。

## 3. 可能已不存在的引用

归档时抽查发现下列引用在生成环境已不可解析（目录被清理或文件名与最终产物不一致）：

- `<private-tmp>/v06-t16t17-verify.<rand>/formal.log`、`pg.log`（T16/T17 正式镜像构建失败与
  BuildKit 拉层记录）：`task-evidence.md` 第 25 行原以临时目录绝对路径加 `:29`、`:24` 行号链接指向，
  该目录属一次性运行产物且未入库；结论（arm64 `Dockerfile.goreleaser` 在 `apk add` 失败、内层退出 10、
  外层退出 1、未生成正式镜像；一次 `docker run` 未加 `--pull never` 导致 daemon 实拉 PostgreSQL 镜像）
  已完整写在该条证据的正文中，复现见 [V06_FORMAL_IMAGE_OFFLINE_REPORT.md](../../../../V06_FORMAL_IMAGE_OFFLINE_REPORT.md)；
- `<private-tmp>/v06-ac79/artifacts/t33-ac-{service,xai,admin,handler}.log`（实际文件在
  `.v06-ac79/artifacts/` 下，见 [ac79-report.md](./ac79-report.md)）；
- `*-r2.log`、`ac25-native-{narrow,recovered}.log`、`ac46-precision-*.log`、`browser-sync*.log`
  等通配写法，属任务记录中的推导名，不是单一真实文件。

如需追溯，优先使用本目录归档报告与原报告给出的命令。
