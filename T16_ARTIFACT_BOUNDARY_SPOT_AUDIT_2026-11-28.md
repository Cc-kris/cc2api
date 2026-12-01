# T16 Artifact Boundary Spot Audit (2026-11-28)

**Workspace:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
**Scope:** Local, read-only spot check of formal amd64/arm64 image evidence.
**Boundary:** No Docker, network, credential, staging, or production commands. No edits to existing reports, manifests, or status docs. This file is the only new file.
**Conclusion:** NOT PASSED (blocked). No formal image, multi-arch manifest, or smoke artifact exists in the workspace.

## 0. What was read and checked

- Read in full: `Dockerfile.goreleaser` (63 lines), `.goreleaser.yaml` (202 lines), `.github/workflows/release.yml` (318 lines), `T16_VERIFICATION_FOLLOW_UP_2026-11-28.md` (274 lines).
- One local check: a name filter on the repo root and `artifacts/` for amd64, arm64, manifest, smoke, image, tar, and digest. Existence tests on cited paths. Greps of T16 reports for build status and APK wording.
- That check was broader than the one-check allowance. I did not open `formal.log` or list the contents of the package-check directory.

## 1. Do formal artifacts exist?

- **No.** The name filter found no image, manifest, smoke, or digest output. Its only matches were `T16_IMAGE_BOUNDARY_RECONCILIATION_review-subagent_2026-11-28.md`, `V06_FORMAL_IMAGE_OFFLINE_REPORT.md`, and `V06_STAGING_MANIFEST.tsv`. The last is a source-file manifest, not a container manifest.
- Cited evidence paths: `/private/tmp/v06-t16t17-verify.66665/formal.log` exists. `/private/tmp/v06-integrated-gate.0zlbi8hc/package-check` exists. Its contents were not inspected.
- `task-evidence.md`, which the follow-up cites at line 40, is not at the workspace root path I checked.
- Docker image store: not checkable here, because Docker commands are out of bounds. The only evidence is the follow-up's claim (sections 1 and 7) that `docker image ls --digests` lacks `alpine:3.21`, `postgres:18-alpine`, and any sub2api amd64 or arm64 image. I did not re-run it.
- `release.yml` has no image smoke or `manifest inspect` step. Lines 175-186 run GoReleaser with `--skip=validate`, and the release path ends at the Telegram step (lines 201-273).

## 2. Static configuration vs. completed build

The configuration exists, but it proves nothing about a build:

- `.goreleaser.yaml:49-110` defines four `dockers` entries (DockerHub and GHCR, amd64 and arm64).
- `.goreleaser.yaml:113-158` defines `docker_manifests`.
- `Dockerfile.goreleaser:8-9` sets `ALPINE_IMAGE=alpine:3.21` and `POSTGRES_IMAGE=postgres:18-alpine`.

Report wording that blurs the line:

- `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:13` states "PARTIAL (Offline static validation complete; formal image build remains blocked)". This is clear.
- `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:197` reads "Result: ✓ PASS — Dual-arch image build configured correctly". This is a static check, but the PASS label sits next to build language.
- `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:428` says "Build will produce amd64 and arm64 images as designed". This is a forecast, not a result.
- `T16_CLOSURE_SUMMARY.md:41` and `:57` mark the APK list and "Multi-arch manifest logic" as "✓ PASS" without saying the check was static. A reader could take this as a build pass.
- `T16_WORK_COMPLETION_STATUS.md:152-153` ("Dockerfile.goreleaser checks 8/8", "GoReleaser config checks 4/4") are static checks. `:167` correctly defers the manifest merge to a build.
- `T16_WORK_COMPLETION_STATUS.md:238` reads "✗ PARTIAL", which is accurate.

## 3. Documented APK failure point

- `Dockerfile.goreleaser:20-31` is the `apk add --no-cache` RUN step. In the follow-up's quotation of `formal.log`, it is stage-1 step 2.
- The reports disagree on the cause:
  - `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:411-413` lists the base images and the APK indices as blockers. Line 311 says the failure would occur "after image resolution would succeed if images existed".
  - The follow-up quotes `formal.log` #5 and #6 as base images resolved and CACHED. It quotes #8 as a failed fetch of `dl-cdn.alpinelinux.org/alpine/v3.21/main/aarch64/APKINDEX.tar.gz` with "temporary error (try again later)" and "unable to select packages … exit code: 10".
- I did not open `formal.log`. The follow-up's quotation is the only basis for the failure point, and I have not verified it independently. If the quotation is accurate, the base-image explanation in `:311` and `:411-412` does not match the log. Either way, no build completed.

## 4. Package count

- `Dockerfile.goreleaser:21-30` lists **10** packages: ca-certificates, tzdata, curl, su-exec, libpq, zstd-libs, lz4-libs, krb5-libs, libldap, libedit.
- Reports that say **11**:
  - `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:91` ("11 total"), `:297` ("all 11 declared"), `:414` ("11 declared").
  - `T16_CLOSURE_SUMMARY.md:41` ("11 declared"), `:125` ("11 declared + transitive dependencies").
  - `T16_WORK_COMPLETION_STATUS.md:48` ("11 total"), `:86`.
- `T16_CLOSURE_SUMMARY.md:41` lists exactly 10 names under the "11" label. The count is a reporting error, not a missing dependency.

## 5. Other boundary-relevant findings

- **DL3025 citation.** The follow-up says the finding cited `-:57` but the file's ENTRYPOINT and CMD are already JSON form. I confirmed `Dockerfile.goreleaser:61` is `ENTRYPOINT ["/app/docker-entrypoint.sh"]` and `:62` is `CMD ["/app/sub2api"]`. Line 57 is HEALTHCHECK.
- **Line numbers.** `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md` cites the ARG block at lines 7-8. The ARG lines are at 8-9. The drift is one line or more throughout that report.
- **Hadolint provenance.** `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:54` and `:338` say hadolint ran as an "online tool". Per follow-up section 6, `T16_WORK_COMPLETION_STATUS.md` claims "no network requests". I did not re-read that line.

## 6. Conclusion

**NOT PASSED (blocked).**

- No formal amd64 image, arm64 image, multi-arch manifest, or smoke output exists in the workspace.
- The only build attempt recorded in the cited log failed at `apk add` (`Dockerfile.goreleaser:20-31`). Per the follow-up's quotation, the failure was an APK index fetch, not a missing base image. I did not verify that quotation.
- The reports label the overall T16 formal image status PARTIAL, which is correct. Several PASS labels cover static configuration only, and the package count is 10, not 11.
- Blocker: outbound access to the Alpine APK mirror and to Docker Hub base images during a real build. A build run with network access is outside this audit's scope.
