# V06 前端可访问性修复独立复核

> **归档说明**：本文件已从仓库根部迁入 `evidence/` 并纳入版本化证据；机器绝对路径已脱敏为 `<repo>` / `<private-tmp>/...`，其余内容未改。

- 日期：2026-11-28
- 工作区：`<repo>`
- 分支：`feat/v06-on-v0317`
- 复核对象：`V06_FRONTEND_ACCESSIBILITY_REPORT.md` 所述的 2 处实现修改 + 2 个新 spec
- 约束遵守：未改 `backend/**`、`deploy/**`、`task-evidence.md`；未 reset / clean / commit / push；全程 OS 层禁网（`sandbox-exec ... (deny network*)`），无外网、无真实凭据。

## 0. 结论

上一轮的修复方向正确，浏览器侧结论（328 条断言、0 控制台错误、0 焦点逃逸）可以复现。但**实现的“模块级对话框栈”实际不是模块级**：`openDialogs`、`dialogInstance`、`dialogIdCounter` 都写在 `<script setup>` 里，按实例各持一份。由此导致嵌套对话框的栈顶判断完全失效、多个对话框共用同一个标题 `id`、一次 Escape 关闭整叠对话框、body 滚动锁被内层对话框提前解除。此外 `CreateAccountModal` 的换步 watcher 在关闭对话框时会把焦点拉回正在离场的节点。

本轮已直接修复上述问题，并新增 8 条回归（其中 1 条用于堵住原“嵌套只锁栈顶”测试的假阳性）。

| 项 | 结果 |
| --- | --- |
| 复核出并修复的缺陷 | 7 处（`BaseDialog` 6，`CreateAccountModal` 1） |
| 测试假阳性 | 1 条确认（嵌套栈顶），1 条偏弱（中间控件不拦截） |
| 定向 Vitest | 2 文件 / 16 用例通过（原 8 + 新 8） |
| 全量 Vitest | 229 文件 / 1334 用例通过 |
| `vue-tsc --noEmit` | exit 0，无输出 |
| ESLint（4 个改动文件） | 无输出 |
| 临时 production dist | 构建成功（`<private-tmp>/v06-fe-a11y/dist-review`） |
| Chromium 抽样 | 4 个原矩阵配置全通过（27/27、28/28），另 1 个矩阵外配置有既有溢出 |

## 1. 发现的问题与修复

### F1（高）对话框栈与标题 ID 计数器不是模块级

`frontend/src/components/common/BaseDialog.vue`：`let dialogIdCounter`、`const openDialogs`、`const dialogInstance` 位于 `<script setup>` 顶层。Vue 的 `<script setup>` 整体编译进 `setup()`，顶层变量**每个实例一份**，因此：

- 每个实例的 `openDialogs` 只含自己，`openDialogs[last] !== dialogInstance` 永远为假，所有对话框的 Tab / Escape 监听都会执行；
- 每个实例的计数器都从 0 开始，所有对话框的标题 `id` 都是 `modal-title-1`，`aria-labelledby` 指向重复 id。

修复：新增普通 `<script lang="ts">` 块承载模块级状态（`nextDialogTitleId()`、`openDialogStack`、`bodyScrollLockCount`），`<script setup>` 只保留每实例状态。

### F2（高）一次 Escape 关闭整叠对话框

`handleEscape` 只判断 `props.show`，不判断栈顶。修复后与 Tab 一致：仅栈顶实例 `emit('close')`。

### F3（中）body 滚动锁不是引用计数

任一对话框关闭或卸载都会直接 `classList.remove('modal-open')`，关闭内层对话框会解除外层的滚动锁。修复：模块级计数 + 每实例 `scrollLocked` 标志，最后一个关闭才解锁；卸载时按标志释放，避免重复减计数。

### F4（中）关闭时对已移除的触发元素调用 `focus()`

原逻辑只检查 `typeof focus === 'function'`，对脱离文档的节点调用 `focus()` 不会报错但焦点会落到 `body`。修复：增加 `isConnected` 判断；同时只有关闭时仍处于栈顶的实例才恢复焦点，避免关闭下层对话框时抢走上层焦点。

### F5（中）`CreateAccountModal` 关闭时把焦点拉回离场节点

`watch(step)` 对 `step === 1` 用 `document.querySelector('[data-tour="account-form-name"]')` 取元素。关闭对话框时 `resetForm()` 把 `step` 归 1，此刻内容仍在离场过渡里，watcher 会把焦点聚焦到即将被移除的输入框；且全局 `document` 查询可能命中对话框之外的同名元素。

修复：watcher 首行 `if (!props.show) return`；账户名输入框改为模板 `ref="nameInputRef"`，不再全局查询。

### F6（低）首焦点选择器与 `tabbableIn` 不一致

打开时的首焦点使用 `'button, [href], input, select, textarea, [tabindex]...'`，会选中 `type="hidden"` 的 input，且不做可见性过滤。修复：统一用 `tabbableIn(root)[0]`。

### F7（低）`tabbableIn` 的可见性/顺序不完整

原实现只看元素自身的 `display/visibility`：

- 祖先 `display:none`（`v-show` 包裹的整块）不会被排除，因为 `display` 不继承；
- 整组未选中的 radio 被无条件排除，导致该组无法通过 Tab 到达（浏览器原生会停在第一个 radio）；
- 正 `tabindex` 未参与排序，首尾回绕与真实 Tab 序不一致。

修复：沿祖先链检查 `display/visibility`；仅当同名 radio 组存在选中项时才排除未选中项；正 `tabindex` 按数值升序排在 0/缺省之前；补充 `:disabled` 判断（覆盖 `fieldset[disabled]` 后代）。

## 2. 测试审查（假阳性）

原 8 条中有 2 条不够严谨，已修正：

1. `traps only the topmost dialog when dialogs stack`：旧实现下**仍然会通过**。两个实例监听同一个 `document` keydown，外层先执行把焦点抢到外层，内层后执行又把焦点拉回内层，最终断言 `inner.contains(activeElement)` 成立——测试通过，但“只锁栈顶”并未发生。新增 `does not move focus through the covered dialog when dialogs stack`，对外层关闭键挂 `focus` 监听并断言未被调用，可真正捕获该缺陷。
2. `lets Tab move normally between controls inside the dialog`：原来从首焦点直接按 Tab，没有真正落在“中间控件”。已改为先聚焦中间按钮 `A` 再断言 `defaultPrevented === false`。

新增回归（8 条，均先在旧实现上确认失败）：

- `gives each dialog instance a unique title id`（F1）
- `does not move focus through the covered dialog when dialogs stack`（F1）
- `closes only the topmost dialog on Escape`（F2）
- `keeps body scroll locked until the last dialog closes`（F3）
- `does not focus the trigger again when it was removed while the dialog was open`（F4）
- `skips controls hidden by an ancestor`（F7）
- `follows positive tabindex order for the first stop`（F7）
- `does not focus the dialog while it is closing`（F5，`CreateAccountModal.stepFocus.spec.ts`）

旧实现上的失败原文（节选）：

```
× gives each dialog instance a unique title id
  → expected 'modal-title-1' not to be 'modal-title-1'
× does not move focus through the covered dialog when dialogs stack
  → expected "spy" to not be called at all, but actually been called 1 times
× closes only the topmost dialog on Escape
  → expected [ [] ] to be undefined
× keeps body scroll locked until the last dialog closes
  → expected false to be true
× does not focus the trigger again when it was removed ...
  → expected "focus" to not be called at all, but actually been called 1 times
× skips controls hidden by an ancestor
  → expected 'ghost' to be 'real'
× follows positive tabindex order for the first stop
  → expected '' to be 'early'
× CreateAccountModal ... does not focus the dialog while it is closing
```

## 3. 验证证据（全部禁网执行）

定向：

```
sandbox-exec ... npx vitest run \
  src/components/common/__tests__/BaseDialog.focusTrap.spec.ts \
  src/components/account/__tests__/CreateAccountModal.stepFocus.spec.ts
# Test Files 2 passed (2) / Tests 16 passed (16)
```

全量：

```
sandbox-exec ... npx vitest run
# Test Files 229 passed (229) / Tests 1334 passed (1334)
# 上一轮为 1326；本轮 +8，正好是新增回归，无既有用例改变行为
```

类型与 lint：

```
sandbox-exec ... npx vue-tsc --noEmit      # exit 0，无输出
sandbox-exec ... npx eslint <4 个改动文件>  # 无输出
```

临时 production 构建（未写入 `backend/**`）：

```
sandbox-exec ... npx vite build --outDir <private-tmp>/v06-fe-a11y/dist-review --emptyOutDir
# ✓ built in 26.01s
```

## 4. Chromium 抽样复跑

驱动与上一轮相同：`<private-tmp>/v06-fe-a11y/drive-a11y.mjs`，chromium-headless-shell 1248 经 `chromium-deny-net` 在 OS 层禁网，页面资源由 CDP `Fetch` 从磁盘直出，`/api/*` 为本地 fixture。抽样全部对**本轮新构建** `dist-review` 执行；旧 artifacts 已备份到 `artifacts-before-review/`。

| 配置 | 结果 | 覆盖维度 |
| --- | --- | --- |
| `zh-dark-390x844-z100` | ok=true，27/27 | 中文、暗色、390px、键盘 |
| `en-light-1280x900-z200` | ok=true，28/28 | 英文、亮色、200%、键盘 |
| `en-dark-1280x900-z100` | ok=true，27/27 | 英文、暗色、桌面、键盘 |
| `en-light-1280x900-z100` | ok=true，27/27 | 英文、亮色、桌面、键盘 |

结果 JSON 中关键键盘断言：`escapes=0`、`stuck=0`、`invisible=0`、`stops=30 distinct=4`、Escape 后焦点回到触发按钮（`closed=true` 且 `focus.insideDialog=false`）。与 `V06_FRONTEND_ACCESSIBILITY_REPORT.md` 的结论一致。

矩阵外观察（不计入报告结论）：`zh-light-390x844-z200` 为 25/28，三条失败均为 `scrollW=215 / clientW=195` 的横向溢出。该配置**不在原报告矩阵内**（原 200% 只跑 1280×900），且对上一轮旧 dist 复跑得到**完全相同**的数值，属于既有布局行为，与本次焦点修复无关。

## 5. Manifest 归类状态与精确路径

`V06_STAGING_MANIFEST.tsv` 目前（mtime 2026-11-28 17:39，复核期间未变化）已归类本轮四个前端文件：

- `include  tracked-modified      frontend/src/components/common/BaseDialog.vue`
- `include  tracked-modified      frontend/src/components/account/CreateAccountModal.vue`
- `include  untracked-frontend-spec frontend/src/components/common/__tests__/BaseDialog.focusTrap.spec.ts`
- `include  untracked-frontend-spec frontend/src/components/account/__tests__/CreateAccountModal.stepFocus.spec.ts`

**未归类**（需最终整合时补入）：

- `V06_FRONTEND_ACCESSIBILITY_REPORT.md`（根部报告，当前 manifest 无对应条目）
- `V06_FRONTEND_FIX_REVIEW.md`（本文件）

按任务要求未抢写 manifest（可能存在扫描工具 worker 正在维护）。建议最终整合时追加两条 `include`，class 可沿用根部报告的既有约定（参考 `AUDIT_V06_T16_QUOTA_REGISTRATION.md` 使用 `root-audit-draft`，或新增 `root-report`）。

本轮四个前端文件的精确路径：

```
frontend/src/components/common/BaseDialog.vue
frontend/src/components/account/CreateAccountModal.vue
frontend/src/components/common/__tests__/BaseDialog.focusTrap.spec.ts
frontend/src/components/account/__tests__/CreateAccountModal.stepFocus.spec.ts
```

## 6. 对上一轮报告的更正

1. 报告第 5 节称“打开时压入**模块级**栈 `openDialogs`”。当时的声明在 `<script setup>` 内，实际是实例级；本轮已真正移到模块级。
2. 报告第 7 节“新增断言 8 条（2 个新 spec）”。本轮补充回归后为 16 条（2 个 spec），全量由 1326 增至 1334。
3. 其余结论（328 条浏览器断言、0 控制台错误、0 焦点逃逸、typecheck 通过）复核成立，未发现夸大。

## 7. 不能本地验证的边界

与上一轮相同，且本轮未改变：

1. 仅 Chromium；Firefox / WebKit 未安装且禁止联网安装，未覆盖。
2. 无读屏软件，live region 仅验证 DOM 契约。
3. 无真实 OAuth / SSO 交换，仅覆盖面板与输入框渲染。
4. 390px 为视口模拟，非真机；软键盘、触控未覆盖。
5. 200% 为 CDP 设备度量模拟。
6. 仍未加 `inert` / 背景 `aria-hidden`，屏幕阅读器虚拟光标仍可浏览背景 DOM。
7. 未对全部 67 个 `BaseDialog` 消费方逐一做浏览器回归；本次通过单元测试与 4 个抽样配置覆盖共享实现。
8. `zh-light-390x844-z200` 的横向溢出为既有问题，未修复（超出本轮焦点修复范围，且低于 WCAG 1.4.10 的 320 CSS px 参考宽度）。
