#!/usr/bin/env python3
"""Summarize recent FLIX audit samples without initiating SSH authentication."""
import collections
import json
from pathlib import Path
import subprocess
import time

now = int(time.time())
cache = Path.home() / ".local/state/sweeparr/flix.jsonl"
lines = cache.read_text().splitlines()[-12:] if cache.is_file() else []
for socket in [cache.with_name("flix-control")]:
    if not socket.is_socket() or socket.owner() != Path.home().owner():
        continue
    ssh = ["ssh", "-S", str(socket), "-o", "ProxyCommand=false", "-o", "BatchMode=yes"]
    try:
        # A failed multiplex connection must never prompt for a hardware key.
        result = subprocess.run(ssh + ["flix.home.arpa",
            "journalctl -u flix-sweeparr-audit.service --since '2 hours ago' -o cat --no-pager | grep '^{' | tail -10"],
            capture_output=True, timeout=12, text=True)
        if result.returncode == 0:
            lines.extend(result.stdout.splitlines())
            break
    except subprocess.TimeoutExpired:
        continue
data = {}
for line in lines:
    try:
        row = json.loads(line)
        if now - 7200 <= row["at"] <= now:
            data[row["at"]] = row
    except (ValueError, KeyError, TypeError):
        continue
if not data:
    raise SystemExit("No recent audit samples. Check FLIX timer or SSH session.")
last = data[max(data)]
print(json.dumps(dict(samples=len(data), age_minutes=(now-max(data))//60,
    issue_samples=collections.Counter(i for r in data.values() for i in r["issues"]),
    recent_errors=sorted({i for r in data.values() for i in r.get("errors", {})}),
    latest=last), separators=(",", ":")))
if now - max(data) > 1200 or "audit_failed" in last["issues"]:
    raise SystemExit(1)
