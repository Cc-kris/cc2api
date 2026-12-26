#!/usr/bin/env python3
"""Fail-closed V09 verification. Python dependencies are standard library only.

Manifest entries require a source-reviewed reason. --enumerate writes an inventory
with reviewed=false and never claims that source/name heuristics prove isolation.
Logs are private, retain command output, and must only contain synthetic fixtures.
"""
import argparse
import collections
import contextlib
import errno
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

VERSION = "go1.27.4"
AUTH = re.compile(r"auth|oauth|credential|token|refresh|forward|passthrough|api.?key|bearer|login|signup|sign.?in|passkey|password|authorization|header", re.I)
RACE = re.compile(r"duplicate|clone|proxy|compareandswap|\bcas\b|channelmonitor|monitorrunner", re.I)
TOP = re.compile(r"(?:Test|Example)\w*\Z")
NETWORKS = {"none", "loopback", "database"}
REQUIRED_MIGRATIONS = (
    "320_composite_model_routes.sql", "321_group_peak_rate.sql",
    "322_group_profit_control.sql", "323_channel_reasoning_effort_multipliers.sql",
    "325_group_i18n.sql", "326_user_restrict_public_groups.sql",
    "327_group_model_allowlist.sql", "328_proxy_expiry_fallback.sql",
    "328a_account_proxy_fallback_origin_idx_notx.sql", "329_channel_monitor_jitter.sql",
    "330_enable_gemini_image_generation_groups.sql",
    "331_usage_logs_api_key_created_cost_notx.sql", "333_admin_duplicate_operations.sql",
    "334_channel_pricing_interval_multipliers.sql",
    "335_ollama_cloud_usage_snapshots.sql",
)


class GateError(RuntimeError):
    pass


def exact_version(output):
    if not re.fullmatch(r"go version go1\.27\.4 [a-z0-9]+/[a-z0-9]+\s*", output):
        raise GateError("exact Go 1.27.4 is required")


def clean_environment(go, home):
    # Never inherit credentials, database addresses, proxies, GOFLAGS or GOENV.
    env = {
        "PATH": str(Path(go).parent) + os.pathsep + os.defpath + ":/opt/homebrew/bin:/usr/local/bin",
        "HOME": str(home), "TMPDIR": tempfile.gettempdir(), "LANG": "C.UTF-8",
        "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off",
        "GOENV": "off", "GOWORK": "off", "CI": "1", "TZ": "UTC",
    }
    # Reuse local dependency caches without reading user Go configuration.
    original_home = Path.home()
    env["GOPATH"] = str(original_home / "go")
    env["GOMODCACHE"] = str(original_home / "go/pkg/mod")
    env["GOCACHE"] = str(original_home / ("Library/Caches/go-build" if sys.platform == "darwin" else ".cache/go-build"))
    return env


def parse_enumeration(text):
    cases = set()
    package_results = {}
    for line in text.splitlines():
        event = json.loads(line)
        if not isinstance(event, dict):
            raise GateError("Go JSON event must be an object")
        package, action = event.get("Package"), event.get("Action")
        if not isinstance(action, str):
            raise GateError("enumeration event has no action")
        if event.get("Test") or action in {"run", "fail", "build-fail"}:
            raise GateError("enumeration executed a test or reported failure")
        if action == "build-output":
            continue
        if not isinstance(package, str) or not package:
            raise GateError("enumeration event has no package")
        if action == "start" and package not in package_results:
            package_results[package] = None
            continue
        if package not in package_results or package_results[package] is not None:
            raise GateError("unexpected enumeration event for " + package)
        if action in {"pass", "skip"}:
            package_results[package] = action
        elif action == "output":
            output = event.get("Output")
            if not isinstance(output, str):
                raise GateError("invalid enumeration output for " + package)
            for name in output.splitlines():
                if TOP.fullmatch(name):
                    key = (package, name)
                    if key in cases:
                        raise GateError("duplicate enumerated case " + repr(key))
                    cases.add(key)
        else:
            raise GateError("unexpected enumeration action for " + package)
    if not cases:
        raise GateError("enumeration returned zero top-level cases")
    if None in package_results.values() or any(package_results[package] != "pass" for package, _ in cases):
        raise GateError("enumerated package did not complete successfully")
    return cases


def inventory_source_hash(backend):
    # Include untracked Go and migration sources in a shared worktree. Exclude
    # the generated manifest and other test outputs from the input fingerprint.
    paths = sorted((*backend.rglob("*.go"), *backend.rglob("*.sql"), backend / "go.mod", backend / "go.sum"))
    digest = hashlib.sha256()
    for path in paths:
        digest.update(path.relative_to(backend).as_posix().encode() + b"\0")
        digest.update(hashlib.sha256(path.read_bytes()).digest())
    return digest.hexdigest()


def validate_manifest(entries, inventories, require_review=True):
    if not isinstance(entries, list) or not entries:
        raise GateError("manifest must be a nonempty JSON array")
    seen = set()
    groups = collections.Counter()
    for entry in entries:
        if not isinstance(entry, dict):
            raise GateError("manifest entry must be an object")
        package, name, tags = (entry.get(k) for k in ("package", "name", "tags"))
        if not isinstance(package, str) or not package.startswith("github.com/Wei-Shaw/sub2api/"):
            raise GateError("invalid manifest package")
        if not isinstance(name, str) or not TOP.fullmatch(name):
            raise GateError("manifest must name a single top-level Test/Example")
        if tags not in {"unit", "integration"} or entry.get("network") not in NETWORKS:
            raise GateError("invalid tags or network classification")
        if not isinstance(entry.get("reason"), str) or not entry["reason"].strip():
            raise GateError("classification reason is required")
        if AUTH.search(package + "/" + name) and entry["network"] != "none":
            raise GateError("auth/forwarding candidate requires network=none: " + name)
        key = (tags, package, name)
        if key in seen:
            raise GateError("duplicate manifest case " + repr(key))
        seen.add(key)
        groups[(tags, entry["network"])] += 1
    for tags, actual in inventories.items():
        registered = {(p, n) for t, p, n in seen if t == tags}
        missing, stale = actual - registered, registered - actual
        if missing or stale:
            raise GateError(f"{tags} manifest mismatch missing={len(missing)} stale={len(stale)} examples={sorted(missing or stale)[:5]}")
        for network in NETWORKS:
            if groups[(tags, network)] == 0:
                raise GateError(f"zero manifest group {tags}/{network}")
    pending = [e for e in entries if e.get("reviewed") is not True]
    if require_review and pending:
        raise GateError(f"classification review incomplete for {len(pending)} entries; inspect source and fake transports before setting reviewed=true")
    return groups


def validate_execution(text, package, name):
    ran = False
    passed = False
    package_passed = False
    run_cases = set()
    passed_cases = set()
    for line in text.splitlines():
        event = json.loads(line)
        if not isinstance(event, dict):
            raise GateError("Go JSON event must be an object")
        action, test = event.get("Action"), event.get("Test")
        if action == "fail" or (test and action == "skip"):
            raise GateError(f"failed/skipped case {event.get('Package')}/{test}")
        if event.get("Package") != package:
            raise GateError("unexpected package in test execution")
        if test and test.split("/", 1)[0] != name:
            raise GateError("unexpected top-level case in test execution")
        if test and action == "run":
            run_cases.add(test)
        if test and action == "pass":
            passed_cases.add(test)
        if test == name:
            ran |= action == "run"
            passed |= action == "pass"
        if not test and action == "pass":
            package_passed = True
    if not (ran and passed and package_passed) or run_cases != passed_cases:
        raise GateError("missing noncached run/pass or incomplete subtest results: " + name)
    return len(passed_cases)


def denied_socket(operation):
    try:
        operation()
    except OSError as error:
        if error.errno in {errno.EPERM, errno.EACCES, errno.ENETUNREACH, errno.EHOSTUNREACH}:
            return error.errno
        raise GateError(f"socket failed without OS isolation evidence errno={error.errno}") from error
    raise GateError("socket operation unexpectedly allowed")


def socket_check(policy, ports=()):
    def connect(host, port):
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as client:
            client.settimeout(2)
            client.connect((host, port))
    evidence = {"policy": policy}
    evidence["external_errno"] = denied_socket(lambda: connect("192.0.2.1", 443))
    # UDP also covers outbound DNS-style traffic without querying a real server.
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as udp:
        evidence["udp_errno"] = denied_socket(lambda: udp.sendto(b"v09", ("192.0.2.1", 53)))
    if policy == "none":
        with socket.socket(socket.AF_INET6, socket.SOCK_STREAM) as ipv6:
            ipv6.settimeout(2)
            evidence["loopback_ipv6_errno"] = denied_socket(lambda: ipv6.connect(("::1", 9)))
        evidence["loopback_errno"] = denied_socket(lambda: connect("127.0.0.1", 9))
        # A network namespace alone leaves filesystem Unix sockets reachable.
        # Require the same OS denial for AF_UNIX before trusting none isolation.
        with tempfile.TemporaryDirectory(prefix="v09-socket-", dir="/tmp") as directory:
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as unix:
                evidence["unix_bind_errno"] = denied_socket(lambda: unix.bind(str(Path(directory) / "probe")))
        with socket.socket() as listener:
            evidence["bind_errno"] = denied_socket(lambda: listener.bind(("127.0.0.1", 0))) if sys.platform == "darwin" else "namespace-lo-down"
    elif policy == "loopback":
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            listener.listen(1)
            connect("127.0.0.1", listener.getsockname()[1])
            accepted, _ = listener.accept()
            accepted.close()
        with socket.socket(socket.AF_INET6, socket.SOCK_STREAM) as listener:
            listener.bind(("::1", 0))
            listener.listen(1)
            with socket.socket(socket.AF_INET6, socket.SOCK_STREAM) as client:
                client.settimeout(2)
                client.connect(("::1", listener.getsockname()[1]))
            accepted, _ = listener.accept()
            accepted.close()
        evidence["loopback"] = "IPv4/IPv6 bind/connect passed"
    elif policy == "database":
        if len(ports) != 2:
            raise GateError("database self-check requires runner-owned PostgreSQL and Redis ports")
        for port in ports:
            connect("127.0.0.1", port)
        evidence["database"] = "owned PostgreSQL/Redis connect passed"
        evidence["other_loopback_errno"] = denied_socket(lambda: connect("127.0.0.1", 9))
    if sys.platform.startswith("linux"):
        interfaces = {p.name for p in Path("/sys/class/net").iterdir()}
        if interfaces != {"lo"}:
            raise GateError("namespace has interfaces other than lo")
        flags = int(Path("/sys/class/net/lo/flags").read_text().strip(), 16)
        if bool(flags & 1) != (policy != "none"):
            raise GateError("namespace loopback state differs from policy")
        routes = subprocess.check_output(["ip", "route", "show", "table", "all"], text=True)
        routes6 = subprocess.check_output(["ip", "-6", "route", "show", "table", "all"], text=True)
        if "default" in routes + routes6 or (policy == "none" and (routes.strip() or routes6.strip())):
            raise GateError("namespace contains disallowed routes")
    print(json.dumps(evidence), flush=True)


def retain_test_events(stream, output):
    # Assertion messages can print synthetic tokens. Keep structural Go test
    # events and durations while suppressing arbitrary program output at source.
    for line in stream:
        try:
            event = json.loads(line)
            if not isinstance(event, dict):
                raise ValueError("event must be an object")
            for field in ("Output", "FailedBuild"):
                if field in event:
                    event[field] = "[program output suppressed to protect fixture credentials]"
            if "/" in event.get("Test", ""):
                top, *subtests = event["Test"].split("/")
                event["Test"] = "/".join([top] + [hashlib.sha256(part.encode()).hexdigest()[:16] for part in subtests])
            output.write(json.dumps(event) + "\n")
        except (ValueError, TypeError):
            output.write("[invalid JSON program output suppressed]\n")


def discard_test_stderr(stream, output):
    count = sum(len(line) for line in stream)
    if count:
        output.write(f"[suppressed {count} stderr characters to protect fixture credentials]\n")


class Runner:
    def __init__(self, args):
        root = os.environ.get("V09_REPO", "")
        if not root or not Path(root).is_absolute():
            raise GateError("V09_REPO must be an absolute repository path")
        self.repo = Path(root).resolve(strict=True)
        self.backend = self.repo / "backend"
        if not (self.backend / "go.mod").is_file() or not (self.repo / "frontend/package.json").is_file():
            raise GateError("V09_REPO does not contain backend and frontend")
        self.args = args
        self.go = os.environ.get("V09_GO") or shutil.which("go")
        if not self.go:
            raise GateError("Go binary is unavailable")
        self.go = str(Path(self.go).resolve(strict=True))
        self.work = tempfile.TemporaryDirectory(prefix="v09-verify-")
        self.tmp = Path(self.work.name)
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.env = clean_environment(self.go, self.home)
        directory = os.environ.get("V09_LOG_DIR")
        self.logs = Path(directory).absolute() if directory else Path(tempfile.mkdtemp(prefix="v09-evidence-"))
        if directory:
            self.logs.mkdir(mode=0o700, parents=True, exist_ok=False)
        self.logs.chmod(0o700)
        self.events = self.logs / "events.jsonl"
        self.sequence = 0
        self.profiles = {}
        self.ports = ()
        self.checked = set()
        self.record("start", phase=args.phase, logs=str(self.logs), network="pending self-check")

    def verify_identity(self):
        version = self.run([self.go, "version"], policy="local", cwd=self.backend).strip()
        exact_version(version)
        mod = (self.backend / "go.mod").read_text()
        if not re.search(r"^go 1\.27\.4$", mod, re.M):
            raise GateError("backend/go.mod must declare exactly go 1.27.4")
        head = self.run(["git", "rev-parse", "HEAD"], policy="local", cwd=self.repo).strip()
        self.record("identity", go=version, head=head)

    def record(self, event, **fields):
        with self.events.open("a") as output:
            output.write(json.dumps({"time": time.time(), "event": event, **fields}) + "\n")
        print(json.dumps({"event": event, **fields}), flush=True)

    def isolated(self, policy, command):
        if sys.platform == "darwin":
            if policy not in self.profiles:
                text = "(version 1)\n(allow default)\n(deny network*)\n"
                if policy != "none":
                    text += '(allow network-bind (local ip "localhost:*"))\n(allow network-inbound (local ip "localhost:*"))\n'
                    if policy == "loopback":
                        text += '(allow network-outbound (remote ip "localhost:*"))\n'
                    else:
                        if len(self.ports) != 2:
                            raise GateError("database policy requires owned services")
                        for port in self.ports:
                            text += f'(allow network-outbound (remote ip4 "localhost:{port}"))\n'
                path = self.tmp / (policy + ".sb")
                path.write_text(text)
                self.profiles[policy] = path
                shutil.copyfile(path, self.logs / path.name)
            return ["/usr/bin/sandbox-exec", "-f", str(self.profiles[policy]), *command]
        if sys.platform.startswith("linux") and policy != "database":
            # Every invocation starts a fresh unconnected namespace. Self-check
            # and payload execute in the same namespace through --namespace-run.
            return ["unshare", "--user", "--map-root-user", "--net", sys.executable, "-I", __file__, "--namespace-run", policy, *command]
        raise GateError("OS isolation unavailable for this policy/platform")

    def run(self, command, policy="none", cwd=None, env=None, check=True, timeout=1800):
        self.sequence += 1
        stem = f"{self.sequence:04d}"
        test_execution = command[:2] == [self.go, "test"] and "-json" in command and "-list" not in command
        if policy in NETWORKS:
            command = self.isolated(policy, command)
        effective = dict(self.env)
        if env:
            effective.update(env)
        self.record("command", id=stem, argv=command, cwd=str(cwd or self.backend), network=policy)
        out_path, err_path = self.logs / (stem + ".stdout"), self.logs / (stem + ".stderr")
        started = time.monotonic()
        with out_path.open("w") as output, err_path.open("w") as errors:
            try:
                process = subprocess.Popen(command, cwd=cwd or self.backend, env=effective, stdout=subprocess.PIPE if test_execution else output, stderr=subprocess.PIPE if test_execution else errors, text=True, start_new_session=True)
                readers = []
                if test_execution:
                    readers = [threading.Thread(target=retain_test_events, args=(process.stdout, output)), threading.Thread(target=discard_test_stderr, args=(process.stderr, errors))]
                    for reader in readers:
                        reader.start()
                try:
                    code = process.wait(timeout=timeout)
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, signal.SIGKILL)
                    process.wait()
                    code = 124
                finally:
                    for reader in readers:
                        reader.join()
                    if test_execution:
                        process.stdout.close()
                        process.stderr.close()
            except OSError as error:
                errors.write(str(error))
                code = 127
        self.record("exit", id=stem, code=code, elapsed=time.monotonic() - started)
        if check and code:
            raise GateError(f"command {stem} failed exit={code}; inspect {out_path} and {err_path}")
        return out_path.read_text()

    def self_check(self, policy):
        if policy in self.checked:
            return
        self.run([sys.executable, "-I", __file__, "--socket-check", policy, *map(str, self.ports)], policy=policy, timeout=15)
        self.checked.add(policy)
        self.record("isolation", network=policy, result="passed")

    def enumerate(self):
        self.self_check("none")
        source_hash = inventory_source_hash(self.backend)
        inventories = {}
        for tags in ("unit", "integration"):
            text = self.run([self.go, "test", "-tags=" + tags, "-count=1", "-json", "-list", ".", "./..."])
            inventories[tags] = parse_enumeration(text)
            self.record("enumeration", tags=tags, count=len(inventories[tags]))
        if inventory_source_hash(self.backend) != source_hash:
            raise GateError("backend Go or SQL inputs changed during enumeration; rerun both tag sets")
        self.record("enumeration-source", go_sql_module_sha256=source_hash,
                    completed_utc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()))
        return inventories

    def inventory_manifest(self, inventories, path):
        # Suggestions only. Source-file heuristics cannot establish whether
        # helpers and subtests use sockets.
        definitions = {}
        module = "github.com/Wei-Shaw/sub2api"
        for source in self.backend.rglob("*_test.go"):
            text = source.read_text()
            package = module + "/" + str(source.parent.relative_to(self.backend))
            package = package.rstrip("/.")
            uses_loopback = bool(re.search(r"httptest\.New(?:TLS|Unstarted)?Server|net\.Listen|(?:miniredis|redismock)\.Run", text))
            needs_database = "//go:build integration" in text or bool(re.search(r"SCOPED_ADMIN_TEST_DSN|testEntClient\(|testTx\(|testRedis\(|T51_REAL_REDIS_ADDR|exec\.Command.*initdb", text))
            for name in re.findall(r"^func ((?:Test|Example)\w*)\(", text, re.M):
                definitions[(package, name)] = (str(source.relative_to(self.repo)), uses_loopback, needs_database)
        current = {}
        for tags, cases in inventories.items():
            for package, name in cases:
                source, loopback, database = definitions.get((package, name), ("source unresolved", False, False))
                network = "database" if database else "loopback" if loopback else "none"
                reason = f"{source}; source-file dependency suggestion={network}; pending per-case helper/subtest review."
                if AUTH.search(package + "/" + name):
                    network = "none"
                    reason = f"{source}; auth/forwarding candidate requires synthetic credentials and fake transports for every hook; pending review."
                current[tags, package, name] = dict(package=package, name=name, tags=tags, network=network, reason=reason, reviewed=False)
        retained = {}
        if path.exists():
            previous = json.loads(path.read_text())
            if not isinstance(previous, list):
                raise GateError("existing manifest must be a JSON array")
            if previous:
                validate_manifest(previous, {}, require_review=False)
            retained = {(e["tags"], e["package"], e["name"]): e for e in previous}
        added = len(current.keys() - retained.keys())
        stale = retained.keys() - current.keys()
        # Keep stale rows visible so manifest validation can reject them until
        # their removal is reconciled against the source.
        current.update(retained)
        entries = [current[key] for key in sorted(current)]
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=path.parent, prefix=".v09-inventory-") as directory:
            output = Path(directory) / path.name
            output.write_text(json.dumps(entries, indent=2) + "\n")
            output.replace(path)
        self.record("inventory-written", path=str(path), count=len(entries), added=added,
                    stale=len(stale), stale_examples=sorted(stale)[:5],
                    pending_review=sum(e.get("reviewed") is not True for e in entries))

    def execute_cases(self, entries, tags, database_env=None):
        selected = [e for e in entries if e["tags"] == tags]
        race_packages = {e["package"] for e in selected if RACE.search(e["name"])}
        for entry in selected:
            policy = entry["network"]
            self.self_check(policy)
            command = [self.go, "test", "-tags=" + tags, "-count=1", "-json", "-timeout=10m"]
            if entry["package"] in race_packages:
                command.append("-race")
            command += [entry["package"], "-run", "^" + re.escape(entry["name"]) + "$"]
            extra = {"V09_TEST_NETWORK": policy}
            if policy == "database":
                if not database_env:
                    raise GateError("database-class unit case requires disposable fixture; move DB-dependent unit tests to integration or provide a reviewed fixture")
                extra.update(database_env)
            text = self.run(command, policy=policy, env=extra)
            count = validate_execution(text, entry["package"], entry["name"])
            self.record("case", package=entry["package"], name=entry["name"], tags=tags, network=policy, count=count, result="passed")

    def migration_inventory(self):
        directory = self.backend / "migrations"
        missing = [name for name in REQUIRED_MIGRATIONS if not (directory / name).is_file()]
        if missing:
            raise GateError("required V09 migrations missing: " + ", ".join(missing))
        hashes = {name: hashlib.sha256((directory / name).read_bytes()).hexdigest() for name in REQUIRED_MIGRATIONS}
        (self.logs / "migration-hashes.json").write_text(json.dumps(hashes, indent=2) + "\n")
        self.record("migration-inventory", count=len(hashes), result="passed")

    @contextlib.contextmanager
    def database(self):
        if sys.platform != "darwin":
            raise GateError("database fixture currently requires macOS sandbox; Linux database namespace adapter is pending")
        needed = ["initdb", "postgres", "psql", "pg_dump", "redis-server"]
        binaries = {name: shutil.which(name, path=self.env["PATH"]) for name in needed}
        if not all(binaries.values()):
            raise GateError("local PostgreSQL and Redis binaries must be prepared before integration")
        # Select ports without connecting to any existing service. Bind conflicts
        # during startup fail closed, and every service dies with this fixture.
        reservations = [socket.socket(), socket.socket()]
        try:
            for item in reservations:
                item.bind(("127.0.0.1", 0))
            self.ports = tuple(item.getsockname()[1] for item in reservations)
        finally:
            for item in reservations:
                item.close()
        self.profiles.pop("database", None)
        self.checked.discard("database")
        data = self.tmp / "postgres"
        self.run([binaries["initdb"], "-D", str(data), "-U", "v09", "-A", "trust", "--no-locale", "--encoding=UTF8"], policy="none")
        commands = [
            [binaries["postgres"], "-D", str(data), "-h", "127.0.0.1", "-p", str(self.ports[0]), "-c", "unix_socket_directories=", "-c", "fsync=off"],
            [binaries["redis-server"], "--bind", "127.0.0.1", "--port", str(self.ports[1]), "--save", "", "--appendonly", "no", "--dir", str(self.tmp)],
        ]
        processes = []
        handles = []
        try:
            for number, command in enumerate(commands):
                handle = (self.logs / f"database-{number}.log").open("w")
                handles.append(handle)
                processes.append(subprocess.Popen(self.isolated("database", command), env=self.env, cwd=self.tmp, stdout=handle, stderr=handle))
            deadline = time.monotonic() + 15
            while True:
                if any(p.poll() is not None for p in processes):
                    raise GateError("disposable database service exited during startup")
                try:
                    ready = ["database system is ready to accept connections", "ready to accept connections"]
                    if not all(marker in (self.logs / f"database-{number}.log").read_text().lower() for number, marker in enumerate(ready)):
                        raise OSError("owned services have not announced readiness")
                    for port in self.ports:
                        with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                            pass
                    if any(p.poll() is not None for p in processes):
                        raise GateError("owned services exited before fixture readiness")
                    break
                except OSError:
                    if time.monotonic() > deadline:
                        raise GateError("disposable database startup timed out")
                    time.sleep(0.1)
            self.self_check("database")
            connection = ["-h", "127.0.0.1", "-p", str(self.ports[0]), "-U", "v09", "-d", "postgres"]
            if self.args.db_fixture == "sanitized":
                dump = os.environ.get("V09_SANITIZED_SNAPSHOT", "")
                if not dump or not Path(dump).is_file():
                    raise GateError("sanitized fixture requires local reviewed V09_SANITIZED_SNAPSHOT plain SQL dump")
                digest = hashlib.sha256(Path(dump).read_bytes()).hexdigest()
                self.record("snapshot", sha256=digest)
                self.run([binaries["psql"], *connection, "-v", "ON_ERROR_STOP=1", "-f", str(Path(dump).resolve())], policy="database")
            fixture_env = {
                "V09_DATABASE_DSN": f"postgres://v09@127.0.0.1:{self.ports[0]}/postgres?sslmode=disable",
                "V09_REDIS_ADDR": f"127.0.0.1:{self.ports[1]}",
                "V09_DB_FIXTURE": self.args.db_fixture,
            }
            schemas = []
            for _ in range(2):
                self.run([self.go, "run", "./scripts/v09-migrate.go"], policy="database", env=fixture_env)
                schema = self.run([binaries["pg_dump"], *connection, "--schema-only", "--no-owner", "--no-privileges"], policy="database")
                # pg_dump randomizes \restrict tokens on recent PostgreSQL.
                schemas.append("\n".join(l for l in schema.splitlines() if not l.startswith(("\\restrict", "\\unrestrict"))))
            (self.logs / "schema-first.sql").write_text(schemas[0])
            (self.logs / "schema-replay.sql").write_text(schemas[1])
            if schemas[0] != schemas[1]:
                raise GateError("schema changed on migration replay")
            self.record("migration-replay", fixture=self.args.db_fixture, schema_sha256=hashlib.sha256(schemas[1].encode()).hexdigest(), result="passed")
            yield fixture_env
        finally:
            for process in reversed(processes):
                process.terminate()
            for process in reversed(processes):
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
            for handle in handles:
                handle.close()

    def phase(self):
        phase = self.args.phase
        if phase == "prepare":
            prepare_env = {"GOPROXY": "https://proxy.golang.org", "GOSUMDB": "sum.golang.org"}
            self.run([self.go, "mod", "download"], policy="prepare-download", env=prepare_env)
            self.run(["pnpm", "install", "--frozen-lockfile"], policy="prepare-download", cwd=self.repo / "frontend")
            # Compile generation tools here so missing modules fail before none.
            for tool in ("entgo.io/ent/cmd/ent", "github.com/google/wire/cmd/wire"):
                self.run([self.go, "build", "-o", str(self.tmp / tool.rsplit("/", 1)[1]), tool], policy="prepare-download", env=prepare_env)
        elif phase in {"unit", "integration"}:
            inventories = self.enumerate()
            manifest = Path(self.args.manifest or self.backend / "testdata/v09-test-manifest.json")
            if self.args.enumerate:
                self.inventory_manifest(inventories, manifest)
                return
            entries = json.loads(manifest.read_text())
            groups = validate_manifest(entries, inventories)
            self.record("manifest", counts={"/".join(k): v for k, v in sorted(groups.items())})
            if phase == "integration" or any(e["tags"] == phase and e["network"] == "database" for e in entries):
                self.migration_inventory()
                with self.database() as fixture_env:
                    self.execute_cases(entries, phase, fixture_env)
            else:
                self.execute_cases(entries, phase)
        else:
            self.self_check("none")
            if phase == "generate":
                generated_hashes = []
                for _ in range(2):
                    self.run([self.go, "generate", "./ent"])
                    self.run([self.go, "generate", "./cmd/server"])
                    hashes = {}
                    for file in list((self.backend / "ent").rglob("*.go")) + list((self.backend / "cmd/server").glob("wire*.go")):
                        if '"encoding/json/jsontext"' in file.read_text():
                            raise GateError("generated code imports encoding/json/jsontext: " + str(file))
                        hashes[str(file.relative_to(self.backend))] = hashlib.sha256(file.read_bytes()).hexdigest()
                    generated_hashes.append(hashes)
                (self.logs / "generated-hashes.json").write_text(json.dumps(generated_hashes, indent=2) + "\n")
                if generated_hashes[0] != generated_hashes[1]:
                    raise GateError("ent/wire regeneration is not stable")
                self.record("generation", result="passed", consistency="second regeneration has identical file hashes")
            elif phase == "static":
                self.run(["git", "diff", "--stat"], cwd=self.repo)
                self.run([self.go, "build", "./..."])
                self.run([self.go, "vet", "-tags=unit", "./..."])
                self.run([self.go, "vet", "-tags=integration", "./..."])
                lint = self.run(["golangci-lint", "version"])
                if not re.search(r"version 2\.15\.0\b", lint):
                    raise GateError("CI requires golangci-lint 2.15.0")
                self.run(["golangci-lint", "run", "--build-tags=unit", "--timeout=30m"], timeout=1900)
            elif phase == "frontend":
                front = self.repo / "frontend"
                self.run(["pnpm", "typecheck"], cwd=front)
                report = self.logs / "vitest.json"
                self.run(["pnpm", "test:run", "--reporter=json", "--outputFile=" + str(report)], cwd=front)
                result = json.loads(report.read_text())
                i18n = [r for r in result.get("testResults", []) if "/src/i18n/__tests__/" in r.get("name", "")]
                assertions = [a for r in i18n for a in r.get("assertionResults", [])]
                if not assertions or any(a.get("status") != "passed" for a in assertions):
                    raise GateError("i18n execution returned zero, skipped or failed assertions")
                self.record("i18n", files=len(i18n), count=len(assertions), result="passed")
                self.run(["pnpm", "build"], cwd=front)


def main(argv=None):
    argv = sys.argv[1:] if argv is None else argv
    if argv and argv[0] == "--socket-check":
        socket_check(argv[1], tuple(map(int, argv[2:])))
        return 0
    if argv and argv[0] == "--namespace-run":
        policy, command = argv[1], argv[2:]
        if policy == "loopback":
            subprocess.run(["ip", "link", "set", "lo", "up"], check=True)
        socket_check(policy)
        os.execvpe(command[0], command, os.environ)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--phase", required=True, choices=["prepare", "generate", "static", "unit", "integration", "frontend"])
    parser.add_argument("--manifest")
    parser.add_argument("--db-fixture", choices=["empty", "sanitized"], default="empty")
    parser.add_argument("--enumerate", action="store_true", help="write unreviewed inventory only, under OS deny-all isolation")
    args = parser.parse_args(argv)
    if args.enumerate and args.phase not in {"unit", "integration"}:
        parser.error("--enumerate requires unit or integration phase")
    runner = None
    try:
        runner = Runner(args)
        runner.verify_identity()
        runner.phase()
        runner.record("complete", phase=args.phase, result="inventory-only" if args.enumerate else "passed", code=0)
        return 0
    except (GateError, OSError, ValueError, subprocess.SubprocessError) as error:
        if runner:
            runner.record("failure", phase=args.phase, error=str(error), code=1)
        else:
            print(json.dumps({"event": "failure", "error": str(error), "code": 1}), file=sys.stderr)
        return 1
    finally:
        if runner:
            runner.work.cleanup()


if __name__ == "__main__":
    sys.exit(main())
