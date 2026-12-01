# V06 前端可访问性与多环境补验报告

> **归档说明**：本文件已从仓库根部迁入 `evidence/` 并纳入版本化证据；机器绝对路径已脱敏为 `<repo>` / `<private-tmp>/...`，其余内容未改。

- 日期：2026-11-28
- 范围：V06（v0.4.5 平台目录 / Grok 创建与编辑流程）在 `release/v0.3.19` 工作区 `<repo>` 上的前端补验
- 前置报告：`../local-frontend-acceptance-2026-11-28.md`（该路径被 `.gitignore` 的 `docs/*` 忽略，未入库，仅作历史记录保留；指向它的链接会在别的检出中悬空，故此处只作路径记录。本文件是可入库的唯一证据入口）

## 1. 结论

| 项 | 结果 |
| --- | --- |
| 发现真实前端缺陷 | 2 处（对话框无 Tab 焦点收束、创建向导换步丢焦点），均已最小修复 |
| 新增断言 | 浏览器侧 328 条（12 个配置）；Vitest 8 条（2 个新 spec） |
| 浏览器矩阵 | Chromium（Playwright `chrome-headless-shell` 1248）；zh/en × light/dark × 1280×900 / 390×844 × 100% / 200% |
| 控制台错误 | 0（全部 12 个配置） |
| 上游/支付 SDK 请求 | 每配置 6 条被本地 mock 明确拦截，0 泄漏 |
| 单元测试 | 229 文件 / 1326 用例全绿（较本轮前 +2 文件 / +8 用例） |
| 类型检查 | `vue-tsc --noEmit` 无输出、无错误 |
| 引擎边界 | 仅 Chromium。Firefox / WebKit 本机未安装，且按约束禁止联网安装，未覆盖 |

## 2. 对上一份报告的复核（是否夸大）

逐条核对结论成立，无夸大：

1. 证据文件真实存在：`<private-tmp>/v06-fe-browser/artifacts/` 下 20 张截图（zh/en × 1280/390 × A-methods / B-diagnostics / B-mapping）与结果 JSON 均在。
2. 抽样复跑 `drive.mjs`（en / 1280 / 100%）得到与原文一致的 `ok=true checks=14/14 errors=0 blocked=6 unknown=9`，可复现。
3. “dist 比 src 新”成立：`find frontend/src -newer backend/internal/web/dist/index.html` 无输出。
4. 原文已如实列出残余缺口（暗色主题、200% 缩放、纯键盘 Tab 序、Firefox/WebKit），本轮正是补这些缺口。

需要补充的准确性说明：上一轮的 56 项断言是 4 个配置 × 14 项，全部基于鼠标驱动；键盘可达性当时完全未验证，本轮在其基础上新增了独立的键盘/焦点断言集。

## 3. 方法与隔离条件

- **绝对禁网**：浏览器以 `sandbox-exec -p '(version 1)(allow default)(deny network*)'` 包装启动（包装脚本 `<private-tmp>/v06-fe-a11y/chromium-deny-net`），在 OS 层拒绝一切网络系统调用。页面资源全部由 CDP `Fetch.enable` + `Fetch.fulfillRequest` 从磁盘直接吐出。
- **无真实凭据**：`/api/*` 全部由本地 fixture 应答（合成管理员用户、Grok 平台、account id=1、诊断数据）；`localStorage.auth_token` 为占位串。不含任何真实 token、cookie 或 OAuth 代码。
- **无外部服务**：非 `https://v06.local` 的请求一律 `Fetch.failRequest(BlockedByClient)`，记录为 blockedRequests。
- **被测产物**：`backend/internal/web/dist`（上一轮验收的同一份生产构建）作为**修复前基线**；修复后重新 `vite build --outDir <private-tmp>/v06-fe-a11y/dist`（临时目录，未写入 `backend/**`），矩阵在临时构建上跑。
- **200% 缩放模拟**：CDP `Emulation.setDeviceMetricsOverride`，CSS 视口宽高取半（如 1280×900 → 640×450 逻辑视口），`deviceScaleFactor=2`。
- **暗色主题**：`<html class="dark">` + `localStorage.theme=dark` + `Emulation.setEmulatedMedia` 的 `prefers-color-scheme` 同步为 dark，双重保证。
- **纯键盘**：仅用 `Input.dispatchKeyEvent` 发送 Tab / Shift+Tab / Enter / Space / ArrowDown / Escape，无任何鼠标点击。
  - 注：Chromium CDP 中 `rawKeyDown` 不会触发按钮默认激活，必须用 `type:'keyDown'` 并带 `text`（Enter=`\r`、Space=`' '`）。已用 `<private-tmp>/v06-fe-a11y/probe-keys.mjs` 实证，避免把驱动缺陷误判为产品缺陷。

## 4. 断言矩阵

驱动：`<private-tmp>/v06-fe-a11y/drive-a11y.mjs`；编排：`<private-tmp>/v06-fe-a11y/run-matrix.sh`。

| 区域 | 配置数 | 每配置断言 | 小计 |
| --- | --- | --- | --- |
| zh/en × light/dark × 1280×900、390×844（100%） | 8 | 27 | 216 |
| zh/en × light/dark × 1280×900（200%） | 4 | 28（多 1 条 `zoom-metrics`） | 112 |
| **合计** | **12** | | **328 全通过** |

12 个配置全部 `ok=true`，`consoleErrors=0`，`blockedRequests=6`（均为上游账户/支付 SDK 探测，被本地 mock 拦截）。

覆盖的断言族（每个配置）：

- 创建流程：对话框 `role=dialog` / `aria-modal` / `aria-labelledby`、打开后首焦点在框内、换步后焦点落在新步骤控件、默认授权方式为 Manual、单选组方向键切换（refresh_token / sso_cookie，含 SSO 输入框出现且不出现密码框）、文本对比度、对话框与页面同主题、Tab 焦点收束（0 次逃逸）、焦点不困住、可见焦点环、Tab 站位数、无横向溢出、无泄漏网络请求、Escape 关闭并焦点回到触发按钮。
- 编辑流程：Tab 可达、首焦点在框内、live-region（`role=status` + `aria-atomic=true`，读屏可播报 “Catalog diagnostics refreshed.”）、对比度、键盘切换白名单/映射模式（`aria-pressed` + `aria-controls`）、焦点收束、可见焦点环、不困住、无横向溢出、Escape 恢复焦点。
- 主题/缩放：`theme-applied`（暗色下 body 背景 `rgb(2,6,23)`）、`zoom-metrics`（200% 下 CSS 视口 640×450、DPR=2）、对话框与页面亮度一致（不会出现暗色页面配白框）。

## 5. 发现的两个真实缺陷（修复前基线证据）

基线用同一个驱动、同一份生产 dist、en/dark/1280×900/100% 跑出 24/27，三条失败：

```
RESULT en-dark-1280x900-z100 ok=false checks=24/27 errors=0 blocked=6
FAIL create-focus-survives-step  :: activeElement = BODY（换到第 2 步后焦点掉到 body）
FAIL create-focus-contained     :: escapes=28（连续 Tab 43 次，28 次落在对话框外）
FAIL edit-focus-contained       :: escapes=27（同理）
```

### 缺陷 A：`BaseDialog` 没有 Tab 焦点收束

`aria-modal="true"` 声明了模态语义，但 Tab 在最后一个控件之后直接跳到背景页面，随后在整页里循环。键盘用户会丢失对话框上下文，`aria-modal` 的承诺与实际行为不符（WCAG 2.4.3 / 2.1.2 范畴）。

修复（`frontend/src/components/common/BaseDialog.vue`）：

- 打开时压入模块级栈 `openDialogs`，只有栈顶对话框处理 Tab，嵌套对话框（确认框）不会互相抢焦点。
- `tabbableIn()` 按可视性过滤焦点候选，并把未选中的 radio 排除在 Tab 序列外（与浏览器原生行为一致）。
- 焦点在框外（含落到 `body`）时，Tab 直接收回边界控件；在首/尾控件上则首尾回绕。中间位置不拦截，保留原生顺序。

### 缺陷 B：`CreateAccountModal` 换到第 2 步后焦点掉到 `body`

点击/回车 “Next” 后，提交按钮被卸载，焦点无处安放，落到 `document.body`。此后第一次 Tab 会从页面开头重新数起，纯键盘用户要在第二步重新按几十次 Tab 才能回到对话框。

修复（`frontend/src/components/account/CreateAccountModal.vue`）：

- 第 2 步容器挂 `step2Ref`；`watch(step)` 在 `nextTick` 后把焦点移到第 2 步的已选中 radio（无则首个可聚焦控件）。
- 返回第 1 步时把焦点送回账户名输入框 `input[data-tour="account-form-name"]`。

修复后在修复后的临时构建上重跑同一配置：27/27，`escapes=0`，`stuck=0`，其余 11 个配置同样全绿。基线与修复后结果并排保存在 `baseline-prefix-en-dark-1280x900-z100.json` / `postfix-en-dark-1280x900-z100.json`。

## 6. 代码改动清单

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| `frontend/src/components/common/BaseDialog.vue` | 修改 | Tab 焦点收束 + 对话框栈 + radio 过滤 |
| `frontend/src/components/account/CreateAccountModal.vue` | 修改 | 步骤切换焦点管理（`step2Ref` + `watch(step)`） |
| `frontend/src/components/common/__tests__/BaseDialog.focusTrap.spec.ts` | 新增 | 6 条：打开聚焦关闭键、Tab 尾→首、Shift+Tab 首→尾、中间不拦截、body 焦点回收、嵌套只锁栈顶 |
| `frontend/src/components/account/__tests__/CreateAccountModal.stepFocus.spec.ts` | 新增 | 2 条：Next 后聚焦第 2 步选中 radio、Back 后回到账户名输入框 |

本轮未修改：`task-evidence.md`、`backend/**`、`deploy/**`。未执行 reset / clean / commit / push。构建产物只写到 `<private-tmp>/v06-fe-a11y/dist`，`backend/internal/web/dist`（生产 dist）保持上一轮验收时的原样。

说明：该共享工作区里 `backend/**`、`deploy/**` 以及另外十几个 frontend 文件本来就处于已修改/未跟踪状态，那是 V06 其它任务的产物，不是本轮产生的。本轮在 `BaseDialog.vue`、`CreateAccountModal.vue` 上只做了第 6 节列出的改动。

## 7. 测试与类型检查

```
定向（新 2 spec + 上一轮 8 spec）  10 文件 / 59 用例 通过
全量 npx vitest run               229 文件 / 1326 用例 通过（22.55s）
npx vue-tsc --noEmit              无输出，无错误
```

全量较本轮开始前增加 2 个文件 / 8 个用例，正好是新增的两个 spec，没有其它测试因修复而改变行为。

## 8. 真实环境边界（未覆盖，勿据此下结论）

1. **引擎只有 Chromium**。`~/Library/Caches/ms-playwright` 内仅有 chromium 与 ffmpeg，系统无 Firefox.app；约束禁止联网安装，因此 Firefox 与 WebKit（Safari）完全未验证。字体度量、原生控件（`datetime-local` 分段输入）、`outline` 渲染在其它引擎可能不同。
2. **无读屏软件**。live region 只验证了 DOM 契约（`role=status`、`aria-atomic=true`、`.sr-only` 仍可访问、文本在刷新后更新），没有用 VoiceOver / NVDA 实际听读，播报时机与打断行为未证实。
3. **无真实 OAuth / SSO**。Grok OAuth 与 SSO 仅覆盖到“方法选择 + 面板渲染 + 输入框出现”，没有真实授权码交换、回调、cookie 写入。
4. **真实设备缺失**。390×844 为 CDP 视口模拟，非真机；触控、软键盘顶起、iOS Safari 视口单位问题未覆盖。
5. **200% 缩放是模拟**。CDP 设备度量可等价复现 WCAG 1.4.4 的“文本放大到 200%”布局压力，但不等于真实浏览器缩放下的全部行为（如操作系统级缩放、浏览器自身 UI 缩放）。
6. **数据为合成**。所有账户、诊断、模型目录均来自本地 fixture，真实数据规模（数百账户、超长模型名、异常上游返回）未压测。
7. **修复只做了最小集**。未加 `inert`/`aria-hidden` 屏蔽背景内容，也未处理对话框打开时的指针事件穿透（overlay 已拦截点击，但屏幕阅读器的“虚拟光标”仍可浏览到背景 DOM）。

## 9. 证据索引

- 本轮基线（修复前，3 条失败）：`<private-tmp>/v06-fe-a11y/artifacts/baseline-prefix-en-dark-1280x900-z100.json`
- 本轮修复后全矩阵结果：`<private-tmp>/v06-fe-a11y/artifacts/result-{zh,en}-{light,dark}-{1280x900,390x844,1280x900-z200}.json`
- 修复前后同配置对照：`postfix-en-dark-1280x900-z100.json` 与 `result-en-dark-1280x900-z100.json`（一致）
- 截图：每个配置 `*-A-methods.png`、`*-B-diagnostics.png`、`*-B-mapping.png`（共 36 张）
- 驱动与工具：`<private-tmp>/v06-fe-a11y/drive-a11y.mjs`、`run-matrix.sh`、`probe-keys.mjs`、`chromium-deny-net`
- 上一轮（鼠标流程）报告与证据：`docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/local-frontend-acceptance-2026-11-28.md`、`<private-tmp>/v06-fe-browser/artifacts/`

> `<private-tmp>/**` 为临时目录，重开机可能被清理。需要长期留存的证据应复制到版本化路径；本文件正文已完整记录断言数、失败原文与复现命令，即使临时目录丢失仍可依据驱动脚本重建。
