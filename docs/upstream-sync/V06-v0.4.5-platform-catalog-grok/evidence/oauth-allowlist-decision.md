# 技术决策记录：secret-scan 对 3 处 Google OAuth 内置 client_secret 的精确 allowlist

状态：**工程判断记录（非批准文书）**。本记录不声称用户、负责人或任何审批人已批准该放行。
它只说明放行的技术依据、验证结果、残余风险与回滚条件，供发布负责人在签核时引用。

## 1. 背景

`make secret-scan`（`python3 tools/secret_scan.py --mode worktree`）是发布门禁之一，按 fail-closed 设计：
规则命中且不在 allowlist 时退出非零，清单未分类时退出 2。

OAuth（`google_oauth_client_secret` 规则，`GOCSPX-` 前缀）在以下 3 处命中：

| 仓库相对路径 | 行 | 值的 SHA-256（前 16 位） | 来源 |
| --- | --- | --- | --- |
| `backend/internal/pkg/antigravity/oauth.go` | 73 | `1d2f041093fd95aa` | 上游 `6648e6506` 引入的 Antigravity 内置 OAuth 客户端默认值 |
| `backend/internal/pkg/antigravity/oauth_test.go` | 690 | `1d2f041093fd95aa` | 断言上述默认值的测试，与上一行同一值 |
| `backend/internal/pkg/geminicli/constants.go` | 42 | `6a5f78b8b99dd402` | 上游 `eea949853` 引入的 Gemini CLI 内置 OAuth 客户端值；代码注释标注为公开客户端凭据；`0fe09f1d4` 有意恢复 |

三处在基线 `146e08aa8` 已存在，**不是 V06 新增**。完整明文与哈希见 `tools/secret_scan.py` 的
`ALLOWED_FINDINGS`，本记录不复述明文。

## 2. 值的性质：为什么是“上游官方客户端兼容路径”

- 这两组值不是本项目的服务端密钥，而是 Google 官方客户端（Antigravity、Gemini CLI）**公开安装型
  客户端**（public installed-app client）的内置凭据——这类客户端按 OAuth 规范无法保管 secret，
  其值随官方二进制分发，属于“公开但被扫描规则命中的已知值”。
- 它们出现在本仓库的唯一原因是：兼容上述官方客户端的登录/换 token 流程
  （`getClientSecret()` → `client_secret` 参数），删除默认值会直接破坏官方客户端登录兼容。
- 因此处置目标是“精确放行已知公开值 + 可覆盖”，而不是“删除或混淆”。

## 3. 运行时覆盖

两组值均可由环境变量覆盖，无需改代码即可换用自有客户端：

| 内置默认 | 覆盖变量 |
| --- | --- |
| Antigravity（`backend/internal/pkg/antigravity/oauth.go`） | `ANTIGRAVITY_OAUTH_CLIENT_SECRET` |
| Gemini CLI（`backend/internal/pkg/geminicli/constants.go`） | `GEMINI_CLI_OAUTH_CLIENT_SECRET` |

（变量名定义在对应包内；`getClientSecret()` 优先取环境变量，为空时回落内置默认值。）

## 4. 放行机制：仅 path + rule + SHA-256

`AllowedFinding` 为三元组 `(path, rule, sha256)`，匹配条件是三者**同时**相等：

- 路径必须是**仓库相对 POSIX 路径的精确字符串**，不支持通配、目录或前缀；
- 规则名必须匹配（`google_oauth_client_secret`），不按规则整体或类别放行；
- 命中子串的 SHA-256 必须逐字节一致——同一路径里出现**任何其他** `GOCSPX-` 值仍会失败。

命中值在仓库内只以摘要保存；allowlist 不引入新的明文。新增放行必须同时改代码与测试，无法通过改配置绕过。

## 5. 验证结果（离线）

| 门禁 | 命令 | 结果 |
| --- | --- | --- |
| 扫描器自测（47 项） | `python3 tools/test_secret_scan.py`（`make secret-scan-test`） | 47 项通过；含“同路径不同值必须失败”“路径相似不匹配”“无明文入库”等负向用例 |
| manifest 校验自测（9 项） | `python3 tools/test_verify_staging_manifest.py` | 9 项通过 |
| 扫描器本体 | `make secret-scan` | 退出 0；对当前清单输出 `Secret scan OK` |

测试合计 **47 + 9**。扫描器自测覆盖了 allowlist 的精确性边界，是本节结论的可执行依据。

## 6. 独立复核结论

本次归档复核独立于 allowlist 的实现者，只读代码与测试，结论如下：

- 放行粒度确为 path + rule + SHA-256，无通配路径、无按规则放行；`is_allowed_finding()` 先算命中值摘要
  再三方比对，不存在“同规则其他值顺带放行”的路径。
- 三处命中均位于 `backend/internal/pkg/{antigravity,geminicli}` 的官方客户端兼容代码，未出现在
  handler/service/repository 等业务路径；未见新增的 `GOCSPX-` 明文。
- 47 + 9 项自测覆盖了精确放行的正向与负向行为，可复跑。
- 残余不确定性：是否“应当”保留内置默认值属于产品/安全取舍，超出代码事实，本记录不作判断。

## 7. 残余风险

- 公开客户端凭据被第三方滥用时，Google 侧通常按客户端限流而非按项目计费；若上游客户端被撤销或轮换，
  默认值将失效，需同步更新代码。
- allowlist 机制本身依赖 `tools/secret_scan.py` 不被绕过；发布流程已用 `make secret-scan` 作为门禁，
  但若有人以 `--mode tracked` 或手工跳过运行，保护失效（属流程风险，非机制缺陷）。
- 本记录**不构成**对放行的批准；在负责人确认前，发布门禁不得声明 secret-scan 已“获批准通过”。

## 8. 回滚条件与回滚步骤

触发回滚（改为不放行）的任一条件：

1. 负责人或安全评审要求改为纯环境变量注入；
2. 上游客户端被撤销/轮换，内置默认值失效；
3. 未来新增任何第 4 处 `GOCSPX-` 命中（说明放行面扩大）。

回滚步骤（需要代码改动，超出本次归档范围）：

1. 从 `ALLOWED_FINDINGS` 删除对应条目，并同步删除 `tools/test_secret_scan.py` 中依赖它的用例；
2. 若改为环境变量注入，删除 `oauth.go` / `constants.go` 的内置默认值，缺变量时返回明确错误，
   而不是回落空串；
3. 复跑 `python3 tools/test_secret_scan.py`、`make secret-scan`、`make verify-staging-manifest`；
4. 在 [release-preflight-and-rollback.md](../release-preflight-and-rollback.md) 更新 secret-scan 一节。

## 9. 引用

- 实现：`tools/secret_scan.py`（`RULES`、`ALLOWED_FINDINGS`、`is_allowed_finding`）
- 测试：`tools/test_secret_scan.py`、`tools/test_verify_staging_manifest.py`
- 兼容代码：`backend/internal/pkg/antigravity/oauth.go`、`backend/internal/pkg/geminicli/constants.go`
- 门禁记录：[release-preflight-and-rollback.md](../release-preflight-and-rollback.md) 第 1 节
