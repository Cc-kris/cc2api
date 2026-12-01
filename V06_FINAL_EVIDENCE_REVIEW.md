# V06 最终证据一致性复核报告（修订版）

**复核日期：** 2026-11-28（本次修订）
**工作树：** `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
**分支 / HEAD（本次检查时）：** `feat/v06-on-v0317` / `604dea1f1`
**修订原因：** 上一版声称"本地全绿""无矛盾项""可发布到预发"。本次检查发现这些说法与当前工作树不符，已撤回。

---

## 一、结论

1. **本地门禁当前不通过。** `make verify-staging-manifest` 与 `make secret-scan` 在本次检查时均失败（fail-closed）：工作树中的 `V06_FINAL_EVIDENCE_REVIEW.md` 未在 `V06_STAGING_MANIFEST.tsv` 中分类。本次修订未改 manifest，该文件的分类需由 manifest 负责人决定（include 或 exclude）。
2. **`git diff --check` 通过**（退出码 0）。
3. **正式镜像未通过（T16）。** 本机缺少两架构基础镜像与 Alpine 3.21 APK 输入；amd64 与 arm64 正式镜像均未生成，未做 smoke。
4. **生产与真实环境工作均未完成**，包括生产副本迁移演练、真实 OAuth/供应商/视频代理/WebSocket 验证、secret-scan allowlist 的书面安全或运维批准。
5. **本地离线门禁通过，不等于获准发布。** 本报告不建议、不发起、不批准任何 staging 或 production 部署。是否部署由用户决定。

---

## 二、一致性核对

### 2.1 前端测试数

- `/private/tmp/v06-vitest.log`（19:06 生成）记录：`Test Files 229 passed (229)`，`Tests 1336 passed (1336)`。
- `V06_BUILD_TEST_RESULTS.md`、`V06_FINAL_LOCAL_STATUS.md` 与该日志一致。
- **不一致，未修改：**
  - `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/evidence/V06_FRONTEND_ACCESSIBILITY_REPORT.md` 第 14 行和 `task-evidence.md` 第 770 行写 1326 用例。
  - `task-evidence.md` 第 17、29–45 行写 227 文件／1317–1318 项，第 21 行写 229 文件／1336 项。两组数字并存，未核对哪组是历史记录。

### 2.2 Reflow 测试的边界

- `frontend/src/components/common/__tests__/BaseDialog.focusTrap.spec.ts` 共 290 行，15 个用例定义（13 个既有 + 2 个新增）。
- 该文件中的 `390x844 200%` 用例在 jsdom 下不做布局计算，`scrollWidth` 与 `clientWidth` 均为 0，只能证明 DOM 结构和 `w-full` 类存在，不能证明真实布局无横向滚动。
- CSS 改动：`frontend/src/style.css` 第 402、412、419 行各加 `w-full`（`git diff` 已确认）。
- 真实浏览器 200% 缩放未验证。无障碍报告中的 200% 为 CDP 设备度量模拟，仅 Chromium；Firefox 与 WebKit 未覆盖。

### 2.3 链接与已删除的重复报告

- 本次对 7 份根部报告的相对 Markdown 链接做了检查，未发现断链。
- `REFLOW_TEST_EVIDENCE.md` 与 `V06_REFLOW_FINAL_REPORT.md` 已不在工作树中。`V06_FRONTEND_REFLOW_REVIEW.md` 仍以纯文本（非链接）提及这两个文件，并描述其行数，应视为历史记录。
- `V06_FRONTEND_ACCESSIBILITY_REPORT.md` 在根目录不存在。正确路径为 `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/evidence/V06_FRONTEND_ACCESSIBILITY_REPORT.md`，该路径已在 manifest 中。
- `V06_FRONTEND_REFLOW_REVIEW.md` 为 375 行（`wc -l`），上一版写 376 行。

### 2.4 正式镜像

- `V06_FORMAL_IMAGE_OFFLINE_REPORT.md` 结论为"未通过"，与本次检查一致。上一版"✅ PASS"的判定撤回。
- 原因已记录：`alpine:3.21` 与 `postgres:18-alpine` 的镜像库与层内容缺失，Alpine APK 索引与包缺失。二进制（amd64/arm64 静态 ELF）存在，摘要与台账一致。
- Dockerfile 无已知缺陷，但正式构建需要可核验的两架构基础镜像与 APK 输入。

### 2.5 Secret allowlist

- `tools/secret_scan.py` 对 3 处 Google OAuth 内置 client_secret 设有精确放行。该放行没有书面批准记录。
- 上一版"make secret-scan 退出 0"已过时。本次检查时 `make secret-scan` 因本节开头所述的未分类文件而失败。
- 在书面批准存在前，该放行不计入已通过项。

### 2.6 任务卡边界

- 本次未逐卡重新核对台账。上一版表格中的"✅ 对齐"判定撤回。
- `task-evidence.md` 第 770 行对 T20 的 AC38 预发手工 OAuth 与 T21 的 AC41 真实供应商四模式的描述，与"待预发验证"边界一致，可作为参考。
- 上一版中的"60/8/1"计数在任何台账中都未找到来源，不作为证据引用。

---

## 三、本地门禁状态（本次检查）

| 检查 | 本次结果 | 说明 |
|---|---|---|
| `make verify-staging-manifest` | 失败 | 未分类路径：`V06_FINAL_EVIDENCE_REVIEW.md` |
| `make secret-scan` | 失败（fail-closed） | 同上 |
| `git diff --check` | 通过（退出 0） | 本次执行 |
| 前端 Vitest | 前次日志通过：229 文件 / 1336 用例 | 本次未重跑 |
| `make secret-scan-test`、Go 测试、vet、构建、迁移幂等 | 前次记录通过 | 本次未重跑；记录所针对的 HEAD 与当前 HEAD 不同 |

**工作树计数不稳定。** 检查过程中 `git status` 路径数持续变化（`-uall` 下分别为 562 与 564）。在 manifest 冻结前，任何计数都只代表检查时刻。
