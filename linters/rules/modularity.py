"""Modularity, line/function budgets, duplicate-block, and empty-dir checks."""

from __future__ import annotations

import ast
from collections import defaultdict
from pathlib import Path
import re

from linters.rules.legacy_budgets import LEGACY_FILE_CEILINGS, LEGACY_LONG_FUNCTIONS
from linters.rules.waivers import SKIP_DIRS, Finding, parse_waivers

MAX_FILE_LINES = {
    ".go": 400,
    ".ts": 400,
    ".tsx": 400,
    ".sh": 250,
    ".py": 300,
    ".nix": 350,
}

MAX_GO_FUNCTION_LINES = 80
MAX_PY_FUNCTION_LINES = 60
DUPLICATE_WINDOW = 14
MIN_DUPLICATE_CHARS = 420
OWNED_CODE_ROOTS = ("cmd", "internal", "web/src", "scripts", "linters")
WHITESPACE_RE = re.compile(r"\s+")
GO_FUNC_RE = re.compile(r"^func\s+(?:\([^)]*\)\s+)?([A-Za-z0-9_]+)\s*\(")


def _is_test_or_exempt(rel: str) -> bool:
    return (
        rel.endswith("_test.go")
        or ".test." in rel
        or "/__tests__/" in rel
        or rel.startswith(("web/src/locales/", "web/src/generated/", "web/e2e/"))
    )


def _check_file_length(rel: str, suffix: str, lines: list[str]) -> list[Finding]:
    limit = LEGACY_FILE_CEILINGS.get(rel, MAX_FILE_LINES.get(suffix))
    if limit is None or _is_test_or_exempt(rel):
        return []
    if len(lines) <= limit:
        return []
    waived = parse_waivers(lines, 0) | parse_waivers(lines, 1)
    if "max-file-lines" in waived:
        return []
    return [
        Finding(
            "max-file-lines",
            rel,
            len(lines),
            f"File has {len(lines)} lines (limit {limit}); split into focused modules.",
        )
    ]


def _check_python_functions(rel: str, text: str) -> list[Finding]:
    findings: list[Finding] = []
    try:
        tree = ast.parse(text)
    except SyntaxError:
        return findings
    lines = text.splitlines()
    for node in ast.walk(tree):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
            end_lineno = node.end_lineno or node.lineno
            length = end_lineno - node.lineno + 1
            if length > MAX_PY_FUNCTION_LINES:
                waived = parse_waivers(lines, node.lineno - 1)
                if "max-function-lines" not in waived:
                    findings.append(
                        Finding(
                            "max-function-lines",
                            rel,
                            node.lineno,
                            f"Function '{node.name}' is {length} lines (limit {MAX_PY_FUNCTION_LINES}); split into helpers.",
                        )
                    )
    return findings


def _check_go_functions(rel: str, lines: list[str]) -> list[Finding]:
    findings: list[Finding] = []
    in_func: tuple[str, int] | None = None
    depth = 0
    for idx, line in enumerate(lines, 1):
        if in_func is None:
            match = GO_FUNC_RE.match(line)
            if match:
                brace_delta = line.count("{") - line.count("}")
                if brace_delta > 0:
                    in_func = (match.group(1), idx)
                    depth = brace_delta
            continue
        depth += line.count("{") - line.count("}")
        if depth <= 0:
            name, start = in_func
            length = idx - start + 1
            in_func = None
            depth = 0
            if (
                length > MAX_GO_FUNCTION_LINES
                and rel not in LEGACY_FILE_CEILINGS
                and (rel, name) not in LEGACY_LONG_FUNCTIONS
                and "max-function-lines" not in parse_waivers(lines, start - 1)
            ):
                findings.append(
                    Finding(
                        "max-function-lines",
                        rel,
                        start,
                        f"Go function '{name}' is {length} lines (limit {MAX_GO_FUNCTION_LINES}); split into helpers.",
                    )
                )
    return findings


def _check_empty_dirs(root: Path) -> list[Finding]:
    findings: list[Finding] = []
    for top in OWNED_CODE_ROOTS:
        top_dir = root / top
        if not top_dir.is_dir():
            continue
        for candidate in sorted(top_dir.rglob("*")):
            if not candidate.is_dir() or candidate.is_symlink():
                continue
            if any(part in SKIP_DIRS for part in candidate.relative_to(root).parts):
                continue
            entries = [p for p in candidate.iterdir() if p.name not in SKIP_DIRS]
            if not entries:
                findings.append(
                    Finding(
                        "no-empty-dirs",
                        candidate.relative_to(root).as_posix(),
                        0,
                        "Orphaned empty directory; remove or populate it.",
                    )
                )
    return findings


def _normalized_code_lines(lines: list[str]) -> list[tuple[int, str]]:
    out: list[tuple[int, str]] = []
    for idx, line in enumerate(lines, 1):
        stripped = line.strip()
        if not stripped or stripped.startswith(("#", "//")):
            continue
        out.append((idx, WHITESPACE_RE.sub(" ", stripped)))
    return out


def _check_duplicate_blocks(root: Path, files: list[Path]) -> list[Finding]:
    seen: dict[str, list[tuple[str, int, list[str]]]] = defaultdict(list)
    for path in files:
        if path.suffix not in (".go", ".ts", ".tsx", ".py", ".sh"):
            continue
        rel = path.relative_to(root).as_posix()
        if _is_test_or_exempt(rel) or rel.startswith("linters/tests/"):
            continue
        raw_lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
        norm = _normalized_code_lines(raw_lines)
        for pos in range(max(0, len(norm) - DUPLICATE_WINDOW + 1)):
            window = norm[pos : pos + DUPLICATE_WINDOW]
            joined = "\n".join(item[1] for item in window)
            if len(joined) >= MIN_DUPLICATE_CHARS:
                seen[joined].append((rel, window[0][0], raw_lines))

    findings: list[Finding] = []
    reported: set[tuple[str, str]] = set()
    for locations in seen.values():
        if len({loc[0] for loc in locations}) < 2:
            continue
        ordered = sorted(locations, key=lambda item: (item[0], item[1]))
        first_file, first_line, _ = ordered[0]
        for dup_file, dup_line, dup_raw in ordered[1:]:
            if dup_file == first_file or "no-duplicate-blocks" in parse_waivers(dup_raw, dup_line - 1):
                continue
            key = (first_file, dup_file)
            if key not in reported:
                reported.add(key)
                findings.append(
                    Finding(
                        "no-duplicate-blocks",
                        dup_file,
                        dup_line,
                        f"Duplicated code block matching {first_file}:{first_line}; extract a shared helper.",
                    )
                )
    return findings


def check_modularity(root: Path, files: list[Path], full_scan: bool = True) -> list[Finding]:
    """Run file-size, function-size, duplicate-block, and empty-dir checks."""
    findings: list[Finding] = []
    for path in files:
        rel = path.relative_to(root).as_posix()
        if path.suffix not in MAX_FILE_LINES:
            continue
        text = path.read_text(encoding="utf-8", errors="replace")
        lines = text.splitlines()
        findings.extend(_check_file_length(rel, path.suffix, lines))
        if not _is_test_or_exempt(rel):
            if path.suffix == ".py":
                findings.extend(_check_python_functions(rel, text))
            elif path.suffix == ".go":
                findings.extend(_check_go_functions(rel, lines))

    if full_scan:
        findings.extend(_check_empty_dirs(root))
        findings.extend(_check_duplicate_blocks(root, files))
    return findings
