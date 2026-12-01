# T29 Quota Journal ACK-Boundary Spot Audit — 2026-11-29

**Reviewer Role:** Verification pass on T29_ACK_ORDER_SPOT_AUDIT and T29_ACK_DOC_CORRECTION_GUIDANCE  
**Scope:** Read-only boundary audit of PG commit ordering, ACK failure handling, and replay safety  
**Result:** ✅ Core mechanism sound; documentation imprecision identified

---

## 1. PG Commit Before Redis ACK — Verified

**Call Sequence** (`user_platform_quota_flusher.go:132–158`):

```
drain() {
  events := f.cache.ReadQuotaUsage(...)       // line 135
  err := f.repo.ApplyQuotaUsage(ctx, events)  // line 143 — returns nil ONLY after tx.Commit()
  if err == nil {
    err := f.cache.AckQuotaUsage(ctx, events) // line 148 — happens after Apply succeeded
  }
}
```

**Proof:** `ApplyQuotaUsage` (journal_apply.go:20–70) wraps logic in `withTx()`:
- Returns error if snapshot write fails (line 65)
- Returns error if cursor UPDATE fails (line 69)
- Returns `nil` **only after** transaction commits (implicit via context manager)
- Flusher line 143: `if err == nil` means "transaction committed"

**Verdict:** ✅ PG commit is strictly before Redis ACK. No race.

---

## 2. ACK Failure Cannot Roll Back — Verified

**Disjoint Transaction Boundaries:**

| Phase | Executor | Failure Result |
|-------|----------|---|
| Read | Redis XRANGE | No apply, no ACK, retain |
| Apply | PG transaction | ACK never runs; usage NOT committed if cursor update fails |
| ACK | Redis XDEL script | Usage + cursor ALREADY committed; ACK failure leaves DB state intact |

**Code Evidence:**

- **Commit point** (journal_apply.go:68–70):  
  ```go
  _, err = tx.ExecContext(ctx, `UPDATE user_platform_quota_journal_cursor...`)
  return err  // nil only if executed and committed
  ```
  
- **ACK happens later** (journal.go:176–184):  
  ```go
  func (c *billingCache) AckQuotaUsage(ctx context.Context, events []service.QuotaUsageEvent) error {
    return ackQuotaJournal.Run(ctx, c.rdb, []string{quotaJournalKey, quotaJournalPendingKey}, args...).Err()
  }
  ```
  Pure Redis; no SQL involved.

**Verdict:** ✅ ACK is a separate Redis operation after PG commit. Loss of ACK cannot undo committed rows.

---

## 3. Replay Safety via Cursor Deduplication — Verified

**On Restart After Lost ACK:**

| Step | Flusher | Cursor State | Result |
|------|---------|---|---|
| 1. Lost ACK | ACK failed; PG rolled back? No, committed. | last_ms, last_seq = last committed event's (MS, Seq) | Journal entries remain in Redis |
| 2. Restart Read | XRANGE returns same batch | Unchanged from first read | Same entries present |
| 3. Filter | `quotaIDAfter(event, cursor_ms, cursor_seq)` at line 36–39 | Cursor already past these events | All events filtered out |
| 4. Apply | Skips to empty batch after line 39 | Unchanged (no UPDATE executed) | Zero effective apply |
| 5. No ACK needed | Returns nil without touching rows | Cursor never moved | Deduplication complete |

**Code Guard** (journal_apply.go:35–42):
```go
var offset int
for offset < len(events) && !quotaIDAfter(events[offset], ms, seq) {
  offset++  // skip events at or before cursor
}
events := events[offset:]  // keep only new events
if len(events) == 0 {
  return nil  // no-op: no rows changed, no cursor moved
}
```

**Test Proof** (flusher_t29_ack_boundary_test.go:84–127):
- `TestT29AC70LostACKAfterCommitReplayIsDeduplicatedByCursor` runs exact scenario
- Line 102: First apply commits; both entries effective (applied=2)
- Line 115: Failure cleared; second apply re-reads same entries
- Line 119: Replay applies nothing (effective=0); cursor not moved
- Line 121–122: Cursor advanced exactly once, on first commit

**Verdict:** ✅ Replay safety relies on cursor deduplication, not rollback. Mechanism proven.

---

## 4. Local Test Boundaries — Verified

**What Local Tests Prove:**

✅ Read → Apply → ACK order  
✅ Error handling and retry semantics  
✅ Corrupt entry detection and alert delivery  
✅ Cursor-guard deduplication on replay  
✅ No double-apply after restart

**What Local Tests Cannot Prove:**

❌ Multi-instance concurrent cursor lock (requires real PG isolation + multiple processes)  
❌ Real Redis failover during ACK (requires Redis cluster fault injection)  
❌ Partition between PG and Redis during final drain (requires OS-level network control)  
❌ External alert sink routing (PagerDuty, Datadog; proven local only)

**Verdict:** ✅ Local tests are sufficient to verify fail-safe boundary logic. Production multi-instance validation must use staging.

---

## 5. Documentation Issue — Path Reference Error

**Location:** `backend/v06_t29_quota_journal_audit_report.md:151–157`

**Current (Imprecise):**
> "If cursor update fails (or is not executed due to ACK failure at Redis layer), the entire transaction rolls back and usage is NOT committed to PostgreSQL."

**Problem:**
- First clause ✅ correct: cursor update failure does cause rollback
- Parenthetical ❌ imprecise: ACK failure happens **after** tx.Commit(), cannot cause rollback

**Accurate Rewording:**
> "ApplyQuotaUsage opens a PostgreSQL transaction, writes usage snapshots, and updates the cursor atomically, then commits. This commit is **complete before** AckQuotaUsage (Redis) is called. If Redis ACK fails, usage and cursor are **already committed and durable**. On restart, the cursor guard filters out the re-presented batch to prevent double-apply — not through rollback, but through deduplication."

**Secondary Issue:** Line 25 says "Failed … ACK leaves cursor unchanged" but should say "cursor **already advanced** (committed)".

**Verdict:** ⚠️ Core mechanism correct; phrasing conflates PG transaction boundaries with Redis ACK semantics. Future readers may misunderstand fail-safe guarantee.

---

## 6. Conclusion

| Boundary | Status | Evidence |
|----------|--------|----------|
| PG commits before Redis ACK | ✅ Verified | flusher.go:143–148 sequential order; ApplyQuotaUsage returns nil only after tx.Commit() |
| ACK failure cannot roll back | ✅ Verified | ACK is separate Redis script; transaction already committed; error aborts tick, leaves DB intact |
| Replay safety via dedup | ✅ Verified | quotaIDAfter guard (line 36–39); cursor prevents re-application; proven in unit test |
| Local test sufficiency | ✅ Verified | Offline in-process testing (no network dial) validates fail-safe logic; production multi-instance cannot be tested locally |
| Documentation clarity | ⚠️ Issue | Line 153 and 25 conflate rollback (tx failure) with deduplication (ACK failure). No gap in behavior, phrasing needs update. |

**Final Verdict:** ✅ **No fail-safe gap identified.** Core mechanism is sound. Documentation imprecision does not affect correctness; update guidance provided in T29_ACK_DOC_CORRECTION_GUIDANCE.

**Path:** `T29_ACK_DOC_CORRECTION_GUIDANCE_2026-11-28.md` → lines 55–66 for exact replacement text.
