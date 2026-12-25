#!/usr/bin/env python3
"""Custom modularity, locale, architecture, and hygiene policy linter for Sweeparr."""

from __future__ import annotations

import argparse
import json
from pathlib import Path
import subprocess
import sys

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from linters.rules.architecture import check_architecture  # noqa: E402
from linters.rules.locales import check_locales  # noqa: E402
from linters.rules.modularity import check_modularity  # noqa: E402
from linters.rules.waivers import Finding, iter_repo_files  # noqa: E402


def _git_staged_paths(root: Path) -> set[Path]:
    result = subprocess.run(
        ["git", "diff", "--cached", "--name-only", "--diff-filter=ACMR"],
        cwd=root,
        text=True,
        capture_output=True,
        check=True,
    )
    return {Path(line.strip()) for line in result.stdout.splitlines() if line.strip()}


def run_policy_lint(root: Path, staged_only: bool = False) -> list[Finding]:
    """Execute all Sweeparr policy rule modules and return sorted findings."""
    staged_paths = _git_staged_paths(root) if staged_only else None
    files = iter_repo_files(root, staged_paths=staged_paths)
    full_scan = not staged_only

    findings: list[Finding] = []
    findings.extend(check_modularity(root, files, full_scan=full_scan))
    findings.extend(check_locales(root, files))
    findings.extend(check_architecture(root, files))
    findings.sort(key=lambda item: (item.path, item.line, item.rule))
    return findings


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Run Sweeparr custom policy checks.")
    parser.add_argument("--root", type=Path, default=REPO_ROOT, help="Repository root path")
    parser.add_argument("--staged", action="store_true", help="Lint only Git staged files")
    parser.add_argument("--json", action="store_true", help="Emit JSON output")
    args = parser.parse_args(argv)

    root = args.root.resolve()
    findings = run_policy_lint(root, staged_only=args.staged)

    if args.json:
        print(json.dumps([item.to_dict() for item in findings], indent=2))
    elif findings:
        for item in findings:
            print(item.format(), file=sys.stderr)
        print(f"\npolicy_lint: {len(findings)} violation(s) found.", file=sys.stderr)
    else:
        print("policy_lint: OK (0 violations)")

    return 1 if findings else 0


if __name__ == "__main__":
    raise SystemExit(main())
