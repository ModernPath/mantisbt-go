"""Run the ordinary pilot suite and write checkout-bound execution evidence."""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


GO_WRAPPER = """#!/usr/bin/env bash
set -euo pipefail
if [[ $# -eq 5 && "$1" == test && "$2" == -race && "$3" == -count=1 && "$4" == -timeout=20m && "$5" == ./... ]]; then
    shift
    "$PILOT_EVIDENCE_GO" test -json "$@" | tee "$PILOT_EVIDENCE_RUN/go.jsonl"
    exit
fi
exec "$PILOT_EVIDENCE_GO" "$@"
"""
PYTHON_WRAPPER = """#!/usr/bin/env bash
set -euo pipefail
if [[ $# -gt 0 && ( "$1" == tests/browser/* || "$1" == tests/parity/attachment_download.py || "$1" == tests/parity/attachment_upload.py ) ]]; then
    result=0
    "$PILOT_EVIDENCE_PYTHON" "$@" || result=$?
    "$PILOT_EVIDENCE_PYTHON" "$PILOT_EVIDENCE_RUN/receipt.py" "$result" "$@"
    exit "$result"
fi
exec "$PILOT_EVIDENCE_PYTHON" "$@"
"""
RECEIPT_WRITER = """import json
import os
from pathlib import Path
import sys

with (Path(os.environ['PILOT_EVIDENCE_RUN']) / 'browser.jsonl').open('a') as output:
    output.write(json.dumps({'argv': sys.argv[2:], 'exit_code': int(sys.argv[1])}) + '\\n')
"""


def git(root, *args):
    return subprocess.check_output(["git", "-C", root, *args], text=True).strip()


def read_lines(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def run_suite(target, scratch, go):
    for name, wrapper in (("go", GO_WRAPPER), ("python3", PYTHON_WRAPPER)):
        path = scratch / name
        path.write_text(wrapper)
        path.chmod(0o700)
    (scratch / "receipt.py").write_text(RECEIPT_WRITER)
    env = {
        **os.environ,
        "PATH": str(scratch) + os.pathsep + os.environ["PATH"],
        "PILOT_EVIDENCE_RUN": str(scratch),
        "PILOT_EVIDENCE_GO": go,
        "PILOT_EVIDENCE_PYTHON": sys.executable,
    }
    subprocess.run(["./tests/run.sh"], cwd=target, env=env, check=True)


def read_results(scratch):
    outcomes = {}
    for event in read_lines(scratch / "go.jsonl"):
        if event.get("Test") and event["Action"] in {"pass", "fail", "skip"}:
            outcomes[event["Package"], event["Test"]] = event["Action"]
    browser = read_lines(scratch / "browser.jsonl")
    if not outcomes or not browser or any(command["exit_code"] for command in browser):
        raise RuntimeError("The runner did not produce successful Go and browser evidence.")
    for required in (
        ["tests/parity/attachment_download.py"],
        ["tests/parity/attachment_download.py", "--break-expectation", "private-note-visibility"],
        ["tests/parity/attachment_upload.py"],
        ["tests/parity/attachment_upload.py", "--break-expectation", "atomic-batch-refusal"],
        ["tests/browser/attachment_journey.py", "inspector-download"],
        ["tests/browser/attachment_journey.py", "configured-picker"],
        ["tests/browser/attachment_journey.py", "remove"],
        ["tests/browser/attachment_journey.py", "remove", "--break-expectation", "sibling-preservation"],
        ["tests/browser/attachment_journey.py", "forms"],
        ["tests/browser/attachment_journey.py", "forms", "--break-expectation", "ordinary-picker-attachment"],
        ["tests/browser/issue_assignment_replay.py"],
        ["tests/browser/issue_assignment_replay.py", "--break-expectation", "visible-handler"],
        ["tests/browser/issue_assignment_replay.py", "--split-threshold"],
        ["tests/browser/issue_edit_replay.py", "--case", "b1"],
        ["tests/browser/issue_edit_replay.py", "--case", "b2"],
        ["tests/browser/issue_edit_replay.py", "--break-expectation", "visible-summary"],
        ["tests/browser/issue_edit_replay.py", "--break-expectation", "stale-state"],
        ["tests/browser/issue_status_journey.py"],
        ["tests/browser/issue_relationship_journey.py"],
    ):
        if sum(command["argv"] == required for command in browser) != 1:
            raise RuntimeError(f"Expected one successful runner receipt for {required!r}.")
    return {
        "go_tests": [
            {"package": package, "test": test, "outcome": result}
            for (package, test), result in sorted(outcomes.items())
        ],
        "browser_commands": browser,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[2]
    output = args.output.resolve()
    if output.is_relative_to(root) or output.exists():
        parser.error("--output must be a new file outside the checkout")
    if git(root, "status", "--porcelain"):
        raise RuntimeError("Start with a clean pilot checkout.")
    revision = git(root, "rev-parse", "HEAD")
    github_run = None
    if os.environ.get("GITHUB_ACTIONS") == "true":
        if os.environ["GITHUB_SHA"] != revision:
            raise RuntimeError("The checkout differs from the GitHub Actions revision.")
        github_run = {field: os.environ[f"GITHUB_{field.upper()}"]
                      for field in ("repository", "run_id", "run_attempt", "event_name")}
    go = shutil.which("go")
    if not go:
        raise RuntimeError("Go is required to run the pilot suite.")
    with tempfile.TemporaryDirectory(prefix="pilot-evidence-") as temp:
        scratch = Path(temp)
        run_suite(root / "target", scratch, go)
        results = read_results(scratch)
    if git(root, "status", "--porcelain") or git(root, "rev-parse", "HEAD") != revision:
        raise RuntimeError("The pilot suite changed the checkout.")
    evidence = {"schema_version": 1, "tested_sha": revision,
                "target_tree": git(root, "rev-parse", "HEAD:target"),
                "browser_channel": os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL", "bundled"),
                "github_run": github_run, **results}
    with output.open("x") as file:
        file.write(json.dumps(evidence, indent=2, sort_keys=True) + "\n")
    print(f"Recorded {len(results['go_tests'])} Go outcomes and "
          f"{len(results['browser_commands'])} browser commands at {revision}.")


if __name__ == "__main__":
    main()
