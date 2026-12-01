#!/usr/bin/env python3
"""轻量 secret scanning（CI 门禁 + 本地自检）。

目标：在不引入额外依赖的情况下，阻止常见敏感凭据误提交。

扫描模式：
- worktree（默认，发布门禁）：扫描「已跟踪文件 ∪ V06_STAGING_MANIFEST.tsv 中
  action=include 的未跟踪文件」，同时排除 action=exclude 的临时证据路径。
  manifest 缺失即失败，没有静默降级。
- tracked：只扫描 ``git ls-files`` 列出的已跟踪文件；必须显式指定
  （``make secret-scan-tracked``）。

安全边界（fail closed）：
- 不做无界目录遍历：文件集合只来自 ``git ls-files`` 与 manifest，绝不递归
  走进 .git、构建缓存或 100MB 临时证据树。
- manifest 缺失、表头/列数/action 非法、路径重复、绝对路径、``..`` 穿越、
  符号链接逃逸仓库根、include 路径不存在、当前修改/未跟踪路径未分类，
  都直接失败（退出码 2）。
- 每个候选文件都必须实际完成文本扫描：读取失败或无法按 UTF-8 解码即失败。
  include 项若是图片等非文本文件，manifest 必须显式分类为 ``binary-evidence``
  （扩展名受限），单独计数输出，绝不静默跳过。
- allowlist 只按「仓库相对路径 + 规则名 + 命中值 SHA-256」精确放行，
  同一行多个 token 逐个匹配，不会因一个已知值而放过同行其他值。

输出仅包含 file:line 与命中类型，不回显完整命中内容（避免二次泄露）。
"""

from __future__ import annotations

import argparse
import hashlib
import re
import subprocess
import sys
from dataclasses import dataclass, field
from pathlib import Path, PurePosixPath
from typing import Iterable, Sequence

MANIFEST_NAME = "V06_STAGING_MANIFEST.tsv"
MANIFEST_HEADER = ("action", "class", "path")
VALID_ACTIONS = ("include", "exclude")

# 非文本文件（图片、压缩包、PDF、构建产物）不做文本扫描。
# manifest 的 include 项若属于这些类型，必须显式分类为 NON_TEXT_CLASSES 之一，
# 否则失败；已跟踪的同类文件只计数输出。其余无法按 UTF-8 解码的文件一律失败。
SKIP_SUFFIXES = (".png", ".jpg", ".jpeg", ".gif", ".pdf", ".zip")
SKIP_PREFIXES = ("backend/bin/",)
NON_TEXT_CLASSES = frozenset({"binary-evidence"})


class ScanError(RuntimeError):
    """扫描配置或清单错误；调用方必须按 fail-closed 处理（退出码 2）。"""


# ---------------------------------------------------------------------------
# 规则与精确 allowlist
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class Rule:
    name: str
    pattern: re.Pattern[str]
    # allowlist 仅用于减少示例文档/占位符带来的误报
    allowlist: Sequence[re.Pattern[str]]


RULES: list[Rule] = [
    Rule(
        name="google_oauth_client_secret",
        # Google OAuth client_secret 常见前缀
        # 真实值通常较长；提高最小长度以避免命中文档里的占位符（例如 GOCSPX-your-client-secret）。
        pattern=re.compile(r"GOCSPX-[0-9A-Za-z_-]{24,}"),
        allowlist=(
            re.compile(r"GOCSPX-your-"),
            re.compile(r"GOCSPX-REDACTED"),
        ),
    ),
    Rule(
        name="google_api_key",
        # Gemini / Google API Key
        # 典型格式：AIza + 35 位字符。占位符如 'AIza...' 不会匹配。
        pattern=re.compile(r"AIza[0-9A-Za-z_-]{35}"),
        allowlist=(
            re.compile(r"AIza\.{3}"),
            re.compile(r"AIza-your-"),
            re.compile(r"AIza-REDACTED"),
        ),
    ),
]


@dataclass(frozen=True)
class AllowedFinding:
    """精确放行一个已知的、明确理由的命中。

    只按「仓库相对路径 + 规则名 + 命中子串的 SHA-256」三者同时匹配，
    不接受通配路径，也不按整个规则或整个类别放行。
    命中值只以摘要保存，仓库内不留明文。
    """

    path: str
    rule: str
    sha256: str
    reason: str


# 已知的公开内置 OAuth 安装客户端凭据。删除默认值会破坏官方客户端登录兼容，
# 运行时仍可通过环境变量覆盖（ANTIGRAVITY_OAUTH_CLIENT_SECRET / GEMINI_CLI_OAUTH_CLIENT_SECRET）。
ALLOWED_FINDINGS: tuple[AllowedFinding, ...] = (
    AllowedFinding(
        path="backend/internal/pkg/antigravity/oauth.go",
        rule="google_oauth_client_secret",
        sha256="1d2f041093fd95aa8995a038c711d50a7960da09a505381c09a745d6ad0ecc60",
        reason="Antigravity 内置 OAuth 客户端 secret 默认值（上游 6648e6506 引入），用于官方客户端兼容。",
    ),
    AllowedFinding(
        path="backend/internal/pkg/antigravity/oauth_test.go",
        rule="google_oauth_client_secret",
        sha256="1d2f041093fd95aa8995a038c711d50a7960da09a505381c09a745d6ad0ecc60",
        reason="断言 oauth.go 内置默认值的测试，与上一条为同一个值。",
    ),
    AllowedFinding(
        path="backend/internal/pkg/geminicli/constants.go",
        rule="google_oauth_client_secret",
        sha256="6a5f78b8b99dd4025e41ba11bf54c304c6af29f924c5569cc7865b2428ce03a9",
        reason="Gemini CLI 内置 OAuth 客户端 secret（上游 eea949853 引入），代码注释标注为公开客户端凭据。",
    ),
)


def is_allowed_finding(rel: str, rule_name: str, token: str, allowed: Sequence[AllowedFinding]) -> bool:
    digest = hashlib.sha256(token.encode("utf-8")).hexdigest()
    return any(a.path == rel and a.rule == rule_name and a.sha256 == digest for a in allowed)


# ---------------------------------------------------------------------------
# staging manifest
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class ManifestEntry:
    action: str
    cls: str
    path: str


@dataclass
class Manifest:
    entries: dict[str, ManifestEntry]
    include: tuple[str, ...]
    exclude: tuple[str, ...]
    exclude_dirs: tuple[str, ...]

    def counts(self) -> dict[tuple[str, str], int]:
        out: dict[tuple[str, str], int] = {}
        for entry in self.entries.values():
            key = (entry.action, entry.cls)
            out[key] = out.get(key, 0) + 1
        return out


def _normalize_manifest_path(raw: str) -> str:
    """校验并返回规范化的仓库相对 POSIX 路径。"""
    if not raw:
        raise ScanError("manifest 含空路径")
    if raw != raw.strip():
        raise ScanError(f"manifest 路径含首尾空白：{raw!r}")
    if any(ch in raw for ch in ("\x00", "\n", "\r")):
        raise ScanError(f"manifest 路径含控制字符：{raw!r}")
    if "\\" in raw:
        raise ScanError(f"manifest 路径不得使用反斜杠：{raw!r}")
    if raw.startswith("/"):
        raise ScanError(f"manifest 路径不得是绝对路径：{raw!r}")
    if re.match(r"^[A-Za-z]:", raw):
        raise ScanError(f"manifest 路径不得带盘符：{raw!r}")
    parts = raw.split("/")
    if any(part in ("", ".", "..") for part in parts):
        raise ScanError(f"manifest 路径含空段/`.`/`..`：{raw!r}")
    if str(PurePosixPath(raw)) != raw:
        raise ScanError(f"manifest 路径未规范化：{raw!r}")
    return raw


def _resolve_within(repo_root: Path, rel: str) -> Path:
    """解析路径并确认没有（经符号链接）逃逸仓库根。"""
    target = repo_root / rel
    try:
        resolved = target.resolve(strict=False)
    except OSError as exc:  # pragma: no cover - 平台相关
        raise ScanError(f"无法解析 manifest 路径：{rel}") from exc
    try:
        resolved.relative_to(repo_root)
    except ValueError as exc:
        raise ScanError(f"manifest 路径逃逸仓库根：{rel}") from exc
    return resolved


def parse_manifest(path: Path, repo_root: Path) -> Manifest:
    """严格解析 staging manifest；任何结构问题都 fail closed。"""
    repo_root = repo_root.resolve()
    if not path.is_file():
        raise ScanError(f"缺少 staging manifest：{path}")
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ScanError(f"无法读取 staging manifest：{path}") from exc
    except UnicodeDecodeError as exc:
        raise ScanError(f"staging manifest 不是 UTF-8：{path}") from exc

    lines = text.splitlines()
    if not lines:
        raise ScanError(f"staging manifest 为空：{path}")
    header = tuple(lines[0].lstrip("﻿").split("\t"))
    if header != MANIFEST_HEADER:
        raise ScanError(f"manifest 表头必须是 {'/'.join(MANIFEST_HEADER)}，实际：{header!r}")

    entries: dict[str, ManifestEntry] = {}
    include: list[str] = []
    exclude: list[str] = []
    for lineno, line in enumerate(lines[1:], start=2):
        if line == "":
            raise ScanError(f"manifest 第 {lineno} 行为空行")
        fields = line.split("\t")
        if len(fields) != 3:
            raise ScanError(f"manifest 第 {lineno} 行应为 3 列，实际 {len(fields)} 列")
        action, cls, raw = fields
        if action not in VALID_ACTIONS:
            raise ScanError(f"manifest 第 {lineno} 行 action 非法：{action!r}")
        if not re.fullmatch(r"[a-z][a-z0-9-]{0,63}", cls):
            raise ScanError(f"manifest 第 {lineno} 行 class 非法：{cls!r}")
        rel = _normalize_manifest_path(raw)
        _resolve_within(repo_root, rel)
        if rel in entries:
            raise ScanError(f"manifest 第 {lineno} 行路径重复：{rel}")
        entries[rel] = ManifestEntry(action=action, cls=cls, path=rel)
        (include if action == "include" else exclude).append(rel)

    if not include:
        raise ScanError("manifest 没有任何 action=include 条目")

    exclude_dirs = tuple(rel for rel in exclude if (repo_root / rel).is_dir())
    return Manifest(
        entries=entries,
        include=tuple(include),
        exclude=tuple(exclude),
        exclude_dirs=exclude_dirs,
    )


def is_excluded(rel: str, manifest: Manifest) -> bool:
    """精确路径或已分类的排除目录前缀。"""
    if rel in manifest.entries and manifest.entries[rel].action == "exclude":
        return True
    return any(rel == d or rel.startswith(d + "/") for d in manifest.exclude_dirs)


def is_classified(rel: str, manifest: Manifest) -> bool:
    return rel in manifest.entries or is_excluded(rel, manifest)


# ---------------------------------------------------------------------------
# git 枚举（有界）
# ---------------------------------------------------------------------------


def _git(repo_root: Path, *args: str) -> bytes:
    try:
        return subprocess.check_output(
            ["git", *args], cwd=repo_root, stderr=subprocess.PIPE
        )
    except (OSError, subprocess.CalledProcessError) as exc:
        raise ScanError(f"git 命令失败：git {' '.join(args)}") from exc


def git_tracked_files(repo_root: Path) -> list[str]:
    raw = _git(repo_root, "ls-files", "-z")
    return [p for p in raw.decode("utf-8", "surrogateescape").split("\0") if p]


def git_status_paths(repo_root: Path) -> list[str]:
    """``-z`` 解析 porcelain v1；重命名只取新路径。"""
    raw = _git(repo_root, "status", "--porcelain=v1", "-z", "--untracked-files=all")
    fields = raw.decode("utf-8", "surrogateescape").split("\0")
    paths: list[str] = []
    i = 0
    while i < len(fields):
        entry = fields[i]
        i += 1
        if not entry:
            continue
        if len(entry) < 4 or entry[2] != " ":
            raise ScanError(f"无法解析 git status 输出：{entry!r}")
        code, rel = entry[:2], entry[3:]
        paths.append(rel)
        if "R" in code or "C" in code:
            i += 1  # 跳过重命名/复制的原始路径
    return paths


# ---------------------------------------------------------------------------
# 扫描计划
# ---------------------------------------------------------------------------


@dataclass
class ScanPlan:
    mode: str
    files: list[Path]
    skipped: list[str]
    excluded: list[str]
    manifest: Manifest | None = None
    non_text_evidence: list[str] = field(default_factory=list)
    stats: dict[str, int] = field(default_factory=dict)


def _is_non_text_path(rel: str) -> bool:
    """按扩展名判断是否为可保留的非文本证据（图片等）。

    构建产物前缀（如 ``backend/bin/``）不算证据：那是产物，不随发布保留。
    """
    if any(rel.startswith(prefix) for prefix in SKIP_PREFIXES):
        return False
    return any(rel.endswith(suffix) for suffix in SKIP_SUFFIXES)


def should_skip(rel: str) -> bool:
    return _is_non_text_path(rel) or any(
        rel.startswith(prefix) for prefix in SKIP_PREFIXES
    )


def _check_file(repo_root: Path, rel: str) -> Path:
    """确认路径是仓库内的常规文件，否则 fail closed。"""
    target = repo_root / rel
    if not target.is_file():
        raise ScanError(f"扫描目标不是常规文件：{rel}")
    try:
        target.resolve(strict=True).relative_to(repo_root)
    except (OSError, ValueError) as exc:
        raise ScanError(f"扫描目标逃逸仓库根：{rel}") from exc
    return target


SCAN_MODES = ("tracked", "worktree")


def build_scan_plan(
    repo_root: Path,
    mode: str = "worktree",
    manifest_path: Path | None = None,
    *,
    tracked_files: Sequence[str] | None = None,
    status_paths: Sequence[str] | None = None,
) -> ScanPlan:
    """构造扫描集合。

    ``worktree`` 是默认且为发布门禁使用的严格模式：manifest 缺失、任何 git
    状态路径未分类都直接失败。``tracked`` 只扫描已跟踪文件，必须显式指定。
    没有“自动降级”模式。

    ``tracked_files`` / ``status_paths`` 仅供离线测试注入；生产调用传 None，
    由 git 枚举。
    """
    repo_root = repo_root.resolve()
    manifest_path = manifest_path or (repo_root / MANIFEST_NAME)

    if mode not in SCAN_MODES:
        raise ScanError(f"未知扫描模式：{mode}（允许：{', '.join(SCAN_MODES)}）")

    tracked = list(tracked_files) if tracked_files is not None else git_tracked_files(repo_root)

    if mode == "tracked":
        candidates: list[str] = []
        for rel in tracked:
            if rel not in candidates:
                candidates.append(rel)
        files: list[Path] = []
        skipped: list[str] = []
        for rel in candidates:
            if should_skip(rel):
                skipped.append(rel)
                continue
            target = repo_root / rel
            if not target.is_file():
                skipped.append(rel)  # 已删除/悬空，不在工作树中
                continue
            files.append(_check_file(repo_root, rel))
        return ScanPlan(
            mode="tracked",
            files=files,
            skipped=skipped,
            excluded=[],
            stats={"tracked": len(tracked), "scanned": len(files), "skipped": len(skipped)},
        )

    manifest = parse_manifest(manifest_path, repo_root)

    status = list(status_paths) if status_paths is not None else git_status_paths(repo_root)
    unclassified = sorted({rel for rel in status if not is_classified(rel, manifest)})
    if unclassified:
        preview = "\n".join(f"  - {rel}" for rel in unclassified[:20])
        more = "" if len(unclassified) <= 20 else f"\n  ... 另有 {len(unclassified) - 20} 项"
        raise ScanError(
            "当前修改/未跟踪路径未在 manifest 分类：\n"
            f"{preview}{more}\n"
            f"请更新 {MANIFEST_NAME}（action=include 或 exclude）。"
        )

    missing = [rel for rel in manifest.include if not (repo_root / rel).is_file()]
    if missing:
        preview = "\n".join(f"  - {rel}" for rel in missing[:20])
        raise ScanError(f"manifest 中 action=include 的路径不存在：\n{preview}")

    # exclude 不得覆盖已跟踪文件：git 仍会发布它们，排除只会制造扫描盲点。
    tracked_excluded = sorted(rel for rel in tracked if is_excluded(rel, manifest))
    if tracked_excluded:
        preview = "\n".join(f"  - {rel}" for rel in tracked_excluded[:20])
        raise ScanError(
            f"manifest 的 action=exclude 覆盖了已跟踪文件（仍会进入提交）：\n{preview}"
        )

    # 同一路径不得既 include 又被 exclude 目录前缀吞掉。
    contradictory = sorted(rel for rel in manifest.include if is_excluded(rel, manifest))
    if contradictory:
        preview = "\n".join(f"  - {rel}" for rel in contradictory[:20])
        raise ScanError(f"manifest 同时 include 且被 exclude 覆盖：\n{preview}")

    include_set = frozenset(manifest.include)
    # include 声明为非文本证据的条目：必须用非文本扩展名，且类名在白名单内。
    non_text_include = {
        rel: manifest.entries[rel].cls
        for rel in manifest.include
        if manifest.entries[rel].cls in NON_TEXT_CLASSES
    }
    bad_non_text = sorted(
        rel for rel in non_text_include if not _is_non_text_path(rel)
    )
    if bad_non_text:
        raise ScanError(
            f"以下 include 声明为 {sorted(NON_TEXT_CLASSES)} 但扩展名不是非文本类型："
            f"{bad_non_text[:20]}"
        )

    # 已跟踪文件 + manifest include，去重保持稳定顺序；exclude 精确/目录前缀剔除。
    candidates: list[str] = []
    seen: set[str] = set()
    for rel in [*tracked, *manifest.include]:
        if rel in seen:
            continue
        seen.add(rel)
        candidates.append(rel)

    files = []
    skipped = []
    excluded = []
    non_text_evidence: list[str] = []
    for rel in candidates:
        if is_excluded(rel, manifest):
            excluded.append(rel)
            continue
        if should_skip(rel):
            if rel in include_set:
                # include 的非文本文件必须是显式声明的证据，不能靠后缀静默跳过。
                if rel not in non_text_include:
                    raise ScanError(
                        f"include 项是非文本文件，必须在 manifest 中显式分类为 "
                        f"{sorted(NON_TEXT_CLASSES)} 之一，否则无法扫描：{rel}"
                    )
                non_text_evidence.append(rel)
            else:
                skipped.append(rel)  # 已跟踪的图片/压缩包等，仅计数
            continue
        target = repo_root / rel
        if not target.is_file():
            if rel in include_set:
                raise ScanError(f"include 路径不是常规文件：{rel}")
            skipped.append(rel)  # 已跟踪但已删除，无法扫描
            continue
        files.append(_check_file(repo_root, rel))

    excluded_paths = sorted(set(excluded) | set(manifest.exclude))
    return ScanPlan(
        mode="worktree",
        files=files,
        skipped=skipped,
        excluded=excluded_paths,
        manifest=manifest,
        non_text_evidence=non_text_evidence,
        stats={
            "tracked": len(tracked),
            "manifest_include": len(manifest.include),
            "manifest_exclude": len(manifest.exclude),
            "scanned": len(files),
            "non_text_evidence": len(non_text_evidence),
            "skipped_non_text": len(skipped),
            "excluded": len(excluded_paths),
            "status_paths": len(set(status)),
        },
    )


# ---------------------------------------------------------------------------
# 扫描
# ---------------------------------------------------------------------------


def scan_file(
    path: Path,
    repo_root: Path,
    allowed: Sequence[AllowedFinding] = ALLOWED_FINDINGS,
) -> list[tuple[str, int]]:
    rel = path.relative_to(repo_root).as_posix()
    # 读取失败或无法按 UTF-8 解码都必须失败：不能把“没扫到”当成“干净”。
    try:
        raw = path.read_bytes()
    except OSError as exc:
        raise ScanError(f"无法读取扫描文件：{rel}") from exc
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise ScanError(
            f"无法按 UTF-8 文本扫描（未知二进制或非文本）：{rel}；"
            "若是确需保留的非文本证据，请在 manifest 中以 binary-evidence 分类并使用图片等扩展名。"
        ) from exc

    findings: list[tuple[str, int]] = []
    for idx, line in enumerate(text.splitlines(), start=1):
        for rule in RULES:
            # finditer 逐 token 匹配：同一行的已知值不会掩盖同一行的新值。
            for m in rule.pattern.finditer(line):
                token = m.group(0)
                if any(pattern.search(token) for pattern in rule.allowlist):
                    continue
                if is_allowed_finding(rel, rule.name, token, allowed):
                    continue
                findings.append((f"{rel}:{idx} ({rule.name})", idx))
    return findings


# ---------------------------------------------------------------------------
# CLI
# ---------------------------------------------------------------------------


def main(argv: Sequence[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--repo-root",
        default=str(Path(__file__).resolve().parents[1]),
        help="仓库根目录（默认：脚本上两级目录）",
    )
    parser.add_argument(
        "--mode",
        choices=SCAN_MODES,
        default="worktree",
        help="worktree（默认，发布门禁）：已跟踪 ∪ manifest include，要求 manifest 存在且状态已分类；"
        "tracked：只扫已跟踪文件，需显式指定",
    )
    parser.add_argument(
        "--manifest",
        default=None,
        help=f"manifest 路径（默认：<repo-root>/{MANIFEST_NAME}）",
    )
    args = parser.parse_args(argv)

    repo_root = Path(args.repo_root).resolve()
    manifest_path = Path(args.manifest).resolve() if args.manifest else None

    try:
        plan = build_scan_plan(repo_root, args.mode, manifest_path)
    except ScanError as exc:
        sys.stderr.write(f"Secret scan BLOCKED (fail-closed): {exc}\n")
        return 2

    problems: list[str] = []
    try:
        for f in plan.files:
            for msg, _line in scan_file(f, repo_root):
                problems.append(msg)
    except ScanError as exc:
        sys.stderr.write(f"Secret scan BLOCKED (fail-closed): {exc}\n")
        return 2

    if problems:
        sys.stderr.write("Secret scan FAILED. Potential secrets detected:\n")
        for p in problems:
            sys.stderr.write(f"- {p}\n")
        sys.stderr.write(
            "\n请移除/改为环境变量注入，或使用明确的占位符（例如 GOCSPX-your-client-secret）。\n"
        )
        return 1

    detail = ", ".join(f"{key}={value}" for key, value in plan.stats.items())
    print(f"Secret scan OK (mode={plan.mode}, {detail})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
