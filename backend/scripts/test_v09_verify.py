#!/usr/bin/env python3
"""Run with python3 -I backend/scripts/test_v09_verify.py.

Tests never execute application auth flows. Socket probes use only loopback and
RFC5737 targets, and are started inside the actual OS sandbox.
"""
import argparse
import contextlib
import errno
import importlib.util
import io
import json
import os
from pathlib import Path
import socket
import sys
import tempfile
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location("v09_verify", Path(__file__).with_name("v09_verify.py"))
verify = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(verify)
PACKAGE = "github.com/Wei-Shaw/sub2api/internal/example"


def events(*items):
    return "\n".join(json.dumps(dict(Package=PACKAGE, **item)) for item in items)


def manifest():
    return [dict(package=PACKAGE, name="Test" + network.title(), tags=tag,
                 network=network, reason="Reviewed local fixture", reviewed=True)
            for tag in ("unit", "integration") for network in sorted(verify.NETWORKS)]


def inventories(entries):
    return {tag: {(e["package"], e["name"]) for e in entries if e["tags"] == tag}
            for tag in ("unit", "integration")}


class Gates(unittest.TestCase):
    def test_exact_version(self):
        verify.exact_version("go version go1.27.4 darwin/arm64\n")
        verify.exact_version("go version go1.27.4 linux/amd64\n")
        for value in ("go version go1.27.3 darwin/arm64", "go version go1.27.40 darwin/arm64", "go version go1.28.0 linux/amd64", "go version devel go1.27.4", "go version go1.27.4rc1 darwin/arm64"):
            with self.subTest(value=value), self.assertRaises(verify.GateError):
                verify.exact_version(value)

    def test_environment_drops_credentials_and_ambient_configuration(self):
        with mock.patch.dict(os.environ, {"OPENAI_API_KEY": "synthetic", "DATABASE_URL": "invalid", "HTTP_PROXY": "invalid", "GOFLAGS": "invalid", "GOTOOLCHAIN": "auto"}):
            env = verify.clean_environment("/tmp/go/bin/go", "/tmp/empty-home")
        for key in ("OPENAI_API_KEY", "DATABASE_URL", "HTTP_PROXY", "GOFLAGS"):
            self.assertNotIn(key, env)
        self.assertEqual(env["GOTOOLCHAIN"], "local")
        self.assertEqual(env["GOPROXY"], "off")
        self.assertEqual(env["GOSUMDB"], "off")
        self.assertEqual(env["GOENV"], "off")

    def test_manifest_complete(self):
        entries = manifest()
        self.assertEqual(sum(verify.validate_manifest(entries, inventories(entries)).values()), 6)

    def test_manifest_missing_duplicate_stale_and_empty_group(self):
        entries = manifest()
        actual = inventories(entries)
        broken = [entries[:-1], entries + entries[:1], entries + [dict(entries[0], name="TestStale")], [], [dict(e, network="none") for e in entries]]
        for values in broken:
            with self.subTest(values=values), self.assertRaises(verify.GateError):
                verify.validate_manifest(values, actual)

    def test_manifest_auth_candidates_require_none(self):
        for name in ("TestOAuthRefresh", "TestForwardRequest", "TestAuthorizationHeader", "TestTokenProvider", "TestCredential", "TestAPIKey", "TestPassword", "TestPassthrough"):
            for network in ("loopback", "database"):
                entries = manifest()
                entries[0].update(name=name, network=network)
                with self.subTest(name=name, network=network), self.assertRaisesRegex(verify.GateError, "requires network=none"):
                    verify.validate_manifest(entries, inventories(entries))

    def test_manifest_requires_review_reason_valid_classification_and_top_level(self):
        for changes in ({"reviewed": False}, {"reason": ""}, {"network": "public"}, {"tags": "all"}, {"name": "TestParent/Subtest"}, {"package": "./..."}):
            entries = manifest()
            entries[0].update(changes)
            with self.subTest(changes=changes), self.assertRaises(verify.GateError):
                verify.validate_manifest(entries, inventories(entries))

    def test_enumeration_is_nonzero_no_execution_and_complete(self):
        start = dict(Action="start")
        output = dict(Action="output", Output="TestOne\nExampleOne\nTest验证\n")
        passed = dict(Action="pass")
        text = events(start, output, passed)
        no_tests = "\n".join(json.dumps(dict(Package=PACKAGE + "/empty", Action=action)) for action in ("start", "skip"))
        self.assertEqual(verify.parse_enumeration(text + "\n" + no_tests), {(PACKAGE, "TestOne"), (PACKAGE, "ExampleOne"), (PACKAGE, "Test验证")})
        incomplete = no_tests.splitlines()[0]
        for value in ("", events(start, output), events(output, passed), events(start, output, dict(Action="skip")),
                      events(start, dict(Action="run", Test="TestOne")), events(start, dict(Action="fail")),
                      events(start, output, output, passed), events(start, output, passed, passed),
                      text + "\n" + incomplete, text + '\n{"Action":"build-fail","ImportPath":"example"}'):
            with self.subTest(value=value), self.assertRaises(verify.GateError):
                verify.parse_enumeration(value)

    def test_execution_checks_parent_and_subtests(self):
        valid = [dict(Action="run", Test="TestParent"), dict(Action="run", Test="TestParent/a"), dict(Action="pass", Test="TestParent/a"), dict(Action="pass", Test="TestParent"), dict(Action="pass")]
        self.assertEqual(verify.validate_execution(events(*valid), PACKAGE, "TestParent"), 2)
        for bad in ([], valid[1:], valid[:-1], valid[:2] + valid[3:], valid + [dict(Action="skip", Test="TestParent/a")], valid + [dict(Action="fail")], valid + [dict(Action="run", Test="TestOther")]):
            with self.subTest(bad=bad), self.assertRaises(verify.GateError):
                verify.validate_execution(events(*bad), PACKAGE, "TestParent")

    def test_test_output_suppresses_fixture_credentials(self):
        output = io.StringIO()
        verify.retain_test_events(io.StringIO(events(dict(Action="output", Output="synthetic-secret-123"), dict(Action="run", Test="TestParent"), dict(Action="run", Test="TestParent/synthetic-secret-123"))), output)
        self.assertNotIn("synthetic-secret-123", output.getvalue())
        self.assertIn('"Test": "TestParent"', output.getvalue())
        errors = io.StringIO()
        verify.discard_test_stderr(io.StringIO("synthetic-secret-123"), errors)
        self.assertNotIn("synthetic-secret-123", errors.getvalue())

    def test_timeout_or_connection_refused_is_not_isolation(self):
        for error in (TimeoutError(), OSError(errno.ECONNREFUSED, "refused")):
            with self.subTest(error=error), self.assertRaises(verify.GateError):
                verify.denied_socket(mock.Mock(side_effect=error))
        self.assertEqual(verify.denied_socket(mock.Mock(side_effect=OSError(errno.EPERM, "denied"))), errno.EPERM)
        with self.assertRaises(verify.GateError):
            verify.denied_socket(lambda: None)


class RunnerTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="v09-runner-test-")
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        (self.root / "backend").mkdir()
        (self.root / "backend/go.mod").write_text("module fixture\ngo 1.27.4\n")
        (self.root / "backend/go.sum").touch()
        (self.root / "frontend").mkdir()
        (self.root / "frontend/package.json").write_text("{}")
        self.args = argparse.Namespace(phase="static", enumerate=False, manifest=None, db_fixture="empty")
        self.env = mock.patch.dict(os.environ, {"V09_REPO": str(self.root), "V09_GO": sys.executable, "V09_LOG_DIR": str(self.root / "logs")})
        self.env.start()
        self.addCleanup(self.env.stop)
        with contextlib.redirect_stdout(io.StringIO()):
            self.runner = verify.Runner(self.args)
        self.addCleanup(self.runner.work.cleanup)

    def test_command_failure_propagates_and_records_exit(self):
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(verify.GateError, "exit=7"):
            self.runner.run([sys.executable, "-I", "-c", "raise SystemExit(7)"], policy="local")
        log = [json.loads(line) for line in self.runner.events.read_text().splitlines()]
        self.assertEqual(log[-1]["code"], 7)
        self.assertNotIn("complete", [event["event"] for event in log])

    def test_timeout_is_failure(self):
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(verify.GateError, "exit=124"):
            self.runner.run([sys.executable, "-I", "-c", "import time; time.sleep(20)"], policy="local", timeout=0.05)

    def test_required_migration_gate_rejects_missing_files(self):
        with self.assertRaisesRegex(verify.GateError, "331_usage_logs"):
            self.runner.migration_inventory()
        directory = self.root / "backend/migrations"
        directory.mkdir()
        for name in verify.REQUIRED_MIGRATIONS:
            (directory / name).write_text("SELECT 1;\n")
        with contextlib.redirect_stdout(io.StringIO()):
            self.runner.migration_inventory()
        self.assertEqual(len(json.loads((self.runner.logs / "migration-hashes.json").read_text())), 15)

    def test_static_stops_at_first_failure(self):
        with mock.patch.object(self.runner, "self_check"), mock.patch.object(self.runner, "run", side_effect=["diff", verify.GateError("build failed")]) as run:
            with self.assertRaisesRegex(verify.GateError, "build failed"):
                self.runner.phase()
        self.assertEqual(run.call_count, 2)

    def test_isolation_failure_prevents_go_execution(self):
        with mock.patch.object(self.runner, "self_check", side_effect=verify.GateError("sandbox unavailable")), mock.patch.object(self.runner, "run") as run:
            with self.assertRaises(verify.GateError):
                self.runner.enumerate()
        run.assert_not_called()

    def test_enumeration_records_both_tag_sets_and_source_hash(self):
        text = events(dict(Action="start"), dict(Action="output", Output="TestOne\n"), dict(Action="pass"))
        with (mock.patch.object(self.runner, "self_check") as self_check,
              mock.patch.object(self.runner, "run", return_value=text) as run,
              mock.patch.object(self.runner, "record") as record):
            found = self.runner.enumerate()
        self_check.assert_called_once_with("none")
        self.assertEqual(found, {tag: {(PACKAGE, "TestOne")} for tag in ("unit", "integration")})
        self.assertEqual([call.args[0][2] for call in run.call_args_list], ["-tags=unit", "-tags=integration"])
        self.assertEqual(record.call_args.args, ("enumeration-source",))
        digest = record.call_args.kwargs["go_sql_module_sha256"]
        self.assertEqual(digest, verify.inventory_source_hash(self.runner.backend))
        self.assertRegex(record.call_args.kwargs["completed_utc"], r"T\d\d:\d\d:\d\dZ$")
        (self.runner.backend / "untracked_test.go").write_text("package fixture\n")
        self.assertNotEqual(digest, verify.inventory_source_hash(self.runner.backend))

    def test_enumeration_rejects_a_source_change_between_tag_sets(self):
        text = events(dict(Action="start"), dict(Action="output", Output="TestOne\n"), dict(Action="pass"))

        def list_tests(command):
            if "-tags=integration" in command:
                (self.runner.backend / "untracked_test.go").write_text("package fixture\n")
            return text

        with (mock.patch.object(self.runner, "self_check"),
              mock.patch.object(self.runner, "run", side_effect=list_tests),
              mock.patch.object(self.runner, "record") as record,
              self.assertRaisesRegex(verify.GateError, "changed during enumeration")):
            self.runner.enumerate()
        self.assertNotIn("enumeration-source", [call.args[0] for call in record.call_args_list])

    def test_case_uses_one_anchored_name_count_json_and_race(self):
        entry = dict(package=PACKAGE, name="TestDuplicate", network="none", tags="unit")
        text = events(dict(Action="run", Test="TestDuplicate"), dict(Action="pass", Test="TestDuplicate"), dict(Action="pass"))
        with mock.patch.object(self.runner, "self_check"), mock.patch.object(self.runner, "record"), mock.patch.object(self.runner, "run", return_value=text) as run:
            self.runner.execute_cases([entry], "unit")
        command = run.call_args.args[0]
        for arg in ("-count=1", "-json", "-race", "^TestDuplicate$"):
            self.assertIn(arg, command)
        self.assertEqual(run.call_args.kwargs["policy"], "none")
        self.assertEqual(run.call_args.kwargs["env"], {"V09_TEST_NETWORK": "none"})

    def test_inventory_preserves_reviewed_reasons_and_stale_entries(self):
        path = self.root / "manifest.json"
        old = dict(package=PACKAGE, name="TestReviewed", tags="unit", network="none", reason="Manually inspected pure fixture", reviewed=True)
        stale = dict(old, name="TestStale")
        path.write_text(json.dumps([old, stale]))
        package_dir = self.runner.backend / "internal/example"
        package_dir.mkdir(parents=True)
        (package_dir / "new_test.go").write_text("package example\nfunc TestOAuthForward() { httptest.NewServer(nil) }\n")
        found = {"unit": {(PACKAGE, "TestReviewed"), (PACKAGE, "TestNew")},
                 "integration": {(PACKAGE, "TestNew"), (PACKAGE, "TestOAuthForward")}}
        with mock.patch.object(self.runner, "record") as record:
            self.runner.inventory_manifest(found, path)
        entries = json.loads(path.read_text())
        self.assertIn(old, entries)
        self.assertIn(stale, entries)
        self.assertEqual(sum(e["reviewed"] is False for e in entries), 3)
        auth = next(e for e in entries if e["name"] == "TestOAuthForward")
        self.assertEqual(auth["network"], "none")
        self.assertFalse(auth["reviewed"])
        self.assertEqual(record.call_args.kwargs["stale_examples"], [("unit", PACKAGE, "TestStale")])
        self.assertEqual(record.call_args.kwargs["added"], 3)
        with self.assertRaisesRegex(verify.GateError, "missing=0 stale=1"):
            verify.validate_manifest(entries, {"unit": found["unit"]}, require_review=False)

    def test_no_platform_fallback(self):
        with mock.patch.object(verify.sys, "platform", "unsupported"), self.assertRaises(verify.GateError):
            self.runner.isolated("none", ["true"])
        with mock.patch.object(verify.sys, "platform", "linux"), self.assertRaises(verify.GateError):
            self.runner.isolated("database", ["true"])

    @unittest.skipUnless(sys.platform == "darwin", "macOS sandbox profile assertions")
    def test_database_profile_restricts_remote_ports(self):
        self.runner.ports = (15432, 16379)
        self.runner.isolated("database", ["true"])
        text = self.runner.profiles["database"].read_text()
        self.assertIn('(remote ip4 "localhost:15432")', text)
        self.assertIn('(remote ip4 "localhost:16379")', text)
        self.assertNotIn('(remote ip "localhost:*")', text)

    @unittest.skipUnless(sys.platform == "darwin", "macOS OS isolation self-tests")
    def test_real_none_and_loopback_sandbox_self_checks(self):
        for policy in ("none", "loopback"):
            with self.subTest(policy=policy), contextlib.redirect_stdout(io.StringIO()):
                self.runner.self_check(policy)
        self.assertEqual(self.runner.checked, {"none", "loopback"})

    @unittest.skipUnless(sys.platform == "darwin", "macOS database OS isolation self-test")
    def test_real_database_sandbox_self_check(self):
        listeners = [socket.socket(), socket.socket()]
        try:
            for listener in listeners:
                listener.bind(("127.0.0.1", 0))
                listener.listen(2)
            self.runner.ports = tuple(listener.getsockname()[1] for listener in listeners)
            with contextlib.redirect_stdout(io.StringIO()):
                self.runner.self_check("database")
            self.assertIn("database", self.runner.checked)
        finally:
            for listener in listeners:
                listener.close()

    def test_version_failure_records_no_success_and_runs_no_phase(self):
        with mock.patch.object(verify, "Runner", return_value=self.runner), mock.patch.object(self.runner, "verify_identity", side_effect=verify.GateError("wrong version")), mock.patch.object(self.runner, "phase") as phase, contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(verify.main(["--phase", "static"]), 1)
        phase.assert_not_called()
        self.assertEqual(json.loads(self.runner.events.read_text().splitlines()[-1])["event"], "failure")


if __name__ == "__main__":
    unittest.main(verbosity=2)
