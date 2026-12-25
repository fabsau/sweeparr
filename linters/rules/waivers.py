"""Shared finding types, inline waiver parsing, and repo file discovery."""

from __future__ import annotations

from dataclasses import asdict, dataclass
from pathlib import Path
import re

SKIP_DIRS = frozenset(
    {
        ".git",
        ".local",
        "__pycache__",
        ".ruff_cache",
        ".mypy_cache",
        ".pytest_cache",
        ".vite",
        "node_modules",
        "dist",
        "coverage",
        "result",
    }
)

SKIP_PREFIXES = (
    "web/src/generated/",
    "web/dist/",
    "web/node_modules/",
    "scripts/openapi/node_modules/",
    ".local/",
)

WAIVER_RE = re.compile(r"(?:#|//)\s*lint-allow:\s*([a-z0-9_,-]+)\s*\(([^)]{3,})\)")


@dataclass(frozen=True)
class Finding:
    rule: str
    path: str
    line: int
    message: str

    def format(self) -> str:
        loc = f"{self.path}:{self.line}" if self.line > 0 else self.path
        return f"{loc}: [{self.rule}] {self.message}"

    def to_dict(self) -> dict[str, str | int]:
        return asdict(self)


def parse_waivers(lines: list[str], line_idx: int) -> set[str]:
    """Return waived rule names from the target line or the line immediately above."""
    waived: set[str] = set()
    for idx in (line_idx - 1, line_idx):
        if 0 <= idx < len(lines):
            for match in WAIVER_RE.finditer(lines[idx]):
                for name in match.group(1).split(","):
                    cleaned = name.strip()
                    if cleaned:
                        waived.add(cleaned)
    return waived


def _should_skip_rel(rel: str) -> bool:
    return any(rel == prefix.rstrip("/") or rel.startswith(prefix) for prefix in SKIP_PREFIXES)


def iter_repo_files(root: Path, staged_paths: set[Path] | None = None) -> list[Path]:
    """List regular repository files excluding vendor/generated/local directories."""
    if staged_paths is not None:
        out: list[Path] = []
        for rel_path in sorted(staged_paths):
            rel = rel_path.as_posix()
            if _should_skip_rel(rel) or any(part in SKIP_DIRS for part in rel_path.parts):
                continue
            full = root / rel_path
            if full.is_file() and not full.is_symlink():
                out.append(full)
        return out

    result: list[Path] = []
    for path in sorted(root.rglob("*")):
        if not path.is_file() or path.is_symlink():
            continue
        rel_path = path.relative_to(root)
        if any(part in SKIP_DIRS for part in rel_path.parts):
            continue
        if _should_skip_rel(rel_path.as_posix()):
            continue
        result.append(path)
    return result
