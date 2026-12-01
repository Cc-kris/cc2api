#!/usr/bin/env python3
"""tools/verify_staging_manifest.py 的离线自测。

运行：python3 tools/test_verify_staging_manifest.py
"""

from __future__ import annotations

import io
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import secret_scan as ss  # noqa: E402
import verify_staging_manifest as vsm  # noqa: E402

HEADER = "action\tclass\tpath"


class VerifyManifestTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name).resolve()

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def _write(self, rel: str, content: str = "package x\n") -> None:
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content, encoding="utf-8")

    def _manifest(self, rows: list[tuple[str, str, str]]) -> Path:
        p = self.root / ss.MANIFEST_NAME
        p.write_text(
            "\n".join([HEADER] + ["\t".join(r) for r in rows]) + "\n",
            encoding="utf-8",
        )
        return p

    def _verify(self, rows, tracked, status, include=("a.go",), exclude=()):
        self._manifest(rows)
        with mock.patch.object(vsm, "REQUIRED_INCLUDE", include), mock.patch.object(
            vsm, "REQUIRED_EXCLUDE", exclude
        ):
            return vsm.verify(
                self.root, tracked_files=tracked, status_paths=status
            )

    def test_complete_manifest_passes_and_reports_counts(self) -> None:
        self._write("a.go")
        result = self._verify(
            [("include", "tracked-modified", "a.go")],
            tracked=["a.go"],
            status=["a.go"],
        )
        self.assertEqual(result["counts"], {("include", "tracked-modified"): 1})
        self.assertEqual(len(result["plan"].files), 1)  # type: ignore[union-attr]
        self.assertEqual(result["root_paths"], ["a.go"])

    def test_missing_required_include_fails(self) -> None:
        self._write("a.go")
        with self.assertRaises(vsm.CheckError):
            self._verify(
                [("include", "tracked-modified", "a.go")],
                tracked=["a.go"],
                status=["a.go"],
                include=("a.go", "b.go"),
            )

    def test_required_path_with_wrong_action_fails(self) -> None:
        self._write("a.go")
        self._write("keep.go")
        with self.assertRaises(vsm.CheckError):
            self._verify(
                [
                    ("include", "tracked-modified", "keep.go"),
                    ("exclude", "root-audit-draft", "a.go"),
                ],
                tracked=["keep.go"],
                status=["a.go", "keep.go"],
                include=("a.go",),
                exclude=(),
            )

    def test_unclassified_status_path_fails(self) -> None:
        self._write("a.go")
        self._write("mystery.go")
        with self.assertRaises(vsm.CheckError):
            self._verify(
                [("include", "tracked-modified", "a.go")],
                tracked=["a.go"],
                status=["a.go", "mystery.go"],
            )

    def test_tracked_exclude_is_rejected(self) -> None:
        self._write("a.go")
        self._write("keep.go")
        with self.assertRaises(vsm.CheckError):
            self._verify(
                [
                    ("include", "tracked-modified", "keep.go"),
                    ("exclude", "temp-artifact", "a.go"),
                ],
                tracked=["a.go", "keep.go"],
                status=["a.go", "keep.go"],
                include=(),
                exclude=(),
            )

    def test_missing_manifest_fails(self) -> None:
        # manifest 缺失是配置错误（CLI 退出码 2），不是内容校验失败。
        with self.assertRaises(ss.ScanError):
            vsm.verify(
                self.root,
                self.root / "does-not-exist.tsv",
                tracked_files=[],
                status_paths=[],
            )

    def test_missing_manifest_cli_exit_code_is_2(self) -> None:
        with redirect_stderr(io.StringIO()):
            rc = vsm.main(["--repo-root", str(self.root)])
        self.assertEqual(rc, 2)

    def test_include_without_binary_class_fails(self) -> None:
        # 清单内容不符合发布要求 → CheckError（退出码 1），与扫描计划错误一致。
        (self.root / "shot.png").write_bytes(b"\x89PNG\r\n\x1a\n\xff\xfe")
        with self.assertRaises(vsm.CheckError):
            self._verify(
                [("include", "temp-artifact", "shot.png")],
                tracked=[],
                status=["shot.png"],
                include=(),
            )

    def test_manifest_structural_error_is_not_content_failure(self) -> None:
        self._write("a.go")
        bad = self.root / ss.MANIFEST_NAME
        bad.write_text("action\tpath\n", encoding="utf-8")
        with self.assertRaises(ss.ScanError):
            vsm.verify(self.root, bad, tracked_files=["a.go"], status_paths=["a.go"])


if __name__ == "__main__":
    unittest.main()
