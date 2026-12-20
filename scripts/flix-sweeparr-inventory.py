#!/usr/bin/env python3
"""On-demand FLIX comparison. Read the encrypted remote directly, never the union."""
import collections
import json
from pathlib import Path
import sqlite3
import subprocess

root = Path("/0/local")
mounts = json.loads(subprocess.check_output(["docker", "inspect", "-f", "{{json .Mounts}}", "sweeparr"], timeout=10))
state = Path(next(m["Source"] for m in mounts if m["Destination"] == "/data"))
db = sqlite3.connect((state / "sweeparr.db").as_uri() + "?mode=ro", uri=True)
jobs = {path: (status, identity) for path, status, identity in db.execute(
    "SELECT source_path,status,identity FROM upload_jobs WHERE kind='upload' ORDER BY id")}
folders = collections.defaultdict(list)
for library in ("movies", "series"):
    base = root / library
    if not base.is_dir():
        raise SystemExit("Local library unavailable")
    for path in base.rglob("*"):
        if path.suffix.lower() not in {".mkv", ".mp4", ".m4v", ".avi", ".mov", ".ts", ".webm", ".m2ts", ".wmv"}:
            continue
        if not path.is_symlink() and path.is_file():
            folders[path.parent.relative_to(root)].append(path)
results = collections.Counter()
for folder, paths in folders.items():
    try:
        listing = subprocess.run(["docker", "exec", "sweeparr-upload", "rclone", "--config",
            "/config/rclone.conf", "lsjson", "--files-only", "--no-mimetype", "--no-modtime",
            "--retries", "1", "gdrive_crypt_0:" + str(folder)], capture_output=True, timeout=45)
        if listing.returncode not in (0, 3):
            raise ValueError()
        remote = collections.defaultdict(list)
        for obj in json.loads(listing.stdout) if not listing.returncode else []:
            remote[obj["Name"]].append(obj["Size"])
    except (ValueError, KeyError, subprocess.TimeoutExpired):
        results["listing_unavailable"] += len(paths)
        continue
    for path in paths:
        try:
            s = path.lstat()
        except FileNotFoundError:
            results["changed"] += 1
            continue
        status, identity = jobs.get("/media/" + str(path.relative_to(root)), ("unregistered", ""))
        if identity and identity != f"{s.st_dev}:{s.st_ino}:{s.st_size}:{s.st_mtime_ns}":
            status = "changed"
        sizes = remote[path.name]
        outcome = "absent" if not sizes else "duplicate" if len(sizes)>1 else "matching_size" if sizes[0]==s.st_size else "size_mismatch"
        results[status + "/" + outcome] += 1
print(json.dumps(dict(total=sum(results.values()), counts=results)))
