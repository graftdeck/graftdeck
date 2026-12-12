#!/usr/bin/env python3
"""ci-summary.py: the Markdown summary of one CI run, for the run page and the pull request comment.

Reads (each optional; a missing file shows as "not run"):
  go-test.json   `go test -json -cover ...` output
  cover.out      the coverage profile (`go tool cover -func` gives the total)
  node.tap       the panel JavaScript tests in TAP form
Environment: OUTCOME_<STEP> for each check (success, failure, skipped, cancelled), GITHUB_SHA, RUN_URL.
Writes the summary to the path given as the first argument and prints it.
"""
import json
import os
import re
import sys

STEPS = [
    ("FMT", "Go formatting"),
    ("VET", "go vet"),
    ("GOTEST", "Go tests"),
    ("JSSYNTAX", "Panel JavaScript syntax"),
    ("JSTEST", "Panel JavaScript tests"),
    ("SHELLCHECK", "shellcheck"),
    ("BUILD", "Builds for every release target"),
    ("COVER", "Go coverage floor"),
]
MAX_LISTED = 20


def go_results(path):
    if not os.path.exists(path):
        return None
    tests, failed, coverage = {}, [], {}
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            try:
                e = json.loads(line)
            except ValueError:
                continue
            pkg = e.get("Package", "")
            test = e.get("Test")
            action = e.get("Action")
            if action == "output" and not test:
                m = re.search(r"coverage: ([0-9.]+)% of statements", e.get("Output", ""))
                if m:
                    coverage[pkg] = float(m.group(1))
            if test and "/" not in test and action in ("pass", "fail", "skip"):
                tests[(pkg, test)] = action
                if action == "fail":
                    failed.append(f"{short(pkg)}: {test}")
    counts = {a: sum(1 for v in tests.values() if v == a) for a in ("pass", "fail", "skip")}
    return counts, failed, coverage


def short(pkg):
    return pkg.removeprefix("github.com/graftdeck/graftdeck/")


def total_coverage(path):
    """Statement coverage of a Go coverage profile, as `go tool cover -func` totals it: covered statements over all
    statements, each block counted once (a block run in any package's tests is covered)."""
    if not os.path.exists(path):
        return None
    blocks = {}
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            m = re.match(r"^(\S+:\d+\.\d+,\d+\.\d+) (\d+) (\d+)$", line.strip())
            if not m:
                continue
            stmts, count = int(m.group(2)), int(m.group(3))
            old = blocks.get(m.group(1), (stmts, False))
            blocks[m.group(1)] = (stmts, old[1] or count > 0)
    total = sum(s for s, _ in blocks.values())
    if total == 0:
        return None
    return 100.0 * sum(s for s, c in blocks.values() if c) / total


def node_results(path):
    if not os.path.exists(path):
        return None
    counts, failed = {"pass": 0, "fail": 0}, []
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            m = re.match(r"# (pass|fail) (\d+)", line)
            if m:
                counts[m.group(1)] = int(m.group(2))
            m = re.match(r"not ok \d+ - (.*)", line)
            if m:
                failed.append(m.group(1).strip())
    return counts, failed


def main(out_path):
    outcomes = {key: os.environ.get("OUTCOME_" + key, "") or "not run" for key, _ in STEPS}
    ok = all(v == "success" for v in outcomes.values())
    go = go_results("go-test.json")
    node = node_results("node.tap")
    total = total_coverage("cover.out")
    sha = os.environ.get("GITHUB_SHA", "")[:7]
    run_url = os.environ.get("RUN_URL", "")

    lines = ["<!-- graftdeck-ci-summary -->", f"### Graftdeck checks: {'passed' if ok else 'failed'}", ""]
    lines += ["| Check | Result |", "| --- | --- |"]
    for key, label in STEPS:
        result = outcomes[key]
        if key == "GOTEST" and go:
            c = go[0]
            result += f" · {c['pass']} passed, {c['fail']} failed, {c['skip']} skipped"
        if key == "JSTEST" and node:
            result += f" · {node[0]['pass']} passed, {node[0]['fail']} failed"
        if key == "COVER" and total is not None and os.path.exists(FLOOR_FILE):
            result += f" · {total:.1f}% of statements, floor {read_floor(FLOOR_FILE):.1f}%"
        lines.append(f"| {label} | {result} |")
    if total is not None:
        lines.append(f"| Go statement coverage | {total:.1f}% |")
    failures = (go[1] if go else []) + (node[1] if node else [])
    if failures:
        lines += ["", "**Failing tests**", ""]
        lines += [f"- `{name}`" for name in failures[:MAX_LISTED]]
        if len(failures) > MAX_LISTED:
            lines.append(f"- and {len(failures) - MAX_LISTED} more")
    if go and go[2]:
        lines += ["", "<details><summary>Coverage by package</summary>", "", "| Package | Coverage |", "| --- | ---: |"]
        lines += [f"| `{short(p)}` | {c:.1f}% |" for p, c in sorted(go[2].items())]
        lines += ["", "</details>"]
    tail = " · ".join(x for x in (f"Commit {sha}" if sha else "", f"[Run details]({run_url})" if run_url else "") if x)
    if tail:
        lines += ["", tail]
    text = "\n".join(lines) + "\n"
    with open(out_path, "w", encoding="utf-8") as f:
        f.write(text)
    print(text)


FLOOR_FILE = ".github/coverage-floor"


def read_floor(path):
    with open(path, encoding="utf-8") as f:
        return float(f.read().split()[0])


def check_coverage_floor(cover, floor_file):
    """Exits 1 when the Go statement coverage is below the floor (a ratchet: raise the floor as coverage grows)."""
    total, floor = total_coverage(cover), read_floor(floor_file)
    if total is None:
        print(f"no coverage total in {cover}")
        sys.exit(1)
    if total < floor:
        print(f"Go statement coverage {total:.1f}% is below the floor {floor:.1f}% ({floor_file}): add tests for the new code.")
        sys.exit(1)
    print(f"Go statement coverage {total:.1f}% (floor {floor:.1f}%).")


def print_go_failures(path):
    """Prints the output of each failed test, for the CI log (the -json stream alone is hard to read)."""
    if not os.path.exists(path):
        return
    output, failed = {}, []
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            try:
                e = json.loads(line)
            except ValueError:
                continue
            key = (e.get("Package", ""), e.get("Test") or "")
            if e.get("Action") == "output":
                output.setdefault(key, []).append(e.get("Output", ""))
            elif e.get("Action") == "fail":
                failed.append(key)
    for pkg, test in failed:
        print(f"--- FAIL {short(pkg)} {test or '(package)'}")
        print("".join(output.get((pkg, test), [])[-80:]), end="")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--go-failures":
        print_go_failures(sys.argv[2])
    elif len(sys.argv) == 4 and sys.argv[1] == "--coverage-floor":
        check_coverage_floor(sys.argv[2], sys.argv[3])
    else:
        main(sys.argv[1] if len(sys.argv) > 1 else "summary.md")
