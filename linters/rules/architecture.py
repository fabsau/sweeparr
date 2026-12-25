"""Architecture, security, hygiene, and strict-testing policy rules."""

from __future__ import annotations

import os
from pathlib import Path
import re

from linters.rules.waivers import Finding, parse_waivers

SQL_IMPORT_RE = re.compile(r'^\s*"database/sql"\s*$')
PRIVATE_LEAK_RE = re.compile(r"(scan\.sauna\.re|\bflix-[a-z0-9_-]+\b)", re.IGNORECASE)
SCRATCH_DOC_RE = re.compile(r"(-prompt\.md|\.go\.txt|-verification\.md)$")
SKIP_CALL_RE = re.compile(r"\bt\.Skip(?:f|Now)?\s*\(")
STRICT_GUARD_RE = re.compile(r"STRICT_TESTS")
SHELL_STRICT_RE = re.compile(r"^\s*set\s+-[a-z]*e[a-z]*u")
SHELL_EVAL_RE = re.compile(r"(?:^|[;&|]\s*)eval\s+")


def _check_go_rules(rel: str, lines: list[str]) -> list[Finding]:
    findings: list[Finding] = []
    if not rel.startswith("internal/db/") and not rel.endswith("_test.go"):
        for idx, line in enumerate(lines, 1):
            if SQL_IMPORT_RE.match(line) and "no-sql-outside-db" not in parse_waivers(lines, idx - 1):
                findings.append(
                    Finding(
                        "no-sql-outside-db",
                        rel,
                        idx,
                        "Importing 'database/sql' outside internal/db/ violates layering; add a helper in internal/db.",
                    )
                )

    if rel.endswith("_test.go"):
        full_text = "\n".join(lines)
        for idx, line in enumerate(lines, 1):
            if (
                SKIP_CALL_RE.search(line)
                and "no-unwaived-skip" not in parse_waivers(lines, idx - 1)
                and not STRICT_GUARD_RE.search(full_text)
            ):
                findings.append(
                    Finding(
                        "no-unwaived-skip",
                        rel,
                        idx,
                        "Test calls t.Skip without STRICT_TESTS enforcement or '// lint-allow: no-unwaived-skip (...)'.",
                    )
                )
    return findings


def _check_shell_rules(path: Path, rel: str, lines: list[str]) -> list[Finding]:
    findings: list[Finding] = []
    is_exec = bool(os.stat(path).st_mode & 0o111)
    if is_exec or rel.startswith(".githooks/"):
        head = lines[:15]
        if not any(SHELL_STRICT_RE.match(line) for line in head):
            findings.append(
                Finding(
                    "shell-strict-mode",
                    rel,
                    1,
                    "Executable shell script must enable 'set -euo pipefail' or 'set -eu' near the top.",
                )
            )
    for idx, line in enumerate(lines, 1):
        stripped = line.lstrip()
        if stripped.startswith("#"):
            continue
        if SHELL_EVAL_RE.search(line) and "no-shell-eval" not in parse_waivers(lines, idx - 1):
            findings.append(
                Finding(
                    "no-shell-eval",
                    rel,
                    idx,
                    "Avoid 'eval' in shell scripts; use arrays or direct invocation.",
                )
            )
    return findings


def check_architecture(root: Path, files: list[Path]) -> list[Finding]:
    """Check layering, private-ops leakage, scratch docs, test skips, and shell safety."""
    findings: list[Finding] = []
    for path in files:
        rel = path.relative_to(root).as_posix()
        if rel.startswith("linters/"):
            continue

        if rel.startswith("docs/") and SCRATCH_DOC_RE.search(path.name):
            findings.append(
                Finding(
                    "no-scratch-docs",
                    rel,
                    0,
                    "Scratch prompts, verification logs, and .go.txt dumps belong in .local/, not docs/.",
                )
            )

        if "flix-" in path.name.lower():
            findings.append(
                Finding(
                    "no-private-ops-leak",
                    rel,
                    0,
                    "Personal/homelab filename must not live in the Sweeparr repository.",
                )
            )

        if path.suffix in (".png", ".ico", ".jpg", ".jpeg", ".woff2", ".db"):
            continue

        text = path.read_text(encoding="utf-8", errors="replace")
        lines = text.splitlines()

        if path.suffix == ".go":
            findings.extend(_check_go_rules(rel, lines))
        elif path.suffix == ".sh" or rel.startswith(".githooks/"):
            findings.extend(_check_shell_rules(path, rel, lines))

        if path.suffix in (".go", ".ts", ".tsx", ".js", ".py", ".sh", ".md", ".yaml", ".yml"):
            for idx, line in enumerate(lines, 1):
                if PRIVATE_LEAK_RE.search(line) and "no-private-ops-leak" not in parse_waivers(lines, idx - 1):
                    findings.append(
                        Finding(
                            "no-private-ops-leak",
                            rel,
                            idx,
                            "Possible personal/homelab operational reference found; keep Sweeparr generic.",
                        )
                    )
    return findings
