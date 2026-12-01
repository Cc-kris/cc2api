# T16 Image-Boundary Reconciliation — Review Sub-Agent

**Date**: 2026-11-28 (CST)
**Workspace**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
**Branch (measured)**: `feat/v06-on-v0317`
**Mode**: read-only reconciliation. No pull, build, push, registry, credentials, deploy, commit, tag, reset or clean.
**Scope**: resolve contradictory wording about APK and base-image availability across the T16 report set; state exactly what is structurally verified versus what was never executed.

---

## 0. Bottom line

**T16 formal image status is unchanged: NOT PASSED.** No amd64 image, no arm64 image, no merged manifest, no runtime smoke exists or was produced in any round under review. Every report in the set agrees on that outcome; they disagree on *why*, *how much*, and *which exact values*.

Six classes of contradiction survived cross-checking against the files on disk. None of them is a production-code defect. Two of them matter for audit integrity:

1. **The recorded build failure was a network denial at `apk add`, not a missing base image.** The T16 reports state the opposite cause and misdescribe their own cited log.
2. **Two lint findings were attributed to an "online tool" and cannot be reproduced against this Dockerfile**, and one of them points at a line that does not contain the construct it names.

Several exact-value claims (binary size, entrypoint permissions and behaviour, package count, manifest totals, branch name, Dockerfile line numbers) are wrong but do not change any conclusion.

---

## 1. Files compared

| File | Role in the set |
|---|---|
| `V06_FORMAL_IMAGE_OFFLINE_REPORT.md` | Original offline closure report (Chinese). Most careful of the set. |
| `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md` | English static-validation report, 8 sections. Most of the value errors live here. |
| `T16_CLOSURE_SUMMARY.md` | Executive summary derived from the above. |
| `T16_WORK_COMPLETION_STATUS.md` | Sub-agent work log derived from the above. |
| `T16_GORELEASER_CONTEXT_BOUNDARY_VALIDATION.md` | Focused `extra_files` staging check. |
| `T16_REAUDIT_COMPLETION_2026-11-28.md` | Re-audit narrative. |
| `Dockerfile.goreleaser` | Subject of the audit. |
| `.goreleaser.yaml` | Release config. |
| `.github/workflows/release.yml` | CI pipeline. |
| `deploy/docker-entrypoint.sh` | Runtime entrypoint. |
| `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/task-evidence.md` | Ledger of record. |
| `V06_STAGING_MANIFEST.tsv` | Manifest (read only; **not edited**). |

Local Docker metadata was read with daemon-local commands only: `docker image ls --digests`, `docker image inspect`, `docker buildx du [--verbose]`. No registry contact, no pull.

---

## 2. Contradictions, resolved

### C1 — APK package count: ten, not eleven

| Source | Claim |
|---|---|
| `Dockerfile.goreleaser:20-31` | **10** packages |
| `V06_FORMAL_IMAGE_OFFLINE_REPORT.md:18,216,244` | 10 packages; §5.2 uses "5/10 coverage" |
| `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:41,91,103,297,414` | "11 declared" / "11 total" (four places) |
| `T16_CLOSURE_SUMMARY.md:41` | "APK packages (11 declared)" |

The Dockerfile lists exactly ten: `ca-certificates`, `tzdata`, `curl`, `su-exec`, `libpq`, `zstd-libs`, `lz4-libs`, `krb5-libs`, `libldap`, `libedit`. `T16_OFFLINE`'s own bullet list at :92-102 enumerates ten and labels it "11 total". `V06_FORMAL` and its 5/10 arithmetic are correct.

**Resolved: ten.** The "11" is an internal miscount in the two English reports. No dependency is missing from the Dockerfile.

### C2 — Entrypoint script: permissions and behaviour are misdescribed

`deploy/docker-entrypoint.sh` measured this round:

```
-rw-r--r--@ 1 mac staff 778 Nov 19 16:47 deploy/docker-entrypoint.sh
git ls-files -s → 100644 47ab6bf1… deploy/docker-entrypoint.sh
grep -c umask  → 0
grep -n "exit 1" → (no match)
chown line → chown -R sub2api:sub2api /app/data 2>/dev/null || true
```

Against `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:137-149`, which claims the script is "executable (`755`)", "Sets `umask 0027` (security hardening)", and has "Error handling present for failed chown (exits 1)":

- It is **not** executable in the repo (mode 100644). `Dockerfile.goreleaser:53` `RUN chmod +x /app/docker-entrypoint.sh` supplies the bit at build time, so the image is unaffected.
- There is **no** `umask` statement.
- Failed `chown` is **swallowed** by `2>/dev/null || true` by design (the script's own comment at line 9 cites read-only mounts). It does not exit 1.

`T16_GORELEASER_CONTEXT_BOUNDARY_VALIDATION.md:69,120-123` gets this right — it records `-rw-r--r--` and correctly explains that the Dockerfile, not the repo, owns the executable bit. The two English reports contradict each other; the boundary-validation report is the accurate one.

### C3 — amd64 binary size is wrong in three places; the hash is right

| Value | Report claim | Measured |
|---|---|---|
| amd64 SHA-256 | `12845bd364f0…` | `12845bd364f0221e9a66f769e4854c97a984086b5ea46bdce75db1e12a016349` ✓ |
| amd64 size | `115,601,968` (`T16_OFFLINE:356`); "115.6 MB" (`T16_WORK_COMPLETION:72`) | **124,477,600** |
| arm64 SHA-256 | `0f8462fe5d31…` | `0f8462fe5d31e9c63720d481b7c2a92e5d05e29e9e72d78d465620d1983cfa27` ✓ |
| arm64 size | `115,605,664` | 115,605,664 ✓ |

Both hashes match `task-evidence.md:40` exactly, so the frozen artifacts are the right ones. Only the amd64 size figure is wrong — it looks like the arm64 size was copied into the amd64 row.

Related: `V06_FORMAL_IMAGE_OFFLINE_REPORT.md:82` says the stale arm64 context binary at `/private/tmp/v06-t16t17-verify.66665/formal-ctx/sub2api` is 115,605,664 bytes. Measured: **115,736,736**. `file` confirms `ELF 64-bit LSB executable, ARM aarch64, statically linked, stripped`. Same architecture, different byte count than claimed.

### C4 — The recorded build failure was a blocked APK fetch, not missing base images

This is the substantive one. `T16_OFFLINE:299-311` and `V06_FORMAL:180-186` both reason that a re-run would fail *first* at base-image resolution, because `alpine:3.21` and `postgres:18-alpine` are not in the local image store. The log both reports cite says otherwise:

```
/private/tmp/v06-t16t17-verify.66665/formal.log
#2 [internal] load metadata for docker.io/library/alpine:3.21      DONE 1.2s
#3 [internal] load metadata for docker.io/library/postgres:18-alpine DONE 2.2s
#5 [stage-1 1/11] FROM .../alpine:3.21@sha256:bc214871… resolve ... done
#5 CACHED
#6 [pg-client 1/1] FROM .../postgres:18-alpine@sha256:0115267a… resolve ... done
#6 CACHED
#8 RUN apk add --no-cache ca-certificates … libedit
#8 0.033 fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/main/aarch64/APKINDEX.tar.gz
#8 5.044 WARNING: fetching ...: temporary error (try again later)
#8 ERROR: unable to select packages: … (no such package) …
#8 ERROR: … exit code: 10
```

At that moment both base images resolved **and were cached**; the failure was `apk` being unable to reach `dl-cdn.alpinelinux.org`. The "no such package" lines are a downstream symptom of the index fetch failing, not evidence that the packages do not exist upstream. Every one of the ten packages the log lists as "no such package" is a standard Alpine 3.21 main/community package.

`task-evidence.md:26` already records this correctly, including the network-boundary incident:

> arm64 `Dockerfile.goreleaser` 执行到 `apk add`，因镜像构建环境无法取得 Alpine 3.21 的 APK 索引及依赖而失败 … worker 有一次 `docker run` 未指定 `--pull never`，Docker daemon 实际拉取了 PostgreSQL 镜像，违反本次离线要求。… `--network=none` 限制构建步骤网络，CLI 沙箱只限制宿主 CLI，二者无法证明 daemon 解析镜像及取层时断网。

**Resolved:** in the round that actually attempted a build, availability of the base images was *sufficient to reach the `apk` step*. What was missing was outbound network for the APK index at build time. The reports' "would fail at image resolution" reasoning describes today's image-store state, not the recorded failure, and neither report reconciles the two or mentions the recorded network violation.

### C5 — Digest-to-platform attribution is partly contradicted by its own log

`T16_CLOSURE_SUMMARY.md:97-107` assigns:
- `alpine:3.21` → amd64 = `sha256:bc214871…`, arm64 = "unavailable offline, must be fetched"
- `postgres:18-alpine` → amd64 = `sha256:ff64c9e3…`, arm64 = `sha256:0115267a…`

But `formal.log` is an **aarch64** build (it fetches the `aarch64` APKINDEX at `#8`) and its stage-1 `FROM` resolves to `alpine:3.21@sha256:bc214871…`. So `bc214871…` is usable for **arm64**, which contradicts its label as the amd64 digest. `V06_FORMAL_IMAGE_OFFLINE_REPORT.md:249` already warned about exactly this: the digests came from local pull records and offline you cannot confirm which platform manifest each one is, so a dual-arch digest list must be supplied.

The postgres assignment happens to agree with the log: `#6` uses `0115267a…` during the same aarch64 build, matching the "arm64" label. `ff64c9e3…` → amd64 remains unverified.

**Resolved:** platform attribution for `bc214871…` is **unresolved**, and the "amd64" label in `T16_CLOSURE_SUMMARY` is contradicted by the cited log. `V06_FORMAL`'s refusal to assert the mapping is the correct position.

### C6 — Manifest totals are inconsistent with each other and with disk

| Report | Claim |
|---|---|
| `T16_OFFLINE:383-389` | 558 entries; include 443 / exclude 115 |
| `T16_CLOSURE_SUMMARY.md:24` | 565 entries; include 449 / exclude 116 |
| `T16_WORK_COMPLETION_STATUS.md:112,157` | 566 entries; include 450 / exclude 116 |
| `T16_REAUDIT_COMPLETION.md:71,209` | 569 rows; include 452 |
| **Disk now** | **570 lines = 1 header + 569 data rows; include 453 / exclude 116 / action 1** |

Each report took its snapshot at a different point as rows were appended, so some drift is expected. But every one of them claims a passing `verify-staging-manifest`, and the current file matches none of the "include" counts. `T16_REAUDIT` is closest on total rows but is off by one on includes.

Separately, `T16_OFFLINE:390-399` and `T16_CLOSURE_SUMMARY.md:80-85` describe `Dockerfile.goreleaser`, `.goreleaser.yaml` and `deploy/docker-entrypoint.sh` as "excluded from manifest". A grep of `V06_STAGING_MANIFEST.tsv` for those three paths returns **0 rows** — they are simply absent, not present as `exclude`-classified entries. The conclusion ("present on disk, consistent with disk state") holds; the manifest characterisation does not.

### C7 — Smaller exact-value errors

| Item | Report | Actual |
|---|---|---|
| Branch | `release/v0.3.19` in `T16_OFFLINE:6`, `T16_CLOSURE_SUMMARY:6`, `V06_FORMAL:4` | `feat/v06-on-v0317` (`T16_REAUDIT:6` is the only correct one) |
| Dockerfile ARG lines | `:65` says "Lines 7–8" | 8–9 |
| apk block lines | `:75` says "Line 20–26" | 20–31 |
| binary COPY lines | `:109` says "Lines 44–50" | 45–53 |
| non-root user lines | `:155` says "Lines 32–34" | 39–41 |
| HEALTHCHECK lines | `:165` says "Lines 51–52" | 57–58 |
| CI job lines | `:207` says "lines 115–138"; `:233` says "lines 70–83" | qemu 122, buildx 125, goreleaser 176, `needs:` 88 |
| `docker_manifests` excerpt | `:189-195` shows 2 entries with `{{ owner }}`/`{{ version }}` | 8 entries; `{{ .Env.DOCKERHUB_USERNAME }}` and `{{ .Env.GITHUB_REPO_OWNER_LOWER }}` |

The line-number drift is systematic and consistent with the English report being written against an earlier revision of `Dockerfile.goreleaser`. The conclusions drawn from each snippet still hold; the citations do not reproduce.

---

## 3. Audit-integrity findings

### I1 — Hadolint was reportedly run online, in a round that claims zero network

`T16_OFFLINE_AUDIT_STATIC_VALIDATION.md:54` — "Hadolint analysis (**online tool**, used read-only)" — and again at `:338`, "hadolint v2.12.0 (**online**, read-only)". `T16_WORK_COMPLETION_STATUS.md:205-207` then states "No network requests made … No production registry requests".

`hadolint` is not installed locally (`command -v hadolint` → not found). These two warnings cannot be reproduced offline against this file, and their provenance conflicts with the round's own boundary claim. `V06_FORMAL` contains no hadolint claim at all, so this is confined to the English reports.

### I2 — The DL3025 finding points at the wrong line and the wrong construct

`T16_OFFLINE:58` records:

```
-:57 DL3025 warning: Use arguments JSON notation for CMD and ENTRYPOINT arguments
```

Line 57 of `Dockerfile.goreleaser` is the `HEALTHCHECK` instruction. `ENTRYPOINT` (line 61) and `CMD` (line 62) are **already** in JSON-array form:

```dockerfile
61 ENTRYPOINT ["/app/docker-entrypoint.sh"]
62 CMD ["/app/sub2api"]
```

So the quoted finding does not describe the current file: either it was run against a different revision, or the line reference is fabricated. `:347-348` then builds an assessment on top of it ("current shell form is compatible"), which is also wrong — the current file is not shell form. `T16_CLOSURE_SUMMARY.md:50` inherits the same claim.

The DL3018 finding (`:20`, unpinned `apk add`) is correctly located and correctly judged non-blocking.

### I3 — BuildKit "zero blobs" is not verified here and is contradicted by cache metadata

`V06_FORMAL:136-143` asserts `buildkit/content/blobs/sha256` does not exist and blob count is 0. Measured today with `docker buildx du --verbose`:

```
Description: pulled from docker.io/library/alpine:3.21@sha256:bc214871…
Type:        regular          Size: 12.09MB   Last used: 9 days ago    Reclaimable: true
Type:        regular          Size: 12.77MB   Last used: 16 hours ago  Reclaimable: true
```

These are non-zero-sized `regular` cache records, not metadata-only stubs. A read-only probe of the Docker VM to count `buildkit/content/blobs/sha256` was attempted and **did not execute** — `docker run` rejected the argument list, no container started and no image was resolved, so the VM-internal count remains unverified this round.

**Status: unresolved.** The claim "blob count is 0" is not supported by the daemon-visible cache, but I cannot confirm or refute the VM-internal filesystem from here without mounting it.

---

## 4. What this round did NOT do (and that no report in the set did either)

- No `docker pull`, no registry query, no `docker build`/`buildx build`, no `--push`.
- No image was produced. `docker image inspect alpine:3.21` and `postgres:18-alpine` both return `No such image`.
- No multi-arch manifest merge was executed or inspected.
- No container smoke test of a formal image. Nothing to run.
- No APK repository was constructed, and none was faked.
- No Dockerfile, goreleaser config, CI workflow, entrypoint, ledger, manifest or production code was modified.

---

## 5. Structurally verified (read-only, this round)

| # | Check | Evidence |
|---|---|---|
| 1 | `Dockerfile.goreleaser` is 2052 bytes / 62 lines, two stages (`pg-client`, final), builds only from pre-built artifacts | whole file |
| 2 | Base-image ARGs present with defaults; **no** `build_arg` override anywhere in `.goreleaser.yaml`, so defaults are what a formal build uses | `Dockerfile.goreleaser:8-9,11,13`; grep `build_arg` in `.goreleaser.yaml` → no match |
| 3 | Ten `apk` packages; `curl` backs `HEALTHCHECK`, `su-exec` backs the entrypoint | `:20-31`, `:57-58`, `:13` of entrypoint |
| 4 | Three `COPY --from=pg-client` (pg_dump, psql, libpq.so.5*) plus two context COPYs (`sub2api`, entrypoint) | `:35-37,46,52` |
| 5 | Non-root uid/gid 1000; `EXPOSE 8080`; JSON `ENTRYPOINT`/`CMD` | `:40-41,55,61-62` |
| 6 | Four docker entries (`amd64`, `arm64`, `ghcr-amd64`, `ghcr-arm64`), each `dockerfile: Dockerfile.goreleaser`, `use: buildx`, `extra_files: deploy/docker-entrypoint.sh`, explicit `--platform` | `.goreleaser.yaml:51-104` |
| 7 | GHCR entries additionally carry `org.opencontainers.image.source`; DockerHub entries skip via `DOCKERHUB_USERNAME=skip` | `:82-95`, `:54,69` |
| 8 | Eight `docker_manifests` (4 DockerHub + 4 GHCR), each merging `-amd64` + `-arm64` | `:113-158` |
| 9 | `extra_files` path matches the Dockerfile COPY path exactly and is Git-tracked | `deploy/docker-entrypoint.sh`, mode 100644 |
| 10 | CI: QEMU → buildx → goreleaser v7, `SIMPLE_RELEASE` switches to `.goreleaser.simple.yaml` | `release.yml:88,122,125,176,179` |
| 11 | Both frozen binaries present; **SHA-256 matches `task-evidence.md:40` exactly** | amd64 `12845bd3…`, arm64 `0f8462fe…` |
| 12 | Both binaries are static, stripped, correct architecture; arm64 context copy also confirmed aarch64 static ELF | `file` on all three paths (binary contents inspected by `file` and `shasum` only; nothing executed) |
| 13 | Local image store has neither required base image; `postgres:18.1-alpine3.23`, `postgres:17-alpine`, `redis:7/8.4-alpine` are present and are not substitutes | `docker image inspect`, `docker image ls --digests` |

---

## 6. Not structurally verified / not executed

| Item | Why |
|---|---|
| amd64 image build | Requires APK reachability or a pre-seeded Alpine 3.21 base. Not attempted. |
| arm64 image build | Same. Never succeeded in any recorded round. |
| OCI manifest merge | Depends on both platform images existing. |
| Container smoke (`/health` 200) | Depends on a built image. Note the smoke commands suggested in the reports (`docker run … curl -f http://localhost:8080/health`) cannot pass without a running server and its database/Redis dependencies; they are not a valid standalone smoke as written. |
| Platform attribution of `bc214871…` | Unresolved; contradicted by `formal.log` (see C5). |
| BuildKit VM-internal blob count | Probe did not execute (see I3). |
| Hadolint findings | Not reproducible offline; tool absent locally (see I1, I2). |
| Exact `verify-staging-manifest` pass state | Manifest is worker-owned and was not executed or edited here. |

---

## 7. Formal boundary preserved

- **amd64 formal image: NOT built, NOT passed.**
- **arm64 formal image: NOT built, NOT passed.**
- **Multi-arch manifest: NOT merged, NOT passed.**
- **Formal image smoke: NOT run, NOT passed.**
- **T16 remains PARTIAL.** Nothing in this reconciliation upgrades it, and no report in the set should be read as doing so.

The minimum external inputs are unchanged from `V06_FORMAL_IMAGE_OFFLINE_REPORT.md:237-249`, with one correction:

1. `docker.io/library/alpine:3.21` and `docker.io/library/postgres:18-alpine`, **with dual-arch manifest digests** — and the digest list must be supplied rather than inferred from pull records.
2. Alpine 3.21 `main`+`community` APK indices for x86_64 and aarch64.
3. The ten declared packages plus transitive dependencies, dual-arch.

Reaching these is necessary and, per C4, was already the binding constraint at the recorded failure — restore outbound access to the APK mirror at build time (or pre-seed a dependency-complete `alpine:3.21` derivative passed as `ALPINE_IMAGE`) and the build path needs no production change.

---

## 8. Corrections the owning workers should apply

These are pointers only; I did not edit any file other than creating this report.

| File | Correction |
|---|---|
| `T16_OFFLINE_AUDIT_STATIC_VALIDATION.md` | :41,91,103,297,414 "11" → 10; :137-149 entrypoint permissions/umask/exit; :353-357 amd64 size; :54,338 drop the "online" hadolint provenance and re-derive locally or mark unverified; :58,347-348 delete the DL3025 finding; :65,75,109,155,165,207,233 line references; :299-311 failure cause; :189-195 manifest excerpt |
| `T16_CLOSURE_SUMMARY.md` | :41 package count; :97-107 digest platform attribution; :24 manifest totals; :80-85 "excluded" wording; :156 "clear BuildKit cache" conflicts with the no-clean boundary |
| `T16_WORK_COMPLETION_STATUS.md` | :72 amd64 size; :205-207 network claim vs the hadolint provenance; :112,157 manifest totals |
| `T16_REAUDIT_COMPLETION_2026-11-28.md` | :71,209 include count (452 → 453 on current disk) |
| `V06_FORMAL_IMAGE_OFFLINE_REPORT.md` | :82 formal-ctx size; :136-143 "blob count 0" needs the VM measurement or a softer claim |

The transition commands quoted at `T16_OFFLINE:419-426,489-495`, `T16_CLOSURE_SUMMARY:211-217` and `T16_WORK_COMPLETION:187-193` are structurally wrong and should not be copied: a single `buildx build --platform=linux/amd64,linux/arm64` with `--tag X-amd64 --tag X-arm64` yields **one** multi-platform image carrying two tags, not one image per architecture. GoReleaser does the opposite — two independent builds at `.goreleaser.yaml:56,71`, then manifest merge at `:113-158`. Those commands also carry `--push`, which contradicts the offline boundary stated in the same documents. `T16_REAUDIT:184-193` replaces them with `docker manifest create`, a third different mechanism.

---

## 9. Note on manifest inclusion

This report is intentionally **not** added to `V06_STAGING_MANIFEST.tsv` — the manifest is worker-owned and outside this review's write scope. The manifest owner may add:

```
include	root-report	T16_IMAGE_BOUNDARY_RECONCILIATION_review-subagent_2026-11-28.md
```

---

**Report by**: T16 review sub-agent
**Files written**: this file only
**Boundary**: no network, no pulls, no image builds, no registry, no credentials, no production data, no deploy, no commit, no tag, no reset, no clean.
