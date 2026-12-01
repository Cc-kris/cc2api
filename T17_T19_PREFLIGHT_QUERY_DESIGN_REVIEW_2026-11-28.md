# T17/T19 Supplemental Preflight Query Design Review (2026-11-28)

Read-only review of the §2.3 proposal in `T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md`. Sources are the migration files, test files, and release doc in this worktree. No SQL was executed, no database was contacted, and no existing report, migration, or release doc was edited. All SQL below is illustrative, not executed.

## 1. Schema before and after 262

| Point | Source | Finding |
|---|---|---|
| `settings` key is unique | `backend/migrations/005_schema_parity.sql:36`, `:38` | `key VARCHAR(100) NOT NULL UNIQUE`, so the legacy lookup returns at most one row. |
| `groups.search_price_per_1k` | `backend/migrations/262_group_search_price_per_1k.sql:1` | Only migration that adds the column. Absent at schema 261, present from 262 on. |
| 263 reads the column | `backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql:8–11` | Requires 262 applied first. |
| Apply order | `backend/internal/repository/migrations_runner.go:153`, `:421`; `backend/migrations/migrations.go:33` | Runner sorts file names and the FS embeds `*.sql`, so 262 runs before 263. |
| `settings.updated_at` default | `backend/migrations/097_fix_settings_updated_at_default.sql:25`, `:27` | Not referenced by the proposed query. |

Not read in this review: the declared type of `settings.value`. The regex and `btrim` calls assume text.

## 2. Why §2.3 fails in the pre-262 window

The §2.3 query (`T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md:88–90`) filters on `groups.search_price_per_1k IS NULL`. At schema 261 that column does not exist. PostgreSQL resolves column names during parse analysis, so the statement fails with SQLSTATE 42703 (undefined column) before it reads any row. The whole statement returns nothing, including the setting classification that would have been valid at 261.

## 3. Why §2.3 miscounts after 262/263

The COUNT at lines 88–90 counts every non-deleted grok group whose price is NULL. It does not join to the legacy setting, so its result depends on when it runs:

- **After 262, before 263:** every grok group is NULL. The count includes groups that 263 is about to backfill, so it overcounts.
- **After 263, setting positive:** backfilled groups are non-NULL, so the count is near zero. The label `affected_..._after_migration_263` suggests impact that is not there.
- **Setting zero:** NULL groups are the F1 set (263 line 10 skips `price = 0`), so the count is right, but only because the NULL set happens to equal it.
- **Setting missing or malformed:** NULL groups are the normal case (no backfill). The count labels them as affected.

The CASE at lines 83–87 cannot separate missing from malformed. With no row, `LIMIT 1` returns NULL for both the raw value and the parsed price, and malformed input also parses to NULL.

The 263 predicate also excludes NULL prices (NULL > 0 is not true), so post-263 NULL groups come from four sources: zero, missing, malformed, and groups created or edited after 263. Only zero is the F1 behavior change.

Test drift: `backend/migrations/v06_t17_t19_migration_263_zero_price_preservation_test.go:78–80` expects raw `999999999999` to backfill. Migration line 10 bounds the ×1000 value (`< 1000000000000`), so the raw ceiling is effectively under 1e9. The test uses hardcoded booleans (`:106`, `predicateResult = tc.predicateMatches`) and never runs the SQL, so it cannot catch this.

## 4. Proposed query shapes

The setting is classified the same way in both stages. The regex and the ×1000 conversion copy migration 263 line 3–7 and release doc §2.2b lines 91–95. `out_of_range` uses the bound from 263 line 10 on the ×1000 value.

Setting classes: `missing` (no row), `malformed` (regex fails, including empty or negative), `zero` (parsed 0), `positive` (parsed > 0 and < 1e12), and `out_of_range` (parsed ≥ 1e12, which 263 skips).

### Stage 1: before 262 (illustrative, not executed)

Does not name `search_price_per_1k`. `to_jsonb(g)->>'search_price_per_1k'` returns NULL for every row while the column is absent (release doc §2.2b, lines 89–90), so the join matches all non-deleted grok groups. This lists the groups that the 262/263 result depends on, grouped by setting class.

```sql
-- illustrative, not executed
WITH setting AS (
    SELECT CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
                THEN btrim(value)::numeric * 1000 END AS price_per_1k
    FROM settings WHERE key = 'x_search_price_per_request'
),
cls AS (
    SELECT CASE
        WHEN NOT EXISTS (SELECT 1 FROM settings WHERE key = 'x_search_price_per_request') THEN 'missing'
        WHEN (SELECT price_per_1k FROM setting) IS NULL THEN 'malformed'
        WHEN (SELECT price_per_1k FROM setting) = 0 THEN 'zero'
        WHEN (SELECT price_per_1k FROM setting) >= 1000000000000 THEN 'out_of_range'
        ELSE 'positive'
    END AS setting_class
)
SELECT cls.setting_class,
       COUNT(g.id) AS grok_group_count,
       array_agg(g.id ORDER BY g.id) FILTER (WHERE g.id IS NOT NULL) AS group_ids
FROM cls
LEFT JOIN groups AS g
  ON g.platform = 'grok' AND g.deleted_at IS NULL
 AND to_jsonb(g)->>'search_price_per_1k' IS NULL
GROUP BY cls.setting_class;
```

### Stage 2: after 262, before 263 (illustrative, not executed)

Predicts the 263 outcome from the setting class, not from the NULL state of the column. Before 263 runs, every grok group is NULL, so a NULL-based count cannot separate the F1 zero set from the rest.

```sql
-- illustrative, not executed
WITH setting AS (
    SELECT CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
                THEN btrim(value)::numeric * 1000 END AS price_per_1k
    FROM settings WHERE key = 'x_search_price_per_request'
),
cls AS (
    SELECT CASE
        WHEN NOT EXISTS (SELECT 1 FROM settings WHERE key = 'x_search_price_per_request') THEN 'missing'
        WHEN (SELECT price_per_1k FROM setting) IS NULL THEN 'malformed'
        WHEN (SELECT price_per_1k FROM setting) = 0 THEN 'zero'
        WHEN (SELECT price_per_1k FROM setting) >= 1000000000000 THEN 'out_of_range'
        ELSE 'positive'
    END AS setting_class
)
SELECT cls.setting_class,
       CASE
         WHEN cls.setting_class = 'zero'     THEN 'f1_skipped_by_263_stays_null'
         WHEN cls.setting_class = 'positive' THEN 'expected_backfill'
         ELSE 'no_backfill_expected'
       END AS expected_263_outcome,
       COUNT(g.id) AS grok_group_count,
       array_agg(g.id ORDER BY g.id) FILTER (WHERE g.id IS NOT NULL) AS group_ids
FROM cls
LEFT JOIN groups AS g
  ON g.platform = 'grok' AND g.deleted_at IS NULL AND g.search_price_per_1k IS NULL
GROUP BY 1, 2;
```

After 263 runs, reuse this query. A row with `expected_263_outcome = 'expected_backfill'` that still has NULL groups is an unexpected miss. Groups in `no_backfill_expected` and `f1_skipped_by_263_stays_null` with NULL are the expected NULL set. Groups created or edited after 263 can also appear as NULL and need a separate check on `created_at`/`updated_at`.

## 5. Owner-only decision (not decided here)

Zero-price groups can either be accepted as billed at $5/1k (Option A, no code change) or preserved as free by changing 263 line 10 to `>= 0` (Option B). This is a business decision for the owner. This review does not choose either option. The supplemental document labels Option A "Recommended if acceptable to ops" (`T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md:20`). That label is not a decision.
