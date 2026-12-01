# T17/T19 Preflight Evidence Spot Audit

**Date:** 2026-11-28 · **Role:** review sub-agent · **Scope:** narrow, local, read-only
**Workspace:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
No migration SQL edited, no F1 decision taken, no existing report or shared manifest touched.
Verified only: ordering/dependencies, the zero-price predicate and its documented behaviour, whether
the supplemental preflight query detects skipped zero/malformed values, and code fact vs owner decision.

## 1. Migration set and ordering — PASS

Read (13): `260_drop_platform_check_constraints.sql`, `261_group_video_model_prices.sql`,
`262_group_search_price_per_1k.sql`, `263_backfill_group_search_price_from_x_search_setting.sql`,
`264_clear_non_grok_video_generation_config.sql`, `265_grok_cross_client_model_map_default_off.sql`,
`266_prune_unconfigured_user_platform_quotas.sql`, `267_grok_video_task_billing_snapshot.sql`,
`268_grok_video_first_completion.sql`, `279_user_platform_quota_journal.sql`,
`280_group_models_list_config.sql`, `281_group_duplicate_operation_id.sql`,
`282_group_web_search_price_per_call.sql`.

- Prefixes are zero-padded and the runner sorts lexicographically before applying
  (`internal/repository/migrations_runner.go:149-155`); order is deterministic.
- `269`–`278` do not exist — a gap, not a collision. No duplicate prefix in the 260–282 range, no `_notx`.
- `262 → 263`: 263 writes `groups.search_price_per_1k`, created only by 262. Satisfied by ordering.
- `261 → 264`: 264 reads and nulls `video_model_prices`, created by 261. Satisfied.
- `260` drops `user_platform_quotas_platform_check` with `IF EXISTS`; safe if 214 never ran.
- `266`/`279` both touch `user_platform_quotas`; 266's 15-column copy list predates the 279
  `*_reset_at` columns and 266 runs first, so the list is correct today. Reordering would break it,
  and the rollback template depends on that list.
- Caveat: `v06_migrations_ledger_test.go` pins the exact set via `f >= "260_" && f < "283_"`, so any
  future file inside that range fails the ledger test until added. The `269`–`278` gap is the likely
  collision point.

## 2. Zero-price predicate and documented behaviour — behaviour real, documentation partial

Code fact (263 line 10): `WHERE legacy.price > 0 AND legacy.price < 1000000000000`. The CTE regex
`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$` accepts `0`, `0.00`, `0.000`; the CASE yields `0`; `0 > 0`
is false, so those rows are never backfilled and stay `NULL`. Established by reading, not execution.

Documentation:
- 263's own comment documents only the CASE/malformed guard. It says nothing about zero.
- 262's column comment says `NULL uses the default, zero is free` — the contract treats zero as
  meaningful and writable, yet 263 can never produce it. The two files' semantics do not line up and
  no comment records which was intended.
- `release-preflight-and-rollback.md` §1 row 263 records the open interval `(0, 1e12)`, so
  zero-excluded is stated there as fact; the consequence (legacy zero → `NULL` → default per-1k) is not.
- The setting is **global** (one `settings` row), so this is all-or-nothing for every active Grok
  group, not per-group. The reports' phrasing "groups configured with `x_search_price_per_request = 0`"
  implies per-group configuration that does not exist.

## 3. Supplemental preflight query — does not do what it claims

Its regex is byte-identical to 263's, so it classifies the setting value correctly. Four defects:

1. **Missing and malformed conflated.** Absent row and regex failure both yield `malformed_or_missing`
   — different causes, different remediation.
2. **The affected-group count is wrong for the case it decides.**
   `affected_grok_groups_with_null_after_migration_263` filters `search_price_per_1k IS NULL` on the
   pre-migration table, where every active Grok group is NULL by default. It never subtracts the groups
   263 will fill, so with a positive setting it reports all Grok groups as affected. It equals the true
   residual only in the zero/malformed branch — the one it cannot distinguish from missing.
3. **Not runnable in the window it targets.** It references `groups.search_price_per_1k` directly;
   before 262 that column does not exist and the query errors. §2.2b uses
   `to_jsonb(g)->>'search_price_per_1k' IS NULL` for exactly this window. The supplemental query must run
   after the DDL it is meant to precede.
4. **No group identities.** It returns one aggregate row, while the same document's ops checklist
   requires "review affected groups and their customers". Minor: `LIMIT 1` without `ORDER BY` is
   nondeterministic if the key ever holds more than one row.

Net: it detects which class the setting falls into; it does not detect which groups are skipped, and
its headline count misleads in the positive-price case.

## 4. Code fact vs owner decision — partly separated

Separated correctly: both reports frame Option A / Option B as an ops decision, and
`IMPLEMENTATION_VERIFICATION` §6–§7 say no code fix is needed and the choice is operational. The decision
stays open, as required.

Not separated:
- "**Predicate: Intentionally excludes zero values**" (§6) is an inference. No comment, spec or commit
  here asserts that intent, and 262's column comment points the other way.
- The v0.3.17 table column ("Access **denied** (403)", "read for access gating only") cannot be verified
  in this checkout. HEAD carries v06 code; the only trace is the deprecation note at
  `internal/service/domain_constants.go:133`. Present it as external/recalled evidence.
- **Test evidence overstated.** `TestMigration263PredicateChangeOptions` is log-only — `t.Logf`, no
  assertions — and passes regardless of the SQL. `TestMigration263ZeroPricePredicateLogic` is skipped
  (reads `./migrations/`, which does not resolve from the package dir), and if it ran it sets
  `predicateResult = tc.predicateMatches`, asserting the expected value against itself; it cannot fail.
  Calling this "✅ Migration 263 Test Execution" claims evidence the tests do not provide.
- "zero/malformed/missing → `NULL` → billed at default" is a valid code-path inference
  (`newGrokSearchQuote`, default 5 per 1k) but that path was not executed here.

## 5. Offline command — one run, exact result

OS-level network denial (`sandbox-exec`, profile `(deny network*)`), `GOPROXY=off`, cwd `backend/`:

```
go test ./migrations/ -run 'TestMigration263|TestV06MigrationLedgerAndReleaseDocConsistency' -v -count=1
```

```
--- PASS: TestV06MigrationLedgerAndReleaseDocConsistency (0.00s)
--- SKIP: TestMigration263ZeroPricePredicateLogic   (file not found: ./migrations/...)
--- PASS: TestMigration263PredicateChangeOptions
    --- PASS: .../Option_A_Current_Behavior_Zero_Skipped
    --- PASS: .../Option_B_Preserve_Zero_Price_Free
PASS
ok  github.com/Wei-Shaw/sub2api/migrations  0.663s
exit 0
```

The ledger/doc-consistency test is real evidence and passes. The two 263 tests are not evidence
(one skips, one asserts nothing — §4).

## 6. Still open

Production replica rehearsal, lock behaviour, WAL/disk growth, migration timing, operations sign-off.
Nothing here closes any of them or substitutes for running §2.2 against a read-only replica.

**Verdict:** ordering and dependency claims hold. The zero-price behaviour is real as described, but its
documentation is thinner than the reports imply. The supplemental preflight query needs rework before it
can be relied on and must not be cited as detecting skipped groups. F1 remains an owner decision, untouched.
