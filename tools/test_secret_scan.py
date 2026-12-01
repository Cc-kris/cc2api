#!/usr/bin/env python3
"""tools/secret_scan.py 的离线自测。

运行：python3 tools/test_secret_scan.py

覆盖：
- 精确 allowlist 只放行「文件 + 规则 + 摘要」全部匹配的命中；
- 同一值出现在其他文件、同一行另有新值、同一行多个新值都逐个报错；
- 其他形态的秘密仍被检出；
- staging manifest 严格解析（表头/列数/action/重复/绝对路径/穿越/符号链接逃逸）；
- worktree 模式扫描 include 未跟踪文件、排除 exclude、未分类与缺失路径 fail closed。

夹具用拼接构造，本文件自身不含可被扫描命中的字面量。
"""

from __future__ import annotations

import hashlib
import io
import os
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import secret_scan as ss  # noqa: E402

SECRET_A = "GOCSPX-" + "AbCdEfGhIjKlMnOpQrStUvWx" + "yz0123"
SECRET_B = "GOCSPX-" + "ZyXwVuTsRqPoNmLkJiHgFe" + "dcba9876"
SECRET_C = "GOCSPX-" + "QqWwEeRrTtYyUuIiOoPpAa" + "sdfg5678"
AIZA_KEY = "AIza" + "0123456789abcdefghijklmnopqrstuvwxy"
PATH_A = "backend/internal/pkg/antigravity/oauth.go"
RULE = "google_oauth_client_secret"
HEADER = "action\tclass\tpath"


def _allow(path: str, token: str, rule: str = RULE) -> ss.AllowedFinding:
    return ss.AllowedFinding(
        path=path,
        rule=rule,
        sha256=hashlib.sha256(token.encode("utf-8")).hexdigest(),
        reason="test fixture",
    )


class SecretScanTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name).resolve()

    def tearDown(self) -> None:
        self._tmp.cleanup()

    # -- 基础扫描 / allowlist ------------------------------------------------

    def _write(self, rel: str, content: str) -> Path:
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")
        return p

    def _scan(self, rel: str, content: str, allowed) -> list[tuple[str, int]]:
        p = self._write(rel, content)
        return ss.scan_file(p, self.root, allowed)

    def test_exact_file_and_value_passes(self) -> None:
        allowed = (_allow(PATH_A, SECRET_A),)
        self.assertEqual(self._scan(PATH_A, f'v = "{SECRET_A}"\n', allowed), [])

    def test_same_value_in_other_file_is_reported(self) -> None:
        allowed = (_allow(PATH_A, SECRET_A),)
        self.assertEqual(len(self._scan("other/leak.go", f'v = "{SECRET_A}"\n', allowed)), 1)

    def test_other_value_in_allowlisted_file_is_reported(self) -> None:
        allowed = (_allow(PATH_A, SECRET_A),)
        self.assertEqual(len(self._scan(PATH_A, f'v = "{SECRET_B}"\n', allowed)), 1)

    def test_allowed_value_plus_new_value_on_one_line_reports_the_new_one(self) -> None:
        allowed = (_allow(PATH_A, SECRET_A),)
        line = f'a = "{SECRET_A}"; b = "{SECRET_B}"\n'
        self.assertEqual(len(self._scan(PATH_A, line, allowed)), 1)

    def test_two_new_values_on_one_line_are_both_reported(self) -> None:
        allowed = (_allow(PATH_A, SECRET_A),)
        line = f'a = "{SECRET_B}"; b = "{SECRET_C}"\n'
        self.assertEqual(len(self._scan(PATH_A, line, allowed)), 2)

    def test_allowlisted_path_prefix_is_not_treated_as_exact(self) -> None:
        allowed = (_allow(PATH_A, SECRET_A),)
        self.assertEqual(len(self._scan(PATH_A + ".bak", f'v = "{SECRET_A}"\n', allowed)), 1)

    def test_rule_mismatch_is_reported(self) -> None:
        allowed = (_allow(PATH_A, AIZA_KEY, rule=RULE),)
        self.assertEqual(len(self._scan(PATH_A, f'k = "{AIZA_KEY}"\n', allowed)), 1)

    def test_unknown_oauth_secret_is_reported_with_default_allowlist(self) -> None:
        self.assertEqual(len(self._scan("app/config.go", f'v = "{SECRET_B}"\n', ss.ALLOWED_FINDINGS)), 1)

    def test_unknown_google_api_key_is_reported_with_default_allowlist(self) -> None:
        self.assertEqual(len(self._scan("app/config.go", f'k = "{AIZA_KEY}"\n', ss.ALLOWED_FINDINGS)), 1)

    def test_placeholders_are_not_reported(self) -> None:
        text = 'a = "GOCSPX-your-client-secret"\nb = "AIza-your-key"\nc = "AIza..."\n'
        self.assertEqual(self._scan("docs/readme.go", text, ss.ALLOWED_FINDINGS), [])

    def test_default_allowlist_is_exact_path_and_hash(self) -> None:
        self.assertTrue(ss.ALLOWED_FINDINGS)
        for a in ss.ALLOWED_FINDINGS:
            self.assertNotIn("*", a.path)
            self.assertRegex(a.sha256, r"^[0-9a-f]{64}$")
            self.assertTrue(a.reason)

    # -- manifest 解析 -------------------------------------------------------

    def _manifest(self, rows: list[tuple[str, str, str]], header: str = HEADER) -> Path:
        p = self.root / ss.MANIFEST_NAME
        lines = [header] + ["\t".join(row) for row in rows]
        p.write_text("\n".join(lines) + "\n", encoding="utf-8")
        return p

    def test_manifest_parses_and_counts(self) -> None:
        self._write("keep.go", "package keep\n")
        p = self._manifest([
            ("include", "untracked-go-prod", "keep.go"),
            ("exclude", "temp-artifact", "evidence/report.md"),
        ])
        m = ss.parse_manifest(p, self.root)
        self.assertEqual(m.include, ("keep.go",))
        self.assertEqual(m.exclude, ("evidence/report.md",))
        self.assertEqual(m.entries["keep.go"].cls, "untracked-go-prod")

    def test_manifest_missing_fails_closed(self) -> None:
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(self.root / ss.MANIFEST_NAME, self.root)

    def test_manifest_bad_header_fails(self) -> None:
        p = self._manifest([("include", "c", "a.go")], header="action\tpath")
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(p, self.root)

    def test_manifest_bad_action_fails(self) -> None:
        p = self._manifest([("add", "c", "a.go")])
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(p, self.root)

    def test_manifest_wrong_column_count_fails(self) -> None:
        p = self._manifest([("include", "c")])
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(p, self.root)

    def test_manifest_absolute_path_rejected(self) -> None:
        p = self._manifest([("include", "c", "/etc/passwd")])
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(p, self.root)

    def test_manifest_traversal_rejected(self) -> None:
        p = self._manifest([("include", "c", "../outside.go")])
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(p, self.root)

    def test_manifest_duplicate_path_rejected(self) -> None:
        p = self._manifest([
            ("include", "c", "a.go"),
            ("exclude", "c", "a.go"),
        ])
        with self.assertRaises(ss.ScanError):
            ss.parse_manifest(p, self.root)

    def test_manifest_symlink_escape_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as outside_tmp:
            outside = Path(outside_tmp).resolve()
            (outside / "secret.go").write_text("package outside\n", encoding="utf-8")
            try:
                os.symlink(outside, self.root / "link")
            except (OSError, NotImplementedError):  # pragma: no cover
                self.skipTest("platform does not support symlinks")
            p = self._manifest([("include", "c", "link/secret.go")])
            with self.assertRaises(ss.ScanError):
                ss.parse_manifest(p, self.root)

    # -- worktree 扫描计划 ---------------------------------------------------

    def _worktree(self, rows, tracked, status):
        p = self._manifest(rows)
        return ss.build_scan_plan(
            self.root, "worktree", p, tracked_files=tracked, status_paths=status
        )

    def test_untracked_include_secret_is_caught(self) -> None:
        leak = self._write("backend/new_prod.go", f'v = "{SECRET_B}"\n')
        plan = self._worktree(
            [("include", "untracked-go-prod", "backend/new_prod.go")],
            tracked=[],
            status=["backend/new_prod.go"],
        )
        self.assertEqual(plan.mode, "worktree")
        self.assertEqual([p.name for p in plan.files], ["new_prod.go"])
        self.assertEqual(len(ss.scan_file(leak, self.root, ss.ALLOWED_FINDINGS)), 1)

    def test_tracked_file_is_scanned_even_if_only_listed_in_manifest_as_modified(self) -> None:
        leak = self._write("backend/tracked.go", f'v = "{SECRET_B}"\n')
        plan = self._worktree(
            [("include", "tracked-modified", "backend/tracked.go")],
            tracked=["backend/tracked.go"],
            status=["backend/tracked.go"],
        )
        self.assertEqual(len(plan.files), 1)
        self.assertEqual(len(ss.scan_file(leak, self.root, ss.ALLOWED_FINDINGS)), 1)

    def test_excluded_file_is_not_scanned(self) -> None:
        self._write("keep.go", "package keep\n")
        self._write("evidence/leak.md", f'v = "{SECRET_B}"\n')
        plan = self._worktree(
            [("include", "c", "keep.go"), ("exclude", "temp-artifact", "evidence/leak.md")],
            tracked=[],
            status=["keep.go", "evidence/leak.md"],
        )
        self.assertEqual([p.name for p in plan.files], ["keep.go"])
        self.assertEqual(plan.stats["excluded"], 1)

    def test_excluded_directory_prefix_covers_new_files(self) -> None:
        self._write("keep.go", "package keep\n")
        self._write("evidence/live/new.md", f'v = "{SECRET_B}"\n')
        plan = self._worktree(
            [("include", "c", "keep.go"), ("exclude", "temp-artifact", "evidence")],
            tracked=[],
            status=["keep.go", "evidence/live/new.md"],
        )
        self.assertEqual([p.name for p in plan.files], ["keep.go"])
        self.assertEqual(plan.stats["excluded"], 1)

    def test_exclude_directory_prefix_is_not_a_loose_string_prefix(self) -> None:
        # exclude evidence 不应顺带排除 evidence2/
        self._write("evidence/keep.md", "keep\n")
        self._write("evidence2/leak.go", f'v = "{SECRET_B}"\n')
        plan = self._worktree(
            [("include", "c", "evidence2/leak.go"), ("exclude", "temp-artifact", "evidence")],
            tracked=[],
            status=["evidence/keep.md", "evidence2/leak.go"],
        )
        self.assertEqual([p.name for p in plan.files], ["leak.go"])

    def test_tracked_file_under_exclude_is_rejected(self) -> None:
        self._write("evidence/keep.go", "package keep\n")
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [("include", "c", "keep.go"), ("exclude", "temp-artifact", "evidence")],
                tracked=["evidence/keep.go"],
                status=["evidence/keep.go"],
            )

    def test_include_under_exclude_directory_is_rejected(self) -> None:
        self._write("evidence/keep.go", "package keep\n")
        self._write("keep.go", "package keep\n")
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [
                    ("include", "c", "keep.go"),
                    ("include", "c", "evidence/keep.go"),
                    ("exclude", "temp-artifact", "evidence"),
                ],
                tracked=[],
                status=["keep.go", "evidence/keep.go"],
            )

    def test_unclassified_status_path_fails_closed(self) -> None:
        self._write("mystery.go", "package mystery\n")
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [("include", "c", "keep.go")],
                tracked=[],
                status=["keep.go", "mystery.go"],
            )

    def test_missing_include_path_fails_closed(self) -> None:
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [("include", "c", "gone.go")],
                tracked=[],
                status=["gone.go"],
            )

    def test_worktree_mode_without_manifest_fails_closed(self) -> None:
        with self.assertRaises(ss.ScanError):
            ss.build_scan_plan(self.root, "worktree", tracked_files=[], status_paths=[])

    def test_cli_returns_2_when_manifest_missing(self) -> None:
        stderr = io.StringIO()
        with redirect_stderr(stderr):
            rc = ss.main(["--repo-root", str(self.root), "--mode", "worktree"])
        self.assertEqual(rc, 2)
        self.assertIn("fail-closed", stderr.getvalue())

    def test_auto_mode_is_removed_and_rejected(self) -> None:
        # 不允许“没 manifest 就退回 tracked”这种静默降级。
        self._write("tracked.go", "package tracked\n")
        with self.assertRaises(ss.ScanError):
            ss.build_scan_plan(self.root, "auto", tracked_files=["tracked.go"])

    def test_default_mode_is_worktree_and_requires_manifest(self) -> None:
        self._write("tracked.go", "package tracked\n")
        with self.assertRaises(ss.ScanError):
            ss.build_scan_plan(self.root, tracked_files=["tracked.go"])

    def test_cli_defaults_to_worktree_and_fails_without_manifest(self) -> None:
        self._write("tracked.go", "package tracked\n")
        stderr = io.StringIO()
        with redirect_stderr(stderr):
            rc = ss.main(["--repo-root", str(self.root)])
        self.assertEqual(rc, 2)
        self.assertIn("fail-closed", stderr.getvalue())

    def test_cli_rejects_auto_mode(self) -> None:
        with redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            ss.main(["--repo-root", str(self.root), "--mode", "auto"])

    # -- 非文本 include：显式分类或失败 ---------------------------------------

    def test_include_non_text_without_binary_class_fails(self) -> None:
        (self.root / "evidence").mkdir()
        (self.root / "evidence/shot.png").write_bytes(b"\x89PNG\r\n\x1a\n\xff\xfe")
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [("include", "temp-artifact", "evidence/shot.png")],
                tracked=[],
                status=["evidence/shot.png"],
            )

    def test_include_binary_evidence_with_text_extension_fails(self) -> None:
        self._write("keep.go", "package keep\n")
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [("include", "binary-evidence", "keep.go")],
                tracked=[],
                status=["keep.go"],
            )

    def test_include_binary_evidence_is_counted_not_scanned(self) -> None:
        self._write("keep.go", "package keep\n")
        (self.root / "evidence").mkdir()
        (self.root / "evidence/shot.png").write_bytes(b"\x89PNG\r\n\x1a\n\xff\xfe")
        plan = self._worktree(
            [
                ("include", "untracked-go-prod", "keep.go"),
                ("include", "binary-evidence", "evidence/shot.png"),
            ],
            tracked=[],
            status=["keep.go", "evidence/shot.png"],
        )
        self.assertEqual([p.name for p in plan.files], ["keep.go"])
        self.assertEqual(plan.non_text_evidence, ["evidence/shot.png"])
        self.assertEqual(plan.stats["non_text_evidence"], 1)
        self.assertEqual(plan.stats["skipped_non_text"], 0)

    def test_tracked_image_without_manifest_entry_is_counted_as_skipped(self) -> None:
        self._write("keep.go", "package keep\n")
        (self.root / "assets").mkdir()
        (self.root / "assets/logo.png").write_bytes(b"\x89PNG\r\n\x1a\n\xff\xfe")
        plan = self._worktree(
            [("include", "untracked-go-prod", "keep.go")],
            tracked=["assets/logo.png"],
            status=["keep.go"],
        )
        self.assertEqual(plan.non_text_evidence, [])
        self.assertEqual(plan.skipped, ["assets/logo.png"])
        self.assertEqual(plan.stats["skipped_non_text"], 1)

    def test_include_build_artifact_prefix_is_not_binary_evidence(self) -> None:
        self._write("keep.go", "package keep\n")
        (self.root / "backend/bin").mkdir(parents=True)
        (self.root / "backend/bin/server").write_bytes(b"\x7fELF\x02\x01\x01\x00\xff")
        with self.assertRaises(ss.ScanError):
            self._worktree(
                [
                    ("include", "untracked-go-prod", "keep.go"),
                    ("include", "binary-evidence", "backend/bin/server"),
                ],
                tracked=[],
                status=["keep.go", "backend/bin/server"],
            )

    def test_include_undecodable_text_file_fails_scan(self) -> None:
        self._write("keep.go", "package keep\n")
        p = self.root / "backend/weird.go"
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(b"package weird\xff\xfe\n")
        plan = self._worktree(
            [
                ("include", "untracked-go-prod", "keep.go"),
                ("include", "untracked-go-prod", "backend/weird.go"),
            ],
            tracked=[],
            status=["keep.go", "backend/weird.go"],
        )
        bad = [f for f in plan.files if f.name == "weird.go"][0]
        with self.assertRaises(ss.ScanError):
            ss.scan_file(bad, self.root, ss.ALLOWED_FINDINGS)

    def test_cli_returns_2_when_include_is_undecodable(self) -> None:
        (self.root / "weird.go").write_bytes(b"package weird\xff\xfe\n")
        self._manifest([("include", "untracked-go-prod", "weird.go")])
        stderr = io.StringIO()
        with mock.patch.object(ss, "git_tracked_files", return_value=[]), mock.patch.object(
            ss, "git_status_paths", return_value=["weird.go"]
        ), redirect_stderr(stderr):
            rc = ss.main(["--repo-root", str(self.root)])
        self.assertEqual(rc, 2)
        self.assertIn("weird.go", stderr.getvalue())

    def test_unknown_binary_tracked_file_fails(self) -> None:
        self._write("keep.go", "package keep\n")
        (self.root / "data.bin").write_bytes(b"\x00\x01\xff\xfe\x00")
        plan = self._worktree(
            [("include", "untracked-go-prod", "keep.go")],
            tracked=["data.bin"],
            status=["keep.go"],
        )
        bad = [f for f in plan.files if f.name == "data.bin"][0]
        with self.assertRaises(ss.ScanError):
            ss.scan_file(bad, self.root, ss.ALLOWED_FINDINGS)

    # -- 路径边界 -------------------------------------------------------------

    def test_symlink_to_file_inside_repo_is_scanned(self) -> None:
        target = self._write("real/leak.go", f'v = "{SECRET_B}"\n')
        link = self.root / "alias.go"
        try:
            os.symlink(target, link)
        except (OSError, NotImplementedError):  # pragma: no cover
            self.skipTest("platform does not support symlinks")
        plan = self._worktree(
            [("include", "untracked-go-prod", "alias.go")],
            tracked=[],
            status=["alias.go"],
        )
        self.assertEqual(len(plan.files), 1)
        self.assertEqual(len(ss.scan_file(plan.files[0], self.root, ss.ALLOWED_FINDINGS)), 1)

    def test_tracked_include_path_does_not_duplicate_paths(self) -> None:
        self._write("keep.go", "package keep\n")
        plan = self._worktree(
            [("include", "tracked-modified", "keep.go")],
            tracked=["keep.go"],
            status=["keep.go"],
        )
        self.assertEqual([p.name for p in plan.files], ["keep.go"])

    def test_include_symlink_escape_fails_before_scan(self) -> None:
        with tempfile.TemporaryDirectory() as outside_tmp:
            outside = Path(outside_tmp).resolve()
            (outside / "leak.go").write_text("package outside\n", encoding="utf-8")
            try:
                os.symlink(outside / "leak.go", self.root / "alias.go")
            except (OSError, NotImplementedError):  # pragma: no cover
                self.skipTest("platform does not support symlinks")
            self._write("keep.go", "package keep\n")
            with self.assertRaises(ss.ScanError):
                self._worktree(
                    [
                        ("include", "untracked-go-prod", "keep.go"),
                        ("include", "untracked-go-prod", "alias.go"),
                    ],
                    tracked=[],
                    status=["keep.go", "alias.go"],
                )

    def test_tracked_mode_plan_scans_given_files(self) -> None:
        self._write("a/tracked.go", f'v = "{SECRET_B}"\n')
        plan = ss.build_scan_plan(self.root, "tracked", tracked_files=["a/tracked.go"])
        self.assertEqual(plan.mode, "tracked")
        self.assertEqual(len(plan.files), 1)
        self.assertEqual(len(ss.scan_file(plan.files[0], self.root, ss.ALLOWED_FINDINGS)), 1)


if __name__ == "__main__":
    unittest.main()
