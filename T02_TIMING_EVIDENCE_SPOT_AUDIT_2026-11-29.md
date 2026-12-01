# T02 Timing Evidence Spot Audit — 2026-11-29

**Reviewer:** Sub-Agent (Report-Only Review)  
**Scope:** Verify T02 audit claims re: injected DB delay inclusion, oversatement of full-service reproducibility, synthetic-as-staging conflation  
**Files Reviewed:** `T02_LOCAL_EVIDENCE_REVIEW_2026-11-28.md`, `scheduler_snapshot_rebuild_timing_test.go`

---

## Claim 1: Injected DB Delay Proof

**Audit Claim (§2.1):** "Injects 10ms delay into mock account repository. Verifies `elapsed_ms >= 10`"

**Test Evidence:**
- `rebuildTimingTestAccountRepo.ListSchedulableByGroupIDAndPlatform()` (test.go:46–52): `time.Sleep(r.delay)` where `delay = 10 * time.Millisecond` (line 62)
- Timer window (audit §1.3 citing service.go:749–766): starts before `loadAccountsFromDB()` call, which invokes the mocked repo
- Test assertion (test.go:88): `require.GreaterOrEqual(t, parseRebuildElapsedMS(...), int64(10))`

**Verdict:** ✅ **Accurate.** Delay is injected and included in measured window. Timer placement verified in audit §1.3 table.

---

## Claim 2: Full-Service Reproducibility Overstatement?

**Audit Language (§5.1):** "Full service test suite" (line 105–109)

**Reality Check:**
- Audit §2.2 clarifies: `go test -v -tags unit` (line 219) — explicitly unit tests
- Section header (§2.2): "Existing Test Suite" not "full-service integration"
- Mocks used: `rebuildTimingTestCache` (line 18–39, test.go), not real Redis
- Mocks used: `rebuildTimingTestAccountRepo` (line 41–52, test.go), not real PG
- Audit §5.1 checkbox: "Confirm typical values <10,000ms | ⏸ Deferred | Cannot access staging Redis (network denied per task scope)"

**Verdict:** ✅ **Not overstated.** Audit correctly labels as unit tests (§2.2), defers staging validation (§5.1 "Deferred" row), and explicitly notes "No production staging data yet" (§5.1, final column).

---

## Claim 3: Synthetic Objects Presented as Staging Evidence?

**Test Objects:**
- `rebuildTimingTestCache` implements `SchedulerCache` interface (test.go:18–23): mock with hard-coded return values
- `rebuildTimingTestAccountRepo` implements `AccountRepository` interface (test.go:41–52): mock with synthetic accounts

**Audit Treatment:**
- §2.1: explicitly labels "mock account repository"
- §5.2 "Known Limitations": lists "Redis key counts (operator must run DBSIZE / SCAN)" as deferred
- §5.2: "Automatic alerting (requires operator alert rules)" — no claim that tests prove production behavior

**Verdict:** ✅ **Boundary is clear.** Audit does not conflate synthetic mocks with staging. §5.1 "Pre-deployment Checklist" correctly defers to operator (row 4: "Cannot access staging Redis").

---

## Minor Precision Issues (Acknowledged by Audit §8.1)

**Finding #1 — "Lock-Hold Time" Terminology**
- Audit §4: claims "total rebuild-lock-hold time"
- Reality: timer starts at service.go:749 (after lock acquired at :732)
- **Audit Self-Identified (§1.3, Finding #1):** LOW impact, minor terminology clarification recommended
- ✅ Audit already flagged and assessed

**Finding #2 — Milliseconds Truncation**
- `Duration.Milliseconds()` truncates, not rounds (audit §4.2)
- ✅ Audit already flagged and assessed as negligible

---

## Local-vs-Staging Boundary (Explicit in Audit)

| Aspect | Local (Tested) | Staging (Deferred) |
|--------|----------------|-------------------|
| Injected delay in mock | ✅ Yes (test.go:62, 100) | — |
| Timing measurement window | ✅ Yes (audit §1.3) | — |
| Redis key count | ❌ No | ⏸ Operator (audit §5.1) |
| Production elapsed values | ❌ No | ⏸ Operator (audit §5.1) |
| Alert rule setup | ❌ No | ⏸ Operator (audit §5.2) |

---

## Conclusion

✅ **Report is accurate and not overstated.** No synthetic-as-staging conflation detected. The audit correctly:
1. Proves injected DB delay is included in measurement (test.go:46–52, timer window)
2. Explicitly defers full-service validation to staging operator
3. Labels all tests as unit-level with mocks
4. Identifies its own minor terminology gaps (§8.1)

**Local validation:** Complete and accurate.  
**Staging readiness:** Correctly identified as operator responsibility per audit §5.2.
