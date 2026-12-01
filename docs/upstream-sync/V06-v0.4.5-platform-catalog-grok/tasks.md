# V06（v0.4.5）平台清单和 Grok 整体换成上游实现 任务卡

> 当前执行范围为 60 张卡，保留原编号。依赖列只列仍在范围内的任务卡；已存在的代码前置不回退。范围调整及原始证据见[移除记录](scope-removals-2026-12-01.md)。

## 依赖总表
| 任务 | 标题 | 关联需求 | 类型 | 依赖 | 工作量 |
|---|---|---|---|---|---|
| V06-T01 | 后端平台清单 domain/platforms.go | V06-R01 | 后端 | 无 | M |
| V06-T03 | 应用层平台校验 + 迁移 260 | V06-R02 | 后端/迁移 | T01 | M |
| V06-T04 | 前端平台清单 | V06-R03 | 前端 | T01 | M |
| V06-T05 | Grok 替换前置：共享依赖与调度阈值子集 | V06-R04 | 后端 | T01 | M |
| V06-T07 | 替换 Grok repository，删除本地 CAS 文件 | V06-R04, V06-R06 | 后端 | T05 | M |
| V06-T08 | 替换 Grok 账号、OAuth、配额与调度 service | V06-R04, V06-R06 | 后端 | T07 | L（拆两天内两批） |
| V06-T09 | 替换 Grok 网关与 Responses 兼容 | V06-R04 | 后端 | T08 | L |
| V06-T10 | 替换 Grok 媒体并合并视频归属落库 | V06-R04, V06-R05 | 后端 | T09 | M |
| V06-T11 | 视频按模型族定价 + 迁移 261、264 | V06-R08 | 后端/迁移 | T10 | M |
| V06-T12 | x_search 分组计价 + 迁移 262、263 | V06-R07 | 后端/迁移 | T09 | M |
| V06-T13 | 跨客户端映射开关 + 迁移 265 | V06-R09 | 后端/迁移 | T05 | S |
| V06-T14 | Grok 模型目录诊断 | V06-R10 | 后端 | T07, T08 | M |
| V06-T15 | Grok 前端替换（账号表单、分组定价、设置页、诊断面板） | V06-R04, R07–R10 | 前端 | T04, T11–T14 | L |
| V06-T18 | 图片/视频文件选择与导入交互 | V06-R11 | 前端/i18n | T04、T15 | M |
| V06-T22 | Grok 用量完整性与 Responses 工具/compact 协议 | V06-R15 | 后端 | T09 | L |
| V06-T23 | Trae/视觉/Messages/WS 与加密 reasoning 恢复 | V06-R15 | 后端 | T22 | L |
| V06-T24 | Free client-tool cache 策略矩阵与缓存身份 | V06-R16 | 后端/前端 | T09、T15 | L |
| V06-T25 | 媒体安全代理、请求归一与端到端时长 | V06-R17 | 后端 | T10 | L |
| V06-T26 | 使用密钥客户端样例与 ccswitch 导入 | V06-R18 | 前端/i18n | T04 | M |
| V06-T27 | Grok 最终模型/价卡/用量/错误/传输语义 | V06-R19 | 后端 | T09、T11 | L |
| V06-T28 | 目录同步、诊断前端时序与映射编辑器 | V06-R10、V06-R20 | 后端/前端/i18n | T14、T15 | L |
| V06-T30 | CN 探测 URL 安全与 native Anthropic 间隔超时 | V06-R21 | 后端 | T01 | M |
| V06-T31 | 代理质检目标列布局保护 | V06-R22 | 前端 | T08 | S |
| V06-T32 | Grok 配额剩余容量与 GroupBadge 分支 | V06-R23 | 前端/测试 | T04、T08、T15 | S |
| V06-T34 | 初始混合提交的图表/分页/用量提示/pending OAuth 回归 | V06-R24 | 后端/前端/测试 | T03、T15 | S |
| V06-T35 | Antigravity 显式 Sonnet 4.5 与兼容别名契约 | V06-R59 | Antigravity | V05-T18 | S |
| V06-T36 | 通用 API Key Messages→Chat-only 回退及最终错误/流式契约 | V06-R60 | OpenAI/apicompat/Ops | V05-T10、V05-T25、V05-T34、V05-T35 | M |
| V06-T37 | Responses/SSE 单扫描、完整边界与 malformed 终态 | V06-R25、V06-R26、V06-R27、V06-R28、V06-R29、V06-R30、V06-R31、V06-R32 | OpenAI/性能 | V05-T09、V05-T33；V04 WS/failover | L |
| V06-T38 | 输出 token 下限与严格 automation/delegation bootstrap | V06-R33、V06-R34 | OpenAI | V05-T38 | M |
| V06-T39 | client tool output、参数 JSON 与精确重复去重 | V06-R35、V06-R36 | OpenAI/apicompat | V05-T07、V05-T08；V04-T68 对应 WS 重放 | M |
| V06-T40 | x_search/file 媒体、OAuth input 与通用错误 envelope | V06-R37、V06-R38 | OpenAI/apicompat | V05-T10、V05-T33 | L |
| V06-T41 | 粘连 JSON、失败瘦身与模型感知 Codex metadata | V06-R39、V06-R40 | OpenAI | V05-T09、V05-T35 | M |
| V06-T42 | Responses probe、严格 stream 与 SSE→JSON | V06-R41、V06-R42 | OpenAI | V05-T06、V05-T35 | L |
| V06-T43 | 版本化端点与 API Key Messages web_search emulation | V06-R43、V06-R44 | OpenAI/前端 | V05-T12、V05-T36 | M |
| V06-T44 | 显式消息类型、文本恢复、DeepSeek 图片与文本账本 | V06-R45、V06-R46 | OpenAI/apicompat | V05-T10、V05-T11 | M |
| V06-T45 | raw input 单重建、standalone delegation 与 Chat fallback tools | V06-R47、V06-R48 | OpenAI/性能 | V06-T38、V06-T39 | M |
| V06-T46 | previous_response 精确错误与 WS 历史/tools 继承 | V06-R49、V06-R50 | OpenAI/WS | V06-T39、V06-T45；V04-T68 | L |
| V06-T47 | 非流式意外 SSE 分类与 Lite 数值保真 | V06-R51、V06-R52 | OpenAI | V05-T06、V06-T42 | M |
| V06-T48 | response.failed 语义状态透传与外来模型连字符边界 | V06-R53、V06-R54 | OpenAI/Ops | V05-T35、V06-T47 | M |
| V06-T49 | Messages count_tokens→Responses input_tokens 桥 | V06-R55 | OpenAI/Claude | V05-T14、V06-T48；V04-T57 对应轻选号 | M |
| V06-T50 | Responses raw patch、映射后图片 gate 与数值保真 | V06-R56 | OpenAI/性能 | V06-T45、V06-T46 | L |
| V06-T51 | b2b2adcf8 的源版协议、owner 与有界缓存子行为 | V06-R57 | OpenAI/安全 | V06-T46、V06-T48、V06-T50；V04-T55、V04-T56 | L |
| V06-T52 | cf3577a3c 的源版工具/schema/输入/usage 子行为 | V06-R58 | OpenAI/WS | V06-T51；V04-T55 | L |
| V06-T53 | OAuth Responses legacy beta 精确剥离与其他 beta 保留 | V06-R61 | OpenAI | V05-T35 | S |
| V06-T54 | GPT 数字代际 reasoning 识别与采样字段边界 | V06-R62 | apicompat | V05-T11 | S |
| V06-T55 | Chat 桥 agent_message 正文与多轮顺序保留 | V06-R63 | apicompat | V05-T10 | S |
| V06-T56 | allowed_tools 选择限制与 reserved alias 引用保留 | V06-R64 | OpenAI | V06-T52 | S |
| V06-T57 | automatic passthrough 保留 reasoning effort none | V06-R65 | OpenAI | V06-T40 | S |
| V06-T58 | Haiku 5.5 精确采样校验与本地冲突清理边界 | V06-R66 | Claude/apicompat | V05-T11、V05-T14 | M |
| V06-T59 | Antigravity 透传上游响应头与请求 ID 回归 | V06-R67 | Antigravity/计费 | V03-T17 | S |
| V06-T60 | Gemini 原生目录、流块与 Vertex SA 生命周期 | V06-R68 | Gemini | V05-T17 | M |
| V06-T61 | Antigravity 路由、OAuth 与项目/凭据生命周期 | V06-R69 | Antigravity | V05-T19 | M |
| V06-T62 | Antigravity OpenAI compat 与 Gemini 推理/内置工具 | V06-R70 | Antigravity/apicompat | T61 | L |
| V06-T63 | Bedrock Claude Code body/header 一致性 | V06-R71 | Claude/Bedrock | V05-T13 | M |
| V06-T64 | Responses 输入回退、工具媒体与 reasoning 回传 | V06-R72 | OpenAI/apicompat | V05-T03、V05-T10 | M |
| V06-T65 | Anthropic 兼容流 usage、异常收尾与心跳 | V06-R73 | Claude/OpenAI | V05-T23、V05-T25 | L |
| V06-T66 | Messages 失败、端点归一、非 JSON failover 与 WS 边界 | V06-R74 | OpenAI/Claude | T65；V04 故障切换 | M |
| V06-T67 | 公开模型别名、可见目录与读取上限 | V06-R75 | OpenAI/模型目录 | V05-T16、V05-T17 | M |
| V06-T68 | 请求/错误体、协议过滤与推理强度边界 | V06-R76 | Claude/OpenAI/资源 | V05-T26、T64 | L |
| V06-T69 | 请求对象图、重试快照与幂等 UTF-8 | V06-R77 | Claude/性能 | T68；V01 请求体预算 | M |

> 2026-11-16 并入：本批 24 张协议兼容卡原为 V05 第二批（V05-T39–T62，含 T55/T56），曾迁至 V13，现按决定落到 V06，编号 V06-T35–T58；需求 V06-R25–R66、用例 V06-AC101–AC142。卡内的 V05-Txx/V04-Txx 引用为跨版本依赖，保持不变。

### 迁移说明
- 2026-11-16 并入：V05-T28–T38 现编号 V06-T59–T69，需求 V05-R26–R36 现编号 V06-R67–R77；实现提交已在 `feat/v0.4.5-platform-catalog-grok`（155a2f513 及之后），不是计划卡。
- 本批验收对应关系：V05-AC37→V06-AC143、AC38→AC144、AC39→AC145、AC40→AC146、AC41→AC147、AC42→AC148、AC43→AC149、AC44→AC150、AC45→AC151、AC46→AC152、AC47→AC153。逐条映射如下：

| V05 任务 / 需求 / 验收 | V06 任务 / 需求 / 验收 |
|---|---|
| T28 / R26 / AC37 | T59 / R67 / AC143 |
| T29 / R27 / AC38 | T60 / R68 / AC144 |
| T30 / R28 / AC39 | T61 / R69 / AC145 |
| T31 / R29 / AC40 | T62 / R70 / AC146 |
| T32 / R30 / AC41 | T63 / R71 / AC147 |
| T33 / R31 / AC42 | T64 / R72 / AC148 |
| T34 / R32 / AC43 | T65 / R73 / AC149 |
| T35 / R33 / AC44 | T66 / R74 / AC150 |
| T36 / R34 / AC45 | T67 / R75 / AC151 |
| T37 / R35 / AC46 | T68 / R76 / AC152 |
| T38 / R36 / AC47 | T69 / R77 / AC153 |

T08、T09、T22–T25、T27–T28、T62、T65、T68 工作量为 L，每张卡内部按「先编译通过、再补测试」分两天做；超过两天就按 3.4 节及新增设计的文件分组再拆。

## V06-T22 Grok 用量完整性与 Responses 工具/compact 协议
- 关联需求：V06-R15
- 类型：后端
- 依赖：V06-T09
- 工作量：L
- 上游参考：5c52fa93d、8ea68bd68、ba92d7042、f8445a241、9ede0f716、2ae61f3da、ad87ddee1、c8deeb0b0、f4820c00d、fd872550d、de6ef7134、787f875dd、ed4207a16、6a61b2dac、7840eb1c4
- 改动文件：usage_integrity、openai_gateway_grok*/raw Chat/Responses handling、responses_client_tools/tool_search_discoveries、openai_ws_http_bridge。
- 实施步骤：先实现 Grok/compatible detail-only 不可提交与 502；再实现 client tools/discovery/namespace round-trip、compact 与单次恢复、schema/null/metadata/orphan 控件清洗；最后实现 WS 首轮真实终态提交和图片模型错误路由。
- 完成条件：通过 V06-AC45、AC46、AC47、AC48、AC95。
- 风险与注意：V05 通用协议和本地计费证据不能整文件覆盖；重试/恢复不得把内容先写客户端。

## V06-T23 Trae/视觉/Messages/WS 与加密 reasoning 恢复
- 关联需求：V06-R15
- 类型：后端
- 依赖：V06-T22
- 工作量：L
- 上游参考：3dcf412b6、752b2eaa9、026d2a808、ef88cf3f8、e14fb2b6f、d5bc576b4、986310d0b、eb7933af4
- 改动文件：openai_gateway_grok_chat_bridge/cache、openai_gateway_messages、apicompat Anthropic converters、openai_gateway_grok。
- 实施步骤：实现 Trae 字段/工具严格桥接与 raw 回退，Lite tools cache identity；实现 Chat 视觉 part 桥接、Anthropic thinking 签名往返及 retry/failover 清理；窄 400 同号单次恢复；Messages 集中错误路径。
- 完成条件：通过 V06-AC49、AC50、AC51、AC95。
- 风险与注意：`986310d0b` 仅等价 lint，必须保留其承载的视觉桥测试；签名和加密 item 不得跨账号回放。

## V06-T24 Free client-tool cache 策略矩阵与缓存身份
- 关联需求：V06-R16
- 类型：后端 / 前端
- 依赖：V06-T09、V06-T15
- 工作量：L
- 上游参考：5af38ccf4、29e39b96e、f041b5cf0、026d2a808、c8ff47887、08ea29428、eea02c38f、9d79b4272、88cb79d8b、038b25c0b
- 改动文件：openai_gateway_grok_cache/grok/messages、openai_ws_http_bridge；EditAccountModal cache extra 与中英文。
- 实施步骤：统一 Responses/Chat/Messages/WS 工具 route；实现 Free 默认、账号/请求覆盖、probed Free/paid 优先级、畸形 fail-closed、严格 Desktop 指纹；前端 true/false/缺省与 extra merge；按六级 cache seed 排序并覆盖 recap/title；最终 Responses egress 删除 input additional_tools 载体且保留顶层 tools。
- 完成条件：通过 V06-AC52、AC53、AC54。
- 风险与注意：早期 opt-in 不是最终默认值；不得把付费/API-key/未知账号隐式迁移到新 route。

## V06-T25 媒体安全代理、请求归一与端到端时长
- 关联需求：V06-R17
- 类型：后端
- 依赖：V06-T10
- 工作量：L
- 上游参考：95d27f2dc、48fad2643、f2e7a5570、3edcbfd12、335edde9c、456c61937、85b65284e、e85348be8
- 改动文件：service/handler grok_media、grok_media_image_geometry；保留 usage_log_repo 的表权威 binding。
- 实施步骤：实现 status→签名源校验→无凭据抓取或同 ID 认证 relay，禁 redirect、Range/416；status URL 同源相对改写；媒体模型映射顺序和四种图片字段/multipart 归一；pending CreatedAt 与首次 done E2E duration；媒体最终移除 Grok HTTP profile，429 request scoped。
- 完成条件：通过 V06-AC55、AC56、AC57、AC58、AC95，并通过 AC16–AC18。
- 风险与注意：签名 URL 不附账号秘密；异任务/跨用户/API-key/group 仍 404；不能靠 forwarded host 生成外发 URL。

## V06-T26 使用密钥客户端样例与 ccswitch 导入
- 关联需求：V06-R18
- 类型：前端 / i18n
- 依赖：V06-T04
- 工作量：M
- 上游参考：b717ed9d0、f3bac4619、b7112d596、a3a1575e9、038b25c0b、ad18ee7c4
- 改动文件：UseKeyModal/spec、ccswitchImport/spec、dashboard 中英文。
- 实施步骤：补 Build/Codex/OpenCode 完整可复制配置、auth/session/features/Imagine/env/model/output limit；Grok 默认 CLI tab、macOS/Windows 路径、Responses/search、OpenCode 四模型与中英文提示；4.5 context=500000；ccswitch 导入 grokbuild、恰一个 /v1、默认 4.5。
- 完成条件：通过 V06-AC59、AC60。
- 风险与注意：凭据只在用户复制时注入，不写死 provider secret；free gate 500000 随既有测试回归。

## V06-T27 Grok 最终模型/价卡/用量/错误/传输语义
- 关联需求：V06-R19
- 类型：后端
- 依赖：V06-T09、V06-T11
- 工作量：L
- 上游参考：892787723、8c4c3c09c、ed4207a16、39485f2e2、0e05c61d3、2e68b10aa、5ade09431、038b25c0b、f187f08ae
- 改动文件：xai models/usage、billing_service、openai_gateway_grok、grok_media_image_geometry、grok_upstream_failure/stream_idle、http_upstream/config。
- 实施步骤：按终点统一 4.6 xhigh、build/4.5 alias、未知文本 4.6/媒体失败关闭、独立价卡与长上下文开关；补 4.3/4.20/Build cache-read 和 Composer→Build fallback；reasoning 正差额；Imagine geometry/null/compaction；政策 403/capacity/idle；Responses 专用 header timeout，媒体例外，Voice 不做；共享 Do/DoWithTLS 的 CLI host 身份和合法版本回退。
- 完成条件：通过 V06-AC61、AC62、AC63、AC64。
- 风险与注意：未知文本最终是 4.6 而非中间提交 4.5；媒体最终不套 5ade09431 的 profile；不得改变本地已发布价格口径。

## V06-T28 目录同步、诊断前端时序与映射编辑器
- 关联需求：V06-R10、V06-R20
- 类型：后端 / 前端 / i18n
- 依赖：V06-T14、V06-T15
- 工作量：L
- 上游参考：ef8275aed、60931bce3、0d374b254、02db748cd、bb11e83c4、21b5b49d0、2db7ce3d2、ae5705da1、32c00d6e7、c68d31237、7f18239be、9534f1c08、00efee430
- 改动文件：upstream_models、grok diagnostics/observed models、account_repo managed extra、gateway models；GrokModelDiagnosticsPanel、EditAccountModal、ModelWhitelistSelector、API/types/locales。
- 实施步骤：OAuth/API Key 同步、可信头与字段解析；受管快照和日志/日期/裸别名/case；xhigh predicate 复用；紧凑 disclosure、own-property 复制、历史文案；账号/version 与独立 generation 防竞态、草稿保留；响应式映射编辑和可访问性。
- 完成条件：通过 V06-AC65、AC66、AC67、AC68、AC69。
- 风险与注意：同步 version 与诊断 generation 不能复用；普通表单不得覆盖受管目录；非 Grok/新建预览不发真实请求。

## V06-T30 CN 探测 URL 安全与 native Anthropic 间隔超时
- 关联需求：V06-R21
- 类型：后端
- 依赖：V06-T01
- 工作量：M
- 上游参考：4b667ccd4（只取 B3/B4）
- 改动文件：新增 `cn_provider_probe_url.go`、`openai_gateway_anthropic_native_pump.go`；改 CN quota/balance service 和 CC/Responses×native Anthropic buffered/streaming 四读循环及测试。
- 实施步骤：quota/balance 在代理解析和出站前过统一 URL policy；四读循环接 interval pump，buffered idle 返回 502，streaming/排水 idle 关 body 并按累计 usage 返回；覆盖 <=0 禁用、正常 EOF、事件边界与连接释放。
- 完成条件：通过 V06-AC71、AC72；平台 CHECK 仍由 T03 删除，不另跑上游 224。
- 风险与注意：不能因移植 B2 又恢复数据库 CHECK；pump.stop 不能替代超时分支 Close body；不得改变已有 streaming usage 语义。

## V06-T31 代理质检目标列布局保护
- 关联需求：V06-R22
- 类型：前端
- 依赖：V06-T08
- 工作量：S
- 上游参考：b8c640d21（只取小布局增量）
- 改动文件：`frontend/src/views/admin/ProxiesView.vue` 及组件测试。
- 实施步骤：目标标签所在单元格增加 `whitespace-nowrap`，保留外层横向滚动；验证长 Grok 标签、窄屏、中英文和明暗色。
- 完成条件：通过 V06-AC73；现有 Grok target、标签映射和 401 判定不回归。
- 风险与注意：不重复移植已有后端质检，不为一个 class 改动扩大代理配置范围。

## V06-T18 图片/视频文件选择与导入交互
- 关联需求：V06-R11
- 类型：前端 / i18n
- 依赖：V06-T04、V06-T15
- 工作量：M
- 上游参考：`bdeb13021`、`12db0f906`
- 改动文件：ImageUpload、ImportDataModal、账号测试弹窗、中英文文件选择文案和 specs。
- 实施步骤：统一选择、取消与重选状态。核对视频模式只提交本地首帧。复验文件校验、桌面和窄屏交互。
- 完成条件：通过 V06-AC31。
- 风险与注意：保留旧 ZDR 输出 URL 的拒绝和文件校验。

## V06-T01 后端平台清单 domain/platforms.go
- 关联需求：V06-R01
- 类型：后端
- 依赖：无
- 工作量：M
- 上游参考：3b89cc08d，`backend/internal/domain/platforms.go`、`domain/platforms_test.go`
- 改动文件：
  - `backend/internal/domain/platforms.go`（新增）：`PlatformSpec` 加 CCAI 字段 `GroupPlatform bool`、`QuotaPlatform bool`；`Gateway` 允许空值表示无聊天网关。登记 10 个平台，seedace（`Gateway: ""`, `GroupPlatform: true`, `QuotaPlatform: true`）、ollama（`Gateway: ""`, `GroupPlatform: false`, `QuotaPlatform: false`）。条目写法见技术方案 3.1。
  - `backend/internal/domain/constants.go`：保留现有 10 个常量，加 `PlatformComposite = "composite"`（只占位，不登记进清单）。
  - `backend/internal/domain/platforms_test.go`（新增）。
- 实施步骤：
  1. 拷上游 platforms.go 的函数（`Platforms`、`LookupPlatform`、`IsConcretePlatform`、`ConcretePlatformIDs`、`PlatformIDsWhere`、`UsesOpenAIGateway`、`IsCNProviderPlatform`），去掉 composite precedence。
  2. 新增 `IsGroupPlatform`（按 `GroupPlatform` 字段）、`QuotaPlatformIDs()`。
  3. 测试：清单和旧的 `AllowedQuotaPlatforms`、group `oneof`、`isOpenAICompatiblePlatform` 三个旧列表逐项相等。
- 完成条件：
  - 通过用例 V06-AC01
  - `go test ./internal/domain/...` 通过
- 风险与注意：seedace 不能标成 OpenAI 网关，否则 `/v1/responses` 会对 seedace 分组放行。

## V06-T03 应用层平台校验 + 迁移 260
- 关联需求：V06-R02
- 类型：后端 / 迁移
- 依赖：V06-T01
- 工作量：M
- 上游参考：eefa7dd9d，`ent/schema/user_platform_quota.go`、`repository/user_platform_quota_repo.go`、`backend/migrations/242_drop_platform_check_constraints.sql`、`repository/platform_list_db_integration_test.go`
- 改动文件：
  - `backend/internal/handler/admin/platform_validation.go`（新增）：注册 `group_platform`、`concrete_platform`、`quota_platform` 三个校验标签。
  - `backend/internal/handler/admin/group_handler.go:89,138`：`oneof=...` 改 `group_platform`。
  - `backend/ent/schema/user_platform_quota.go:40-49`：Validate 改 `domain.IsQuotaPlatform`，跑 `go generate ./ent`。
  - `backend/internal/repository/user_platform_quota_repo.go:69`：`BulkInsertInitial` 等原生 SQL 写入前 `validateQuotaPlatforms`。
  - `backend/migrations/260_drop_platform_check_constraints.sql`（新增）。
- 实施步骤：
  1. 写迁移 260，只删 `user_platform_quotas_platform_check`，注释写明 125/128/169/209 的渠道监控约束保留。
  2. 写迁移测试：跑完后插入 `platform='foo'` 能写库（约束已删），再测 repository 拒绝。
  3. 注册校验标签，替换 `oneof`。
- 完成条件：
  - 通过用例 V06-AC04、V06-AC05、V06-AC06、V06-AC07
- 风险与注意：注册流程 `snapshotPlatformQuotaDefaults` 是 fail-open，校验失败只能 warn，不能让注册报错。

## V06-T04 前端平台清单
- 关联需求：V06-R03
- 类型：前端
- 依赖：V06-T01
- 工作量：M
- 上游参考：94225b5ed（完整额度列表、加载失败与保存保留）、7ffa38a8a（清单派生及历史项排序），`backend/internal/service/platform_catalog.go`、`frontend/src/constants/platformCatalog.builtin.json`、`platformCatalog.ts`、`platforms.ts`
- 改动文件：
  - `backend/internal/service/platform_catalog.go`、`platform_catalog_test.go`（新增，`MultiProtocol` 恒为 nil）。
  - `frontend/src/constants/platformCatalog.builtin.json`、`platformCatalog.ts`、`platforms.ts`（新增）。
  - `frontend/src/types/index.ts`、`utils/platformColors.ts`、`views/admin/GroupsView.vue`、`ChannelsView.vue`、`SettingsView.vue`、`components/admin/group/GroupRPMOverridesModal.vue`、`GroupRateMultipliersModal.vue`、`components/admin/user/UserPlatformQuotaModal.vue`、`components/user/UserPlatformQuotaCell.vue`、`components/admin/account/AccountTableFilters.vue`、`components/admin/ErrorPassthroughRulesModal.vue`。
  - `frontend/src/api/admin/users.ts`、`settings.ts` 和 `components/account/ModelWhitelistSelector.vue`：额度/同步平台派生；`useModelWhitelist` 的 profile 空默认留到 V11。
  - `Makefile`：加生成清单 JSON 的目标。
- 实施步骤：
  1. 后端生成 JSON，`TestFrontendBuiltinPlatformCatalogInSync` 校验一致。
  2. 前端各页平台选项改从清单取，分组页只列 `group_platform=true` 的平台（ollama 消失）；渠道、分组弹窗和复制源名称回退到清单。
  3. 全局/认证来源额度和用户额度/配额单元格按清单派生，保留 0/null 与异步归一化边界；弹窗首次加载和加载失败都生成完整清单行，保存只修改目标窗口且保留其他平台/窗口值；用户配额单元格的未登记历史项排最后；同步按钮按已登记平台显示。
  4. 跑平台清单、设置额度、模型白名单、渠道/分组前端 specs 和 vitest。
- 完成条件：
  - 通过用例 V06-AC08、V06-AC09
- 风险与注意：前端工作区有未提交改动，开发时以合并后的 main 为准。

## V06-T05 Grok 替换前置：共享依赖与调度阈值子集
- 关联需求：V06-R04
- 类型：后端
- 依赖：V06-T01
- 工作量：M
- 上游参考：`backend/internal/service/account_scheduling_threshold_eval.go`、`backend/internal/service/account_scheduling_threshold_reason.go`，`pkg/redissession/store.go`
- 改动文件：
  - `backend/internal/pkg/redissession/`（新增，上游整目录）。
  - `backend/internal/service/account_scheduling_threshold_*.go`：V04 已上线则跳过；未上线则带入最小子集，默认不生效。
  - `backend/internal/service/openai_grok_shared.go`：拆散，函数移到上游对应位置（见技术方案 3.4 的映射）。
- 实施步骤：
  1. 确认 V04 状态。
  2. 拷入 redissession，补 wire。
  3. 拆 `openai_grok_shared.go`，保证不改行为。
- 完成条件：
  - `go build ./...` 通过
  - 通过用例 V06-AC10 的编译部分
- 风险与注意：阈值子集默认关闭，不能改变非 Grok 账号的调度。

## V06-T07 替换 Grok repository，删除本地 CAS 文件
- 关联需求：V06-R04、V06-R06
- 类型：后端
- 依赖：V06-T05
- 工作量：M
- 上游参考：`repository/account_repo.go:1322,1569-1760`，`repository/account_repo_grok_models.go`，`repository/grok_oauth_client.go`，6b2590040、b32b815e4
- 改动文件：
  - `backend/internal/repository/account_repo_grok_oauth.go`：删除，5 个方法合入 `account_repo.go`（按上游写法）。
  - `backend/internal/repository/grok_oauth_client.go`：替换。
  - `backend/internal/repository/account_repo_grok_models.go`：新增。
  - `backend/internal/repository/usage_log_repo.go:1843-1937`：保留不动。
- 实施步骤：
  1. 逐个方法对比 SQL，确认 `credentials = $expected AND proxy_id IS NOT DISTINCT FROM $expected` 和 scheduler_outbox 插入一致。
  2. 实现游标候选页和 `ClearRateLimitIfObserved` 的 limitedAt/resetAt 双条件，0 行不清新代际，成功写 outbox/同步调度。
  3. 删除本地文件，跑 CAS、恢复代际和缓存失效 partial 测试。
- 完成条件：
  - 通过用例 V06-AC13、V06-AC19
- 风险与注意：CCAI 用的是 `syncSchedulerAccountSnapshot`，上游是 `syncSchedulerAccountSnapshotDetached`，要确认 CCAI 有这个函数，没有就一起带入；不能用无条件 clear 覆盖更新后的限流。

## V06-T08 替换 Grok 账号、OAuth、配额与调度 service
- 关联需求：V06-R04、V06-R06
- 类型：后端
- 依赖：V06-T07
- 工作量：L
- 上游参考：`service/grok_oauth_*.go`、`grok_token_*.go`、`grok_quota_*.go`、`grok_credential_failure.go`、`grok_free_quota_gate.go`、`grok_team_rate_limit.go`、`grok_model_quota_block.go`、`grok_spending_reauth.go`、`grok_upstream_failure.go`、`grok_upstream_errors.go`、`grok_upstream_url.go`、`grok_upstream_headers.go`、`account_grok_media_eligibility.go`；`handler/admin/grok_oauth_handler.go`、`grok_import_probe.go`、`grok_media_eligibility_handler.go`，6b2590040、b32b815e4
- 改动文件：
  - 上述文件替换或新增；`service/account_grok.go` 删除，函数并入 `service/account.go`。
  - `backend/internal/server/routes/admin.go`：加 `/accounts/:id/grok-media-eligibility` 和 `/grok/oauth/reconcile`。
  - `token_refresh_service.go`、`config.go`、`deploy/config.example.yaml`：主动刷新六项配置、分页与平台 gate。
- 实施步骤：
  1. 第一天：OAuth、token、配额、凭据失败，编译通过；实现游标刷新、六项默认值/上限、attempt/cycle deadline、QPS/并发/熔断。
  2. 第二天：free 门禁、team 冷却、上游失败、URL/头覆写；实现请求级一次 OAuth 429 follow-up、10/30/60 冷却和 observed-generation 恢复，接 wire。
  3. 实现 dry-run/apply 对账、六分类/两动作/五结果、apply 前 durable reread、CAS 后副作用和 metadata-only DTO。
  4. 实现凭据失败 account/provider/request 分类、15 秒请求预算、CAS/runtime generation、取消歧义确认和固定 503；Ops account_auth 查询/日志/筛选/徽章/详情与中英文同批。
  5. 实现 free gate TTL=0 已知条目不失效、查询失败负缓存和首次 miss fail-open；刷新确定性抖动/预热窗口。
  6. 实现媒体资格三态 GET/PUT、Extra 局部更新、当前判定/原因/强开警告、过期响应隔离和 partialSave 重读；落实未观测/畸形观测 fail-closed、仅完全未观测 OAuth 可探测，以及周度付费用量资格（5199a610af7c）。
  7. 软门禁仅匹配显式 free OAuth，默认 500k/24h/95%；保留 500k/1M/2M 快照识别，调度阈值不采用 billing 7d/30d（72a56f862c3f）。
- 完成条件：
  - 通过用例 V06-AC12、V06-AC13、V06-AC19、V06-AC100、V06-AC75
- 风险与注意：free 门禁缓存未命中时 fail-open（上游 7eb131070），不要改成 fail-close；dry-run 零副作用，陈旧 apply 不得阻断已重新授权账号，缓存失败必须 partial。

## V06-T09 替换 Grok 网关与 Responses 兼容
- 关联需求：V06-R04
- 类型：后端
- 依赖：V06-T08
- 工作量：L
- 上游参考：`service/openai_gateway_grok*.go`（含新增 `_sse_filter`、`_model_input`、`_chat_image_tools`）、`grok_stream_idle.go`、`grok_search_count.go`，45b51a8ac、bdfe215cb、6cacccc76、522f1fb99
- 改动文件：
  - `backend/internal/service/openai_gateway_grok*.go`：替换。
  - `backend/internal/server/routes/gateway.go`：Grok 路由对齐上游，保留 seedace 两条路由（169-191 行）。
  - `backend/internal/repository/http_upstream.go:60-192`：确认 403 回落与上游一致后保留或替换。
- 实施步骤：
  1. 拷文件，修 `OpenAIForwardResult` 新字段（`SearchCount`、`AudioUsage` 先加字段不用）。
  2. 回归 fb62dabc5 的四项行为；实现 event:ping 的有界 16 行/16KiB 候选缓冲、非 ping 重放及 EOF/读错/Close 传播（30967d5d9）。
- 完成条件：
  - 通过用例 V06-AC14、V06-AC15
- 风险与注意：AudioUsage 字段属于 V11 Voice，这里只占位，不接 Voice 路由。

## V06-T10 替换 Grok 媒体并合并视频归属落库
- 关联需求：V06-R04、V06-R05
- 类型：后端
- 依赖：V06-T09
- 工作量：M
- 上游参考：`service/grok_media.go`、`grok_media_image_geometry.go`、`handler/grok_media.go`；本地 fb62dabc5、迁移 171
- 改动文件：
  - `backend/internal/service/grok_media.go`、`handler/grok_media.go`：替换后改写 `BindGrokMediaVideoRequestAccount`（先写表再写缓存，TTL 用上游的 pending billing TTL）和 `ResolveGrokMediaVideoRequestAccount`（缓存未命中查表并回填）。
  - `backend/internal/service/account_usage_service.go:33`：保留 `CreateGrokVideoTaskBinding`、`GetGrokVideoTaskAccountID` 接口。
  - 上游 seedance 原生分支（`IsSeedance`、`SeedanceEndpoint*`）不带入，或保留常量但不注册路由。
- 实施步骤：
  1. 替换文件。
  2. 合并两个函数，保留 `ErrGrokVideoTaskBindingConflict`。
  3. 跑 `repository/grok_video_task_binding_test.go` 和新增的「清空 Redis 后查询」测试。
- 完成条件：
  - 通过用例 V06-AC16、V06-AC17、V06-AC18
- 风险与注意：上游 Redis TTL 比本地长，合并时用两者较大值。

## V06-T11 视频按模型族定价 + 迁移 261、264
- 关联需求：V06-R08
- 类型：后端 / 迁移
- 依赖：V06-T10
- 工作量：M
- 上游参考：eb6c9663e、165b07290、7eb131070，`service/video_billing.go`、`admin_group.go:446,614,946`、上游迁移 217、220
- 改动文件：
  - `backend/ent/schema/group.go`：加 `video_model_prices`。
  - `backend/internal/service/video_billing.go`（新增）、`billing_service.go:1169-1303`。
  - `handler/admin/group_handler.go`、`handler/dto/types.go`、`repository/group_repo.go`、`repository/api_key_repo.go`、`service/api_key_auth_cache.go`、`api_key_auth_cache_impl.go:17`（版本号 13→14）。
  - `backend/migrations/261_group_video_model_prices.sql`、`264_clear_non_grok_video_generation_config.sql`（新增，SQL 见技术方案 3.8）。
- 实施步骤：
  1. 写 261，跑 ent 生成。
  2. 写 264：快照表 `groups_video_price_backup_264`，WHERE 排除 grok、seedace、composite。
  3. 测试：seedace 分组有价格，跑 264 后价格不变，Seedance 创建视频成功。
- 完成条件：
  - 通过用例 V06-AC24、V06-AC25、V06-AC26、V06-AC27
- 风险与注意：不要原样拷上游 220，它没有排除 seedace。

## V06-T12 x_search 分组计价 + 迁移 262、263
- 关联需求：V06-R07
- 类型：后端 / 迁移
- 依赖：V06-T09
- 工作量：M
- 上游参考：79df1647d、7eb131070，`handler/openai_x_search.go`、`handler/gateway_web_search.go`、`service/billing_service.go:2210-2211,2245-2257`、`openai_gateway_usage.go:660-672`、上游迁移 219
- 改动文件：
  - 删除：`handler/x_search.go`、`handler/x_search_test.go`、`service/x_search_billing_service.go`、`service/x_search_price_test.go`、`handler/admin/setting_handler_x_search_test.go`，以及 `setting_service.go:2796-2835`、`setting_handler.go:735-754`、`routes/admin.go:572-573` 的相关代码。
  - `domain_constants.go:141` 的键名保留常量（迁移 263 要读），加注释说明已废弃。
  - 新增上游两个 handler；`openai_gateway_handler.go:426-429,473-494,1203-1224`、`openai_gateway_service.go:6589-6701` 改为按 `SearchCount` 计费。
  - `backend/migrations/262_group_search_price_per_1k.sql`、`263_backfill_group_search_price_from_x_search_setting.sql`。
- 实施步骤：
  1. 写 262、263（SQL 见技术方案 3.7）。263 只写 `platform='grok' AND deleted_at IS NULL AND search_price_per_1k IS NULL` 的分组。
  2. 替换计费路径，测流式不重复计数。
  3. 测试：设置为 0.012 → 分组得 12。
- 完成条件：
  - 通过用例 V06-AC20、V06-AC21、V06-AC22、V06-AC23
- 风险与注意：本地按次价是 decimal(20,10)，分组列是 DECIMAL(20,8)，乘 1000 后不丢精度；超过 8 位小数时 ROUND 并在迁移注释里写明。

## V06-T13 跨客户端映射开关 + 迁移 265
- 关联需求：V06-R09
- 类型：后端 / 迁移
- 依赖：V06-T05
- 工作量：S
- 上游参考：74249b8fe、7eb131070，`service/setting_parse.go:199,824`、`setting_update.go:429`
- 改动文件：
  - `backend/internal/service/domain_constants.go`、`setting_service.go`：加 `grok_default_text_model`、`grok_cross_client_model_map_enabled`。
  - `backend/migrations/265_grok_cross_client_model_map_default_off.sql`：`INSERT ... ON CONFLICT (key) DO NOTHING` 写 false。
- 实施步骤：
  1. 加键和解析（默认值逻辑沿用上游）。
  2. 写 265，保证新装和存量库都关闭。
  3. 在 `pkg/xai/models.go` 和 `service/account.go` 加 runtime mapping generation，纳入账号 mapping cache 有效性；验证默认模型/开关更新对旧账号副本即时生效且显式 mapping 不变（cda6de44da60）。
- 完成条件：
  - 通过用例 V06-AC28、V06-AC29
- 风险与注意：不跑 265 时上游默认会打开。

## V06-T14 Grok 模型目录诊断
- 关联需求：V06-R10
- 类型：后端
- 依赖：V06-T07、V06-T08
- 工作量：M
- 上游参考：d4136cea5、87266a7b1、41a6ff8ac，`service/grok_model_diagnostics.go`、`grok_model_catalog.go`、`grok_model_catalog_store.go`、`grok_observed_models.go`
- 改动文件：
  - 上述 service 文件新增；`handler/admin/account_handler.go`、`handler/dto/types.go`、`service/upstream_models.go`。
- 实施步骤：
  1. 拷文件，接管理端接口。
  2. 跑上游诊断测试和 CAS 快照测试。
- 完成条件：
  - 通过用例 V06-AC30
- 风险与注意：诊断返回不能带出凭据，跑 `account_mapper_redact_test.go`。

## V06-T15 Grok 前端替换
- 关联需求：V06-R04、V06-R07、V06-R08、V06-R09、V06-R10
- 类型：前端
- 依赖：V06-T04、V06-T11、V06-T12、V06-T13、V06-T14
- 工作量：L
- 上游参考：上游 `frontend/src/api/admin/grok.ts`、`composables/useGrokOAuth.ts`、`components/account/Grok*.vue`（新增 `GrokModelDiagnosticsPanel.vue`）、`views/admin/GroupsView.vue`、`SettingsView.vue`
- 改动文件：
  - 上述文件替换；`ReAuthAccountModal` Grok 分支。
  - `GroupsView.vue:795-839,2057-2101`：加模型族视频价、搜索每千次单价。
  - `SettingsView.vue:1483-1486`、`api/admin/settings.ts:1387-1392`：删 x_search 单价，加跨客户端开关。
- 实施步骤：
  1. 第一天：账号相关组件和测试。
  2. 第二天：分组、设置页、诊断面板。
- 完成条件：
  - 通过用例 V06-AC12、V06-AC23、V06-AC27、V06-AC29、V06-AC30 的前端部分
- 风险与注意：保留本地 `grokConfigurationFlow.spec.ts`、`grokAccountLocales.spec.ts`，改成新界面的断言。

## V06-T34 初始混合提交的共享回归
- 关联需求：V06-R24
- 类型：后端 / 前端 / 测试
- 依赖：V06-T03、V06-T15
- 工作量：S
- 上游参考：39be1ec97f。
- 改动文件：共享图表归一与运行时分页设置读取、UsageCell legacy tooltip、PendingOAuth DTO 及对应测试。
- 实施步骤：图表非有限数归零；运行 page-size 优先 localStorage；legacy positive image_count 无 billing_mode 显示图片计费；pending email-verification 对缺失 invitation/adoption 省略字段。
- 完成条件：通过 V06-AC96–AC99。
- 风险与注意：这是混合提交拆分，不重做 Grok 初始替换，不改变既有运行默认或授权语义。

## V06-T32 Grok 配额剩余容量与 GroupBadge 分支
- 关联需求：V06-R23
- 类型：前端 / 测试
- 依赖：V06-T04、V06-T08、V06-T15
- 工作量：S
- 上游参考：cbddb57de、60da9ba17
- 改动文件：`AccountUsageCell.vue`、`UsageProgressBar.vue` 及各自 specs；`GroupBadge.vue` 及对应组件测试。
- 实施步骤：为两条 Grok request/token 配额条启用剩余容量显示，保留现有 remaining/limit 计算；实现剩余模式配色与显示 clamp 且默认已用率模式不回归；补 Grok zinc、Antigravity purple/fuchsia 的 label/subscription/standard badge 分支。
- 完成条件：通过 V06-AC76，验证发布版已有配额计算、图标、套餐快照优先级、Create/ReAuth 本地 zinc 色阶和监控不回归。
- 风险与注意：不要整体套用 60da9ba17 的旧平台色板，也不要因 UI 小交互跳过低剩余量及已用率 >100% 测试。

## V06-T35 Antigravity 显式 Sonnet 4.5 与兼容别名契约
- 关联需求：V06-R59
- 类型：后端 / 测试
- 依赖：V05-T18
- 工作量：S
- 上游参考：71aa6e357448736105f24f4032836bb6e570ed65
- 上游测试：`backend/internal/domain/constants_test.go` 中 canonical 与别名用例；本地需调整断言而不是照搬。
- 改动文件：`backend/internal/domain/constants.go`、`backend/internal/domain/constants_test.go`。
- 实施步骤：固定 canonical `claude-sonnet-4-5` 直通；将本地 `-thinking` 和 `-20250929` 别名分别保持到 4.5 thinking/4.5；补三项显式请求最终模型和限流归属测试。
- 完成条件：通过 V06-AC101；Opus、Haiku 与 Bedrock 映射不变。
- 风险与注意：上游后两项仍迁到 4.6，本地明确选择保留 4.5；不得把用户显式请求静默升级。

## V06-T36 通用 API Key Messages→Chat-only 回退及最终错误/流式契约
- 关联需求：V06-R60
- 类型：后端 / apicompat / Ops / 计费 / 测试
- 依赖：V05-T10、V05-T25、V05-T34、V05-T35
- 工作量：M
- 上游参考：5c0e580fbe7c73da0ac768a64c6108d3b8412dc1、dad92488e57a1d9e1807d50f1b2fe08005a32184
- 上游测试：`openai_gateway_messages_chat_fallback_test.go` 的非流式、流式闭块/工具聚合/length/空流、非 failover 400、读错误、Responses 支持门控；本地补 header/proxy/pool/断开与 usage 回归。
- 改动文件：`openai_gateway_messages.go` 分流及本地 Chat helper、`pkg/apicompat` 复用桥、统一 Anthropic error/Ops 和 ForwardResult。
- 实施步骤：CN 协议优先→API Key ShouldUseResponsesAPI 门控→复用本地转换/模型/代理/header→非流式与流式规范化→共享错误和 typed failover→读错误不 finalize、离线 drain 与单 usage。
- 完成条件：通过 V06-AC102；留在 V05 的第 42、43 号用例（流 usage 契约）、V04 故障续写和 V03 计费全绿。
- 风险与注意：生产只存在 CN 平台专用实现，不可标为已覆盖；非 failover 不走旧 map/api_error 旁路；截断不能补 message_stop；Messages 不调用 Fast policy。

## V06-T37 Responses/SSE 单扫描、完整边界与 malformed 终态
- 关联需求：V06-R25、V06-R26、V06-R27、V06-R28、V06-R29、V06-R30、V06-R31、V06-R32
- 类型：后端 / 性能 / 测试；依赖：V05-T09、V05-T33；V04 WS/failover；工作量：L
- 上游参考：V06-R25–V06-R32 对应审计哈希逐项保留在 PRD；以真实 diff 文件/函数为准，不机械要求上游拆分路径。
- 改动文件：Responses auth error、SSE event parser/pending flush、WS text exits/malformed handler、image intent context 及测试/基准。
- 实施步骤：稳定 insufficient_quota envelope→每事件一次 type→图片完成状态保 result→malformed 输出前后分类→完整边界 flush/drain→图片意图一次计算复用→六字段视图单扫描与旧 Decode 对照。
- 完成条件：通过 V06-AC103、V06-AC104、V06-AC105、V06-AC106、V06-AC107、V06-AC108、V06-AC109、V06-AC110；功能和分配基准都通过。
- 风险与注意：keepalive/flush 不拆半事件、不重复终态，committed 不换号；不能用性能断言代替正确性。

## V06-T38 输出 token 下限与严格 automation/delegation bootstrap
- 关联需求：V06-R33、V06-R34
- 类型：后端 / 配置 / 安全 / 测试；依赖：V05-T38；工作量：M
- 上游参考：2a8cb088af205586b514a27f6a63e9bcf7adb4e6、a67b10f468230c28649154f9240504661ad22073、421a83282a062942eac798c1e937a3ca0daecaec、1be69e56aa6ebe061016f9fa63aaaea5c7eaa9e5
- 改动文件：config/deploy、ParsedRequest/session hash、automation/delegation bootstrap parser 及测试。
- 实施步骤：默认 128/最小 16 和 max_completion 优先→inputRange/InputRaw 与仅无文本 hash fallback→两类严格白名单/envelope/UseNumber 转换。
- 完成条件：通过 V06-AC111、V06-AC112；普通工具输出和非可信 bootstrap 不改变。
- 风险与注意：拒绝歧义/混合上下文和不安全 memory 路径；不因兼容吞掉普通输入。

## V06-T39 client tool output、参数 JSON 与精确重复去重
- 关联需求：V06-R35、V06-R36
- 类型：后端 / 测试；依赖：V05-T07、V05-T08；V04-T68 WS 当前轮重放；工作量：M
- 上游参考：50ba146298538b4b683ef38f88548985d6871f47、25da02dddde6333cab114cc530e9278cfbc6fe95、e2d9ce0cadadb68c35b08ca434258a4d5a9de0c9、fbc9ee626d7298ddc1ba96c95349625f54737543、2b49d662cc5a237997ebe7705b9e966311371458
- 改动文件：Responses client tools、HTTP bridge replay、function arguments/history sanitizer 及测试。
- 实施步骤：严格 output array→不完整上下文才 replay→合法 JSON 和最终 length 行为→历史坏配对隔离→仅精确两遍 object/array 去重。
- 完成条件：通过 V06-AC113、V06-AC114；完整历史不重复累积，合法 `{}` 不被旧 length 规则误杀。
- 风险与注意：不能因容错让非法 arguments  poisoning 历史；重放必须有界。

## V06-T40 x_search/file 媒体、OAuth input 与通用错误 envelope
- 关联需求：V06-R37、V06-R38
- 类型：后端 / apicompat / 测试；依赖：V05-T10、V05-T33；工作量：L
- 上游参考：c4d883b8da728d19ca065db2398e1a27db5f9d5f、4d4a0be1ad2a994bcf8ca175444a9eb2facb28b4、851436c552bdc003d4a1b1affa13b19855494b8d、c044d5c1f1f244548525a9ea825c7e4221453153、536865032c9ca41e3dac6065115aa11448d3b56e
- 改动文件：Chat↔Responses x_search/file 桥、OAuth input/system normalization、passthrough error writer/header filter 及测试。
- 实施步骤：x_search 元数据和独立 sources 隔离→file 字段完整映射→input 三形态与无损 system 提升→通用 JSON/401/403→502/Retry-After。
- 完成条件：通过 V06-AC115、V06-AC116；普通请求无 x_search 提示污染，无敏感 header。
- 风险与注意：空文件跳过；JSON object/mixed media/malformed 不错误提升 system。

## V06-T41 粘连 JSON、失败瘦身与模型感知 Codex metadata
- 关联需求：V06-R39、V06-R40
- 类型：后端 / 测试；依赖：V05-T09、V05-T35；工作量：M
- 上游参考：b286cca0c4adc92de8a2f9958a96f6fbcea18ea3、8a7269f53999bceed3f316bbae5322c25ccea0c1、5e6effd79c74a8422bbf4e6147455cb850ca3e09
- 改动文件：Responses JSON splitter/HTTP+WS、response.failed writer、Codex model instructions/installation metadata 及测试。
- 实施步骤：16 文档/16MiB 严格拆分→输出后失败瘦身→模型顺序选择/空回退和真实 device id 仅缺失注入。
- 完成条件：通过 V06-AC117、V06-AC118；compact 不注入，已有 SSE 子行为不重复实现。
- 风险与注意：模型不存在/普通 JSON 不误拆；专用 prompt 为空不能发出空 instructions。

## V06-T42 Responses probe、严格 stream 与 SSE→JSON
- 关联需求：V06-R41、V06-R42
- 类型：后端 / 测试；依赖：V05-T06、V05-T35；工作量：L
- 上游参考：b88f8e4c04e9a7de74b5b61babd5a5641f54369d、9461196864191a9406bea0ca48fc14ffdc61df97、3571b082fb8e36513835771e5cf4e33c53a115a3、32ea9cfe1f4ccc708a6c369c2a49986500e39d90、4db8402b5081d2f3caa2b870b64aa7c18ff057ed、9b5407449c8d0b8f41abba4756da3bab47a67945
- 改动文件：Responses capability probe/cache、共享 stream parser、API Key/OAuth 非流式 SSE→JSON 与终态测试。
- 实施步骤：probe_ping+required 且 function_call 才支持、模型不存在 unknown→严格 boolean 400→先 JSON usage 后 framing 转换→incomplete/cancelled/canceled 保字段。
- 完成条件：通过 V06-AC119、V06-AC120；无 Content-Type OAuth 和正常 JSON 不错转。
- 风险与注意：2xx 空响应不等于支持；stream 非 boolean 不模糊接受。

## V06-T43 版本化端点与 API Key Messages web_search emulation
- 关联需求：V06-R43、V06-R44
- 类型：后端 / 前端 / i18n / 浏览器 / 测试；依赖：V05-T12、V05-T36；工作量：M
- 上游参考：679c0865a0832a6aac4df88f071c6c87c0dd2790、26e55cf332e73ae25ae0e17f1e0ef90bcbf03e54
- 改动文件：`buildOpenAIEndpointURL`/raw Chat fallback、API Key Messages web_search 转换、EditAccountModal/API 类型/zh/en 及测试。
- 实施步骤：版本化 base 拼接和 unknown 下 404/405 有界回退→后端 emulation 与账号配置→表单/i18n→浏览器保存刷新和实际请求。
- 完成条件：通过 V06-AC121、V06-AC122；后端、前端和浏览器检查同卡完成。
- 风险与注意：已知支持/不支持和其他错误不回退；不能只交后端留“前端以后”。

## V06-T44 显式消息类型、文本恢复、DeepSeek 图片与文本账本
- 关联需求：V06-R45、V06-R46
- 类型：后端 / apicompat / 测试；依赖：V05-T10、V05-T11；工作量：M
- 上游参考：82d2552360bf7b7b267ecdc6320fef34b0e93ac7、090b2cc00091e0bd4858a28d04143bb693366a1b、7e530c9d4e085b566c159fbce5de5158063d9678、196c15b5cd26436c209e50466ec1b4fe1a98f8c9、1ed36679bd8f2be0ec69c9b2ea3ff7b4e4da49bf
- 改动文件：Chat→Responses message、终态文本恢复、DeepSeek 图片、metadata 精确剥离和 Responses→Anthropic 文本账本。
- 实施步骤：显式 type→聚合 delta 后缀恢复→input_image 双字段→只剥 item 顶层 metadata→按 output/content index 只补后缀。
- 完成条件：通过 V06-AC123、V06-AC124；根/content/arguments 同名字段保留，文本不重复。
- 风险与注意：保留 R35/V07-R58 的 DeepSeek reasoning 分工，不在本卡改模型家族白名单。

## V06-T45 raw input 单重建、standalone delegation 与 Chat fallback tools
- 关联需求：V06-R47、V06-R48
- 类型：后端 / 性能 / 测试；依赖：V06-T38、V06-T39；工作量：M
- 上游参考：7e62731863c8f21ca32292e3923860e7f45221e9、985428d9d2f5fabb7aa99b10ac702f3e41dfae5d、51631d032474fe8001d0711b067ba9ac8e65a78f
- 改动文件：`replaceOpenAIRawInput`、delegation standalone input、Chat fallback EffectiveResponsesTools 及测试/基准。
- 实施步骤：raw view/span 单次拼接和无变更 byte-identical→具名无 call_id standalone 保留→复用原生 tool_search discoveries。
- 完成条件：通过 V06-AC125、V06-AC126；2MiB 功能与 69MiB 分配基准确认。
- 风险与注意：不另建与原生不一致的 tools 映射；chunked read 不改变 JSON。

## V06-T46 previous_response 精确错误与 WS 历史/tools 继承
- 关联需求：V06-R49、V06-R50
- 类型：后端 / WS / 测试；依赖：V06-T39、V06-T45；V04-T68；工作量：L
- 上游参考：b6740c937f007a0e103d182bc6197c31e3c3a14f、66808413df18bc1af96c8832648de6c1ebf33122、b94e484e23698621f8fd3b339eb9df8679009d64
- 改动文件：previous_response validation/replay、WS historical sanitizer、bridge tools inheritance 及测试。
- 实施步骤：精确不存在错误和一次完整配对重放→历史 orphan call 清理且当前轮保留→tools 缺省才继承、显式始终替换、降级 ID 清理。
- 完成条件：通过 V06-AC127、V06-AC128；item_reference 不算 output，完整配对不变。
- 风险与注意：不能与 b2b2adcf8 的不级联删 opaque output/reference 规则冲突。

## V06-T47 非流式意外 SSE 分类与 Lite 数值保真
- 关联需求：V06-R51、V06-R52
- 类型：后端 / 测试；依赖：V05-T06、V06-T42；工作量：M
- 上游参考：81ac8ccd64267a9518e23b1acecaad3d3093abb5、d6012b0b351b43d5170a63ae1d562c81f7a5d53b、277aa1411dd0f14bfdd11f4de31d130e661aabcb、cf6aa1a5c3259ce754032c9faab571105f73f594
- 改动文件：普通/passthrough 非流式终态分类、compact signal、Responses Lite UseNumber decoder 及测试。
- 实施步骤：语义输出前复用 response.failed/裸 error 分级 classifier→tools/parallel_tool_calls 统一 UseNumber。
- 完成条件：通过 V06-AC129、V06-AC130；大整数/高精度/超大指数字节语义不变。
- 风险与注意：compact fallback 优先，committed 后不二次响应。

## V06-T48 response.failed 语义状态透传与外来模型连字符边界
- 关联需求：V06-R53、V06-R54
- 类型：后端 / Ops / 测试；依赖：V05-T35、V06-T47；工作量：M
- 上游参考：7918b1a9c5806b77c1a06d1fc2edaebbbfdf30a6、fa01aec80d101fa3a28639b1b6324e6fdfc1d777
- 改动文件：Chat/Messages 四路径与 Responses 两路径 passthrough rule、Ops、外来模型 matcher 及测试。
- 实施步骤：以语义推断状态+归一化 body 调规则，helper 传 account.Platform→统一连字符前缀和 qwen/llama 变体。
- 完成条件：通过 V06-AC131、V06-AC132；Responses 命中仍记 Ops，合法 deepseekcoder 不误拒。
- 风险与注意：只取协议/Ops，不做 V08 管理角色/i18n；不得改回 status=0。

## V06-T49 Messages count_tokens→Responses input_tokens 桥
- 关联需求：V06-R55
- 类型：后端 / 路由 / 计费 / 测试；依赖：V05-T14、V06-T48；V04-T57 轻选号；工作量：M
- 上游参考：7a38c66214b6a4a8c363e2a23adaef5a79919af3
- 改动文件：OpenAI routes/handler、Anthropic→Responses count conversion、模型映射/代理/base URL、轻选号接入及测试。
- 实施步骤：AllowMessagesDispatch 和分组/计费校验→桥到 `/v1/responses/input_tokens`→成功仅 input_tokens，OAuth 401/403/404 明确不支持，不记 usage。
- 完成条件：通过 V06-AC133；不占 generation slot，V07 自有端点不改。
- 风险与注意：不能复用普通 generation slot 或写 usage；路由和模型映射不可遗漏。

## V06-T50 Responses raw patch、映射后图片 gate 与数值保真
- 关联需求：V06-R56
- 类型：后端 / 性能 / 安全 / 测试；依赖：V06-T45、V06-T46；工作量：L
- 上游参考：8ac2e23fb3e16323cea0a6d7dea8986467487486、1afae0a4cded8d4ca81bc7ea70bf55bbbaa5c72c
- 改动文件：Responses raw patch/decode、模型映射后图片 gate、图片计费 raw reader、output context precheck 及测试/基准。
- 实施步骤：简单 raw set/delete、复杂 decode 和 UseNumber→映射后重新 gate→最终安全 path/messages.#-1/早停。
- 完成条件：通过 V06-AC134；功能、数值保真、分配/复杂度基准和 panic/安全回归通过。
- 风险与注意：空段/反斜杠/转义路径安全回退；文本别名不能绕过 gpt-image 权限。

## V06-T51 b2b2adcf8 的源版协议、owner 与有界缓存子行为
- 关联需求：V06-R57
- 类型：后端 / 协议 / 安全 / 缓存 / 测试；依赖：V06-T46、V06-T48、V06-T50；V04-T55、V04-T56；工作量：L
- 上游参考：b2b2adcf8d190352868a24e5d7d1e7be7b2ff39a
- 改动文件：HTTP owner store/validator、item ID/replay/bare error、schema/prompt、API Key health、访问状态、compact fallback、cyber Redis/transcript 及测试。
- 实施步骤：分别实现 owner 用户边界→跨轮 bare reference 与不级联删除→最后权威终态/usage 快路径→schema 平台边界和仅字符串 prompt→滚动健康窗口→结构化访问状态→严格 compact→128/256 有界 cyber。Ops writer、reader join、recovered telemetry、语义 429 由 V04 对应卡完成并联验。
- 完成条件：通过 V06-AC135；每项子行为都有独立断言，不能只写“混合兼容修复”。
- 风险与注意：owner lookup fail closed，同用户跨 key 可续；object prompt 保留；active transcript overflow 不 bypass scope gate。

## V06-T52 cf3577a3c 的源版工具/schema/输入/usage 子行为
- 关联需求：V06-R58
- 类型：后端 / 协议 / WS / 测试；依赖：V06-T51；V04-T55；工作量：L
- 上游参考：cf3577a3c5367afcda9e02bd08ba1f077074c7f4
- 改动文件：Codex reserved tool alias/reverse map、typed IDs、OAuth fields/reasoning/schema、image/search/header、compaction/input/retry/usage/error classifier、body log/WS 耗尽及测试。
- 实施步骤：原子别名与冲突 400→全回程恢复→类型化 ID 和无歧义 reference→OAuth/schema/image/search 兼容→trigger 顺序→孤儿/截断/精确有界重试→渐进 usage→结构化错误与脱敏日志→WS intended close。
- 完成条件：通过 V06-AC136；prompt 最终只迁移字符串并与 V06-R57 组合，Ops middleware/调度职责由 V04 联验。
- 风险与注意：冲突不能留下半改写请求；合法 JSON echoed input 不触发分类；日志不记正文/秘密。

## V06-T53 OAuth Responses legacy beta 精确剥离与其他 beta 保留
- 关联需求：V06-R61
- 类型：后端 / 测试
- 依赖：V05-T35
- 工作量：S
- 上游参考：8b95dc94f8db0c258dfbd6c045ff6dd3a9a9b2d4（`openai_gateway_forward.go`、`openai_gateway_service.go`；精确 helper 位于 `openai_gateway_passthrough.go`）
- 上游测试：`service/openai_gateway_service_test.go` 的 `TestOpenAIBuildUpstreamRequestOAuthResponsesPreservesCallerBeta` 全部分支。
- 改动文件：本地 `service/openai_gateway_forward.go` 请求构造分支、`openai_gateway_service.go` 允许头与既有 legacy beta helper；不机械搬上游拆分文件。
- 实施步骤：允许客户端 beta→普通/compact OAuth 调精确剥离 helper→覆盖 multi-agent、未知 token、多个头值、缺省、全 legacy 和 API Key 对照。
- 完成条件：通过 V06-AC137；除 legacy token 外 beta 不丢，V02 不再自动合成 legacy 的行为不变。
- 风险与注意：禁止删除整个 OpenAI-Beta；API Key 显式头保持调用方控制。

## V06-T54 GPT 数字代际 reasoning 识别与采样字段边界
- 关联需求：V06-R62
- 类型：后端 / 测试
- 依赖：V05-T11
- 工作量：S
- 上游参考：82b092ffc20f32b0d485fff57c65b88ab1dc5dcf
- 上游测试：`pkg/apicompat/reasoning_generation_test.go` 整搬，含代际解析和 gpt-6-astra temperature/top_p 删除。
- 改动文件：`pkg/apicompat/anthropic_to_responses.go` 的 `isReasoningModel`、`openAIModelGeneration` 及测试。
- 实施步骤：数字代际解析→N≥5 reasoning 判定→保留 Sol/Luna 拼写→转换验证和旧代际/非数字 GPT/非 GPT/空值边界。
- 完成条件：通过 V06-AC138；GPT-4o/image/audio 等原 sampling 行为不变。
- 风险与注意：只改变 Anthropic→Responses 的 reasoning/sampling 分支，不泛化为全平台模型能力目录。

## V06-T55 Chat 桥 agent_message 正文与多轮顺序保留
- 关联需求：V06-R63
- 类型：后端 / 测试
- 依赖：V05-T10
- 工作量：S
- 上游参考：df8eceba0c150436835f1b02b74b397df81205ac
- 上游测试：`pkg/apicompat/chatcompletions_responses_bridge_agent_message_test.go` 整搬，并覆盖两轮混合 message/reasoning/agent_message。
- 改动文件：`pkg/apicompat/chatcompletions_responses_bridge.go` 的 item 分发和 `agentMessageText`，及对应测试。
- 实施步骤：支持字符串与片段数组→按原顺序拼接文本和明文 encrypted_content→在 item 原位合成 user 消息→空/无文本跳过。
- 完成条件：通过 V06-AC139；本地 message、reasoning、工具配对、x_search 与续写测试不回归。
- 风险与注意：只处理 agent_message 的明文片段；不解密或透传 reasoning 密文，不把媒体对象伪造成文本。

## V06-T56 allowed_tools 选择限制与 reserved alias 引用保留
- 关联需求：V06-R64
- 类型：后端 / 测试
- 依赖：V06-T52
- 工作量：S
- 上游参考：2e31d8b702aa4d27e2c71e3066d7c6c612ae2025
- 上游测试：`service/openai_codex_transform_test.go` 中 `PreservesAllowedTools`、`InvalidAllowedToolsNeverBecomesAuto`、`AllowedToolsKeepsReservedNameReferences` 三组。
- 改动文件：`service/openai_codex_transform.go` 的 `normalizeCodexToolChoice`；`openai_codex_tool_names.go` 的选择引用收集及测试。
- 实施步骤：allowed_tools 在通用声明兜底前保留→合法 auto/required 与 top-level/additional_tools 引用不变→非法限制原样交上游→reserved alias 同步改引用并保留 reverse map。
- 完成条件：通过 V06-AC140；普通 function/auto/required 和现有工具撞名 400 不回归。
- 风险与注意：不得因非法 mode/tools/缺失引用而降级 auto；allowed_tools 不被误当作声明类型查找。

## V06-T57 automatic passthrough 保留 reasoning effort none
- 关联需求：V06-R65
- 类型：后端 / 测试
- 依赖：V06-T40
- 工作量：S
- 上游参考：10c8f523c49663d6061eabc1cdce13a2a975063f
- 上游测试：`service/openai_gateway_request_body_reasoning_test.go` 的 `TestFilterOpenAIResponsesNoneReasoningEffortForAccount_APIKeyAutomaticPassthroughPreservesRequest`，并补其他 effort 与非 passthrough 对照。
- 改动文件：`service/openai_gateway_request_body.go` 的 `shouldPreserveOpenAIResponsesNoneReasoningEffort` 及 raw/object 清理回归。
- 实施步骤：自动 passthrough 前置放行→验证显式 none 及整个 body 不变→验证其他 effort 不变和非 passthrough 自定义兼容上游旧清理不变。
- 完成条件：通过 V06-AC141；OAuth/官方 API Key 既有保留行为不变。
- 风险与注意：不是所有 API Key 都放行 none；不修改其他 reasoning 字段或 model metadata 能力。

## V06-T58 Haiku 5.5 精确采样校验与本地冲突清理边界
- 关联需求：V06-R66
- 类型：后端 / 测试
- 依赖：V05-T11、V05-T14
- 工作量：M
- 上游参考：c4bdc484753acc95f9a775854af303146389286c
- 改动文件：`service/gateway_request.go`、`pkg/apicompat/responses_to_anthropic_request.go`、OAuth body 默认注入及对应测试；本地 `StripClaudeSamplingConflict` 仅按已明确的调用边界调整，不删除生产目录/预设。
- 实施步骤：分别移植原生与 Responses 严格采样矩阵→验证仅传 top_p 时 OAuth 不补 temperature→用调用点测试证明严格校验不会被本地冲突清理绕过→保留有意支持的本地兼容入口及默认模型/价格/前端回归。
- 完成条件：通过 V06-AC142；afacb727b 的“删 top_p、保留 temperature”不得再被当作整提交 local 的证据。
- 风险与注意：Haiku 的 top_p 精确值不能套 Sonnet 区间；不得把兼容清理与上游严格校验混为同一无差别规则。

## V06-T59 Antigravity 透传上游响应头与请求 ID 回归
- 关联需求：V06-R67
- 类型：后端 / 计费 / 测试
- 依赖：V03-T17
- 工作量：S
- 上游参考：708b85a6a（只取 `ForwardResult.UpstreamHeaders` 及其边界测试；其余本地已有）
- 改动文件：`service/antigravity_gateway_service.go` 的 `ForwardUpstream` 成功返回；`upstream_request_id` 与 Antigravity 透传用量测试。
- 实施步骤：
  1. 在最终成功 `ForwardResult` 中加 `UpstreamHeaders: resp.Header`，不另建默认头专用旁路。
  2. 对流式/非流式分别验证默认 `x-request-id` 和自定义头落库；无值、控制字符、合法长 Unicode 截断及截断后为空均符合本地统一函数契约。
  3. 回归 CreateAccountModal reset、账号头名校验、响应脱敏与 WS nil 语义，不重复改这些已有实现。
- 完成条件：通过 V06-AC143，V03-AC31/AC32 不回归。
- 风险与注意：不把内部响应头转发给客户端，不改变计费；本地已有校验与 UTF-8 安全边界不能由上游旧实现覆盖。

## V06-T60 Gemini 原生目录、流块与 Vertex SA 生命周期
- 关联需求：V06-R68
- 类型：后端 / 前端 / 测试
- 依赖：V05-T17
- 工作量：M
- 上游参考：0a521f09f、20c4bf5ae、da74bf13a、28f673e4c、f98a056f7、4dc0aedbf、5753552b9
- 上游测试：`gemini_messages_compat_service_test.go` 的 tool→text 生命周期；`gemini_vertex_token_error_test.go`（unit）；`gemini_mixed_models_test.go`、`gemini_v1beta_handler_test.go`；`account_handler_available_models_test.go`、`account_wildcard_test.go`、`pkg/geminicli/models_test.go`；`gemini_chat_completions_compat_service_test.go`；`useGeminiOAuth.errors.spec.ts`。
- 改动文件：`gemini_messages_compat_service.go`、`gemini_chat_completions_compat_service.go`、新增 `gemini_vertex_token_error.go`、`vertex_service_account.go`、`handler/gemini_v1beta_handler.go`、`pkg/geminicli/models.go`、`service/account.go`、admin available-models、`useGeminiOAuth.ts` 及 GroupsView/i18n。
- 实施步骤：先闭块顺序；再精确识别 SA invalid_grant/account not found 并统一三入口；再合并模型映射与自定义目录；补 Google One 特例；最后 Chat 图片和统一 OAuth 错误。
- 完成条件：通过 V06-AC144；R14/R15/R16 既有测试通过。
- 风险与注意：Google One 旧渠道目录是 R16 默认列表的特例；混合调度必须 opt-in；Anthropic 不输出 inlineData data URL；token 测试不放宽 SSRF 白名单。

## V06-T61 Antigravity 路由、OAuth 与项目/凭据生命周期
- 关联需求：V06-R69
- 类型：后端 / 前端 / i18n / 测试
- 依赖：V05-T19
- 工作量：M
- 上游参考：1a9898a6a、21c07e835、e7a3c1202、cbfeab964、650c50e34、72b29a7d4、b28ac9036、b23475ac0、65559ac58、a6430bfe2
- 上游测试：`oauth_test.go`、`antigravity_rate_limit_test.go`、`antigravity_gateway_service_test.go`、`antigravity_subscription_test.go`、`useAntigravityOAuth.spec.ts`、`ratelimit_service_401_test.go`、`token_refresh_service_test.go`、`request_transformer_test.go`；Create/EditAccountModal 与 credentialsBuilder 用例。
- 改动文件：`pkg/antigravity/oauth.go`、`antigravity_gateway_service.go`、`antigravity_subscription_service.go`、`antigravity_token_refresher.go`、`ratelimit_service.go`、`token_refresh_service.go`、`request_transformer.go`；Create/EditAccountModal、credentialsBuilder、i18n。
- 实施步骤：cbfeab964 默认生产→21c07e835 daily 主机→e7a3c1202 套餐路由；补 project fallback 与套餐；手工 token fallback；401 强制刷新全生命周期；system role 合并和 UA 默认值。
- 完成条件：通过 V06-AC145；1a9898a6a 的 64000 token 钳制在 T62 验收。
- 风险与注意：免费/未知/Abnormal 默认 prod，环境覆盖优先；保留手动 refresh token 但新返回 token 优先；非 Antigravity 不得写 force-refresh extra。

## V06-T62 Antigravity OpenAI compat 与 Gemini 推理/内置工具
- 关联需求：V06-R70
- 类型：后端 / apicompat / 测试
- 依赖：V06-T61
- 工作量：L
- 上游参考：71d7f8688、1a9898a6a、f5b296127、b1737cc84、cb5e03a72
- 上游测试：`antigravity_gateway_compat_test.go`、`handler/endpoint_test.go`、`gateway_handler_error_fallback_test.go`、`openai_gateway_credential_failover_test.go`、Gemini reasoning/mixed tools 与 x_search 回归。
- 改动文件：新增 `antigravity_gateway_compat.go`、`antigravity_gateway_compat_stream.go`；Chat/Responses handler 与实际端点；`pkg/antigravity/claude_types.go`、`request_transformer.go`、`gemini_types.go`、`pkg/apicompat/chatcompletions_to_responses.go`。
- 实施步骤：建 OAuth compat 转发和流式/非流式；接 64000 token 钳制；按上游枚举 reasoning 模型处理 ToolConfig 和采样字段；保留混合 built-ins 和 includeServerSideToolInvocations。
- 完成条件：通过 V06-AC146；x_search、图片桥、本地流式续写回归通过。
- 风险与注意：仅 OAuth，不把 upstream/API Key 账号误送 Gemini；usage-only 非流式失败；未知内置工具仍丢弃；不复制一套账号错误策略。

## V06-T63 Bedrock Claude Code body/header 一致性
- 关联需求：V06-R71
- 类型：后端 / 测试
- 依赖：V05-T13
- 工作量：M
- 上游参考：12962bab2、bf28a0098、a9c7a3a09、448936d96（修正 context-management 支持断言）
- 上游测试：`bedrock_request_test.go` 的 final beta/context_management 用例，补 provider/metadata/空 token/header 集成断言；448936d96 明确支持 token 必须保留 `context_management`。
- 改动文件：`handler/gateway_handler.go` Bedrock 调用点、`gateway_service.go:ApplyBedrockCCCompat`、`bedrock_request.go`。
- 实施步骤：合并 HTTP beta 过滤到 Apply；过滤 provider/metadata 与空 anthropic_beta，扩白名单；按最终 token 保留/剥离 context_management。
- 完成条件：通过 V06-AC147；生产 `bedrock_request_test.go` 全部通过。
- 风险与注意：保留本地 Bedrock defer_loading、thinking、tool id、beta transforms；不将直连 sanitize 替换本地白名单。

## V06-T64 Responses 输入回退、工具媒体与 reasoning 回传
- 关联需求：V06-R72
- 类型：后端 / apicompat / 测试
- 依赖：V05-T03、V05-T10
- 工作量：M
- 上游参考：983cf297d、63800c50d、901a77cfb、881ab1b0c、acc05620c、b27cd76a8、cef18b4ad
- 上游测试：`openai_gateway_chat_completions_test.go` 结构化回退与 unsafe boundaries；`chatcompletions_anthropic_reasoning_passback_test.go`；`responses_tool_output_media_test.go`、`cn_providers_test.go`、`openai_gateway_responses_client_tools_test.go`。
- 改动文件：`openai_gateway_chat_completions.go`、`chatcompletions_anthropic_bridge.go`、新增 `responses_tool_output_media.go`、OpenAI forward/passthrough/response handling。
- 实施步骤：983cf297d 有界回退→63800c50d 安全门；Anthropic tool turn reasoning 回传；图片提升与并行输出连续；DeepSeek 原生/适配/passthrough 工具还原。
- 完成条件：通过 V06-AC148；保留生产已有 Chat-only 分流、tool_search/x_search 与财务字段。
- 风险与注意：不能用标题所述“非幂等禁止”替代真实 63800c50d 条件；原始 body 不变；compact 不套用工具改写。

## V06-T65 Anthropic 兼容流 usage、异常收尾与心跳
- 关联需求：V06-R73
- 类型：后端 / 测试
- 依赖：V05-T23、V05-T25
- 工作量：L
- 上游参考：4355236e0、b13200d7a、ece1ecccc、0416c9ede、da10822d7、2707f2793、7511e4de5、9f84204c2、f7ac5e5931aaa4b3f7ec5c683dda12c01efb2164
- 上游测试：`gateway_forward_compat_client_disconnect_test.go`、`gateway_compat_stream_usage_test.go`、`anthropic_chat_stream_usage_test.go`、Responses usage、tool arguments、compact SSE、ping keepalive 测试。
- 改动文件：`gateway_forward_as_chat_completions.go`、`gateway_forward_as_responses.go`、新增 `gateway_forward_compat_stream.go`、共享 line pump、两个 handler 的 usage 错误分支。
- 实施步骤：共享终止状态和行泵→异常收尾/带结果 usage→权威 usage 归一（终态 event.usage 可提取、response.usage 优先、Messages 缓冲/流式传播及级联零值回归）→空对象参数与紧凑 SSE→ping 注释。
- 完成条件：通过 V06-AC149；V04 流式续写、错误脱敏、财务与 Bedrock 回归通过。
- 风险与注意：不能补 completed 假成功；未输出才 failover；cache bucket 迟到不得任意减 input；仅实际上游 usage 生成 Chat usage chunk。

## V06-T66 Messages 失败、端点归一、非 JSON failover 与 WS 边界
- 关联需求：V06-R74
- 类型：后端 / 测试
- 依赖：V06-T65；V04 故障切换
- 工作量：M
- 上游参考：8f97953e5、104fd2b6e、2e212d18e3128c0506f0e1bf20e92980ca758668、75e308949、ddd63a8402a03e946dc2316fe757cd27c96d8643、a5781fe31、ab9987b2e、fc5a1b78d、8a999f438、d754be0d8ec8b85eb477b4b813af3045a1e9445d
- 上游测试：`openai_gateway_response_failed_passthrough_test.go`、`openai_gateway_messages_failed_response_test.go`、`endpoint_test.go`、streaming keepalive、`gateway_non_streaming_response_test.go`、WS ingress/prewarm 和 token-event 测试；含 d754be0d8 的 noop delta keepalive 用例。
- 改动文件：`openai_gateway_messages.go`、`openai_gateway_chat_completions.go`、`handler/endpoint.go`、`handler/stream_error_event.go`、`gateway_service.go` 非流式与 keepalive、`openai_ws_forwarder.go`。
- 实施步骤：response.failed failover/透传，Chat 缓冲/流式在输出前返回 nil+typed error、输出后返回结果+错误且不 replay，保留原 payload/message；middleware/getter 的 raw URL endpoint 优先与 wildcard 实际路由测试；Responses 家族 root/compact 错误事件；Claude Code 版本化空增量；非 JSON 2xx 双路径 failover；WS 预热比较和 TTFT。d754be0d8 的 keepalive 在本卡，非 JSON passthrough 由 V04-T48 提供，不重复写两套。
- 完成条件：通过 V06-AC150；生产 CN 专用 Chat 基础分流、共享错误处理和 53acde1ef writer 不回归。
- 风险与注意：any-error failover 与流式续写优先；response.failed 按语义推断状态和归一化 body 匹配 HTTP 错误码透传规则（见 V06-R53，不再传 0）；空增量必须同 index/type，旧版仍 ping。

## V06-T67 公开模型别名、可见目录与读取上限
- 关联需求：V06-R75
- 类型：后端 / 配置 / 测试
- 依赖：V05-T16、V05-T17
- 工作量：M
- 上游参考：0920e06a4、1c0932e17、41cdd438d、a288bab73、847c0c452
- 上游测试：`openai_response_model_rewrite_test.go`、raw chat alias、`gateway_models_retrieve_test.go`、`gateway_models_pinned_test.go`、`gateway_models_test.go`、`gateway_hotpath_optimization_test.go`、model list limit/config 测试。
- 改动文件：OpenAI response helpers/raw passthrough；`handler/gateway_handler.go`、新增模型 retrieve/routes；`gateway_service.go:GetAvailableModels`；config、upstream_models、Codex/Antigravity model reads、deploy example。
- 实施步骤：公开别名恢复→单模型从最终目录取值→Anthropic custom/passthrough 目录→统一 8MiB 可配读取上限。
- 完成条件：通过 V06-AC151；Grok 模型、V02 隐藏规则与财务上游模型审计不回归。
- 风险与注意：不改工具参数/文本中的 model；单条不沿用集合 ETag；V09 composite 视频创建边界不在本版实现。

## V06-T68 请求/错误体、协议过滤与推理强度边界
- 关联需求：V06-R76
- 类型：后端 / 资源安全 / 测试
- 依赖：V05-T26、V06-T64
- 工作量：L
- 上游参考：1411b7eb7、213de0797、4e5d67df3、f5ae32e53、142d8c361、2074fe3ba、53a5c45bd、40c563c4a、6c7203d83、6baf00d78、c1c28ac7b、34de99ee0、2264a3308、867616fca
- 上游测试：`gateway_thinking_budget_test.go`、`gateway_accept_encoding_test.go`、Claude Code probe、GLM/native effort、`body_lenient_json_test.go`、parse log、`gateway_streaming_test.go`、thinking protocol、`decompress_response_test.go`、error-body limit、long suffix、websearch filter 测试。
- 改动文件：`gateway_request.go`、`header_util.go`、`claude_code_validator.go`、OpenAI/Messages native、`pkg/httputil/body.go`、handler parse log、`repository/http_upstream.go`、SSE error、thinking protocol 与各错误体 reader。
- 实施步骤：按“推理字段→请求解析/日志→SSE/thinking 过滤→zstd/错误体→模型后缀/websearch”串行，保留所有本地策略。
- 完成条件：通过 V06-AC152；完整错误脱敏、any-error failover、图片/Grok/财务回归通过。
- 风险与注意：诊断日志不能泄露完整 prompt/key；不为性能删除必要 body；错误体上限默认 512KiB，配置只在开启诊断时可提高。V07-R58 落地时只让 DeepSeek V4 等最终白名单保留 native max，旧 DeepSeek 仍执行本版 max→xhigh。

## V06-T69 请求对象图、重试快照与幂等 UTF-8
- 关联需求：V06-R77
- 类型：后端 / 性能 / 测试
- 依赖：V06-T68；V01 请求体预算
- 工作量：M
- 上游参考：d8cbf9ab5、b1c4be4ac、619e5ae61、2caee9d88、c10598dfe
- 上游测试：`gateway_request_test.go`、`anthropic_session_test.go`、`generate_session_hash_test.go`、API Key passthrough、OpenAI OAuth passthrough、热路径 benchmark、`idempotency_test.go`。
- 改动文件：`gateway_request.go`、`anthropic_session.go`、`gateway_service.go`、Chat/Responses/Gemini handler 与 usage worker；`idempotency.go`。
- 实施步骤：严格 d8cbf9ab5→b1c4be4ac→619e5ae61→2caee9d88；比较重试前原始 body、attempt-local body、最终 accepted wire body；按 2c45f91d3/c8cd91e3c 为 OpenAI 每次 failover 用当次模型映射重建缓存请求体；按 6a5f6b96b/5a3e193b5 缓存热路径原始标量视图并缩短请求对象保留，不牺牲工具续接；最后 UTF-8 边界。
- 完成条件：通过 V06-AC153；记录分配/驻留改善，但不得为等待未来压测而悬置行为和正确性验收。
- 风险与注意：换号不串 body，失败 attempt 不污染原 parsed，序列化锁正常释放；Claude Max/Gemini 长上下文/财务语义不变。
