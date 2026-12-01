# T17 Preflight Query — Spot Audit (read-only)

**Scope**: `T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md` §"Supplemental Preflight Query"
(lines 58–99) vs `backend/migrations/262_group_search_price_per_1k.sql` and
`backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql`.
**Method**: static reading only. No SQL executed, no migrations or existing files edited.

## Verdict

Two defects confirmed. (1) The query cannot run at pre-deployment time: it selects a
column that migration 262 creates. (2) Its affected-row expression counts *all* active
Grok groups, not the groups the zero/malformed-price skip actually affects.

## Finding 1 — column referenced before migration 262 creates it

- `262_group_search_price_per_1k.sql:1` — `ALTER TABLE groups ADD COLUMN IF NOT EXISTS
  search_price_per_1k DECIMAL(20,8);` This is the file's only statement; the column does
  not exist before it runs.
- Supplemental query, lines 88–89: `(SELECT COUNT(*) FROM groups WHERE platform = 'grok'
  AND deleted_at IS NULL AND search_price_per_1k IS NULL)` — reads that column.
- The query's own stated purpose is preflight: line 60 "before migration 263 runs", line 62
  "Add this to release-preflight-and-rollback.md as §2.3", line 107 "Run supplemental query
  to identify zero-price groups" in the *before go-live* checklist.
- Consequence: executed at pre-deployment time, PostgreSQL raises `42703 column
  "search_price_per_1k" does not exist` and the whole statement fails, including the
  `settings`-only parts that would otherwise be valid. It is runnable only after 262 has
  been applied — an inter-migration check, not a preflight check.
- 262 and 263 are presented as one release (lines 10–14, 66–67), so "run before deploy" and
  "run after 262" are mutually exclusive unless 262 is applied as a separate step.

**Illustrative correction (not applied)**: split the rollout so 262 lands first, or drop
the `groups` term from the preflight form and emit only the `settings`-based
classification (lines 69–78, 79–87), leaving the group count to a post-262 run.

## Finding 2 — affected-row expression does not identify the actually-skipped groups

- Migration 263 predicate: `263_...sql:10-11` — `legacy.price > 0 AND legacy.price <
  1000000000000 AND g.platform = 'grok' AND g.deleted_at IS NULL AND
  g.search_price_per_1k IS NULL`.
- Supplemental expression (lines 88–90) reproduces only the `platform` / `deleted_at` /
  `IS NULL` terms; it omits both `legacy.price` terms and is not gated on
  `case_classification`.
- Before 263 runs, *every* active Grok group has `search_price_per_1k IS NULL` — 262 adds
  the column nullable with no default (`262...sql:1`). So the count equals the total number
  of active Grok groups whatever the legacy setting is:
  - `zero_price` / `malformed_or_missing` → 263 skips all of them; the count is right only
    by coincidence of the alias, not by construction.
  - `positive_price` → 263 backfills all of them, yet the alias still reports every group
    as "with null after migration 263", which is false once the migration has run.
- A scalar `COUNT(*)` cannot identify *which* groups anyway: no ids, names, or per-platform
  breakdown are returned, and the schema holds no per-group legacy marker (the only
  per-group signal, `groups.search_price_per_1k`, is NULL for all rows at this point). The
  genuinely identifiable affected set is "all active Grok groups", exactly what the count
  already is — the alias claims specificity the expression does not have.
- Same statement, minor: lines 81, 82, 84, 85 each call `(SELECT … LIMIT 1)` with no
  `ORDER BY` over the same CTE; if `settings.key` were ever non-unique the sub-selects could
  describe different rows (unverified — settings schema is out of scope here).

**Illustrative correction (not applied)**: gate the count on the classification and label
it honestly, e.g. `CASE WHEN parsed_price_per_1k IS NULL OR parsed_price_per_1k = 0 THEN
(SELECT COUNT(*) FROM groups WHERE platform='grok' AND deleted_at IS NULL) ELSE 0 END AS
groups_263_would_skip`; if per-group enumeration is required, return `id, name` rows.

## Notes

- Outer `SELECT` has no `FROM`, so it always returns one row; with a missing `settings` row
  the CTE is empty, the `LIMIT 1` sub-selects yield NULL, and the result is
  `malformed_or_missing` — consistent with lines 83–86.
- Regex at lines 72–73 matches 263's line 4 verbatim; `* 1000` and the `'^(0|…)$'` zero form are preserved.
- No SQL executed; no migrations or existing files modified; no network or repo state touched.
