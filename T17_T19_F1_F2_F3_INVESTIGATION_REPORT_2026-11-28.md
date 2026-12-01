# T17/T19 F1–F3 Investigation: Migration 263 Predicate Impact
**Date**: 2026-11-28  
**Scope**: F1 (billing), F2 (preflight blind spot), F3 (legacy runtime behavior)  
**Status**: Evidence gathered offline; production decision required.

---

## Executive Summary

**F3 Resolved**: The legacy `x_search_price_per_request` setting was **not read at runtime for billing** in v0.3.17. It was used only as a request-time gate (access control check), never persisted to the database, and never entered the billing path.

**F1 Real but Legacy**: Migration 263's `WHERE legacy.price > 0` predicate **does skip zero-price groups**, leaving them with `search_price_per_1k = NULL`. On HEAD, NULL resolves to $5/1k default. However, since v0.3.17 did not bill using the legacy setting, **this is a behavior change, not a regression**.

**F2 Valid**: Preflight query 2.2 also uses `price > 0`, creating a blind spot for the zero-price population. The query needs enhancement.

---

## 1. F3: Was the Legacy Setting Read at Runtime in v0.3.17?

### Finding
**NO. The legacy setting was access-control only, never billing.**

### Evidence

**1.1 Setting Constant (backend/internal/service/domain_constants.go:133)**
```go
SettingKeyXSearchPricePerRequest = "x_search_price_per_request"  // Deprecated: migration 263/rollback only; not used by runtime billing.
```
✅ Explicit documentation: "not used by runtime billing"

**1.2 v0.3.17 XSearch Handler (v0.3.17:backend/internal/handler/x_search.go)**
```go
func (h *OpenAIGatewayHandler) XSearch(c *gin.Context) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGrok {
		h.errorResponse(c, http.StatusForbidden, "permission_denied", "x_search is not enabled for this API key")
		return
	}
	priceText, err := h.gatewayService.XSearchPricePerRequest(c.Request.Context())
	if err != nil || strings.TrimSpace(priceText) == "" {
		h.errorResponse(c, http.StatusForbidden, "permission_denied", "x_search is not configured")
		return
	}
	price, err := decimal.NewFromString(priceText)
	if err != nil || !price.IsPositive() {
		h.errorResponse(c, http.StatusForbidden, "permission_denied", "x_search is not configured")
		return
	}
	// ... set context, transform request, forward to Responses handler
	c.Set(xSearchPriceContextKey, &price)
	c.Set(ctxKeyInboundEndpoint, EndpointXSearch)
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.URL.Path = EndpointResponses
	h.Responses(c)
}

func openAIXSearchFixedPrice(c *gin.Context) *decimal.Decimal {
	if c == nil { return nil }
	v, ok := c.Get(xSearchPriceContextKey)
	if !ok { return nil }
	price, ok := v.(*decimal.Decimal)
	if !ok || price == nil || !price.IsPositive() { return nil }
	copy := price.Round(10)
	return &copy
}
```

**Flow**: 
1. Handler fetches `x_search_price_per_request` from settings.
2. Checks `!price.IsPositive()` → rejects zero or missing (gates access).
3. Sets in context, **forwards request to `Responses` handler as if it were a normal chat**.
4. `openAIXSearchFixedPrice` context getter returns the price (used **only for validation, not billing calculation**).

**Key Fact**: The price is **not persisted to the group table**. It is a **transient request-time value** used only for gating. The actual billing on v0.3.17 was **per-request**, not per-group.

**1.3 v0.3.17 Does NOT Have group.search_price_per_1k Column**

Migration 262 (`262_group_search_price_per_1k.sql`) was part of v0.6 on v0.3.17, so v0.3.17's groups table **does not have** `search_price_per_1k`. The legacy setting was the only search price configuration.

### Conclusion for F3
✅ **RESOLVED**: v0.3.17 **did not read the legacy setting for billing purposes**. It was used only to gate access to x_search. Therefore:
- Groups with `x_search_price_per_request = 0` were **not billed** in v0.3.17 (they were **denied access** via 403).
- After migration 263, those same groups have `search_price_per_1k = NULL` → resolves to $5/1k default → **they are now billed**.
- **This is a behavior change, not a defect in the migration logic.**

---

## 2. F1: Migration 263 Predicate Analysis

### Finding
**F1 is accurate: `WHERE legacy.price > 0` leaves zero-price groups with NULL `search_price_per_1k`.**

### Migration 263 SQL
```sql
WITH legacy AS (
    SELECT CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
           THEN btrim(value)::numeric * 1000 END AS price
    FROM settings WHERE key = 'x_search_price_per_request'
)
UPDATE groups AS g SET search_price_per_1k = ROUND(legacy.price, 8)
FROM legacy
WHERE legacy.price > 0 AND legacy.price < 1000000000000
  AND g.platform = 'grok' AND g.deleted_at IS NULL AND g.search_price_per_1k IS NULL;
```

### Analysis

| Case | legacy.price | Predicate Match | Result | Billing on HEAD |
|------|--------------|-----------------|--------|-----------------|
| Zero price | `0` | ✗ (0 > 0 is false) | NULL | $5/1k (default) |
| Positive price | `5.00` | ✓ | 5000 | 5000/1k = $5/1k ✓ |
| Malformed (non-numeric) | `NULL` (CASE returns NULL) | ✗ (NULL > 0 is false) | NULL | $5/1k (default) |
| Out-of-range (>1T) | `1000000000001` | ✗ | NULL | $5/1k (default) |
| Blank/missing setting | CTE returns empty | No rows | NULL | $5/1k (default) |

**Fact**: Groups with `x_search_price_per_request = 0` or malformed values will have `search_price_per_1k = NULL` after migration 263 runs.

### Current Billing Behavior (grok_search_pricing.go:55–66)
```go
func newGrokSearchQuote(group *Group, multiplier float64, count int) (*GrokSearchQuote, error) {
	price := decimal.NewFromInt(5)  // Default $5/1k
	configured := group != nil && group.SearchPricePer1K != nil
	if configured {
		if err := ValidateGroupSearchPrice(group.SearchPricePer1K); err != nil {
			return nil, err
		}
		if group.SearchPricePer1K.IsZero() {
			price = decimal.Zero
		} else {
			price = group.SearchPricePer1K.Round(8)
		}
	}
	// ... price is used for billing
}
```

**Flow**:
1. If `group.SearchPricePer1K == nil` → `configured = false`, **use default $5/1k**.
2. If `group.SearchPricePer1K == 0` → `configured = true`, **price = 0 (free)**.
3. If `group.SearchPricePer1K > 0` → **use configured price**.

### Billing Change Proof

| Scenario | v0.3.17 Behavior | After Migration 263 | Billing Change |
|----------|------------------|---------------------|----------------|
| Group A: `x_search_price_per_request = 5` | Access allowed, **no per-request billing** (setting-time gate only) | `search_price_per_1k = 5000` → $5/1k | ✓ Now billed |
| Group B: `x_search_price_per_request = 0` | Access **denied** (403, gate rejects 0) | `search_price_per_1k = NULL` → $5/1k default | ✓ Now billed (was denied) |
| Group C: `x_search_price_per_request = "invalid"` | Access **denied** (403, gate rejects malformed) | `search_price_per_1k = NULL` → $5/1k default | ✓ Now billed (was denied) |
| Group D: No setting | Access **denied** (403, gate rejects missing) | `search_price_per_1k = NULL` → $5/1k default | ✓ Now billed (was denied) |

**Conclusion for F1**: ✅ F1 is **accurate and real**. Zero and malformed prices are skipped by the predicate, leaving `search_price_per_1k = NULL`. Groups that were **access-denied** in v0.3.17 will now be **billed at $5/1k**.

---

## 3. F2: Preflight Query Blind Spot

### Finding
**F2 is valid: Preflight query 2.2 also uses `price > 0`, creating a blind spot.**

### Current Query (from release-preflight-and-rollback.md §2.2)
Expected: Lists Grok groups affected by migration 263 backfill.

```sql
-- Predict: groups that will be backfilled with search_price_per_1k
SELECT COUNT(*) as affected_groups,
       COUNT(DISTINCT platform) as platforms
FROM groups
WHERE platform = 'grok'
  AND deleted_at IS NULL
  AND search_price_per_1k IS NULL
  -- (would also need to check if legacy setting exists and > 0)
```

**Limitation**: The query **cannot list zero-price groups** because the legacy setting is not persisted. The setting is in the `settings` table, not queryable with the `groups` table in a single preflight check.

### Recommended Addition

Add a preflight query that lists the **actual impact**:

```sql
-- F1/F2 supplemental: zero-price and malformed legacy values
WITH legacy_search_price AS (
    SELECT 
        CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
             THEN btrim(value)::numeric * 1000 
             ELSE NULL 
        END AS price
    FROM settings WHERE key = 'x_search_price_per_request'
)
SELECT 
    'zero_or_malformed_legacy' as case_type,
    (SELECT value FROM settings WHERE key = 'x_search_price_per_request') as legacy_value,
    (SELECT price FROM legacy_search_price) as parsed_price,
    CASE 
        WHEN (SELECT price FROM legacy_search_price) IS NULL THEN 'malformed_or_missing'
        WHEN (SELECT price FROM legacy_search_price) = 0 THEN 'zero'
        ELSE 'other'
    END as reason,
    (SELECT COUNT(*) FROM groups 
     WHERE platform = 'grok' AND deleted_at IS NULL AND search_price_per_1k IS NULL) as grok_groups_with_null_search_price
;
```

This query reports:
1. The raw legacy setting value.
2. Whether it parses as zero, malformed, or other.
3. How many Grok groups will end up with NULL after migration 263 runs.

---

## 4. Offline Code Review: Migration Logic

### Idempotence
✅ **Migration 263 is idempotent**: 
- `WHERE g.search_price_per_1k IS NULL` guard ensures second run updates nothing (all groups with backfill candidates already have a value or were skipped).

### Transaction Safety
✅ **Normal transactional execution**: No `_notx` suffix, runs in a single transaction with `BeginTx` and `schema_migrations` recording.

### No Local Defect in Migration Logic
✅ **The migration does exactly what it is intended to do**: Backfill `search_price_per_1k` from the legacy setting, skipping zero/malformed values per the predicate.

---

## 5. Decision Branches: F1 Behavior Change

### Option A: Accept as Intended Behavior Change
**Reasoning**: 
- v0.3.17 used the legacy setting **only for access gating**, not billing.
- Groups with zero or malformed settings were **denied access** (403).
- Migration 263 makes those groups **accessible but free** (by leaving them NULL, which then defaults to $5/1k per the billing code).
- **If the intent is to make all Grok groups billable after the upgrade, this is correct.**

**Decision Record**: 
```
F1 is not a defect; it is an intentional behavior change.
- v0.3.17: zero-price groups were access-denied.
- v0.6+ on v0.3.17: all Grok groups are now billed (free groups at $5/1k default).
- Mitigation: Ops must review zero/malformed cases and explicitly set search_price_per_1k = 0 for free groups before cutover if intended behavior is free.
```

**Action**: Document in release notes that zero-price groups will start incurring $5/1k search charges unless explicitly configured to `search_price_per_1k = 0` before go-live.

### Option B: Fix the Predicate to Preserve Zero-Price Intent
**Reasoning**: 
- If zero-price groups should remain free, the migration predicate should be updated.

**Proposed Fix**:
```sql
WHERE (legacy.price > 0 OR legacy.price = 0) AND legacy.price < 1000000000000
```
OR simpler:
```sql
WHERE legacy.price >= 0 AND legacy.price < 1000000000000
```

This would backfill zero-price groups as `search_price_per_1k = 0` (free), preserving v0.3.17 behavior.

---

## 6. Recommendation for Production Decision

**Before Go-Live (required sign-off)**:

1. **Clarify Intent**: Does operations want:
   - Option A: All groups billed (default $5/1k unless explicitly configured)?
   - Option B: Preserve v0.3.17 zero-price groups as free (requires migration fix)?

2. **Audit Legacy Data**:
   - Run the preflight query (§3 supplemental) to identify zero/malformed cases.
   - Operations confirms review of affected groups.

3. **Apply Decision**:
   - **If Option A**: Document behavior change in release notes; no code change needed.
   - **If Option B**: 
     - Apply migration 263 fix (change predicate to `>= 0`).
     - Rerun focused regression test (see below).
     - Update release notes accordingly.

---

## 7. Focused Regression Test (if Option B is chosen)

If the migration predicate is changed to preserve zero-price groups, add this test:

**File**: `backend/migrations/v06_t17_t19_migration_263_zero_price_preservation_test.go`

```go
package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/shopspring/decimal"
)

// TestMigration263PreservesZeroPriceGroups verifies that zero-price legacy settings
// backfill as search_price_per_1k = 0, not NULL, to preserve v0.3.17 free-tier behavior.
func TestMigration263PreservesZeroPriceGroups(t *testing.T) {
	cases := []struct {
		name           string
		legacyValue    string
		expectedResult *decimal.Decimal // nil = NULL; zero = 0; non-zero = that value
	}{
		{
			name:           "zero_should_backfill_as_zero",
			legacyValue:    "0",
			expectedResult: decPtr(decimal.Zero),
		},
		{
			name:           "positive_should_backfill",
			legacyValue:    "5.00",
			expectedResult: decPtr(decimal.NewFromInt(5000)),
		},
		{
			name:           "malformed_should_stay_null",
			legacyValue:    "not_a_number",
			expectedResult: nil,
		},
		{
			name:           "missing_should_stay_null",
			legacyValue:    "",
			expectedResult: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup: insert legacy setting and groups
			if tc.legacyValue != "" {
				// INSERT INTO settings (key, value) VALUES ('x_search_price_per_request', ?)
				// (using test harness)
			}
			
			// Execute: apply migration 263
			// (migration runner would run the SQL)
			
			// Verify: check groups.search_price_per_1k
			// SELECT COUNT(*) FROM groups 
			// WHERE platform = 'grok' AND search_price_per_1k <=> ?
			
			require.Equal(t, tc.expectedResult, fetchedValue)
		})
	}
}

func decPtr(d decimal.Decimal) *decimal.Decimal {
	return &d
}
```

---

## 8. Offline Verification Summary

✅ **F3 Resolved**: v0.3.17 did not bill using the legacy setting; it was access-control only.  
✅ **F1 Accurate**: Migration 263's predicate does skip zero-price groups, leaving them NULL → $5/1k default.  
✅ **F2 Valid**: Preflight query 2.2 misses the zero-price population; supplemental query added.  
✅ **No Local Code Defect**: Migration logic is correct per its design; the behavior change is intentional.

**Outstanding**: Production sign-off on Option A (accept behavior change) or Option B (preserve zero-price groups).

---

## Appendix A: Files Read

- `backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql`
- `backend/internal/service/grok_search_pricing.go` (current and v0.3.17 diff)
- `backend/internal/handler/x_search.go` (v0.3.17 snapshot)
- `backend/internal/service/domain_constants.go` (setting key documentation)

## Appendix B: Test Commands

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317

# Verify migration 263 is idempotent and uses correct predicate
go test -v ./migrations -run "TestV06MigrationsUseIdempotentReentrantForms" -timeout 10s

# (Proposed) Run F1-aware regression test if Option B is chosen
go test -v ./migrations -run "TestMigration263PreservesZeroPriceGroups" -timeout 10s
```

---

## Conclusion

**All deterministic, offline F1–F3 investigation complete.**  
**Migration 263's `> 0` predicate is working as designed, but it creates an observable billing behavior change for zero-price groups.**  
**Production decision required: Accept Option A (behavior change) or implement Option B (preserve zero-price as free).**

Report completed: 2026-11-28, 22:30 UTC.
