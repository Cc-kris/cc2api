# 2026-12-01 V06 范围移除记录

用户确认将 T02、T06、T16、T17、T19、T20、T21、T29、T33 从 V06 当前任务范围移除。不是标记通过，也不延期挂在 V06。当前范围保留 60 张已验卡，原编号不重排。此变更不撤回代码、测试或数据库迁移，也不代表批准生产上线。

移除卡片专属的验收条目同时归档；共享的 AC02、AC06、AC32–AC36、AC39–AC40、AC95 仍用于在范围内的功能或共享回归。发布条件独立维护，见[上线与回滚手册](release-preflight-and-rollback.md)；正式镜像、生产副本演练和真实供应商结果不因范围调整而改为通过。

## 移除前未闭合条件

| 未闭合任务卡 | 本地已闭合子项 | 唯一剩余真实环境边界 |
|---|---|---|
| T02 | 派生列表、调度桶、outbox 实时路径、视频路由与历史路由在隔离 PG17/Redis 上的离线证据；实时桶门另有纯单元断言。 | AC03 在预发测量调度快照重建耗时和 Redis 键数。 |
| T06 | AC11 跨实例 Redis 会话的合成双进程及竞态验证，实际 OAuth service。 | AC11 在预发完成跨实例 OAuth 手工验证。 |
| T16 | 固定提交的 Go build、默认与 `unit` 门禁，Grok 路由、前端门禁及私有 PostgreSQL 回归。正式 arm64 镜像构建未通过（缺可用 Alpine 3.21 APK 索引），不计为已通过。 | 验收第 3 节的真实供应商与手工环境联验。 |
| T17 | 全迁移与旧写入形状、双版本仓储并发读写、隔离容器双架构启动及 22 项 HTTP 联验。 | 生产副本演练（迁移、回滚、耗时、空间），并完成真实环境签核、发布与回滚。 |
| T19 | 隔离集成与 266 保留备份、哨兵缓存、额度保存与网关联验、注册额度预填及额度生命周期的离线项（AC06、AC32–AC37）。 | 生产副本演练，核对迁移 266 与回滚的耗时和空间。 |
| T20 | 官方 issuer 派生、Cookie 边界、代理失败保留会话、单次兑换；双语生产页面 30/30 及前端 50 项。 | AC38 在预发完成真实授权与 SSO 手工检查。 |
| T21 | AC41 本地页面中英 × 390/1280 四组四模式 OS 全禁网实点；隔离 Magpie 复验文本、搜索、图片通过，视频路径不兼容。AC42、AC44、AC74 的本地项。 | AC41 在预发完成真实供应商四模式验证。 |
| T29 | 启动与停止、故障与 ACK 失败、journal 重放与损坏项告警、capture 脚本重试幂等（根部深度复核）。 | 多实例停用、生产副本配对恢复，以及实际告警投递。 |
| T33 | AC84、AC92 本地缺口已收敛；前端焦点陷阱与向导步骤焦点两处缺陷已修复并有 spec 覆盖。 | 原任务回归中 T20 的 AC38 与 T21 的 AC41 预发证据。 |

## 移除前逐卡证据

| 卡 | 验收索引 | 原状态 | 已取证 / 下一步 |
|---|---|---|---|
| T02 | AC02–03 | 局部 | `8f3975482` 派生列表及调度桶；隔离 PG17/Redis 的启动全量重建实测 8 个网关平台 single/forced 各保留两账号，无 Seedace/Ollama（`<private-tmp>/v06t02int/ac03_run{4,5}.txt`）。`6aff90055` 修复 outbox 实时路径：旧实现真实 Redis 已索引 Seedace；修复后 watermark 证明事件处理，Seedace/Ollama 不在索引且无活跃指针，Kimi/Anthropic single/forced 与 Anthropic mixed 保持，两轮 race（`<private-tmp>/v06-t11-joined.oGZDzS/scheduler-{red,green}.log`）。`0be4b2854`/`974a094f5` 的实际路由和视频 handler 在 OS 全禁网下各两轮通过：Seedace 分组两 OpenAI 入口派往通用校验器，合成 Seedance 创建/轮询成功，创建计费桩一次、轮询不重复；双向跨平台视频请求返回明确的路由 404（`<private-tmp>/v06-next-coord.81rhu3/video-r2.log`）。不是供应商实测、真实鉴权或 SQL 扣款。`68e94db1f` 验证实际历史路由按用户分发查询和写入，OS 禁网两轮；`43ddaa17d` 在隔离 PG17 每轮迁移单独库，两个用户共用 session ID、更新一方不影响另一方、重建 service 精确回读，两轮 tagged race（`<private-tmp>/v06-next-coord.81rhu3/history-pg-r3.log`）。另一份私有 PG17/Redis 复跑使用 20 个合成账号，两轮均重建 36 桶及 204 个 Redis 键，分别约 42.44 ms 和 41.91 ms。outbox 定向两轮通过（`<private-tmp>/v06-ac03-ac45.tmLJ3c/repository-{1,2}.log`）。本地 5,000 合成账号冷启动两轮通过，36 桶、8,172 Redis 键，重建约 1.187 s 和 1.214 s，详见页首。AC03 预发测量仍待完成。 |
| T06 | AC11 | 局部 | `483823d60` 跨实例 Redis 会话合成测试及竞态。使用冻结候选、实际 OAuth service 和两个独立 Redis client，在仅放行专用 Redis Unix socket 的环境下复跑 `unit -race` 两轮。实例 A 发起授权，实例 B 拒绝错误 state 或 redirect 后仍能完成一次合成兑换。实例 A 的重复兑换失败，上游夹具总调用一次。测试后 Redis 已停止（`<private-tmp>/v06-ac11-redis.qy0k72ar/results.log`）。在 `0zlbi8hc` 冻结上补两轮独立进程验证。A 发起会话，B 先拒绝错误 state 和 redirect，再完成一次合成兑换，A 读回已消费并拒绝重放。两轮均核对不同 PID 和恰一次兑换。进程之间用匿名管道传递合成输入，OS 只放行私有 Redis Unix socket，夹具已停止并移除 socket。覆盖实际 OAuth service，日志 `<private-tmp>/v06-ac11-process.fWUmYBIh/results.log`。最终冻结候选补跑正式 Grok Gin 路由两轮，核对 PKCE、错误响应、成功兑换及会话消费，详见页首。AC11 预发手工 OAuth 尚待验证。 |
| T16 | 验收第 3 节 | 局部 | 固定 `f698b38e9` 的 Go build、默认 vet、默认与 `unit` 全量通过（`<private-tmp>/v06-f698-full.Capv6K/`）；`b605bd2fe` 前端类型、198 文件 / 1115 单测、Vite build 及内嵌浏览器诊断通过，此后前端源码无变化（`<private-tmp>/v06-b605-frontend.8xqlwE/`）。同 `b605bd2fe` 两项 PostgreSQL 回归在私有 PG17 启动 overlay 下各两轮 race（`<private-tmp>/v06-b605-gates.xU8zdy/`），非固定 Docker。较早 `f49f29868` 另通过回环 WS race（`<private-tmp>/v06-next-full.wcdMyy/`）。未把这些门禁当成前端发布、全卡完成或生产演练。`bd624254e` 的完整 build/默认 vet 禁网通过；全量默认与 `unit` 实际结束为失败，多包在 `httptest` 或 miniredis 的监听权限错误处提前结束（`<private-tmp>/v06-t11-joined.oGZDzS/bd624-backend-{default,unit}-denied.log`），不记全量通过。`e8a761b4b` 删除 8 个钉钉用例对 9 个监听器的依赖、保留原断言；8 个具名用例各两轮严格 OS 禁网通过（`<private-tmp>/v06-t62-t16-coordinator.jSFhu8/handler-denied.log`），旧 sentinel skip 不计。`6e50ba38d` 将 Antigravity OAuth 授权码交换、刷新、用户信息改走不回落的进程内 transport；19 个具名 `unit` OAuth 用例各两轮严格 OS 禁网通过（`<private-tmp>/v06-t51-t62-t16.2M6IaC/antigravity-auth-denied.log`）。`3ef0d9292` 将该包余下模型发现请求改为顺序匹配的进程内 transport，保留各回退状态码和终态错误。完整 Antigravity `unit` 包在 OS 全禁网下两轮绿，308 条顶层具名 PASS（`<private-tmp>/v06-t516216-r2.XHboxv/antigravity-unit.log`）；不代表所有后端包。`5c7d7eb42` OIDC 与 `c5be37ab0` 三类 WS 握手改为进程内，默认/`unit` 各两轮严格 OS 禁网。`81dd3f465` 的完整 Vite 构建、类型、210 文件/1178 项前端、Go server build 和 embed build/web 测试通过；不是固定镜像或全量后端通过。11-26 冻结候选另已通过整仓默认 race（5,210 项）、全禁网 `unit` 分区（8,536 项）、两套 vet 和独立的 53 条非鉴权 Redis 用例；既有自跳过分别为 2 和 6。候选未含稍后加入的 `[1m]` 回归，其定向结果见页首。页首 `68vi_pot` 冻结记录最终离线 race、53 项回环调度、vet 和双架构构建。`Si1WRWjq` 提供私库回归和双架构离线启动证据。完整前端测试复跑通过 1318 项。验收第 3 节的真实供应商与手工环境证据待验。正式 arm64 镜像构建因缺可用的 Alpine 3.21 APK 索引及依赖失败，基础镜像探针无法证明离线输入齐备，详见页首。正式镜像的两架构构建和生产演练仍在发布边界。 |
| T17 | 验收第 4 节 | 边界 | `1a35a07ea` 已验全迁移及旧写入形状。`v0.3.17` 与 `0zlbi8hc` 的 repository 测试二进制在私有 PG17 同库并发读写通过两轮，包含旧版读回新版写入及迁移 266 后重造记录的兼容性，见页首。双版本标准 HTTP 报文经匿名管道进入实际 Gin 路由与权限中间件，在两个独立 PG17 库完成并发及精确交叉读回。最新候选也已在隔离容器通过双架构完整启动。缓存旧版和候选完整服务已在同一回环容器环境经实际 HTTP 通过 22 项联验，详见页首。生产副本及实际发布和回滚待验。 |
| T19 | AC06、09、32–37 | 局部 | `491352625` 隔离集成、266 保留备份；`6c96e72cc` 补实际注册额度回读。`3e3ac019f` 两轮 OS 禁网 tagged race 通过零 sentinel TTL 回退一小时及相邻资格用例（`<private-tmp>/v06-quota-catalog.xUPKSc/`）。`491352625` 引入的迁移 266 重跑及备份恢复回归已在当前树的私有 PG17 复验两轮（`<private-tmp>/v06-t19-db-rerun.X51dtV/`）；`23bec4b67`/`aa4b4bd30` 再补全部额度清空按目标用户和每个允许平台精确失效缓存，两轮 OS 禁网 tagged race 通过（`<private-tmp>/v06-wave-stream-final.lnDirW/unit.log`）。`ad3cac8cf` 联验实际 admin 保存和 `BillingCacheService`：共享内存缓存先以旧额度拒绝，保存只失效目标用户，下次网关从同一仓储读新额度并保持已用量，旁用户缓存不变；删缓存 no-op 的反证失败，主会话 tagged OS 禁网 race 两轮通过（`<private-tmp>/v06-t19-join.eGnUAC/`）。`5b60ec185` 实际 SQL/Redis 与 admin 保存/重置和网关判定联验两轮回环 race：保留用量、定向失效、清空→无限额哨兵→零限额拒绝均通过。实际嵌入 app EN/ZH × 1280/390 × light/dark 全矩阵验证管理弹窗与用户仪表板（`<private-tmp>/v06-t19-real-join.ELpmSg/`）。AC37 的私有 PG17 旧库升级通过两轮。266 分别归档并删除首次升级的 9 条与旧版重造的 10 条未配置记录，保留已配置行及用量，初次清理后重复执行两次无新增归档。新增回归通过实际服务和 SQL 仓储核对迁移前、重跑和恢复后的放行与拒绝判定一致，详见页首。生产副本演练待验。 注册额度预填的 6 个新增单测与 2 项集成测试以 `-race` 通过；集成测试在 PostgreSQL 18.1 与 Redis 8.4 容器上运行，覆盖 linuxdo 与 grok 显式 0、全局层保留及已存在用户不写额度（[后端本地复核](backend-local-evidence-review-2026-11-28.md)）。 |
| T20 | AC38–40、95 | 局部 | `d0d81f6c7`/`a31e44f66` 与双语生产页面各 15/15。离线新增官方 issuer 派生、Cookie 域及长度边界、耗尽优先、代理失败保留会话、单次兑换及 nil client 对照。保留 V06 约定的 120s。xai 全包、repository/service/admin/routes 定向 race 通过，前端两组合计 50 项通过（`<private-tmp>/t20-final-evidence/`）。授权使用进程内 transport 和合成会话。预发 OAuth 手工验证仍待执行。 |
| T21 | AC41–44、74、95 | 局部 | 有界批处理/探测与独立授权投影有证据；AC41 本轮实际构建页面的中英 × 390/1280 四组在 OS 全禁网下通过：从 More→Test 实际切到 Image 并提交，核对出站 mode/model/prompt；两份有效合成 PNG 中仅第一份显示，灯箱可点击开关且无残留（`<private-tmp>/v06-ac41-ac84.nvagdv/`）。AC44 已有真实页面 usage 刷新，AC74 已有 AccountsView 两个移动宽度的合成 API 保存/刷新、桌面在途列表刷新保留名称/备注草稿，以及 Grok 转发同请求配额隔离。真实 admin→PostgreSQL 已复验改名、带旧 `extra` 保存及上游倍率审计保留最新 Codex 快照。11-28 补中英宽窄屏四种模式实点，第二张图片预览及合成视频原生播放通过，AC42 只读诊断及 AC44 批量缓存再验证。最新冻结再以四组共 16 次实际点击联验 Gin `AccountHandler.Test` 和测试服务，视频 pending → done、媒体预览及刷新重开通过，详见页首。只读诊断的成功配额头、非成功正文和付费账单短路补验见页首，以及 AC84/AC92 条款对照。AC41 指定的预发真实供应商四模式仍待验。 |
| T29 | AC70 | 局部 | `95c10e89e` 隔离 6000+3 批与重放、`0e8dbce6e` 故障和 3 秒虚拟停机；固定 `54ee13fa3` 禁网 tagged race 复验默认关闭、批次保留到提交/ACK、取消后重试、慢 writer 与 final drain 有界。本地 `f932e5c67` 采用有序 journal/cursor，已将 AC70、R12、T29 与技术设计对齐实际提交和 ACK 协议，保留副本演练条件。`d6314a728` 通过生产 Start/Stop 和 quota adapter 联验 PG17/Redis：以批大小 2 重放数据库已提交但 Redis 未 ACK 的前缀，不重复累加，停机写入余项并清空 journal/pending，二次 Stop 不重复刷新；隔离原生启动及窄 overlay 下具名两轮通过（`<private-tmp>/v06-t29-coordinator.aAftVc/native-r2.log`）。追加 `TestV06AC70AdminInvalidationFailureLeavesMutationAndAlerts` 和 `TestV06AC70FlusherACKFailureAlertsAndCrashRecoveryReplaysOnce`，使用实际 Gin PUT/reset handler、service 与私有 PG17/Redis Unix socket。关闭 Redis client 后 SQL 变更仍提交，旧投影保留并发出本地 ERROR 告警。重试清理投影后 eligibility 从 SQL 重装。PG 提交后 ACK 失败，journal 保留且本地记录 ALERT，新 flusher 重放后用量恰为 1.0，journal/pending 清空。全组 12 顶层/14 子例通过，新增两项各通过两轮 race，两个移除告警的 overlay 反向对照按预期失败（`<private-tmp>/ac70-quota.IJP2DH/logs/`）。运行时禁 TCP/UDP，允许本机 Unix socket。flusher 告警为本地 INFO，管理端为 ERROR。另有两轮私有 PG17 从 v0.3.17 旧库升级并应用 279 的迁移记录。合成库配对恢复、cursor 归零负对照及停用后仓储直写各四轮通过。原生 Redis 快照回归与实际网关切回直写的具名回归已入仓，覆盖空流 ID、Redis 同步投影、SQL 用量及准入读回，详见页首。生产副本、跨实例停用及实际告警投递待验证。 [深度复核](evidence/V06_T17_T19_T29_DEEP_REVIEW.md) 新增 `TestT19QuotaJournalCaptureRetryIsIdempotent` 与 `TestT19QuotaJournalCaptureWrongKeyTypeFallsBackWithoutWrites`：同一 marker 的 capture 脚本重试不再追加 stream、不重复累加投影；错误 key 类型回落且不写入。两项在本地 PostgreSQL 17.10 与 Redis 8.8 上以 `-race` 通过，Quota/T19/T29/AC70 回归子集通过（12.429 秒）。该复核未覆盖 AC34、AC35、AC09。 |
| T33 | AC77–95 | 局部 | AC88 原装 Linux/amd64 CLI 抓包比对通过，AC95 两种路由前缀的编码 ID 矩阵经实际 Gin 和私有 PG17 三轮通过。AC89 的媒体槽异常矩阵已由新增具名用例与既有归属、资格和结算回归联验。AC84 补齐失败正文分类和恢复，AC92 核对只读连接测试与独立配额 GET，生产构建 Chromium 四组实点通过。卡片还要求回归原任务既有验收。T20 的 AC38 预发手工 OAuth 和 T21 的 AC41 真实供应商四模式超出当前离线范围，保留待验。分条证据见 [T33 条款对照](#t33-条款对照)。 [前端可访问性报告](evidence/V06_FRONTEND_ACCESSIBILITY_REPORT.md) 修复 BaseDialog Tab 焦点逃逸与创建账号向导切换步骤时焦点丢失两处缺陷，新增两个 spec。浏览器侧 328 条断言覆盖 12 个配置（zh/en × 明暗 × 1280×900、390×844 × 100%/200%），consoleErrors 为 0，仅 Chromium。Vitest 229 文件 / 1326 用例全绿，`vue-tsc --noEmit` 无错误。 |

## 归档验收用例

| 用例 ID | 关联需求 | 前置条件 | 步骤 | 预期结果 | 验证方式 |
|---|---|---|---|---|---|
| V06-AC03 | V06-R01 | 无 | 调度快照重建 | 桶覆盖所有有网关的平台，无 seedace、ollama 桶；重建耗时和 Redis 键数量记录在案 | `scheduler_snapshot_service` 单测 + 预发实测 |
| V06-AC11 | V06-R04 | 两个后端实例共用 Redis | 在实例 A 发起 Grok OAuth，回调打到实例 B | 授权成功 | `oauth_redis_fallback_test.go` + 预发手工 |
| V06-AC37 | V06-R12 | 生产库副本含全空限额行和有限额行 | 执行迁移 266 两遍；再按备份表回滚演练 | 只删全空行，有限额行不动；备份表行数等于删除数；第二遍无变化；回滚后行数还原；删除前后同一用户的额度判定结果一致 | 迁移集成测试 + 副本演练 |
| V06-AC38 | V06-R13 | Grok OAuth client 可分别配置/缺失；授权会话含固定 redirect | bare code/错 state/覆盖 redirect/空 token/proxy 查询失败；四入口 nil client；成功授权 | 非法交换拒绝且会话不被提前消费；四入口返回配置错误不 panic；state/redirect/空 token/proxy 均失败关闭；耗尽错误优先于 entitlement；成功路径正常（6d632eec4、769f1c2de） | oauth service/client 单测 + 预发手工 |
| V06-AC41 | V06-R14 | Grok 测试账号与真实测试上游 | 运行文本、图片、视频、搜索；视频 pending 后完成；检查路由与音频字段 | 四种 V06 模式返回真实结果和预览，视频轮询有界；data URL/upload URL 校验不放宽；TTS/STT/Realtime 无 V06 路由，Voice 归 V11（d0767eab9） | account_test_service/AccountTestModal specs + 预发 |
| V06-AC42 | V06-R14 | 账号分别处于 disabled/payment/rate/overload/manual cooldown；旧 token 有效/过期 | 手动连接测试与 quota 诊断；模拟 billing GET transport/502/503/504/401/403/429 和 POST | 手动只读路径可获 token/quota但不清冷却、不恢复调度；刷新失败仅有效旧 token 回退，过期给具体错误；billing GET 仅瞬态 100ms 后一次重试，其他状态/POST 不重试（4a97491be、d4e8ddb0c、c99e479bc） | token_provider/quota_service 状态码矩阵 |
| V06-AC43 | V06-R14 | Free 账号有旧 forbidden；批量导入大量账号；媒体资格含 inconclusive/未观测 | 旧/同秒/更新主动成功探测、被动/失败/billing-only 探测；重复入队、队满、worker 完成/退出；检查资格矩阵 | 仅同秒或更新主动成功清 forbidden/verification/banned，其他结果不清；请求为 hi+stream+Accept；pending 上限 64，同账号不重复，完成/退出无残留，队满 debug；成功但不完整 `billing_inconclusive` eligible，明确 Free/forbidden 拒绝，未观测继续 probe/fail-closed（dd7a2b22f、962da308c、a77423066） | quota_fetcher/import_probe/eligibility specs + 压测 |
| V06-AC44 | V06-R14 | 桌面/移动端账号列表，部分账号用量失败 | 批量请求含重复/不存在 ID；快速翻页/筛选；成功后再加载 | API 去重、一次 GetByIDs、并发 6、逐项 errors；桌面合批且成功缓存 5 分钟，旧 token 响应被丢弃，失败项不缓存；移动端仍单独加载（7c62382d0） | account_usage_service_batch + AccountsView specs |
| V06-AC74 | V06-R14 | Grok 账号增量自动刷新，快照仅键序变化或实际内容变化；canonical/legacy tier 与空白套餐值 | 连续刷新同一账号，改变 billing/usage/quota 快照、JWT/Heavy 证据和无关字段；观察行身份与套餐徽章 | 实际 billing/usage 快照变化替换行并同步相关弹窗，纯键序变化不替换；canonical tier 非空时 legacy quota 不制造刷新差异；明确 JWT 档位优先、Heavy 证据与空白回退正确；OpenAI 刷新和移动端行为不回归；同一请求后续读取账号副本可见新配额，不引入共享指针（0ae151a23） | accountUsageRefresh/AccountsView specs + 浏览器 |
| V06-AC70 | V06-R12 | flusher 默认关闭/开启；多用户多平台、部分无 limit、损坏数据、FK、失败重入、管理端 reset/upsert、关库 | 运行旧路径对照、ticks/批上限/故障注入/final flush；观察指标与 ALERT | 关闭时无定时器，使用旧直写。开启时仅采集已配置限额的记录，每批最多 6000 条。按 Redis journal 顺序落库，绝对值快照与 PostgreSQL cursor 同事务提交，提交后才 ACK。失败保留日志并告警，重放跳过已提交事件，损坏项跳过且告警。用 `flush_error`、`flush_invalid`、`flush_backlog`、`capture_uncertain` 观察失败、损坏、积压与采集结果不明。管理端缓存失效失败告警，关库前有界排空。副本演练验证启用、恢复、排空及回滚（上游 `f7f5e3383`，本地 `f932e5c67`） | flusher 单测/集成/故障注入 + 副本演练 |
| V06-AC77 | V06-R04、R15 | 合成普通/WS 错误和 compact 流；序号分配失败 | 检查 0 序号、output-item/completed 与错误输出 | 0 显式存在，compact 严格 0,1,2,...，分配失败不产出无效事件（08798707） | sequence/compact/WS specs |
| V06-AC78 | V06-R04 | 模型级 Free block、spending-limit、sticky 与异步目录观测 | 测 TTL 20m/2h/6h、已有更长 block、兄弟模型、到期或手动清除、账期结束和缺失账期、历史标记刷新与 6h/15s 观测 | 不缩短已有 block，sticky 按请求模型隔离。spending-limit 按未来账期结束时间恢复，缺失时 10m 探测。成功刷新清历史软标记。观测超时或过期不污染配额（`2413441b5`、`165b07290`、`a397724f6`、`cec922d33`） | free-block/refresh/observation specs |
| V06-AC79 | V06-R04 | access/ID token 含各 numeric tier、别名、缺 claim、陈旧快照 | 刷新并查看 UI/媒体/cache/调度判定 | 仅 access claim 权威，缺 claim 保留，snake_case 规范化；ID token 无效；软门禁仍只显式 free（bb9e7428） | xai JWT/tier/cache/gate specs |
| V06-AC80 | V06-R04、R17 | image 200 空/非空；pending store 临时/永久失败，有无正 duration | 生成/编辑图片并查询视频；观察换号、claim、usage | 空图 502 换号且不计费；pending load 先重试再 claim，缺状态无 duration 失败关闭且不耗 claim，有 duration 仅按明示风险结算；成功仅一次（e8606315、e01ce90d） | media integrity/pending billing specs |
| V06-AC81 | V06-R04、R13 | Redis 正常/写失败/remote miss/重放；SSO legacy/consent | 跨实例回调，验证前后消费；检查 header/cookie | 仅写失败允许进程回退，remote miss 不复活；校验后 exchange 前一次消费；consent 派生 Origin/Referer且不入 cookie，自定义头仅初始请求（25d2b03e、54810f8c） | OAuth session/SSO consent 集成 specs |
| V06-AC82 | V06-R04、R07 | 并发 cache miss/stale；搜索+token 价/search-only；TTL 0 与缓存年龄 | 并发请求、故障定价、检查 sweeper/审计 | miss 刷新 coalesce；token 价失败不被搜索附加费掩盖，search-only 正常；TTL<=0 不 sweep，阈值 max(20×TTL,5m)；/web_search 内容审计（7eb13107、07b46e93） | cache/search/moderation specs |
| V06-AC83 | V06-R10 | 裸/data/models 数组及所有非法形状；含秘密/query endpoint；交错 attempt | 同步、合并、重复 merge、读 legacy | parser 严格接受/拒绝；显示无秘密而指纹区分 query+账号；旧/等时不覆盖，新失败保留成功 models/scope，幂等（6202da0f） | catalog parser/merge/fingerprint specs |
| V06-AC84 | V06-R14 | 手动 Responses probe、reset、各建号入口、陈旧/新鲜 quota；非成功 account-test body | 检查请求、实际模型、调度、UI、队列与 body restore | probe 固定模型/`.`/1/store false/20s，Reset 501；自动并发 3/上游 25s 不含排队、每账号一次且不回滚；只新鲜快照暂停；body 读后恢复，长 temporary-unsched 不缩短（0d286421、1a0a6ea9、a1b5c75c、8399a304） | probe/create/scheduler/UI specs |
| V06-AC85 | V06-R04、R08、R14 | 池模式 401/402/403/429/5xx；付费/Free 用量探测与 billing 429；无关编辑 | 检查调度、用量窗口、模型探测、受管快照 | 池模式均不默认临时停调，429 仅观测；billing-only 不耗模型探测，部分窗口保留，429 不停调度，singleflight；无关编辑保留 billing 快照（5c9629dd、c896cacf、d2ac6b2c） | pool/quota/account-update specs |
| V06-AC86 | V06-R08、R13、R17 | 独立视频倍率/媒体字段旧缓存/usage 过滤；header JSON import/copy；OAuth reason；原始 size | 改价后请求、筛选视频；非法/合法 JSON；模拟授权失败；生成图片 | 视频倍率独立、必要回源、usage 排除 legacy 图片行；非法导入不覆盖且反馈正确；OAuth 双语 reason 安全；原 size 与规范化计费 tier 保留（4d702e32、22158140、b480545c） | pricing/UI/i18n/media metadata specs |
| V06-AC87 | V06-R15、R16、R17 | 委托 agent_message、cache 稳定前缀、无锚/model-only、无图 video-1.5、四图源图 | 检查最终上游 body/cache 与拒绝路径 | 委托仅按 input_text/text/plain encrypted_content 保序提取且不解密；前缀含 tools/instructions/system/developer 排除对话内容，无锚不产共享 model-only 身份；无图保留 video-1.5，源图最多三张（522f1fb9、d8a07e91、165b0729） | protocol/cache/media specs |
| V06-AC88 | V06-R13、R14、R19 | OAuth 正/零/负并发；CLI 版本 1.0.46/1.0.13/非法/低版本；各调用方 | 保存调度配置并检查上游头与 UA | 非正数默认 1，显式正并发保留且无 unsafe override；CLI 版本单一来源且默认 1.0.46、最低 1.0.13，非法/低版本安全回退，api.x.ai 不改写（44f502ba、2b462b07、b74cb7891、fdce5b8d0） | OAuth concurrency/config/http specs |
| V06-AC89 | V06-R04、R05、R17 | 视频 done 无 URL、URL-only、pending/failed、重复 poll/download；无归属查询；槽错误/取消/panic/换号/等待 | 检查结算、claim、归属、槽计数和 sticky | 仅官方 done+非空 URL 首次结算，duration/model/create-time 顶层解析；失败/无时长失败关闭；owner 才可查，槽恰好释放一次且 DB 归属 TTL 不变（21d0905c、b97a798e） | media lifecycle/slot/binding specs |
| V06-AC90 | V06-R04、R14 | 媒体资格 true/false/auto；generation/status；403、billing probe 失败、部分/畸形/未观测证据 | 生成/查状态/清 override，观察路由、持久证据和候选 | generation 与 status 分离；true 覆盖陈旧 403、false 禁止、auto 清 override；失败 probe 保留双窗口，partial/malformed fail-closed，完全未观测才 probe，无候选 503（8bc0a277） | media eligibility/probe/scheduling specs |
| V06-AC91 | V06-R04、R15、R19 | 池 entitlement 403、405、temporary-unsched；纯工具/互补/native/function/custom 搜索；billing 7d/30d | 检查换号/冷却、上游工具、JSON/SSE 去重、UA 与阈值 | entitlement 换号但无默认持久冷却，405 不恢复 30 分钟整账号停调；互补搜索只加一次，等价调用按 ID 去重，纯客户端工具不注入；7d/30d 不进阈值（4d13925c、146b8b66、7043982a、ccf7ba3b） | error/native-search/quota specs |
| V06-AC92 | V06-R04、R07、R15、R19 | Messages/Chat/Responses-WS、账号测试、各入口无账号；Composer 视觉与两次 usage | 检查 transform、bridge、错误平台、模型 aliases、Build 描述和计费 | 三入口分别正确，WS 固定 HTTP/SSE，Messages 不走 Codex OAuth transform；文本账号测试经 Responses 使用账号 mapping 和 proxy，成功配额头与失败分类均不写配额快照或调度状态。配额诊断由只读 GET 提供，aliases 排序；错误按解析平台。Composer 每图一次 Build 描述且两次上游 usage 相加，失败不伪造成功（4a7148e2、8a22dc73、c34db70a） | protocol/account-test/composer specs |
| V06-AC93 | V06-R04、R07、R13、R15、R17 | SSO operator-key import、重复相同搜索、STT 边界、视频 auth cache、claim overflow；previous response/message ID；ReAuth 密码/RT；legacy 4.5/自定义/空白 | 检查秘密、独立计费、时长、缓存版本、释放；cache seed/优先级；授权默认值；启动迁移 | 秘密仍清洗，独立搜索各自计费，STT 不低报；视频价入 auth cache，失败/overflow 释放 durable claim。仅合法 previous response ID 最后 seed；ReAuth 不预载密码/覆盖输入；启动只迁移精确 4.5，失败仅告警（7a814682、e12e0dc1、f7145c75） | mixed regression/migration specs |
| V06-AC94 | V06-R08、R15 | 工具含合法 function/custom/web/x、external_web_access、空/悬空 choice；真实上游金额/分组族/flat/渠道/默认/0/缺价及陈旧分组 | 检查最终上游 body 与 Grok/Seedance 计费 | 仅支持工具保留且尽量原样，非法/空 choice 清除，其他平台不变；真实金额优先，回退顺序确定，0 合法、缺价失败，新鲜分组重载有效且 Seedance 不变（438510d2、43391de9） | protocol sanitizer/pricing fallback specs |

## 归档任务定义

### V06-T20 OAuth/SSO 安全、能力发现与共享授权 UI
- 关联需求：V06-R13
- 类型：后端 / 前端 / i18n
- 依赖：V06-T06、V06-T07
- 工作量：L
- 上游参考：370bdcf69、0a28c99aa、9b7ea3aab、d0930c4bd、6d632eec4、769f1c2de、a3aae134e、e549931cf、eb2b8632d、ff4bb3bd2、e8e360c80、6c441637、91f5b006、f29ccc7d
- 改动文件：`pkg/xai/oauth.go`、`sso_device.go`，`repository/grok_oauth_client.go`，`service/grok_oauth_service.go`、`token_refresh_service.go`，`handler/admin/grok_oauth_handler.go`、`routes/admin.go`；前端 useGrokOAuth、OAuthAuthorizationFlow、Create/ReAuth、HeaderOverrideEditor 与 locales。
- 实施步骤：先加四入口 nil client/state/redirect/空 token/proxy 错误守卫和 CookieJar/16KiB/HTTPS 域限制；再实现默认关闭的 capabilities、密码/SSO 授权与秘密清洗，最终隐藏密码 UI；最后统一 header 编辑器、120 秒超时、base URL ForceQuery、条件清 needs-reauth 和 locale 编译。
- 完成条件：通过 V06-AC38、AC39、AC40、AC95；密码/raw SSO 不出现在 credentials、响应或日志，密码入口默认不可见。
- 风险与注意：不能因批量密码建号提交而覆盖后续默认禁用/隐藏；安全回归只验证隔离和拒绝，不写攻击载荷。

### V06-T21 账号多模态测试、探测、批量用量与导入队列
- 关联需求：V06-R14
- 类型：后端 / 前端
- 依赖：V06-T08、V06-T15
- 工作量：L
- 上游参考：d0767eab9、4a97491be、c99e479bc、dd7a2b22f、d4e8ddb0c、962da308c、7c62382d0、0ae151a23
- 改动文件：account_test_service、grok_token_provider、grok_quota_service/fetcher、account_usage_service，admin account/grok_import_probe handlers 和 routes；AccountTestModal、AccountUsageCell、AccountsView、`utils/accountUsageRefresh.ts`。
- 实施步骤：实现 text/image/video/search 测试 opts 和预览，Voice 仅保留类型边界；实现 manual token/quota 只读例外、billing GET 单次重试、主动探测时间戳清 forbidden 和 `billing_inconclusive` eligible/未观测 fail-closed 矩阵（`a77423066`）；队列 64+去重；批量 API 一次加载/并发 6/逐项错误，桌面合批缓存和最新 token，移动端单载；补 Grok 确定性快照刷新键、行替换和套餐非空白证据优先级；当前请求副本同步更新 Extra 投影。
- 完成条件：通过 V06-AC41、AC42、AC43、AC44、AC74、AC95。
- 风险与注意：测试/诊断不能恢复调度；不得注册 Voice 路由；批量部分失败不能污染成功缓存。

### V06-T29 可选用户平台配额 Redis 快照 flusher
- 关联需求：V06-R12
- 类型：后端
- 依赖：V06-T19
- 工作量：L
- 上游参考：`f7f5e3383`。本地方案：`f932e5c67` 有序配额 journal。
- 改动文件：flusher/port、Redis journal、PostgreSQL 配额仓储与 cursor、billing cache、wire、配置示例和迁移 279。
- 实施步骤：验证关闭时旧直写、限额守卫及批上限。注入 Redis 和 PostgreSQL 故障，覆盖提交前失败、提交后 ACK 失败、重放、管理端缓存失效告警及有界停机。再做副本恢复演练。
- 完成条件：通过 V06-AC70。配置示例完整，关闭时无定时器且使用旧直写。
- 风险与注意：采集结果不明、Redis 持久化丢失、独立恢复 Redis 或 PostgreSQL、投影失效后的短期读取滞后均按部署手册处理。

### V06-T19 用户平台限额只存已配置记录、哨兵缓存与迁移 266
- 关联需求：V06-R12
- 类型：后端 / 前端 / i18n / 迁移
- 依赖：V06-T03、V06-T04
- 工作量：M
- 上游参考：4a4b50d80、06fca6627，上游迁移 238
- 改动文件：
  - `backend/internal/repository/user_platform_quota_repo.go`：`HasAnyLimit`、`configuredRecords`、`BulkInsertInitial`、`UpsertForUser`（冲突 COALESCE，清空软删）、`IncrementUsageWithReset`（无行返回 nil）、`BatchSnapshotUsage`（UPDATE FROM VALUES）。
  - `backend/internal/service/auth_service.go`、`setting_service.go`：只预填有限额的平台。
  - `backend/internal/handler/admin/user_handler.go`：跳过无限额条目、日志 `submitted_count`、保存和重置后失效缓存。
  - `backend/internal/service/billing_cache_service.go`、`backend/internal/config/config.go`、`deploy/config.example.yaml`：哨兵缓存与 `billing.user_platform_quota_sentinel_ttl_seconds`。
  - `backend/migrations/266_prune_unconfigured_user_platform_quotas.sql`。
  - 前端 `UserPlatformQuotaModal.vue`、`UserDashboardStats.vue`，中英文 `admin/overview.ts`、`settings.ts`，对应 specs。
- 实施步骤：
  1. 先改仓储与服务，补单测，确认注册、保存、清空、重设四条路径。
  2. 加哨兵缓存和配置键，核对所有写额度的入口都失效缓存。
  3. 写迁移 266（先备份后删除），在生产库副本演练并记录耗时。
  4. 改弹窗置灰与仪表盘并集卡片，补中英文文案；桌面与窄屏、明暗色、中英文做浏览器验收。
  5. 修订本版 V06-AC06、AC09 的措辞已在验收文档完成，实现时按新措辞回归。
- 完成条件：通过 V06-AC32、V06-AC33、V06-AC34、V06-AC35、V06-AC36、V06-AC37。
- 风险与注意：哨兵让「无限额」缓存最长 1 小时，漏掉任何一个写额度入口的缓存失效都会放行超限；266 是数据删除，必须先备份；清空限额会丢弃已累计用量，管理端保存前应有明确提示或日志；财务和计费证据字段不受影响，回归时确认。

### V06-T02 硬编码平台列表改为清单派生
- 关联需求：V06-R01
- 类型：后端
- 依赖：V06-T01
- 工作量：M
- 上游参考：3b89cc08d，`service/domain_constants.go`、`scheduler_snapshot_service.go`、`model/error_passthrough_rule.go`、`server/routes/gateway.go`、`service/platform_list_test.go`
- 改动文件：
  - `backend/internal/service/domain_constants.go:52-75`：`AllowedQuotaPlatforms = domain.QuotaPlatformIDs()`。
  - `backend/internal/service/setting_service.go:5331-5350`：默认额度 map 用 `AllowedQuotaPlatforms` 生成（现在只有 5 个键，修正后 9 个）。
  - `backend/internal/service/scheduler_snapshot_service.go:484,786`：改为 `domain.PlatformIDsWhere(有网关)`。
  - `backend/internal/model/error_passthrough_rule.go:43`：`AllPlatforms()` 改派生。
  - `backend/internal/server/routes/gateway.go:41-45`、`service/account.go`（`IsOpenAICompatible`）：改 `domain.UsesOpenAIGateway`。
  - `backend/internal/service/platform_list_test.go`（新增）。
- 实施步骤：
  1. 逐处替换，每处保留原注释里的语义说明。
  2. 调度快照扩到 grok、kimi、zhipu、deepseek 后，确认 `rebuildBucketsForPlatform` 对这些平台的单/强制桶不报错。
  3. 测试派生列表和旧列表的差异，只允许在 2 的范围内新增。
- 完成条件：
  - 通过用例 V06-AC02、V06-AC03
- 风险与注意：调度快照桶数变多，启动重建时间要测一次。

### V06-T06 替换 pkg/xai
- 关联需求：V06-R04
- 类型：后端
- 依赖：V06-T05
- 工作量：M
- 上游参考：8e92c892b，`backend/internal/pkg/xai/*`（新增 `cli_identity.go`、`usage.go`、`oauth_redis_fallback_test.go`），54810f8c8
- 改动文件：
  - `backend/internal/pkg/xai/`：整目录替换为上游版本。
- 实施步骤：
  1. 拷目录，修 import。
  2. 确认 `models.go` 的跨客户端通配受运行时开关控制（T13 用）。
  3. 跑 `go test ./internal/pkg/xai/...`。
- 完成条件：
  - 通过用例 V06-AC11
- 风险与注意：CLI 版本号从 0.2.93 变为上游值；V02 已升级则无变化。

### V06-T16 测试移植与回归
- 关联需求：全部
- 类型：测试
- 依赖：V06-T01 至 V06-T15、V06-T18 至 V06-T34
- 工作量：M
- 上游参考：上游 71 个 Grok 测试文件；新增行为以 V06-T20 至 V06-T29 各自列出的 83 个提交为追溯输入
- 改动文件：
  - `backend/internal/**/grok*_test.go` 等，详见技术方案第 7 节。
- 实施步骤：
  1. 拷入上游测试，删掉依赖 composite、Voice、Seedance 原生协议的用例。
  2. 跑本地保留测试和回归清单。
- 完成条件：
  - 验收文档第 3 节回归用例全部通过
  - `go test ./...`、`pnpm test` 通过
- 风险与注意：上游测试数量多，被删的用例要列清单，不要静默跳过。

### V06-T17 发布演练与上线
- 关联需求：全部
- 类型：部署
- 依赖：V06-T16、V06-T18、V06-T19
- 工作量：S
- 上游参考：无
- 改动文件：无代码改动
- 实施步骤：
  1. 生产库副本跑 260–266，核对 263 写入的分组数、264 快照行数、seedace 分组价格不变、266 备份表行数等于删除行数。
  2. 通知运营：x_search 改分组计价、非 Grok 分组视频价被清、无限额平台不再有额度行；Grok 密码授权默认禁用且 UI 隐藏，配额 flusher 默认关闭；未知 Grok 文本模型按最终 4.6 价卡回退。
  3. 上线后按验收文档第 5 节观察。
- 完成条件：
  - 验收文档第 4 节清单全部打勾
- 风险与注意：认证缓存版本升级会让所有 Key 重建缓存一次，避开高峰发布。

### V06-T33 既有 Grok 语义审计补充回归
- 关联需求：V06-R04、V06-R07、V06-R08、V06-R10、V06-R13、V06-R14、V06-R15、V06-R16、V06-R17、V06-R19
- 类型：后端 / 前端 / i18n / 测试
- 依赖：V06-T08、V06-T09、V06-T10、V06-T11、V06-T12、V06-T20、V06-T21、V06-T22、V06-T24、V06-T25、V06-T27、V06-T28
- 工作量：L
- 上游参考：08798707、2413441b、bb9e7428、e8606315、e01ce90d、25d2b03e、54810f8c、7eb13107、07b46e93、6202da0f、0d286421、1a0a6ea9、a1b5c75c、b480545c、5c9629dd、c896cacf、d2ac6b2c、22158140、3ae94df7、2c8836e4、4d702e32、dfca6246、522f1fb9、d8a07e91、165b0729、8399a304、720db898、b74cb789、44f502ba、21d0905c、b97a798e、8bc0a277、4d13925c、146b8b66、7043982a、ccf7ba3b、4a7148e2、8a22dc73、7a814682、c34db70a、e12e0dc1、f7145c75、438510d2、43391de9。
- 改动文件：上述任务既有 Grok 后端/前端文件，不新增平台、迁移或 Voice 路由。
- 实施步骤：按 PRD「本轮语义审计补充的既有需求边界」和技术方案 3.24 逐项补齐；优先处理空媒体/未计费失败、未知视频族与池模式状态矩阵，再补 OAuth/探测/JWT/cache/catalog 与 UI。旧提交中被后续撤销的并发强制、video-1.5 自动降级等不恢复。
- 完成条件：通过 V06-AC77–AC95，并回归原任务既有验收；不声称本轮文档补账等于功能实现。
- 风险与注意：保留表权威视频归属、默认关闭跨客户端映射、Free 500k/95%、本地价卡、财务账本和 CAS 语义；不得用整体替换破坏本地定制。
