# T29 ACK Documentation Correction Guidance — 2026-11-28

## Contradiction Identified

**Location 1:** `backend/v06_t29_quota_journal_audit_report.md:151–157`
> "If cursor update fails (or is not executed due to ACK failure at Redis layer), the **entire transaction rolls back** and usage is **NOT committed** to PostgreSQL."

**Location 2:** `backend/v06_t29_quota_journal_test_evidence.md:147–149`  
> "If ACK fails → cursor is already committed in DB → restart skips already-processed entries"

**Location 3:** Flusher code comment `user_platform_quota_flusher.go:11–12`
> "PG commits its cursor together with the absolute usage updates; losing an ACK (or restarting after commit) **cannot double-apply**."

---

## Root Cause: Actual Execution Order

**`user_platform_quota_flusher.go:143–148`** (sequential, not atomic):
```
err = f.repo.ApplyQuotaUsage(ctx, events)   ← Opens TX, writes PG, COMMITS
if err == nil {
  err = f.cache.AckQuotaUsage(ctx, events)  ← Redis call; PG already committed
}
```

**`user_platform_quota_journal_apply.go:20–51`** (within ApplyQuotaUsage):
- Lock cursor `FOR UPDATE`
- Filter entries: skip if `quotaIDAfter` ≥ cursor (dedup guard at `:35–39`)
- Write absolute snapshots
- Update cursor in **same PG transaction**
- **Return `nil` and implicitly commit** (transaction completes)

**Result:** Redis ACK is a **separate step after PG commit**. Lost ACK cannot roll back already-committed usage/cursor.

---

## Mechanism: Cursor Deduplication (Not Rollback)

**On restart after lost ACK:**

1. Same `[event1, event2]` re-read from Redis
2. Applied to ApplyQuotaUsage with cursor already past these events
3. **Line 35–39 filters them out:** `if quotaIDAfter >= oldCursor → skip`
4. Effective apply count = 0; no row mutation; cursor advances zero positions
5. Transaction commits as no-op
6. ACK finally succeeds; entries removed from Redis

**Why this is safe but different from rollback:**
- Usage + cursor are durably committed after apply succeeds
- Failure window between apply-commit and ACK: **Redis entries left in stream**
- Restart does not re-apply because cursor guards the replay, not because apply was rolled back

---

## Exact Wording Replacement

**Replace in `backend/v06_t29_quota_journal_audit_report.md:151–157`:**

**Current (incorrect):**
> If cursor update fails (or is not executed due to ACK failure at Redis layer), the entire transaction rolls back and usage is NOT committed to PostgreSQL.

**Replacement (correct):**
> ApplyQuotaUsage opens a PostgreSQL transaction, writes usage snapshots, and updates the cursor atomically, then commits. This commit is **complete before** AckQuotaUsage (Redis) is called. If Redis ACK fails, usage and cursor are **already committed and durable**. On restart, the cursor guard filters out the re-presented batch to prevent double-apply — not through rollback, but through deduplication. The fail-safe property holds: either both succeed, or if ACK is lost, cursor prevents re-application.

**Also correct line 25** ("Failed … ACK leaves cursor unchanged"):  
Replace → "Failed ACK leaves the cursor **advanced** (already committed); Redis entries remain in the stream until the next ACK succeeds."

---

## Coverage Check

- **Unit test proof:** `TestT29AC70LostACKAfterCommitReplayIsDeduplicatedByCursor` (in T29_LOCAL_EVIDENCE_REVIEW:108–119) demonstrates cursor-skip on replay; proves dedup, not rollback.
- **Code guarantee:** `quotaIDAfter` guard at `user_platform_quota_journal_apply.go:35–39` and cursor update at `:49` both in same `withTx()` block.
- **Existing test citation:** `v06_t29_ac70_corrupt_alert_flusher_test.go` already verifies no double-apply on restart; wording was misleading about *why*.

---

## Boundaries Explicitly Preserved

- ✅ Multi-instance stop/recovery: `FOR UPDATE` serializes cursor reads across processes
- ✅ Real PG isolation: transaction commit visibility; cursor update atomicity
- ✅ Real Redis failover: stream `XDEL`/`XRANGE` semantics under connection loss
- ✅ External alert delivery: `ALERT: quota batch retained for retry` sink unchanged

**Non-local only:** verify true multi-instance interleaving and real failover routing in staging/production integration.

---

## Action: Document Maintainer

Update lines 151–157 in `backend/v06_t29_quota_journal_audit_report.md` with the replacement wording above, and line 25 for the cursor-state correction. The mechanism is correct (fail-safe); the phrasing conflates PG commit/rollback with Redis ACK semantics and must be clarified for future readers.
