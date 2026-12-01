# T16 Evidence Boundary — Spot Audit 2026-11-29

**Brief**: Read-only re-check of T16 evidence boundaries. Confirm failure cause, package count, formal artifacts, and flag overclaims.

**Scope**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317` (Dockerfile.goreleaser, formal.log, T16 reports).

---

## Verified Facts

### (a) Failure Cause ✓ CONFIRMED
- **Claim**: Base images not found, so build failed at resolution.
- **Evidence**: formal.log steps #5–#6 show both `alpine:3.21` and `postgres:18-alpine` **resolved and cached**.
- **Actual failure**: Step #8 at APK index fetch; `dl-cdn.alpinelinux.org` returned "temporary error", exit code 10.
- **Finding**: Reports conflate *current local store state* (images not present) with *build failure cause* (network denial). The log proves failure occurred **after** base images were cached.

### (b) Formal Artifacts ✓ CONFIRMED
- **amd64 image**: NOT built, NOT in store, NOT passed.
- **arm64 image**: Build failed at step #8; NOT in store, NOT passed.
- **Multi-arch manifest**: NOT merged, NOT passed.
- **Smoke test**: NOT executed (no image to test), NOT passed.
- **Status**: PARTIAL / NOT PASSED (unchanged).

### (c) Package Count ✓ CONFIRMED
- **Claim**: "11 total" (T16_WORK_COMPLETION_STATUS.md:48, T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:91, :297, :414).
- **Dockerfile.goreleaser:20–31**: ca-certificates, tzdata, curl, su-exec, libpq, zstd-libs, lz4-libs, krb5-libs, libldap, libedit = **10 packages**.
- **Finding**: Off-by-one error in reporting only. T16_OFFLINE_AUDIT itself enumerates all 10 but then states "11 total" (self-contradiction).

### (d) Static Config Files ✓ CONFIRMED ABSENT
- **Claim** (T16_CLOSURE_SUMMARY.md:80–85): "Dockerfile.goreleaser, .goreleaser.yaml, docker-entrypoint.sh … Excluded (CI input)".
- **V06_STAGING_MANIFEST.tsv**: grep returns 0 rows for these files.
- **Finding**: Files are absent from manifest entirely, not marked as `exclude` entries.

---

## Overclaims and Contradictions

| Issue | Evidence | Verdict |
|-------|----------|---------|
| Network boundary (hadolint online vs. "no network requests") | T16_OFFLINE:54, :338 vs. T16_WORK_COMPLETION:205–207 | **Important contradiction** |
| DL3025 finding points to HEALTHCHECK; ENTRYPOINT/CMD already JSON | Dockerfile:57 vs. :61–62 | **Finding inapplicable** |
| Manifest row counts stale across reports (558 vs. 565 vs. 566 vs. 569 vs. current 570) | T16_VERIFICATION_FOLLOW_UP:Section 4 | **Nit: snapshot drift** |
| Static Dockerfile line numbers off by +1 to +6 | T16_OFFLINE:line references vs. measured | **Nit: citation drift** |

---

## Conclusion

T16 evidence boundaries remain valid: **formal image build PARTIAL/NOT PASSED**. No formal amd64/arm64 images, no multi-arch manifest, no smoke artifacts exist on disk. Static Docker/GoReleaser config is correctly excluded from build evidence. Package count is 10, not 11. Failure cause is network denial at APK mirror, not missing base images. All reports broadly agree on PARTIAL status despite citing different failure causes and stale row counts.

**Files read (unchanged)**: Dockerfile.goreleaser, formal.log, V06_STAGING_MANIFEST.tsv, T16_WORK_COMPLETION_STATUS.md, T16_VERIFICATION_FOLLOW_UP_2026-11-28.md, T16_CLOSURE_SUMMARY.md, T16_OFFLINE_AUDIT_STATIC_VALIDATION.md.

**Constraints respected**: Read-only. No Docker, network, credentials, commits, deploys, or cleanup executed.
