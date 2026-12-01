# T16 Formal Build Failure — Log Spot Audit
**Date**: 2026-11-28  
**Workspace**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`  
**Log source**: `/private/tmp/v06-t16t17-verify.66665/formal.log`  
**Mode**: Read-only verification. No edits, no network, no Docker commands.  
**Scope**: Verify T16 build-failure claim against formal.log evidence.

---

## Build Failure Root Cause

### T16 Report Claim
From `T16_VERIFICATION_FOLLOW_UP_2026-11-28.md:12-13`:
- Base images `alpine:3.21` and `postgres:18-alpine` are "not in the local image store"
- "a re-run would fail first at base-image resolution"

### Formal.log Evidence

**Base image resolution — SUCCEEDED (Lines 7-23)**:
```
#2 [internal] load metadata for docker.io/library/alpine:3.21
#2 DONE 1.2s

#3 [internal] load metadata for docker.io/library/postgres:18-alpine
#3 DONE 2.2s

#5 [stage-1  1/11] FROM docker.io/library/alpine:3.21@sha256:bc21487…
#5 resolve docker.io/library/alpine:3.21@sha256:bc21487… done
#5 CACHED

#6 [pg-client 1/1] FROM docker.io/library/postgres:18-alpine@sha256:0115267a…
#6 resolve docker.io/library/postgres:18-alpine@sha256:0115267a… done
#6 CACHED
```

Both base images **resolved successfully** and were **cached** before build layer 2/11.

**Actual failure point — APK index fetch (Lines 29-55)**:
```
#8 [stage-1  2/11] RUN apk add --no-cache …
#8 0.033 fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/main/aarch64/APKINDEX.tar.gz
#8 5.044 WARNING: fetching https://dl-cdn.alpinelinux.org/alpine/v3.21/main: temporary error (try again later)
#8 5.044 fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/community/aarch64/APKINDEX.tar.gz
#8 10.05 WARNING: fetching https://dl-cdn.alpinelinux.org/alpine/v3.21/community: temporary error (try again later)
#8 10.05 ERROR: unable to select packages:
```

Build failed at step #8 (`RUN apk add`) when attempting to fetch Alpine package index from `dl-cdn.alpinelinux.org`.

Final error (line 86):
```
ERROR: failed to build: failed to solve: process "/bin/sh -c apk add --no-cache …" did not complete successfully: exit code: 10
```

---

## Verdict

**CONTRADICTION CONFIRMED**.

- **Report states**: Failure at base-image resolution
- **Formal.log shows**: Both base images resolved and cached (steps #5–#6, CACHED), build reached step #8, failed at APK index fetch (network-boundary incident)

**Root cause**: Network denial to `dl-cdn.alpinelinux.org` (Alpine package CDN), not missing base images.

**Evidence path**: `/private/tmp/v06-t16t17-verify.66665/formal.log:7-23` (resolution ✓), `:29-55` (network failure ✗)

---

## Files Read and Preserved
- ✓ `/private/tmp/v06-t16t17-verify.66665/formal.log` (read-only snapshot)
- ✓ No edits, no builds, no network, no credentials

---

**Status**: Build failure cause verified as network boundary (APK fetch), not base-image resolution.
