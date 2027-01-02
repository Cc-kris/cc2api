#!/usr/bin/env python3
"""Read-only V14 documentation R&D-readiness checks against main (`v0.3.32`), not implementation acceptance."""
import hashlib
import json
import re
import subprocess
import sys
from collections import Counter
from pathlib import Path

folder = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent
repo = folder.parents[2]
texts = {n: (folder / n).read_text(encoding='utf-8') for n in ('prd.md', 'tech-design.md', 'tasks.md', 'acceptance.md')}
all_text = '\n'.join(texts.values())
issues = []

for name, text in texts.items():
    if '\x00' in text or '\ufffd' in text:
        issues.append(f'{name}: contains NUL or Unicode replacement character')

def ids(text, kind):
    result = set()
    pattern = rf'(?<![A-Za-z])(?:V14-)?{kind}(\d+)(?:\s*[–—~～至到-]\s*(?:V14-)?{kind}?(\d+))?'
    for match in re.finditer(pattern, text):
        start, end = int(match[1]), int(match[2] or match[1])
        if end < start or end - start > 60:
            issues.append(f'invalid range {match[0]}')
            continue
        result.update(f'V14-{kind}{n:02d}' for n in range(start, end + 1))
    return result

# 1. Requirements strictly R01..R11 in PRD §3, PRD §4, Tech §2, Tech §3
expected_reqs = [f'V14-R{n:02d}' for n in range(1, 12)]
prd_sec3_rows = re.findall(r'^\|\s*(V14-R\d+)\s*\|', texts['prd.md'], re.M)
if prd_sec3_rows != expected_reqs:
    issues.append(f'PRD §3 requirements not strictly R01..R11: got={prd_sec3_rows}')

prd_sec4_headings = re.findall(r'^###\s*(V14-R\d+)\b', texts['prd.md'], re.M)
if prd_sec4_headings != expected_reqs:
    issues.append(f'PRD §4 headings not strictly R01..R11: got={prd_sec4_headings}')

tech_sec2_reqs = re.findall(r'^\|\s*(V14-R\d+)\s*\|', texts['tech-design.md'], re.M)
if tech_sec2_reqs != expected_reqs:
    issues.append(f'tech-design §2 reqs not strictly R01..R11: got={tech_sec2_reqs}')

tech_sec3_headings = re.findall(r'^###\s*3\.\d+\s+(V14-R\d+)\b', texts['tech-design.md'], re.M)
if tech_sec3_headings != expected_reqs:
    issues.append(f'tech-design §3 headings not strictly R01..R11: got={tech_sec3_headings}')

# 2. Acceptance strictly AC01..AC17
ac_rows = re.findall(r'^\|\s*(V14-AC\d+)\s*\|([^\n]+)', texts['acceptance.md'], re.M)
acceptance = dict(ac_rows)
ac_numbers = [int(item.removeprefix('V14-AC')) for item, _ in ac_rows]
if ac_numbers != list(range(1, 18)):
    issues.append(f'acceptance IDs not strictly AC01..AC17: got={ac_numbers}')
for item, count in Counter(i for i, _ in ac_rows).items():
    if count > 1:
        issues.append(f'duplicate acceptance row {item}')

# 3. Tasks strictly T01..T12, summary/body match, 9 fields, 0 stale deps, topological invariants & DAG 0 cycles
parts = re.split(r'^##\s+(V14-T\d+)\b[^\n]*\n', texts['tasks.md'], flags=re.M)
tasks = {}
task_order = []
for n in range(1, len(parts), 2):
    task, body = parts[n:n+2]
    if task in tasks:
        issues.append(f'duplicate task {task}')
    tasks[task] = body
    task_order.append(task)

summary = {}
summary_order = []
for line in texts['tasks.md'].splitlines():
    cells = [x.strip() for x in line.split('|')[1:-1]]
    if cells and re.fullmatch(r'V14-T\d+', cells[0]):
        summary[cells[0]] = cells
        summary_order.append(cells[0])

expected_tasks = [f'V14-T{n:02d}' for n in range(1, 13)]
if set(summary) != set(tasks):
    issues.append(f'task summary mismatch: {sorted(set(summary) ^ set(tasks))}')
if summary_order != task_order:
    issues.append('task body order does not match summary table order')
if task_order != expected_tasks:
    issues.append(f'task order not strictly T01..T12: {task_order}')

def task_refs(text):
    result = set()
    for match in re.finditer(r'(?<![A-Za-z0-9-])(?:V14-)?T(\d+)(?:\s*[–—~～至到-]\s*(?:V14-)?T?(\d+))?', text):
        start, end = int(match[1]), int(match[2] or match[1])
        result.update(f'V14-T{n:02d}' for n in range(start, end + 1))
    return result

edges = {}
covered_ac = set()
covered_req = set()
for task, body in tasks.items():
    dep_match = re.search(r'^- 依赖[：:]\s*(.*)$', body, re.M)
    dependency = dep_match[1].strip() if dep_match else ''
    if re.search(r'V0[1-9]-T\d+|实际生产基线', dependency):
        issues.append(f'{task}: stale archived external dependency in body: {dependency}')
    deps = task_refs(dependency)
    if task in deps:
        issues.append(f'{task}: self dependency')
    unknown = deps - tasks.keys()
    if unknown:
        issues.append(f'{task}: undefined dependencies {sorted(unknown)}')
    edges[task] = deps & tasks.keys()

    row = summary.get(task)
    if row and len(row) >= 6:
        if re.search(r'V0[1-9]-T\d+|实际生产基线', row[4]):
            issues.append(f'{task}: stale archived external dependency in summary: {row[4]}')
        if task_refs(row[4]) != deps:
            issues.append(f'{task}: summary/body dependency mismatch {sorted(task_refs(row[4]))} vs {sorted(deps)}')
        req_line = re.search(r'^- 关联需求[：:]\s*(.*)$', body, re.M)
        declared_req = ids(req_line[1] if req_line else '', 'R')
        if ids(row[2], 'R') != declared_req:
            issues.append(f'{task}: summary/body requirement mismatch')
        type_m = re.search(r'^- 类型[：:]\s*(.*)$', body, re.M)
        if type_m and row[3] != type_m[1].strip():
            issues.append(f'{task}: summary/body 类型 mismatch ({row[3]} vs {type_m[1].strip()})')
        eff_m = re.search(r'^- 工作量[：:]\s*([SMLXL]+)\b', body, re.M)
        if eff_m and row[5] != eff_m[1].strip():
            issues.append(f'{task}: summary/body 工作量 mismatch ({row[5]} vs {eff_m[1].strip()})')
    else:
        req_line = re.search(r'^- 关联需求[：:]\s*(.*)$', body, re.M)
        declared_req = ids(req_line[1] if req_line else '', 'R')

    for field in ['关联需求', '类型', '依赖', '工作量', '上游参考', '改动文件', '实施步骤', '完成条件', '风险与注意']:
        if not re.search(r'^- ' + field + r'[：:]', body, re.M):
            issues.append(f'{task}: missing card field {field}')

    covered_req |= declared_req
    cond_match = re.search(r'^- 完成条件[：:]\s*(.*)$', body, re.M)
    actual_ac = ids(cond_match[1] if cond_match else '', 'AC')
    covered_ac |= actual_ac
    if actual_ac - acceptance.keys():
        issues.append(f'{task}: unknown acceptance {sorted(actual_ac - acceptance.keys())}')

# Verify critical topological invariants (T09 before T03 & T04; T02+T08 before T09; T05 backend before T11 frontend; T06->T07->T04 go.mod serial)
if 'V14-T09' not in edges.get('V14-T03', set()):
    issues.append('V14-T03 must depend on V14-T09 (sse_transport_limits.go foundation)')
if not {'V14-T07', 'V14-T09'}.issubset(edges.get('V14-T04', set())):
    issues.append('V14-T04 must depend on V14-T07 and V14-T09 (go.mod serial + body_budget.go foundation)')
if not {'V14-T02', 'V14-T08'}.issubset(edges.get('V14-T09', set())):
    issues.append('V14-T09 must depend on V14-T02 and V14-T08')
if 'V14-T05' not in edges.get('V14-T11', set()):
    issues.append('V14-T11 (frontend) must depend on V14-T05 (backend-first rule)')
if 'V14-T06' not in edges.get('V14-T07', set()):
    issues.append('V14-T07 must depend on V14-T06 (go.mod serial)')

visiting, visited = set(), set()
def visit(task, chain):
    if task in visiting:
        issues.append('dependency cycle: ' + ' -> '.join(chain + [task]))
        return
    if task in visited:
        return
    visiting.add(task)
    for dep in sorted(edges.get(task, set())):
        visit(dep, chain + [task])
    visiting.remove(task)
    visited.add(task)
for task in tasks:
    visit(task, [])

req_set = set(expected_reqs)
if req_set - covered_req:
    issues.append(f'requirements without assigned task: {sorted(req_set - covered_req)}')
if acceptance.keys() - covered_ac:
    issues.append(f'acceptance without assigned task: {sorted(acceptance.keys() - covered_ac)}')
for req in expected_reqs:
    if not any(req in ids(row.split('|')[0], 'R') for row in acceptance.values()):
        issues.append(f'{req}: no acceptance')

# 4. Migrations check (0 migrations), 5-locale i18n gate, V08 gate, govulncheck gate, local preservation gates
mig_match = re.search(r'^##\s*4\.\s*数据库迁移.*?$(.*?)(?=^##\s|\Z)', texts['tech-design.md'], re.S | re.M)
mig_text = mig_match.group(1) if mig_match else ''
mig_nums = sorted({int(n) for n in re.findall(r'^\|\s*`?(\d{3})[a-z]?[_`\s|]', mig_text, re.M)})
if mig_nums:
    issues.append(f'V14 expects 0 migrations, found: {mig_nums}')
if 'check:i18n' not in texts['tech-design.md'] or 'check:i18n' not in texts['acceptance.md']:
    issues.append('missing 5-locale pnpm check:i18n gate')
if 'adminaccess/catalog.go' not in texts['prd.md'] or 'adminaccess/catalog.go' not in texts['tech-design.md']:
    issues.append('missing V08 adminaccess/catalog.go zero-route gate')
if 'govulncheck' not in texts['tech-design.md'] or 'govulncheck' not in texts['acceptance.md']:
    issues.append('missing real govulncheck gate')
if 'openai_images_ccai.go' not in texts['tech-design.md'] or 'NewPrereadBody' not in texts['tech-design.md']:
    issues.append('missing openai_images_ccai.go dedup or Composite NewPrereadBody guard')

# 5. Stale / broken claims check
forbidden_patterns = [
    (r'实施以生产基线\s*v0\.3\.14', 'stale prod baseline v0.3.14 claim'),
    (r'V05\s*仍在开发|V05\s*开发中', 'stale V05 in-development claim'),
    (r'本版不要求提前实现该平台', 'stale Grok Voice pre-V11 claim'),
    (r'拒绝没有匹配函数调用的孤儿工具输出|孤儿输出在转发前拒绝', 'inverted V14-R04 orphan precheck rejection claim'),
    (r'^\|\s*`server\.request_body_idle_timeout`', 'superseded server.request_body_idle_timeout still in config table'),
    (r'未核实|未逐行核实', 'unresolved unverified placeholder'),
]
for name, text in texts.items():
    for pat, msg in forbidden_patterns:
        if re.search(pat, text, re.M):
            issues.append(f'{name}: {msg}')

# 6. Verify every explicit backticked CCAI file path & file:line anchor against `main`
main_files = set(subprocess.check_output(['git', '-C', str(repo), 'ls-tree', '-r', '--name-only', 'main'], text=True).splitlines())
line_cache = {}
def main_lines(path):
    if path not in line_cache:
        raw = subprocess.check_output(['git', '-C', str(repo), 'show', f'main:{path}'], text=True, errors='ignore')
        line_cache[path] = raw.splitlines()
    return line_cache[path]

KNOWN_NEW_V14_FILES = {
    'backend/internal/pkg/httputil/body_budget.go',
    'backend/internal/pkg/httputil/body_read_error.go',
    'backend/internal/pkg/httputil/read_timeout.go',
    'backend/internal/pkg/httputil/write_timeout.go',
    'backend/internal/pkg/httputil/upstream_drain.go',
    'backend/internal/pkg/apicompat/stream_string_buffer.go',
    'backend/internal/pkg/sysutil/memory.go',
    'backend/internal/server/middleware/request_body_memory.go',
    'backend/internal/server/middleware/request_body_read_failure.go',
    'backend/internal/service/openai_responses_orphan_precheck.go',
    'backend/internal/service/sse_transport_limits.go',
    'backend/internal/service/session_memory_cache.go',
    'backend/internal/service/billing_notification_worker.go',
    'deploy/EDGE_SECURITY.md',
    'docs/agent-resource-safety.md',
    'docs/moego-json-batching.md',
}
for nf in KNOWN_NEW_V14_FILES:
    if nf in main_files:
        issues.append(f'file marked as newly added in V14 already exists on main: {nf}')

path_re = re.compile(r'`((?:backend|frontend|deploy|docs)/[A-Za-z0-9_./{}\-*]+?)(?::([0-9,\-]+))?`')
anchor_count = 0
verified_paths = set()
for name, text in texts.items():
    in_upstream_map = False
    for line in text.splitlines():
        if name == 'tech-design.md' and line.startswith('### 上游拆分文件'):
            in_upstream_map = True
            continue
        if in_upstream_map and line.startswith('## '):
            in_upstream_map = False
        for m in path_re.finditer(line):
            raw_p, ln = m.group(1), m.group(2)
            # Skip left column of upstream mapping table
            if in_upstream_map and line.startswith('|') and m.start() < line.index('|', 2):
                continue
            # Skip glob wildcards like backend/migrations/*.sql
            if '*' in raw_p:
                continue
            if '{' in raw_p and '}' in raw_p:
                pre, rest = raw_p.split('{', 1)
                opts, suf = rest.split('}', 1)
                expanded = [pre + o.strip() + suf for o in opts.split(',')]
            else:
                expanded = [raw_p]
            tail_after = line[m.end():m.end() + 28]
            for p in expanded:
                if p.endswith('_test.go') or p.endswith('.spec.ts'):
                    continue
                if p.endswith('/'):
                    if not any(f.startswith(p) for f in main_files):
                        issues.append(f'{name}: missing dir in main: {p}')
                    continue
                if p in KNOWN_NEW_V14_FILES:
                    # Must be explicitly marked as新增/更新 in code-location or task改动文件 tables unless in prose reference
                    if ln:
                        issues.append(f'{name}: new file cannot have main line anchor: {p}:{ln}')
                    continue
                if p not in main_files:
                    issues.append(f'{name}: non-existent file in main: {p} (tail={tail_after!r})')
                else:
                    verified_paths.add(p)
                    if ln:
                        lines = main_lines(p)
                        total = len(lines)
                        for part in ln.split(','):
                            bounds = [int(x) for x in part.split('-')]
                            anchor_count += 1
                            for b in bounds:
                                if b > total or b < 1:
                                    issues.append(f'{name}: line out of range in main: {p}:{b} (total={total})')
                            if all(1 <= b <= total for b in bounds):
                                if len(bounds) == 1 and not lines[bounds[0] - 1].strip():
                                    issues.append(f'{name}: anchor points to empty line in main: {p}:{bounds[0]}')
                                elif len(bounds) == 2 and not any(lines[k - 1].strip() for k in range(bounds[0], bounds[1] + 1)):
                                    issues.append(f'{name}: anchor range all empty in main: {p}:{part}')

# 7. Check upstream-commit-ledger.tsv V01->V14 mapped covered/missing commits & V01 audit missing commits (0 uncited)
v01_docs = '\n'.join((repo / 'docs/upstream-sync/V01-v0.3.9-security-hotfix' / n).read_text(encoding='utf-8') for n in ('prd.md', 'tech-design.md', 'tasks.md', 'acceptance.md'))
map_rows = [l.split('\t') for l in (repo / 'docs/upstream-sync/_evidence/coverage/MIGRATION-V12-V16-MAP.tsv').read_text(encoding='utf-8').splitlines() if l.strip()]
v01_to_v14 = {r[2]: r[3] for r in map_rows if r[0] == 'V01'}
ledger = (repo / 'docs/upstream-sync/upstream-commit-ledger.tsv').read_text(encoding='utf-8').splitlines()
uncited_ledger = []
for i, line in enumerate(ledger[1:], 2):
    cols = line.split('\t')
    if len(cols) >= 5 and ('V01' in cols[2] or 'V14' in cols[2]) and cols[1] in ('missing', 'covered'):
        sha = cols[0]
        tags = re.findall(r'V01-[RTAC]+\d+|V14-[RTAC]+\d+', cols[2])
        mapped_to_v14 = any(t in v01_to_v14 or t.startswith('V14-') for t in tags)
        untraced_v01_missing = (cols[1] == 'missing' and 'V01' in cols[2] and sha[:9] not in v01_docs and sha not in v01_docs)
        if mapped_to_v14 or untraced_v01_missing:
            if sha[:8] not in all_text and sha[:9] not in all_text and sha[:10] not in all_text and sha not in all_text:
                uncited_ledger.append(f'L{i}:{sha[:10]}({cols[2]})')
if uncited_ledger:
    issues.append(f'uncited V14 ledger commits ({len(uncited_ledger)}): {uncited_ledger}')

# Also require fdfadb2442 merge resolution anchor
if 'fdfadb244' not in all_text:
    issues.append('missing upstream merge resolution commit fdfadb2442 anchor')

# 8. Verify all cited commit hashes exist in repo
hashes = set()
for text in texts.values():
    hashes |= set(re.findall(r'(?<![A-Za-z0-9/._=-])([0-9a-f]{8,40})(?![A-Za-z0-9])', text))
missing_hashes = []
valid_hashes = set()
for commit in sorted(hashes):
    if commit.isdigit():
        continue
    check = subprocess.run(['git', '-C', str(repo), 'cat-file', '-e', commit + '^{commit}'], capture_output=True)
    if check.returncode:
        missing_hashes.append(commit)
    else:
        valid_hashes.add(commit)
if missing_hashes:
    issues.append(f'unknown commits: {missing_hashes}')

result = {
    'requirements': len(prd_sec3_rows),
    'tasks': len(tasks),
    'acceptance': len(acceptance),
    'migrations': mig_nums,
    'existing_main_paths_verified': len(verified_paths),
    'anchors_verified_on_main': anchor_count,
    'commits_verified': len(valid_hashes),
    'files': {n: {'bytes': len(t.encode()), 'sha256': hashlib.sha256(t.encode()).hexdigest()} for n, t in texts.items()},
    'issues': issues,
}
print(json.dumps(result, ensure_ascii=False, indent=2))
sys.exit(bool(issues))
