# T17/T19 证据边界抽检（2026-11-29，只读）

**范围**：离线 predicate model/test、真实 PostgreSQL UPDATE、真实副本 preflight、迁移复演是否被清楚区分；零价行为是否被误写成已有 owner 决策。
**方法**：静态阅读 `T17_PREFLIGHT_QUERY_SPOT_AUDIT_2026-11-28.md`、`backend/migrations/v06_t17_t19_migration_263_predicate_semantics_offline_test.go`、`backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql` 及 T17/T19 报告；另用 `git show v0.3.17` 核对旧版基线。未执行 SQL/测试，未联网、未接触数据库，未改 migration、共享 status/release/task-evidence，未选 F1 选项。

## 结论

新离线测试与副本 handoff 的边界写得清楚；11-28 的实现系列报告没有同等清楚，且旧版基线有事实错误。F1 在文字上仍开放，但 "Recommended"/"intentional" 的写法实质上暗示零价已按现状接受。未发现任何报告声称 owner 已正式拍板，因此属于“暗示”而非“冒称”。

## 1. 离线 predicate model 与真实 UPDATE

- `v06_t17_t19_migration_263_predicate_semantics_offline_test.go:4-23` 明确：不执行 SQL、不连库、F1 仍开放、只钉住当前行为。正确。
- 模型覆盖：从 SQL 解析两个 `legacy.price` 比较与 btrim 守卫，用 big.Rat 复现 `*1000` 和 NULL/UNKNOWN；17 个用例含 `0`、`0.00`、上限。范围限于 predicate。
- 未建模：`ROUND(...,8)`、`g.platform`/`deleted_at`/列 `IS NULL` 守卫、UPDATE 是否真的发生、事务与锁。引用时不能把它说成“263 更新语义已验证”。
- 残留假设：Go RE2 与 PostgreSQL ARE 在该正则上等价，只是论证，未执行。
- 该文件 `git status` 为未跟踪，`grep` 未见任何报告引用，也无运行记录；目前未进入证据链。
- 报告仍在把旧测试当执行证据：`T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md:193-204` 的 “✅ Migration 263 Test Execution” 实际是只 `t.Logf` 的 `TestMigration263PredicateChangeOptions`；`TestMigration263ZeroPricePredicateLogic` 被跳过，且 `:106` 用期望值给自己赋值。11-28 spot audit 已指出，但未修正。

## 2. 真实 PG 执行 / 副本 preflight / 复演

- 真实 PG 证据存在，但来自别的记录：`docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/task-evidence.md:81`（隔离 PG17 执行 261–264 实际文件与发布文档 SQL，263 回填 `12.34567890`）和 `:370`（隔离库 259→272 升级复演）。二者都不是生产副本，也未覆盖零价。
- T17/T19 报告系列本身只有静态阅读 + Go 模型，未引用上述 PG 记录；因此 `IMPLEMENTATION_VERIFICATION:114` 的 “CONFIRMED ACCURATE AND REAL” 与 `INVESTIGATION_COMPLETE_INDEX:291` 的 “all findings verified” 描述的是阅读结论，不是执行结论。
- 正确分离存在：`T17_T19_REPLICA_READINESS_HANDOFF_review-subagent_2026-11-28.md` §3–4 与 `T17_T19_AUDIT_REPORT_2026-11-28.md` §8 明确列出副本/生产未做；应以它们为“开放项”的权威表述。

## 3. 零价决策与旧版基线

- 字面上仍开放：测试 `:20-23`、`T17_T19_PREFLIGHT_SPOT_AUDIT_2026-11-28.md` §4、`T17_T19_IMPLEMENTATION_SUBAGENT_HANDOFF_2026-11-28.md:129/225` 都写明未决。
- 但存在软默认：Option A 被标 “✅ (Recommended…)”（`T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md:20`、`IMPLEMENTATION_VERIFICATION:241`、`T17_T19_F1_F2_F3_FINAL_SUMMARY_2026-11-28.md:206`），predicate 被称 “intentional”（`IMPLEMENTATION_VERIFICATION:231`、`HANDOFF:48`）。没有任何 artifact 证明该意图；262 的列注释指向相反语义。建议删除推荐与意图断言。
- 旧版基线错误：`FINAL_SUMMARY:228-230` 称 v0.3.17 零价分组 “free”，`SUPPLEMENTAL:39-40` 称 “zero = free”。tag v0.3.17 的 `x_search.go:38-39` 对非正价直接 403，零价是“禁用”，不是免费。
- 同时 `IMPLEMENTATION_VERIFICATION:109` 的 “no per-request billing” 也不对：tag 的正价请求按固定单价计费（`openai_gateway_handler.go:444`、`openai_gateway_service.go:7526-7527`、`x_search_billing_service.go:34-43`）。真正变化只有“403 → 默认 $5/1k 计费”这一条，决策叙事应以它为准。
- F3 的 “not used for billing” 结论因此与 tag 相反；副本 handoff 曾把它列为 open，这一分歧应保留为未决，而不是 “CONFIRMED”。

## 4. 补充 preflight 查询

- 直接引用 `groups.search_price_per_1k` 在 262 前不可执行（42703），11-28 spot audit 已记。
- 新增问题：“add as §2.3” 与现有编号冲突——`release-preflight-and-rollback.md:105` 的 §2.3 已是 264 视频价检查，需另立编号。
- `SUPPLEMENTAL:88-90` 的计数仍统计全部活跃 Grok 分组，而非 263 实际跳过的分组，不能作为影响清单。

## 5. 建议修正（本次未改）

1. 将 2026-11-29 离线测试作为 predicate 钉住证据引用，并注明“未对 PostgreSQL 执行”；撤下 “263 Test Execution” 表述。
2. 每条结论标注证据类型：静态 / Go 模型 / 隔离 PG / 副本 / 生产。
3. 更正 v0.3.17 基线：正价=按次计费，零/畸形=403；没有免费层。
4. 删除 Option A 的 “Recommended” 与 “intentional”，只保留两个选项与后果。
5. 补充查询改用新编号，并修正计数口径。

**边界结论**：新测试与副本 handoff 区分清楚；11-28 实现系列把“阅读/模型”与“真实执行”混在一起，并以错误的旧版基线暗示零价现状可接受。本次只读，未修改任何文件。
