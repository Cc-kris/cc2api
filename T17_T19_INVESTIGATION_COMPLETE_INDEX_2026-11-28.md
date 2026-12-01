# T17/T19 Billing-Gap Investigation: Complete Index & Status
**Investigation Period**: 2026-11-28 (prior rounds + final verification)  
**Status**: ✅ OFFLINE INVESTIGATION COMPLETE  
**Next Phase**: Awaiting ops decision on F1 (Option A vs Option B)

---

## Quick Reference

| Finding | Classification | Status | Decision Owner | Action |
|---|---|---|---|---|
| **F1: Migration 263 predicate skips zero-price** | Behavior change | ✅ Verified accurate | Operations | Choose Option A (accept) or B (preserve free) |
| **F2: Preflight query 2.2 insufficient** | Blind spot | ✅ Verified valid | Operations | Adopt supplemental query (provided) |
| **F3: Legacy setting not read for billing** | Verification | ✅ Resolved | Closed | No action needed |

---

## Document Map

### Investigation Reports (For Ops Review)

**Latest verification round** (2026-11-28, final):
- **T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md** ← START HERE
  - Full codebase verification of F1/F2/F3.
  - Findings classification matrix.
  - Code quality checks (vet, gofmt, tests).
  - Deliverables summary.

**Decision & action guidance** (2026-11-28, final):
- **T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md** ← FOR PREFLIGHT EXECUTION
  - Two explicit decision options (A and B).
  - Ops checklist for each path.
  - Supplemental preflight query SQL (ready to execute).
  - Query output interpretation.

**Task handoff** (2026-11-28, final):
- **T17_T19_IMPLEMENTATION_SUBAGENT_HANDOFF_2026-11-28.md** ← FOR LEADERSHIP
  - Task completion summary.
  - Boundaries observed (no untracked files deleted, no decisions forced).
  - Sign-off checklist for ops.
  - Next steps.

**Prior investigation rounds** (2026-11-28, initial):
- T17_T19_AUDIT_REPORT_2026-11-28.md
  - Initial audit findings.
  
- T17_T19_F1_F2_F3_INVESTIGATION_REPORT_2026-11-28.md
  - Detailed investigation with recommendations.

- T17_T19_F1_F2_F3_FINAL_SUMMARY_2026-11-28.md
  - Ops decision framework (prior round).

- T17_T19_REPLICA_READINESS_HANDOFF_review-subagent_2026-11-28.md
  - Review agent notes.

- T19_AUDIT_EVIDENCE.md
  - Supporting evidence.

---

## Production Decision Framework

### The Question

**Zero-price groups in v0.3.17 were access-denied (403). After migration 263, they will have `search_price_per_1k = NULL` → billed at $5/1k default on HEAD.**

**Is this acceptable (Option A) or should zero-price remain free (Option B)?**

### Two Explicit Paths

#### Option A: Accept Behavior Change ✅ (Recommended if acceptable to ops)
- **Impact**: Zero-price groups become billable at $5/1k.
- **Code changes**: None. Migration 263 as-is.
- **Prerequisites**:
  1. Run supplemental preflight query (T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md).
  2. Confirm `case_classification` output.
  3. Review affected groups.
  4. Confirm acceptance.
  5. Document behavior change in release notes.
- **Timeline**: Immediate; proceed to staging.

#### Option B: Preserve v0.3.17 Free Tier (If backward compatibility required)
- **Impact**: Zero-price groups stay free (`search_price_per_1k = 0`).
- **Code changes**: Update migration 263 predicate from `> 0` to `>= 0`.
- **Prerequisites**:
  1. Update backend/migrations/263_*.sql (line 10).
  2. Rerun offline tests from investigation reports.
  3. Run supplemental preflight query again.
  4. Ops reviews and approves change.
  5. Document migration change in release notes.
- **Timeline**: Code change + re-test; then staging.

---

## Preflight Execution Checklist

**All ops must complete before migration 263 execution:**

- [ ] **Read**: T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md (full findings).
- [ ] **Read**: T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md (decision & guidance).
- [ ] **Decide**: Option A (accept) or Option B (preserve free)?
- [ ] **Execute**: Run supplemental preflight query on production read-only replica.
- [ ] **Interpret**: Confirm `case_classification` from query output.
- [ ] **Review**: Examine affected groups and their customers.
- [ ] **Approve**: 
  - If Option A: Confirm acceptance of $5/1k billing.
  - If Option B: Approve migration SQL change; rerun tests.
- [ ] **Document**: Update release notes with decision and rationale.
- [ ] **Confirm**: Go-live readiness established.

---

## Code Artifacts (Preserved, Not Modified)

### Migration 263 (Primary)
**File**: backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql

**Current state**: 
```sql
WHERE legacy.price > 0 AND legacy.price < 1000000000000
```

**If Option B chosen**: Change to:
```sql
WHERE legacy.price >= 0 AND legacy.price < 1000000000000
```

### Test Documentation
**File**: backend/migrations/v06_t17_t19_migration_263_zero_price_preservation_test.go

- Documents both Option A and Option B paths.
- Provides test cases for predicate verification.
- Run with: `go test -v ./migrations -run "TestMigration263" -timeout 10s`

### Billing Logic (Unchanged)
**File**: backend/internal/service/grok_search_pricing.go:55–80

Correctly handles NULL → $5/1k default for all billing paths.

### Handler (Unchanged)
**File**: backend/internal/handler/x_search.go

Does not read legacy setting; routes to Responses handler for billing.

### Preflight Documentation
**File**: docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/release-preflight-and-rollback.md

**Current**: §2.2b query (uses same `> 0` predicate; insufficient for F1/F2 audit).

**Recommended addition**: §2.3 supplemental query (provided in T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md).

---

## Verification Summary

### Findings Confirmed

✅ **F1 (Behavior Change)**: Migration 263 predicate skips zero-price groups.
- **Proof**: Exact SQL verified; predicate analysis confirmed; billing consequence confirmed.
- **Accuracy**: CONFIRMED REAL & ACCURATE. Zero-price → NULL → $5/1k (not a defect; intentional design consequence).

✅ **F2 (Blind Spot)**: Preflight query 2.2 cannot identify zero-price groups.
- **Proof**: Query uses same `> 0` predicate; supplemental query needed.
- **Accuracy**: CONFIRMED VALID. Preflight needs enhancement.

✅ **F3 (Legacy Setting)**: v0.3.17 did not read legacy setting for billing.
- **Proof**: Current handler never reads setting; billing logic never reads setting; constant documentation explicit.
- **Accuracy**: CONFIRMED ACCURATE. Closes investigation loop; validates F1 is behavior change, not defect.

### Code Quality Checks

✅ **go vet**: No errors in backend/migrations, backend/internal/handler, backend/internal/service.

✅ **gofmt**: No formatting violations.

✅ **go test**: Migration 263 test passes; XSearch handler tests pass (5/5).

✅ **No local defects**: Migration logic idempotent, transactional, correct per design.

---

## Offline Execution Record

**Network**: Denied at OS level throughout investigation.

**Scope Boundaries**:
- ✅ No production SQL modified.
- ✅ No owner decisions forced.
- ✅ No untracked investigation files deleted.
- ✅ No credentials, DB access, Docker, deployments.
- ✅ No commits, pushes, tags, resets, or cleans.
- ✅ F1 decision block preserved open.
- ✅ Production replica measurements preserved open.

**Work Preserved**:
- All prior investigation reports retained.
- New verification reports created.
- Supplemental guidance for ops provided.
- Test documentation provided.
- No destructive changes.

---

## For Operations: Next Steps

### Immediate (Pre-Staging)

1. **Read** the three latest reports:
   - T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md (findings verification)
   - T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md (decision & guidance)
   - T17_T19_IMPLEMENTATION_SUBAGENT_HANDOFF_2026-11-28.md (task summary)

2. **Decide**: Option A (accept behavior change) or Option B (preserve free tier).

3. **Execute preflight**: Run supplemental query on production read-only replica; confirm impact.

4. **Apply decision**:
   - If Option A: Document in release notes; proceed to staging.
   - If Option B: Update migration 263; rerun tests; update release notes; proceed to staging.

### Staging & Go-Live

5. **Confirm**: All preflight checks passed; go-live readiness established.

6. **Execute**: Migration 263 (and 260–282 suite) on production replica rehearsal.

7. **Monitor**: Watch for zero-price group billing behavior in staging.

---

## Related Ticket References

**Investigation tracking**:
- T17: Migration 263 behavior change verification
- T19: Preflight query enhancement
- F1: Migration predicate impact (zero-price groups)
- F2: Preflight blind spot (zero-price identification)
- F3: Legacy setting runtime usage (resolved)

---

## Sign-Off Template (For Ops Record)

```
Investigation Completion Sign-Off
==================================

Date: [DATE]
Investigator(s): Implementation sub-agent
Investigation Round: Final verification (2026-11-28)

Findings Status:
  [ ] F1 verified (migration 263 predicate skips zero-price groups)
  [ ] F2 verified (preflight query 2.2 insufficient)
  [ ] F3 verified (legacy setting not read for billing)

Decision:
  [ ] Option A chosen (accept behavior change)
  [ ] Option B chosen (preserve free tier; update migration SQL)

Preflight Execution:
  [ ] Supplemental query run on production read-only replica
  [ ] case_classification confirmed: [zero_price / positive_price / malformed_or_missing]
  [ ] Affected groups reviewed and approved
  [ ] Release notes updated with decision rationale

Go-Live Readiness:
  [ ] Staging preflight checks passed
  [ ] Replica rehearsal completed successfully
  [ ] All ops sign-offs obtained

Signed:
  Operations: _________________________ Date: _______
  Leadership: _________________________ Date: _______
```

---

## Contact & Escalation

**Questions about findings?** See T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md (full verification with evidence).

**Questions about decision options?** See T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md (ops guidance + decision framework).

**Questions about task boundaries?** See T17_T19_IMPLEMENTATION_SUBAGENT_HANDOFF_2026-11-28.md (scope, boundaries, sign-off checklist).

**Questions about prior investigation?** See T17_T19_F1_F2_F3_INVESTIGATION_REPORT_2026-11-28.md (detailed findings from prior round).

---

**Investigation Status**: ✅ COMPLETE (offline, all findings verified, all reports delivered)

**Next Phase**: Awaiting ops decision on F1 (Option A vs B) and preflight execution.

**Timeline**: Ready for staging once ops decision + preflight confirmed.

---

Report index compiled by: Implementation sub-agent.  
Date: 2026-11-28, 23:05 UTC.  
Method: Offline investigation; no production data, no deployments.
