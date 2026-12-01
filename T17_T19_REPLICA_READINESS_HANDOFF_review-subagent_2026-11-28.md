# T17/T19 production-replica readiness handoff (review sub-agent, read-only)

- Worktree: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`, HEAD `604dea1f1` (uncommitted changes present, not reviewed here).
- Scope: migrations 260–268, 279–282, rollback templates, offline evidence, and the 262/263/264/266 dependency chain.
- Constraints followed: no production or real DB, no network or credentials, no Docker, no commit/push/tag/reset/clean, no edits to shared manifest, status, evidence or other workers' files.

## 1. Local proof (verified in this session)

| Claim | Evidence |
|---|---|
| 13 V06 migration files present, 260–268 and 279–282 | `ls backend/migrations`; 272 SQL files total, 269–278 absent as documented |
| Forward migrations use the normal transactional path (no `_notx`) | `internal/repository/migrations_runner.go:232–251` runs each non-`_notx` file in one `BeginTx`, records `schema_migrations` in the same tx |
| Dependency order 261 → 264 and 262 → 263 | 264 references `video_model_prices` (created in 261); 263 updates `search_price_per_1k` (created in 262) |
| Offline shape tests pass | Re-ran `go test ./migrations -run TestV06` in this session: all 5 PASS |
| Rollback templates in the release doc match the forward SQL | `TestV06RollbackTemplateShapeMatchesForwardMigrations` PASS; 266 15-column list matches the `RETURNING`/backup INSERT |

Not re-run here: secret-scan, full `go test ./...`, PG17 container apply, frontend suites. Those are recorded in `release-preflight-and-rollback.md` §0 and `release-gate-audit-2026-11-28.md`; I did not verify them.

## 2. Findings

**F1 (important, billing): legacy zero is dropped by 263.** Migration 263 has `WHERE legacy.price > 0`. A Grok group that inherited `x_search_price_per_request = 0` (free search) stays `search_price_per_1k = NULL`. On HEAD, NULL resolves to the $5/1k default (`internal/service/grok_search_pricing.go:56`), so those groups start charging after upgrade. Malformed or out-of-range legacy values are skipped the same way.

**F2 (important, preflight blind spot): query 2.2 misses F1.** The preview SQL in `release-preflight-and-rollback.md` §2.2 uses the same `price > 0` predicate, so it cannot list the zero-price population. Add a query that lists Grok groups with `search_price_per_1k IS NULL` when the legacy value is 0 or unparseable.

**F3 (open question): was the legacy setting read at runtime in v0.3.17?** `git grep` on tag `v0.3.17` finds the key only in `domain_constants.go` and `setting_service.go` (get/set/delete). I did not locate the runtime reader, so I cannot confirm whether v0.3.17 billed NULL groups at the legacy rate. Resolve this before deciding F1's fix.

**F4 (mixed-version window, unverified):** During a rolling deploy, old binaries still read `x_search_price_per_request` per request while new binaries use `search_price_per_1k`. Old writers omitting the new 262/282 columns is safe (nullable). Whether old binaries overwrite `groups` rows with full-row writes was not checked.

**F5 (timing, unmeasured):** Lock timeouts in §3 (`lock_timeout = '5s'`) are only in rollback templates. The forward runner does not set one; I did not confirm session timeouts for the forward run. 266 `DELETE` + `INSERT` runs in one transaction on `user_platform_quotas`. Its duration, WAL, and space are unmeasured.

**Nit:** `release-preflight-and-rollback.md` §3.3 claims old binaries "fail-open rebuild" missing rows. Not verified in this pass.

## 3. Required production / replica evidence (not done, cannot be done locally)

1. Read-only production queries §2.1–§2.6, with output archived.
2. Replica clone rehearsal: run 260–268 and 279–282 in order, rerun for idempotence, record each step's duration, lock waits, WAL generated, and free space. The §2.6 table is still all `TBD`.
3. 263 check: legacy value per group, including zero/malformed cases (F1, F2). Operations sign-off on each group's `search_price_per_1k`.
4. 264 check: backup row count equals cleared groups; `seedace`/`composite` values unchanged.
5. 266 check: `user_platform_quotas_backup_266` row count equals pre-check count; sequence max below bigint limit.
6. Old/new writer test on a two-version replica (F4).
7. Rollback drill on the replica for 260, 264, 266, with post-check results.
8. Redis journal: confirm `billing:upq:journal:v1` XLEN = 0 before enabling flusher (279).
9. Secret-scan approval: `release-preflight-and-rollback.md` §0.7 says no written approval for three Google OAuth values exists in the repo. Sign-off must not claim secret-scan approved.

## 4. Sign-off blockers

- F1/F2 decision and fix or accepted behavior change, recorded by the owner.
- Replica measurement table filled in (currently `TBD`).
- Secret-scan approval record.
- Post-release metric baselines from §5 of the release doc.

Local proof here covers migration shape, ordering, and transaction model only. It does not establish timing, space, lock behavior, or billing equivalence on real data.
