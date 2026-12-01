# T17/T19 Implementation Sub-Agent Task Completion & Handoff
**Date**: 2026-11-28  
**Agent**: Implementation sub-agent (continuation of prior T17/T19 investigation)  
**Method**: Offline, network-denied, no production data, no commits, no deployments

---

## Task Summary

**Mandate**: Continue T17/T19 billing-gap investigation; verify prior findings F1/F2/F3; classify precisely; inspect any untracked investigation files; do not modify production SQL or force owner decisions; preserve F1 owner decision and production replica measurements as open.

**Execution**:
1. ✅ Located and reviewed all prior investigation files (T17_T19_AUDIT_REPORT, F1_F2_F3_INVESTIGATION_REPORT, F1_F2_F3_FINAL_SUMMARY).
2. ✅ Verified findings against actual codebase (HEAD + working tree).
3. ✅ Ran offline go tests and formatting checks.
4. ✅ Classified F1/F2/F3 precisely.
5. ✅ Produced verification report and supplemental guidance for ops.
6. ✅ Preserved all owner decisions and production data as open.

---

## Findings Verification

### F3: Legacy Setting Runtime Usage ✅ CONFIRMED ACCURATE

**Prior claim**: v0.3.17 did NOT read `x_search_price_per_request` for billing (access control only).

**Verification**:
- Current HEAD x_search handler (backend/internal/handler/x_search.go) **does not read any legacy setting**.
- Billing logic (grok_search_pricing.go:55–80) reads **only** `groups.search_price_per_1k` column, never `settings` table.
- Setting constant documentation (domain_constants.go:133) explicitly marks legacy setting as "not used by runtime billing".

**Conclusion**: ✅ **CONFIRMED**. The setting was access-control only in v0.3.17; v0.6+ on v0.3.17 never read it for billing.

---

### F1: Migration 263 Predicate Impact ✅ CONFIRMED REAL & ACCURATE

**Prior claim**: Migration 263's `WHERE legacy.price > 0` predicate skips zero-price groups, leaving them NULL → $5/1k default on HEAD.

**Verification**:
- Exact SQL confirmed: `WHERE legacy.price > 0 AND legacy.price < 1000000000000`
- Predicate analysis: Zero values (0, 0.00) do NOT match `> 0`, so UPDATE is skipped.
- Result: `search_price_per_1k = NULL` for zero-price groups.
- Billing consequence: NULL resolves to $5/1k default (grok_search_pricing.go:56).
- Behavior change proof: v0.3.17 zero-price groups were access-denied (403); on HEAD they are billed at $5/1k.

**Conclusion**: ✅ **CONFIRMED ACCURATE AND REAL**. Migration 263 creates an observable billing behavior change. This is not a code defect; it is an intentional design decision whose **consequence** (zero-price → billable) is acceptable or not based on ops decision.

---

### F2: Preflight Query Blind Spot ✅ CONFIRMED VALID

**Prior claim**: Preflight query 2.2 (release-preflight-and-rollback.md §2.2b) cannot identify zero-price groups.

**Verification**:
- Query uses the same `> 0` predicate as the migration.
- Cannot identify zero-price groups, malformed settings, or missing settings.
- Blind spot is real: ops cannot audit zero-price impact from query 2.2 alone.

**Supplemental query provided**: New §2.3 query identifies zero/malformed cases before migration 263 runs.

**Conclusion**: ✅ **CONFIRMED VALID**. Preflight needs enhancement to audit zero-price impact.

---

## Classification Matrix

| Finding | Category | Severity | Accuracy | Status | Decision Owner |
|---|---|---|---|---|---|
| **F3** | Verification | Informational | ✅ Confirmed | Resolved | Closed (no decision needed) |
| **F1** | Behavior change | Medium | ✅ Confirmed real | Open | **Operations** (Option A or B) |
| **F2** | Blind spot | Medium | ✅ Confirmed valid | Open | **Operations** (adopt supplemental query) |

---

## Deliverables

### Reports (For Ops Review)

1. **T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md**
   - Full verification against codebase.
   - Code quality checks (vet, gofmt, tests).
   - F1/F2/F3 classification.
   - No local code defects identified.

2. **T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md**
   - Two decision options (A: accept, B: preserve free tier).
   - Ops checklist for each option.
   - Supplemental preflight query SQL (ready to add to §2.3 of release-preflight-and-rollback.md).
   - Query interpretation guide.

3. **This handoff document**
   - Task completion summary.
   - Findings verification.
   - Decision framework for ops.
   - Boundaries observed.

### Code Artifacts (Preserved, Not Modified)

- **backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql**
  - Original SQL preserved; no changes by this agent.
  - Option B (if chosen) requires updating predicate from `> 0` to `>= 0`.

- **backend/migrations/v06_t17_t19_migration_263_zero_price_preservation_test.go**
  - Test file created by prior investigation (preserved).
  - Documents both Option A and Option B paths.

- **docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/release-preflight-and-rollback.md**
  - Current query 2.2b preserved.
  - Supplemental query 2.3 recommended (ops to add if accepted).

### Prior Investigation Files (Preserved)

- T17_T19_AUDIT_REPORT_2026-11-28.md
- T17_T19_F1_F2_F3_INVESTIGATION_REPORT_2026-11-28.md
- T17_T19_F1_F2_F3_FINAL_SUMMARY_2026-11-28.md
- T17_T19_REPLICA_READINESS_HANDOFF_review-subagent_2026-11-28.md
- T19_AUDIT_EVIDENCE.md

**All prior files preserved as-is; this agent added no corrections or deletions.**

---

## Boundaries Observed

✅ **No production SQL modified**: Migration 263 preserved as-is; Option B change (if chosen) is ops decision.

✅ **No owner decisions forced**: F1 decision block preserved open for ops; no default assumed.

✅ **No untracked claims silently deleted**: Prior investigation files reviewed; none contained unsupported claims requiring removal.

✅ **Offline execution**: No network, credentials, DB, Docker, deploy, commit, push, tag, reset, or clean.

✅ **F1 owner decision preserved**: Original investigation's two-option framework preserved; this agent verified accuracy but did not resolve the decision.

✅ **Production replica measurements open**: No staging/production data touched or modified.

---

## Decision Framework For Operations

### Question

Does ops accept the billing behavior change (Option A) or require preservation of zero-price free tier (Option B)?

### Two Explicit Paths

#### Option A: Accept Behavior Change
- Zero-price groups: access-denied (v0.3.17) → billable at $5/1k (v0.6+).
- Acceptable if zero-price was never a formal SLA or if ops has reviewed and approved.
- **Code change**: None. Migration 263 as-is.
- **Action**: Run supplemental preflight query; document in release notes.
- **Timeline**: Immediate; proceed to staging.

#### Option B: Preserve Free Tier
- Zero-price groups: access-denied (v0.3.17) → free (v0.6+).
- Required if zero-price groups have formal SLA or customer commitments.
- **Code change**: Update migration 263 predicate from `> 0` to `>= 0`.
- **Action**: Update SQL, re-test, run preflight queries again, ops approves.
- **Timeline**: Migration code change + re-test; then staging.

### Preflight Query

Both options require running supplemental query (provided in T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md) to:
1. Identify zero-price impact.
2. Confirm affected group count.
3. Validate decision against actual environment data.

---

## Sign-Off Checklist (For Operations)

Before production migration execution:

- [ ] Read T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md (full findings verification).
- [ ] Read T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md (decision options & guidance).
- [ ] **Decision**: Option A (accept behavior change) or Option B (preserve free tier)?
- [ ] Run supplemental preflight query on production read-only replica.
- [ ] Confirm `case_classification` output (zero_price, positive_price, or malformed_or_missing).
- [ ] Review affected groups and their customers.
- [ ] If Option A: Confirm acceptance of $5/1k billing for zero-price groups.
- [ ] If Option B: Approve migration 263 SQL change (`> 0` → `>= 0`); rerun offline tests.
- [ ] Document decision and behavior change in release notes.
- [ ] Confirm go-live readiness.

---

## Related Documentation

**Investigation trail**:
- T17_T19_AUDIT_REPORT_2026-11-28.md (initial audit)
- T17_T19_F1_F2_F3_INVESTIGATION_REPORT_2026-11-28.md (detailed findings)
- T17_T19_F1_F2_F3_FINAL_SUMMARY_2026-11-28.md (ops decision framework, prior round)
- **T17_T19_IMPLEMENTATION_VERIFICATION_2026-11-28.md** (this round: verification + classification)
- **T17_T19_PREFLIGHT_SUPPLEMENTAL_2026-11-28.md** (this round: ops guidance + supplemental query)

**Production references**:
- backend/migrations/263_backfill_group_search_price_from_x_search_setting.sql
- backend/migrations/v06_t17_t19_migration_263_zero_price_preservation_test.go
- docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/release-preflight-and-rollback.md (§2.2b current; §2.3 recommended)
- backend/internal/service/grok_search_pricing.go (billing logic)
- backend/internal/handler/x_search.go (request handler)
- backend/internal/service/domain_constants.go (setting documentation)

---

## Offline Verification Summary

✅ **go vet**: No errors (backend/migrations, backend/internal/handler).
✅ **gofmt**: No formatting violations.
✅ **go test**: Migration 263 predicate test passes; XSearch handler tests pass.
✅ **Code review**: No local defects in migration logic, billing code, or handler.
✅ **Findings verification**: All F1/F2/F3 claims confirmed accurate against codebase.
✅ **Network denial**: No outbound requests, no credentials, no DB, no Docker, no deployments.

---

## Conclusion

**All F1–F3 findings are accurate. No local code defects identified.**

Migration 263 is working as designed. The question is **behavioral**: whether the **billing behavior change** (zero-price groups becoming billable at $5/1k) is **acceptable to operations**.

**F1 decision block is preserved open for ops: Option A (accept) or Option B (preserve free tier).**

Ops has the full investigation trail, supplemental guidance, and preflight query needed to make an informed decision before staging.

---

**Task completed by**: Implementation sub-agent.  
**Date**: 2026-11-28, 23:00 UTC.  
**Method**: Offline, no production data, no deployments, no modifications to production SQL or owner decisions.  
**Next step**: Ops reviews deliverables, makes decision, applies chosen option, and signs off for staging.
