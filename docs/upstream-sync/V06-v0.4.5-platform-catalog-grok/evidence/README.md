# V06 发布证据归档（evidence/）

本目录是 `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/` 的**版本化证据归档**。
目标只有一个：让 `task-evidence.md`、`release-preflight-and-rollback.md` 里指向
`.v06-*` 临时目录的验收证据在**排除临时目录之后仍然可复核**，同时不把临时运行目录整包入库。

## 与 `V06_STAGING_MANIFEST.tsv` 的关系

- 本目录下所有文件均在 manifest 中 `include`（class `evidence-archive`）。
- 对应的临时原目录（`.v06-ac100/`、`.v06-ac79/`、`.v06-t21/` 等）**保持 `exclude temp-artifact`**，
  其中可执行/大体积产物（`.test` 二进制、截图、浏览器 profile、sandbox profile）不入库。
- 入库内容限于：纯文本报告、脱敏后的结构化摘要、命令/退出码/哈希/必要片段。
- `.gitignore` 里 `docs/*` 会忽略整个 `docs` 树，本目录通过逐级 negation 显式放行；
  该放行**只覆盖 `evidence/`**，同目录下其他草稿 `.md` 仍被忽略。

## 脱敏规则（本目录内所有文件共同遵守）

1. 不出现本机绝对路径（用户主目录写作 `<user-home>/...`，临时目录写作 `<private-tmp>/...`）：临时目录一律写作
   `<private-tmp>/<dir-basename>`，仓库路径写作相对仓库根。
2. 不出现凭据、cookie、token、API key、个人邮箱或账号名；原证据中的合成账号名保留为 `synthetic-*`。
3. 大日志只保留：命令、退出码、结果计数、涉及文件 hash、以及复核所需的必要片段（≤ 30 行）。
4. 原始证据的 sha256 记录在本文件“来源清单”中；原始文件若已被轮转/清理，以本目录摘要为准。

## 文件索引

| 文件 | 来源（temp-artifact，不入库） | 内容 |
| --- | --- | --- |
| [V06_FRONTEND_ACCESSIBILITY_REPORT.md](./V06_FRONTEND_ACCESSIBILITY_REPORT.md) | 仓库根部（原 `exclude root-audit-draft`，误分类已纠正） | 前端可访问性补验（桌面/窄屏/键盘/焦点） |
| [V06_FRONTEND_FIX_REVIEW.md](./V06_FRONTEND_FIX_REVIEW.md) | 仓库根部（原未分类） | 对上述两处修复的独立复核 |
| [V06_T17_T19_T29_DEEP_REVIEW.md](./V06_T17_T19_T29_DEEP_REVIEW.md) | 仓库根部（原 `exclude root-audit-draft`，误分类已纠正） | T17 发布演练 / T19 限额 / T29 journal 深度复核 |
| [acc100-offline-report.md](./acc100-offline-report.md) | `.v06-ac100/REPORT.md` | AC100/AC12 离线验收（32/32 双语、OS 禁网） |
| [ac100-pg-report.md](./ac100-pg-report.md) | `.v06-ac100/PG-REPORT.md` | AC100 真库联验（Gin→service→PG17，5/5 `-race`） |
| [ac100-live-report.md](./ac100-live-report.md) | `.v06-ac100/live/REPORT-LIVE.md` | AC100 实链路（真实点击→真实 Gin→私有 PG17，31/31） |
| [ac100-live-result-summary.json](./ac100-live-result-summary.json) | `.v06-ac100/live/result.json` | 上述实链路的结构化摘要（`passed`、逐项检查、被拒请求） |
| [ac79-report.md](./ac79-report.md) | `.v06-ac79/REPORT.md` | T33 AC79 目录 freshness / 套餐轮换补证（29 PASS + 页面 12/12） |
| [t21-report.md](./t21-report.md) | `.v06-t21/REPORT.md` | T21 AC41–44/74 收尾补证（页面 40/40、后端 80+26 PASS、真库 AC74） |
| [oauth-allowlist-decision.md](./oauth-allowlist-decision.md) | 无（工程判断记录） | OAuth 精确 allowlist 的技术决策记录与回滚条件 |
| [external-evidence-index.md](./external-evidence-index.md) | 各 `<private-tmp>` 运行目录 | 无法入库的外部证据清单：用途、复核要点、复现命令 |

### 仍在仓库根部、以 manifest `include root-report` 入库的报告

| 文件（根部） | 说明 |
| --- | --- |
| [`../../../../V06_FORMAL_IMAGE_OFFLINE_REPORT.md`](../../../../V06_FORMAL_IMAGE_OFFLINE_REPORT.md) | T16 正式镜像离线闭合专项：**正式镜像未通过**（本机缺 alpine/postgres 基础镜像与 APK 索引），已列出重建所需的最小外部输入。与 `release-preflight-and-rollback.md` 的“本地基础镜像缺失”一致。 |
| [`../../../../V06_BUILD_TEST_RESULTS.md`](../../../../V06_BUILD_TEST_RESULTS.md) | 测试子代理生成的构建/测试摘要占位（生成时为空表）。因作者可能仍在写入，本轮只做分类、不迁移；若后续成为正式证据，应迁入本目录并同步 manifest。 |
| [`../../../../V06_RELEASE_EXECUTION_PLAN.md`](../../../../V06_RELEASE_EXECUTION_PLAN.md) | 发布执行计划（manifest `include release-plan`）。版本默认 `v0.4.5`、发布方式 amd64+arm64。 |

## 来源清单（sha256）

对原始临时证据文件计算，便于确认摘要与原始一致：

```
# 生成方式（在共享工作树根目录执行，只读）：
# shasum -a 256 <file>
```

| 原始路径 | sha256 |
| --- | --- |
| `.v06-ac100/REPORT.md` | 见下方“重新计算”说明 |
| `.v06-ac100/PG-REPORT.md` | 同上 |
| `.v06-ac100/live/REPORT-LIVE.md` | 同上 |
| `.v06-ac100/live/result.json` | 同上 |
| `.v06-ac79/REPORT.md` | 同上 |
| `.v06-t21/REPORT.md` | 同上 |

“重新计算”：这些文件位于 `exclude temp-artifact` 目录，随时可能被清理；若需校验，
在仍保留原始目录的环境执行 `shasum -a 256 .v06-ac100/REPORT.md …` 与本表比对。
本文件生成时的哈希清单保存在 `evidence-manifest.sha256`。

## 残余边界（本目录**不能**替代的部分）

- 截图（`.v06-*/artifacts/*.png`）与 113MB 测试二进制（`.v06-ac100/live/ac100_live.test`）不入库。
- 浏览器 sandbox profile（`chromium-deny-net`、`deny-net.sb`）不入库；OS 禁网证据以报告中的命令与退出码为准。
- 真实供应商、生产环境、真实 OAuth/SSO 回环、视频代理、WS 终态、真机可访问性：**均未覆盖**，
  只能在目标环境补跑。
- 大日志的“必要片段”只保留复核所需部分，不作为完整日志使用。
