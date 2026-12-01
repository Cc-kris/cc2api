# AC100 真库联验（归档摘要）

来源：`.v06-ac100/PG-REPORT.md`（exclude temp-artifact，不入库）
原始 sha256：见 [evidence-manifest.sha256](./evidence-manifest.sha256)
日期：2026-11-27 ｜ 代码基线：工作区未提交（`feat/v06-on-v0317`）

## 目的

补上 [acc100-offline-report.md](./acc100-offline-report.md)“未覆盖层”第 1 项：资格读写与 `jsonb_set` CAS
此前只有单测/假 API 证据。本轮用**真实 Gin 路由 + 真实 admin service + 真实 PostgreSQL 17**覆盖
三态读回、仅资格键修改、与其他 `extra` 写并发、软删除/非 OAuth 拒绝。页面矩阵沿用离线报告的 32/32，未重跑。

## 环境（合成、离线）

- 私有 PG 17 集群：`listen_addresses=''`，仅 Unix socket（`<private-tmp>/v06-t08-pg.<rand>/sock`），
  库 `ac100_fixture`，角色 `fixture`；与本机主会话的 `ac75_fixture` 隔离。
- 系统层禁网：`sandbox-exec -f .v06-ac100/pg/deny-net.sb`，profile `(deny network*)` + 只放行该 socket
  的 `.s.PGSQL.5432`。
- 禁网证明（`deny-net-proof.log`）：同一 profile 下 `curl https://example.com` → rc=6（DNS 失败），
  `nc 1.1.1.1:443` → rc=1，`psql -h <socket>` → rc=0。
- 全部为合成账号（`synthetic-ac100-*`），无外部网络、无真实供应商/生产/凭据。

## 新增文件（原目录，不入库）

| 文件 | 作用 |
| --- | --- |
| `.v06-ac100/pg/ac100_grok_media_eligibility_pg_integration_test.go` | 5 个 `TestAC100*`，`//go:build integration`，`package admin_test` |
| `.v06-ac100/pg/overlay.json` | `go test -overlay` 把上述文件映射进 `internal/handler/admin`，不入树；CI 不会因缺私有环境变量失败 |
| `.v06-ac100/pg/deny-net.sb` | 禁网 profile |
| `.v06-ac100/pg/{pg-test,unit-handler,unit-service,deny-net-proof}.log` | 原始输出 |

## 运行

```
cd backend
AC100_PG_SOCKET_DIR=<private-tmp>/v06-t08-pg.<rand>/sock \
sandbox-exec -f ../.v06-ac100/pg/deny-net.sb \
go test -overlay ../.v06-ac100/pg/overlay.json -tags=integration \
  ./internal/handler/admin -run 'TestAC100' -count=1 -race -v
```

结果：`ok github.com/Wei-Shaw/sub2api/internal/handler/admin 3.252s`，**5/5 PASS（`-race`）**，
共 132 条断言。

## 覆盖矩阵

### 1. 三态读回（`TestAC100GinAdminEligibilityThreeStateRoundTrip`）

真实 `gin.Engine` 挂 `GET/PUT /accounts/:id/grok-media-eligibility`，adminService/repository 全真：

- `auto`：无 `grok_media_eligible` 键 → `mode=auto`、`eligible=false`、`reason=billing_unobserved`。
- `PUT {"mode":"enabled"}` → 200，DB 该键 `true`；`PUT {"mode":"disabled"}` → 200，键 `false`。
- `PUT {"mode":"auto"}` → 键被删除（`jsonb - key`），回到 `billing_unobserved`；再 PUT auto 幂等。
- 每次成功写后另走一次真实 GET，确认持久化读回一致。
- **仅资格键修改**：每次写前后 `(extra - 'grok_media_eligible')::text` 完全一致；以
  `md5(to_jsonb(a) - 'extra' - 'updated_at')` 行指纹确认其他列零变化。
- **outbox**：`repo.Create` 先产生 1 条 `account_changed`；每次 PUT 恰好 +1（共 4 次），GET 不新增。

### 2. 拒绝面（`TestAC100GinAdminEligibilityRejectsInvalidAccounts`）

- `{"mode":"force"}` → 400 `GROK_MEDIA_ELIGIBILITY_INVALID_MODE`；`{}` → 400 `mode is required`。
- Grok **API Key** 与非 Grok OAuth（OpenAI OAuth）→ 400 `GROK_MEDIA_ELIGIBILITY_UNSUPPORTED_ACCOUNT`，
  extra/outbox 不变。
- 软删除的 Grok OAuth → GET/PUT 均 404 `ACCOUNT_NOT_FOUND`，行 extra 保持删除前状态、outbox 不增。
- 不存在 id → 404；`id<=0` → 400 `INVALID_ACCOUNT_ID`。
- 以上拒绝均验证未写入资格键、未写其他列、未新增 outbox。

### 3. 与其他 extra 写并发（`TestAC100EligibilityCASConcurrentOtherExtraWrites`）

- 24 轮并发：每轮一条 CAS（enabled/disabled 交替）与一条 `UpdateExtra`（唯一键 `phase1_extra_XX`）
  同时打同一行。断言无丢失键、`stable_marker` 保留、资格键仍为 `bool`、CAS 每轮 `applied=true`、
  outbox ≥ 1+24。
- 第二阶段 24 轮：`nil`（auto 清除）与 `UpdateExtra` 并发；清除后资格键不存在、两阶段 48 个独立键全保留。

### 4. service 契约与时间戳

- `adminService.UpdateGrokMediaEligibility` enabled → 快照 `Extra[key]=true`，DB 同步，其他键不变；`nil` → 键移除。
- Grok API Key → `service.ErrAccountNotFound`，extra/outbox 不变（CAS 0 行）；软删除行两个读接口均 `ErrAccountNotFound`。
- 成功 CAS 后 `updated_at` 不回退；对不存在 id 的失败写不影响既有行时间戳。

## 关于「过期」的契约判定

`expires_at` 是调度字段，资格路由**不做** `expires_at` 判断；可写集合由“Grok 平台 + OAuth + 未软删除”
界定（CAS 的 `deleted_at IS NULL` + ent 软删除读）。因此本轮「过期或失效」按软删除/不存在行验证；
若产品要给资格路由加时间失效，需先补契约与实现，再补用例。

## 与既有覆盖的边界

- 仓储级 CAS/outbox 已有 in-tree 集成用例
  `internal/repository/account_repo_grok_recovery_integration_test.go:86`（testcontainers 依赖 Docker + Redis，
  与本环境 OS 禁网冲突），本轮从 Gin→service→PG 全链路验证同一 SQL。
- handler 单测（假 service）已覆盖三态/非法 mode/API Key/写次数；本轮新增真实持久化与并发。

## 回归（同一禁网 profile）

- `go test -tags=unit ./internal/handler/admin -run 'GrokMedia'` → PASS
- `go test -tags=unit ./internal/service -run 'GrokMedia|AC12'` → PASS

未触碰 Ops、台账、`docs/upstream-sync/**`、迁移、生产配置；未 commit/push/deploy。
