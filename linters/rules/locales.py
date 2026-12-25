"""Locale key parity and {{placeholder}} interpolation consistency rules."""

from __future__ import annotations

from pathlib import Path
import re

from linters.rules.waivers import Finding

ENTRY_RE = re.compile(r'^\s*"([^"]+)":\s*(?:\n\s*)?(?:"((?:\\.|[^"\\])*)"|\'((?:\\.|[^\'\\])*)\')', re.MULTILINE)
PLACEHOLDER_RE = re.compile(r"\{\{\s*([a-zA-Z0-9_.-]+)\s*\}\}")


def _extract_locale_entries(path: Path) -> dict[str, set[str]]:
    text = path.read_text(encoding="utf-8")
    entries: dict[str, set[str]] = {}
    for key, dq_val, sq_val in ENTRY_RE.findall(text):
        value = dq_val or sq_val
        entries[key] = set(PLACEHOLDER_RE.findall(value))
    return entries


def check_locales(root: Path, _files: list[Path]) -> list[Finding]:
    """Ensure all locale files share identical keys and {{placeholder}} sets."""
    locale_dir = root / "web" / "src" / "locales"
    if not locale_dir.is_dir():
        return []
    locale_files = sorted(locale_dir.glob("*.ts"))
    if not locale_files:
        return []

    parsed = {path: _extract_locale_entries(path) for path in locale_files}
    base_path = locale_dir / "en.ts"
    if base_path not in parsed:
        base_path = locale_files[0]
    base = parsed[base_path]
    base_keys = set(base)
    findings: list[Finding] = []

    for path, entries in parsed.items():
        if path == base_path:
            continue
        rel = path.relative_to(root).as_posix()
        keys = set(entries)
        missing = sorted(base_keys - keys)
        extra = sorted(keys - base_keys)
        if missing:
            findings.append(
                Finding(
                    "locale-key-parity",
                    rel,
                    0,
                    f"Missing {len(missing)} key(s) from {base_path.name}: {', '.join(missing[:5])}",
                )
            )
        if extra:
            findings.append(
                Finding(
                    "locale-key-parity",
                    rel,
                    0,
                    f"Extra {len(extra)} key(s) not in {base_path.name}: {', '.join(extra[:5])}",
                )
            )
        for key in sorted(base_keys & keys):
            if base[key] != entries[key]:
                findings.append(
                    Finding(
                        "locale-placeholder-parity",
                        rel,
                        0,
                        f"Key '{key}' placeholders {sorted(entries[key])} do not match {base_path.name} {sorted(base[key])}.",
                    )
                )
    return findings
