# T17/T19 F1–F2 Preflight Supplemental Guidance
**For Operations**: Production migration 263 decision & preflight audit enhancement.  
**Date**: 2026-11-28  
**Agent**: Implementation sub-agent (T17/T19 offline investigation)

---

## Context

Investigation findings confirmed:
- **F1**: Migration 263's `WHERE legacy.price > 0` predicate skips zero-price groups, leaving them NULL → $5/1k default on HEAD.
- **F2**: Current preflight query 2.2 (release-preflight-and-rollback.md §2.2b) cannot identify zero-price groups.

**Impact**: Zero-price groups will transition from **access-denied (403)** in v0.3.17 to **billable at $5/1k** after migration 263.

---

## Production Decision: Two Options

### Option A: Accept Behavior Change ✅ (Recommended if acceptable to ops)

**What it means**:
- Groups configured with `x_search_price_per_request = 0` were **denied access** (403) in v0.3.17.
- After migration 263, those groups will have `search_price_per_1k = NULL` → **billed at $5/1k default** on HEAD.
- This is a **behavior change**, not a defect in the migration logic.

**Prerequisites**:
1. Run supplemental preflight query (§2 below) to identify zero-price impact.
2. Ops reviews affected groups and confirms acceptance.
3. Document behavior change in release notes.

**Code changes required**: None. Migration 263 stays as-is.

---

### Option B: Preserve v0.3.17 Zero-Price Behavior (If backward compatibility required)

**What it means**:
- Zero-price groups will stay free: `search_price_per_1k = 0` → no billing.
- Preserves v0.3.17 intent (zero = free, not "default to $5/1k").

**Prerequisites**:
1. Update migration 263 SQL: change predicate from `legacy.price > 0` to `legacy.price >= 0`.
2. Rerun offline tests (provided in prior investigation reports).
3. Run preflight queries again with updated migration.

**Code changes required**: 
```sql
-- File: backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql
-- Line 10: change
WHERE legacy.price > 0 AND legacy.price < 1000000000000
-- to
WHERE legacy.price >= 0 AND legacy.price < 1000000000000
```

---

## Supplemental Preflight Query

**Purpose**: Identify zero-price and malformed legacy values before migration 263 runs.

**Add this to release-preflight-and-rollback.md as §2.3**:

```sql
-- 2.3 检查项 #2 补充：迁移 263 预期跳过的零价/格式错误的遗留设置值
-- Purpose: Identify zero-price and malformed x_search_price_per_request values
-- that will NOT be backfilled by migration 263 (predicate: legacy.price > 0).

WITH legacy_search_price AS (
    SELECT 
        value as raw_value,
        CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
             THEN btrim(value)::numeric * 1000 
             ELSE NULL 
        END AS parsed_price_per_1k
    FROM settings 
    WHERE key = 'x_search_price_per_request'
)
SELECT 
    'F1_F2_supplemental: zero_or_malformed_legacy_search_price' as check_name,
    (SELECT raw_value FROM legacy_search_price LIMIT 1) as legacy_setting_raw_value,
    (SELECT parsed_price_per_1k FROM legacy_search_price LIMIT 1) as parsed_price_per_1k,
    CASE 
        WHEN (SELECT parsed_price_per_1k FROM legacy_search_price LIMIT 1) IS NULL THEN 'malformed_or_missing'
        WHEN (SELECT parsed_price_per_1k FROM legacy_search_price LIMIT 1) = 0 THEN 'zero_price'
        ELSE 'positive_price'
    END as case_classification,
    (SELECT COUNT(*) FROM groups 
     WHERE platform = 'grok' AND deleted_at IS NULL AND search_price_per_1k IS NULL
    ) as affected_grok_groups_with_null_after_migration_263;
```

**Interpretation**:

| Classification | Meaning | Action |
|---|---|---|
| `zero_price` | Setting is 0 or 0.00 | Decision needed: Option A or B |
| `malformed_or_missing` | No setting or regex failed | Standard case; all groups use $5/1k |
| `positive_price` | Setting is a positive number | Standard case; groups backfilled normally |

---

## Ops Checklist: Before Go-Live

### If Running Option A (Accept Behavior Change)

- [ ] Run supplemental query to identify zero-price groups.
- [ ] Review affected groups and their customers.
- [ ] Confirm acceptance of $5/1k billing.
- [ ] Document in release notes.
- [ ] No code changes to migration 263.

### If Running Option B (Preserve Free Tier)

- [ ] Run supplemental query to identify zero-price groups.
- [ ] Update migration 263: `s/legacy.price > 0/legacy.price >= 0/`
- [ ] Rerun offline tests from investigation reports.
- [ ] Ops reviews and approves migration change.
- [ ] Document in release notes.

---

**Report prepared by**: Implementation sub-agent, T17/T19 offline investigation.  
**Date**: 2026-11-28, 22:55 UTC.  
**Network**: Offline, no production data or deployments.
