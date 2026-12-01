#!/usr/bin/env python3
"""V06_STAGING_MANIFEST.tsv 一致性校验（离线、只读）。

用途：在发布/暂存前确认「当前 git status 的每一个修改/未跟踪路径」都被
manifest 分类，且 include 路径真实存在、关键发布产物没有漏分类。所有计数
从当前仓库动态计算，不依赖手写静态数字，避免计数漂移。

运行：
    python3 tools/verify_staging_manifest.py
    python3 tools/verify_staging_manifest.py --repo-root /path/to/worktree

退出码：0 通过；1 校验失败（含未分类路径/缺失路径）；2 manifest 或 git 错误。
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path
from typing import Iterable, Sequence

sys.path.insert(0, str(Path(__file__).resolve().parent))

import secret_scan as ss  # noqa: E402

# 独立于 manifest 的关键清单：即使有人误删 manifest 行，这里也会拦住。
REQUIRED_INCLUDE: tuple[str, ...] = (
    # V06 生产 Go（9）
    "backend/internal/service/grok_ac63_capacity.go",
    "backend/internal/service/grok_ac63_stream_idle.go",
    "backend/internal/service/grok_catalog_refresh.go",
    "backend/internal/service/grok_model_quota_block.go",
    "backend/internal/service/grok_spending_reauth.go",
    "backend/internal/service/grok_sticky_affinity.go",
    "backend/internal/service/grok_team_rate_limit.go",
    "backend/internal/service/openai_gateway_grok_chat_image_tools.go",
    "backend/internal/service/openai_gateway_grok_model_input.go",
    # 三个额度集成测试
    "backend/internal/repository/user_platform_quota_journal_integration_test.go",
    "backend/internal/repository/user_platform_quota_prune_integration_test.go",
    "backend/internal/repository/v06_t19_quota_admin_sql_redis_integration_test.go",
    # secret 扫描工具/测试与 manifest 自身
    "tools/secret_scan.py",
    "tools/test_secret_scan.py",
    "tools/verify_staging_manifest.py",
    "tools/test_verify_staging_manifest.py",
    "V06_STAGING_MANIFEST.tsv",
)

# 已知不应进入发布包的根目录临时审计稿（当前为 exclude）。
REQUIRED_EXCLUDE: tuple[str, ...] = ("AUDIT_V06_T16_QUOTA_REGISTRATION.md",)


class CheckError(RuntimeError):
    pass


def verify(
    repo_root: Path,
    manifest_path: Path | None = None,
    *,
    tracked_files: Sequence[str] | None = None,
    status_paths: Sequence[str] | None = None,
) -> dict[str, object]:
    repo_root = repo_root.resolve()
    manifest_path = manifest_path or (repo_root / ss.MANIFEST_NAME)

    # manifest 结构/缺失错误保持 ScanError（CLI 退出码 2），与扫描器一致；
    # 只有“清单内容不符合发布要求”才是 CheckError（退出码 1）。
    manifest = ss.parse_manifest(manifest_path, repo_root)

    tracked = list(tracked_files) if tracked_files is not None else ss.git_tracked_files(repo_root)
    status = list(status_paths) if status_paths is not None else ss.git_status_paths(repo_root)

    # 与扫描器共用同一套分类/存在性规则，避免两套逻辑漂移。
    try:
        plan = ss.build_scan_plan(
            repo_root,
            "worktree",
            manifest_path,
            tracked_files=tracked,
            status_paths=status,
        )
    except ss.ScanError as exc:
        raise CheckError(str(exc)) from exc
    assert plan.manifest is not None

    problems: list[str] = []

    for rel in REQUIRED_INCLUDE:
        entry = manifest.entries.get(rel)
        if entry is None:
            problems.append(f"关键 include 未分类：{rel}")
        elif entry.action != "include":
            problems.append(f"关键路径应为 include，实际 {entry.action}：{rel}")

    for rel in REQUIRED_EXCLUDE:
        entry = manifest.entries.get(rel)
        if entry is None:
            problems.append(f"关键 exclude 未分类：{rel}")
        elif entry.action != "exclude":
            problems.append(f"关键路径应为 exclude，实际 {entry.action}：{rel}")

    tracked_set = set(tracked)
    tracked_excluded = sorted(rel for rel in manifest.exclude if rel in tracked_set)
    if tracked_excluded:
        problems.append(
            "action=exclude 不能用于已跟踪文件（git 仍会发布它们）："
            + ", ".join(tracked_excluded)
        )

    # 当前根目录下的修改/未跟踪路径必须被分类（顶部报告/清单最容易漏）。
    root_paths = sorted({rel for rel in status if "/" not in rel})
    unclassified_root = [rel for rel in root_paths if not ss.is_classified(rel, manifest)]

    if problems:
        raise CheckError("；\n".join(problems))

    return {
        "repo_root": repo_root,
        "manifest": manifest,
        "plan": plan,
        "tracked": tracked,
        "status": status,
        "counts": manifest.counts(),
        "root_paths": root_paths,
        "unclassified_root": unclassified_root,
    }


def _print_report(result: dict[str, object]) -> None:
    repo_root: Path = result["repo_root"]  # type: ignore[assignment]
    manifest: ss.Manifest = result["manifest"]  # type: ignore[assignment]
    plan: ss.ScanPlan = result["plan"]  # type: ignore[assignment]
    tracked: list[str] = result["tracked"]  # type: ignore[assignment]
    status: list[str] = result["status"]  # type: ignore[assignment]
    counts: dict[tuple[str, str], int] = result["counts"]  # type: ignore[assignment]
    root_paths: list[str] = result["root_paths"]  # type: ignore[assignment]

    tracked_set = set(tracked)
    modified = [p for p in status if p in tracked_set]
    untracked = [p for p in status if p not in tracked_set]

    print("V06 staging manifest OK")
    print(f"  manifest entries: {len(manifest.entries)} "
          f"(include {len(manifest.include)} / exclude {len(manifest.exclude)})")
    print(f"  current git status: {len(status)} paths "
          f"(tracked-modified {len(modified)} / untracked {len(untracked)})")
    print(f"  tracked files: {len(tracked)}")
    missing = [rel for rel in manifest.include if not (repo_root / rel).is_file()]
    print(f"  include on disk: {len(manifest.include) - len(missing)} / missing {len(missing)}")
    stale_exclude = [rel for rel in manifest.exclude if not (repo_root / rel).exists()]
    print(f"  scan set: {len(plan.files)} files "
          f"(excluded {plan.stats.get('excluded', 0)}, "
          f"non-text evidence {plan.stats.get('non_text_evidence', 0)}, "
          f"skipped non-text {plan.stats.get('skipped_non_text', 0)})")
    print(f"  root-level status paths: {len(root_paths)} "
          f"({', '.join(root_paths) if root_paths else 'none'})")
    if stale_exclude:
        print(f"  note: {len(stale_exclude)} exclude 路径当前不存在（允许，视为未产生的证据）")
    print("  classes:")
    for (action, cls), n in sorted(counts.items()):
        print(f"    {action:8s} {cls:32s} {n}")


def main(argv: Sequence[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--repo-root",
        default=str(Path(__file__).resolve().parents[1]),
        help="仓库根目录（默认：脚本上两级目录）",
    )
    parser.add_argument("--manifest", default=None, help="manifest 路径覆盖")
    args = parser.parse_args(argv)

    repo_root = Path(args.repo_root).resolve()
    manifest_path = Path(args.manifest).resolve() if args.manifest else None
    try:
        result = verify(repo_root, manifest_path)
    except CheckError as exc:
        sys.stderr.write(f"V06 staging manifest FAILED:\n{exc}\n")
        return 1
    except ss.ScanError as exc:
        sys.stderr.write(f"V06 staging manifest BLOCKED (fail-closed): {exc}\n")
        return 2

    _print_report(result)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
