# T16 Highest-Impact Contradictions — Verification Follow-Up
**Date**: 2026-11-28 23:52 UTC  
**Workspace**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`  
**Branch**: `feat/v06-on-v0317`  
**Mode**: Read-only verification. No edits to reports, manifests, images, or deployments.  
**Scope**: Verify formal build failure cause, APK package count, binary sizes/hashes, manifest row counts, and unsupported claims against current disk state.

---

## 1. Build Failure Cause: Network Denial vs. Missing Base Images

**T16 Report Claim**: (`T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:299-311`, `V06_FORMAL_IMAGE_OFFLINE_REPORT.md:180-186`)
- Base images `alpine:3.21` and `postgres:18-alpine` are "not in the local image store" and therefore "a re-run would fail first at base-image resolution".

**Recorded Evidence** (`/private/tmp/v06-t16t17-verify.66665/formal.log`):
```
#2 [internal] load metadata for docker.io/library/alpine:3.21      DONE 1.2s
#3 [internal] load metadata for docker.io/library/postgres:18-alpine DONE 2.2s
#5 [stage-1  1/11] FROM docker.io/library/alpine:3.21@sha256:bc21487… resolve … done
#5 CACHED
#6 [pg-client 1/1] FROM docker.io/library/postgres:18-alpine@sha256:0115267a… resolve … done
#6 CACHED
#8 [stage-1  2/11] RUN apk add --no-cache …
#8 0.033 fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/main/aarch64/APKINDEX.tar.gz
#8 5.044 WARNING: fetching https://dl-cdn.alpinelinux.org/alpine/v3.21/main: temporary error (try again later)
#8 10.05 ERROR: unable to select packages: … exit code: 10
```

**Current Verification**:
- Local image store now: `docker image ls --digests` lists `postgres:17-alpine`, `redis:7-alpine`, `redis:8.4-alpine` but **no** `alpine:3.21` or `postgres:18-alpine`. ✓ Correct description of *current* state.
- **But**: the formal.log shows both base images **resolved and cached** at steps #5-#6 before the build reached `apk add` at step #8.
- Failure point was **network denial to `dl-cdn.alpinelinux.org`** at the APK index fetch, not base-image resolution.
- The two "no such package" errors listed at `:8 10.05 ERROR` are **downstream symptoms** of the index fetch failing, not evidence that packages do not exist.

**Citation verification**: `task-evidence.md:40` already records this correctly:
> "arm64 `Dockerfile.goreleaser` 执行到 `apk add`，因镜像构建环境无法取得 Alpine 3.21 的 APK 索引及依赖而失败"  
> ("failed at `apk add` because the build environment could not reach the Alpine 3.21 APK index")

**Verdict**: ✗ **CONTRADICTION CONFIRMED**. Reports attribute failure to base-image absence; recorded log and task-evidence show it reached and cached both base images, failing instead at APK index fetch (network-boundary incident).

---

## 2. APK Package Count: 10, not 11

**T16 Report Claims**:
- `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:41, :91, :103, :297, :414` — "11 declared" / "11 total" (four instances)
- `T16_CLOSURE_SUMMARY.md:41` — "APK packages (11 declared)"
- `T16_WORK_COMPLETION_STATUS.md:48` — "11 total"

**Dockerfile.goreleaser:20-31** (measured):
```dockerfile
RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    curl \
    su-exec \
    libpq \
    zstd-libs \
    lz4-libs \
    krb5-libs \
    libldap \
    libedit \
    && rm -rf /var/cache/apk/*
```
Exact count: **10 packages** (lines 21-30 inclusive).

**T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:92-102** enumerates all ten packages but then concludes ":103 11 total". Self-contradiction within the report.

**V06_FORMAL_IMAGE_OFFLINE_REPORT.md:18, :216, :244** correctly states "10 packages" and uses "5/10 coverage" arithmetic correctly.

**Verdict**: ✓ **CONTRADICTION CONFIRMED**. English reports incorrectly state "11"; source is 10. No missing dependency; miscount is in reporting only.

---

## 3. Binary Sizes and Hashes

**Frozen artifacts** (`task-evidence.md:40`):
- amd64 SHA-256: `12845bd364f0221e9a66f769e4854c97a984086b5ea46bdce75db1e12a016349`
- arm64 SHA-256: `0f8462fe5d31e9c63720d481b7c2a92e5d05e29e9e72d78d465620d1983cfa27`

**Measured at `/private/tmp/v06-integrated-gate.0zlbi8hc/package-check/`**:
```
12845bd364f0221e9a66f769e4854c97a984086b5ea46bdce75db1e12a016349  sub2api-linux-amd64
0f8462fe5d31e9c63720d481b7c2a92e5d05e29e9e72d78d465620d1983cfa27  sub2api-linux-arm64
```
Both hashes **match exactly**. ✓

**Size Claims**:
| Binary | Report Claim | Measured | Match? |
|---|---|---|---|
| amd64 | `T16_OFFLINE:356` → 115,601,968 bytes | 124,477,600 | ✗ **WRONG** |
| amd64 | `T16_WORK_COMPLETION:72` → "115.6 MB" | ≈ 118.6 MB | ✗ **WRONG** |
| arm64 | `T16_OFFLINE:363` → 115,605,664 | 115,605,664 | ✓ Correct |

**Hypothesis for amd64 error**: The size 115,605,664 bytes is correct for arm64; it appears to have been incorrectly copied into the amd64 row in `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md`.

**Additional finding** (`V06_FORMAL_IMAGE_OFFLINE_REPORT.md:82`):
- Stale formal-ctx binary: `115,736,736` bytes (aarch64 static ELF, confirmed by `file`).
- Report claims: `115,605,664` bytes.
- This is **off by 131,072 bytes** (0x20000, exactly 2^17).

**Verdict**: ✓ **CONTRADICTIONS CONFIRMED**. Hashes verified correct; amd64 size is wrong in reports (looks like arm64 value was copied). Formal-ctx size off by 128 KB.

---

## 4. Manifest Row Counts

**Current disk state** (`V06_STAGING_MANIFEST.tsv`):
```
570 total lines = 1 header + 569 data rows
Columns: action | class | path
```
Breakdown:
- `include`: 453 rows
- `exclude`: 116 rows
- `action`: 1 row (special case)

**Report Claims**:
| Report | Claim | Measured | Match? |
|---|---|---|---|
| `T16_OFFLINE:383` | 558 entries; include 443 / exclude 115 | 570 total; include 453 / exclude 116 | ✗ |
| `T16_CLOSURE_SUMMARY:24` | 565 entries; include 449 / exclude 116 | 570 total; include 453 / exclude 116 | ✗ |
| `T16_WORK_COMPLETION:112,157` | 566 entries; include 450 / exclude 116 | 570 total; include 453 / exclude 116 | ✗ |
| `T16_REAUDIT_COMPLETION:70,209` | 569 rows; include 452 | 570 total; include 453 / exclude 116 | ✗ (closest) |

**Citation Check**: Each report took a snapshot at a different point as rows were appended. All claim passing `verify-staging-manifest`, but current counts do not match any of them.

**Current check**: `grep -c "^include\|^exclude"` confirms 453 include + 116 exclude = 569 rows + 1 header.

**Additional claim** (`T16_OFFLINE:390-399`, `T16_CLOSURE_SUMMARY:80-85`):
- Reports state Dockerfile.goreleaser, .goreleaser.yaml, and docker-entrypoint.sh are "excluded from manifest".
- Verification: `grep -i "Dockerfile.goreleaser\|\.goreleaser\.yaml\|docker-entrypoint" V06_STAGING_MANIFEST.tsv` returns **0 rows**.
- These files are **absent** from the manifest, not present as `exclude` entries.

**Verdict**: ✓ **CONTRADICTIONS CONFIRMED**. All report counts are out of sync with current disk. Current state: 570 total (1 header + 569 rows), 453 include, 116 exclude.

---

## 5. Dockerfile Line Numbers and Branch Name

**Branch misidentification**:
- `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:6` → "Branch: `release/v0.3.19`"
- `T16_CLOSURE_SUMMARY.md:6` → "Branch: `release/v0.3.19`"
- `V06_FORMAL_IMAGE_OFFLINE_REPORT.md:4` → "分支：`release/v0.3.19`"
- **Measured** (`git rev-parse --abbrev-ref HEAD`): `feat/v06-on-v0317`
- Only `T16_REAUDIT_COMPLETION_2026-11-28.md:6` has the correct branch name.

**Line number drift** in `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md`:
| Reference | Report Claim | Actual | Drift |
|---|---|---|---|
| ARG block | Lines 7–8 | 8–9 | +1 |
| apk install | Lines 20–26 | 20–31 | extends to 31 |
| BINARY COPY | Lines 44–50 | 45–53 | +1, extends to 53 |
| Non-root user | Lines 32–34 | 39–41 | +7 |
| HEALTHCHECK | Lines 51–52 | 57–58 | +6 |

**Hypothesis**: Report was written against an earlier revision of `Dockerfile.goreleaser`. Conclusions drawn from each snippet still hold; citations do not reproduce.

**Verdict**: ✓ **ERRORS CONFIRMED**. Branch name wrong in three reports. Line numbers systematically off by +1 to +6. Conclusions remain valid; citations do not.

---

## 6. Audit-Integrity Findings: Hadolint and DL3025

### Hadolint Provenance

**Claim** (`T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:54, :338`):
- "Hadolint analysis (**online tool**, used read-only)"
- "hadolint v2.12.0 (**online**, read-only)"

**Current verification**: `command -v hadolint` → `hadolint: not installed` on this system.

**Boundary conflict** (`T16_WORK_COMPLETION_STATUS.md:205-207`):
- "No network requests made … No production registry requests"

**Verdict**: ⚠ **UNRESOLVED**. Hadolint was run online (online tool), but boundary claims "no network requests". These warnings cannot be reproduced offline against this Dockerfile; tool is not installed locally. `V06_FORMAL_IMAGE_OFFLINE_REPORT.md` contains no hadolint claim, confining this to English reports.

### DL3025 Finding Points at Wrong Line

**Claim** (`T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:58, :347-348`):
```
-:57 DL3025 warning: Use arguments JSON notation for CMD and ENTRYPOINT arguments
```

**Measured** (`Dockerfile.goreleaser:57, :61-62`):
```
57  HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
58      CMD curl -f http://localhost:${SERVER_PORT:-8080}/health || exit 1
...
61  ENTRYPOINT ["/app/docker-entrypoint.sh"]
62  CMD ["/app/sub2api"]
```

**Finding assessment** at `:347-348`:
> "current shell form is compatible"

**Contradiction**: Both `ENTRYPOINT` and `CMD` **are already in JSON-array form** (lines 61-62), not shell form. The finding either:
1. Was run against a different Dockerfile revision, or
2. The line reference is wrong (actual finding may be elsewhere or fabricated).

**Current state**: No shell-form `ENTRYPOINT` or `CMD` exists to fix. Report conclusion holds accidentally; citation does not.

**Verdict**: ✗ **CONTRADICTION CONFIRMED**. DL3025 finding points to `line 57` (HEALTHCHECK), not to ENTRYPOINT/CMD. Current ENTRYPOINT and CMD are already JSON form. Finding appears inapplicable to current file.

---

## 7. Formal Build Status and Boundary

**Measured state**:
- **amd64 image**: NOT built, NOT in `docker image ls`, NOT passed.
- **arm64 image**: NOT built (failed at `apk add` due to APK index network denial), NOT in store, NOT passed.
- **Multi-arch manifest**: NOT merged, NOT passed.
- **Formal image smoke test**: NOT run (no image to test), NOT passed.
- **T16 formal image status**: **PARTIAL** / **NOT PASSED**.

**Recorded in formal.log**:
- Build stopped at step #8 (`RUN apk add`) due to: `ERROR: unable to select packages … exit code: 10` (network-boundary incident at APK mirror, not missing base images).

**Blocking external inputs** (`task-evidence.md:40`):
1. `docker.io/library/alpine:3.21` and `docker.io/library/postgres:18-alpine` with dual-arch manifest digests.
2. Alpine 3.21 `main`+`community` APK indices for x86_64 and aarch64.
3. The 10 declared packages plus transitive dependencies, dual-arch.

**Conclusion**: Restoring outbound network access to the Alpine APK mirror at build time (or pre-seeding an Alpine 3.21 derivative as `ALPINE_IMAGE`) is the binding constraint. No production Dockerfile change required; build environment requires network restoration.

**Verdict**: ✓ **VERIFIED**. Formal image boundary remains PARTIAL. All reports agree on that outcome despite disagreeing on cause and exact values.

---

## 8. Summary of Verified Contradictions

| # | Category | Finding | Severity | Evidence |
|---|---|---|---|---|
| **C1** | Package count | "11" in reports vs. 10 in Dockerfile | Nit | Dockerfile:20-31 (10 lines) |
| **C2** | Build failure cause | Reports cite missing base images; log shows network denial at APK fetch | **Important** | formal.log #8, task-evidence.md:40 |
| **C3** | Binary size (amd64) | 115,601,968 reported vs. 124,477,600 measured | Nit | sha256 matches; size is miscopy of arm64 value |
| **C4** | Binary size (formal-ctx) | 115,605,664 reported vs. 115,736,736 measured | Nit | 128 KB drift, aarch64 static ELF confirmed |
| **C5** | Manifest totals | Four different counts (558, 565, 566, 569) vs. 570 current | Nit | V06_STAGING_MANIFEST.tsv line count |
| **C6** | Dockerfile/goreleaser "excluded" | Claimed in manifest; actually absent (0 rows) | Nit | grep returns 0 |
| **C7** | Branch name | `release/v0.3.19` in three reports vs. `feat/v06-on-v0317` | Nit | git branch HEAD |
| **C8** | Dockerfile line numbers | Off by +1 to +6 systematically | Nit | Actual lines measured |
| **I1** | Hadolint provenance | Marked "online" but boundary claims "no network" | **Important** | T16_OFFLINE:54, T16_WORK_COMPLETION:205-207 |
| **I2** | DL3025 finding | Points to HEALTHCHECK line 57; ENTRYPOINT/CMD already JSON | **Important** | Dockerfile:57 vs. :61-62 |

---

## 9. Files Read and Preserved

- ✓ `Dockerfile.goreleaser` (not edited)
- ✓ `deploy/docker-entrypoint.sh` (not edited)
- ✓ `.goreleaser.yaml` (not edited)
- ✓ `V06_STAGING_MANIFEST.tsv` (not edited)
- ✓ `task-evidence.md` (not edited)
- ✓ `/private/tmp/v06-t16t17-verify.66665/formal.log` (read-only snapshot)
- ✓ `/private/tmp/v06-integrated-gate.0zlbi8hc/package-check/` binaries (measured, not moved)
- ✓ All T16 reports (measured, not edited)

---

## 10. Boundary Compliance

- ✗ No network requests  
- ✗ No pulls, registry queries, or Docker builds executed  
- ✓ No images produced or modified  
- ✓ No manifests edited, commits, pushes, tags, deployments, or credentials used  
- ✓ No staging/production changes  
- ✓ Read-only verification only  

---

**Report by**: Implementation sub-agent, T16 verification follow-up  
**Files written**: This report only (`T16_VERIFICATION_FOLLOW_UP_2026-11-28.md`)  
**Status**: Formal image build/manifest/smoke remain open (PARTIAL). No upgrade in this verification.
