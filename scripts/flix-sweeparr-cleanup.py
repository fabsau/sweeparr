#!/usr/bin/env python3
"""FLIX only. Release verified local originals without trusting the union for checksums."""
import concurrent.futures
import ctypes
import fcntl
import json
import os
from pathlib import Path
import sqlite3
from contextlib import closing
import stat
import subprocess
import sys
import time
import uuid

LOCAL = Path("/0/local")
MERGED = Path("/0/merged")
STAGE = LOCAL / ".sweeparr-staging/jobs"
REMOTE = "gdrive_crypt_0:"
QUERY = """
SELECT id,source_path,identity,bytes FROM upload_jobs u
WHERE server_id='saunaflix' AND kind='upload' AND status='uploaded'
AND scan_verified=1 AND analysis_verified=1 AND verified_part_key<>'' AND bytes>0
AND json_extract(execution_json,'$.mapping.analysis_mode')='required'
AND json_extract(execution_json,'$.mapping.remote')='gdrive_crypt_0'
AND json_extract(execution_json,'$.mapping.destination') IN ('movies','series')
AND json_extract(execution_json,'$.mapping.source')='/media/'||json_extract(execution_json,'$.mapping.destination')
AND instr(source_path,json_extract(execution_json,'$.mapping.source')||'/')=1
AND NOT EXISTS (SELECT 1 FROM upload_jobs x WHERE x.server_id=u.server_id
    AND x.source_path=u.source_path AND x.id>u.id)
AND EXISTS (SELECT 1 FROM scan_history h WHERE h.server_id=u.server_id
    AND h.item_key=u.item_key AND h.status='complete'
    AND h.finished_at BETWEEN u.created_at AND u.finished_at
    AND json_array_length(h.missing_caps_json)=0
    AND h.detail NOT LIKE '%Dry-run%' AND h.detail NOT LIKE '%best effort%')
"""


def run(*args, data="", timeout=60):
    return subprocess.run(args, input=data, capture_output=True, text=True,
                          timeout=timeout, check=True).stdout


def identity(s):
    return f"{s.st_dev}:{s.st_ino}:{s.st_size}:{s.st_mtime_ns}"


def remote_info(rel):
    listing = json.loads(run(*RCLONE, "lsjson", "--files-only", "--no-mimetype",
                             REMOTE + str(rel.parent)))
    matches = [x for x in listing if x["Name"] == rel.name]
    if len(matches) != 1 or not matches[0].get("ID"):
        raise ValueError("ambiguous destination")
    obj = matches[0]
    return obj["ID"], obj["Size"], obj["ModTime"]


RCLONE = ("docker", "exec", "-i", "sweeparr-upload", "rclone",
          "--config", "/config/rclone.conf", "--retries", "1")


def checksum(rel):
    name = rel.name + "\n"
    result = run(*RCLONE, "cryptcheck", "/media/" + str(rel.parent),
                 REMOTE + str(rel.parent), "--files-from-raw", "-", "--one-way",
                 "--match", "-", data=name, timeout=3600)
    return result == name


def rename(src, name, dst, target):
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.renameat2(src, os.fsencode(name), dst, os.fsencode(target), 1):
        raise OSError(ctypes.get_errno(), "no-replace rename failed")


def release(rel, expected, size, job):
    flags = os.O_DIRECTORY | os.O_NOFOLLOW
    parent = os.open(LOCAL, flags)
    try:
        for part in rel.parts[:-1]:
            child = os.open(part, flags, dir_fd=parent)
            os.close(parent)
            parent = child
        stage = os.open(STAGE, flags)
        try:
            claim = f"verified-{job}-{uuid.uuid4().hex}.remove"
            rename(parent, rel.name, stage, claim)
            try:
                def unchanged():
                    s = os.stat(claim, dir_fd=stage, follow_symlinks=False)
                    if not stat.S_ISREG(s.st_mode) or identity(s) != expected:
                        raise ValueError("changed original")
                unchanged()
                # Evict only this cached union entry. Require it to reopen after
                # moving the local name out of the library, before unlinking.
                rc = ("docker", "exec", "rclone", "rclone", "rc", "--url",
                      "http://127.0.0.1:5573")
                for attempt in range(2):
                    run(*rc, "vfs/forget", "file=" + str(rel))
                    refreshed = json.loads(run(*rc, "vfs/refresh", "dir=" + str(rel.parent)))
                    if refreshed.get("result", {}).get(str(rel.parent)) != "OK":
                        raise ValueError("could not refresh union directory")
                    try:
                        with (MERGED / rel).open("rb") as visible, (STAGE / claim).open("rb") as original:
                            if os.fstat(visible.fileno()).st_size != size or visible.read(4096) != original.read(4096):
                                raise ValueError("merged playback unavailable")
                        break
                    except OSError:
                        if attempt:
                            raise
                unchanged()
                os.unlink(claim, dir_fd=stage)
            except BaseException:
                rename(stage, claim, parent, rel.name)
                raise
        finally:
            os.close(stage)
    finally:
        os.close(parent)


def database():
    mounts = json.loads(run("docker", "inspect", "-f", "{{json .Mounts}}", "sweeparr"))
    state = Path(next(m["Source"] for m in mounts if m["Destination"] == "/data"))
    if not any(m["Destination"] == "/media" and m["Source"] == str(LOCAL) for m in mounts):
        raise ValueError("unexpected media mapping")
    return (state / "sweeparr.db").as_uri() + "?mode=ro"


def process(row):
    job, source, expected, size = row
    phase = "identity"
    try:
        rel = Path(source).relative_to("/media")
        if ".." in rel.parts or any(c in source for c in "\r\n") or rel.parts[0] not in ("movies", "series"):
            raise ValueError()
        path = LOCAL / rel
        if not path.exists():
            return 0
        s = path.lstat()
        if path.resolve() != path or not stat.S_ISREG(s.st_mode) or identity(s) != expected or size != s.st_size:
            raise ValueError()
        phase = "destination"
        before = remote_info(rel)
        if before[1] != size:
            raise ValueError()
        phase = "cryptcheck"
        if not checksum(rel):
            raise ValueError()
        phase = "revalidate"
        if database() != DB:
            raise ValueError("deployment changed")
        with closing(sqlite3.connect(DB, uri=True)) as db:
            if db.execute(QUERY + " AND u.id=?", (job,)).fetchone() != row:
                raise ValueError()
        if before != remote_info(rel) or identity(path.lstat()) != expected:
            raise ValueError()
        if "--apply" in sys.argv:
            phase = "handoff"
            release(rel, expected, size, job)
            print(f"removed job={job} bytes={size}", flush=True)
        else:
            print(f"verified job={job} bytes={size}", flush=True)
        return size
    except Exception as exc:
        print(f"retained job={job} phase={phase} error={type(exc).__name__}", flush=True)
        return -1


def restore_interrupted(rows):
    # A reboot or SIGKILL can land between the claim and the playback probe.
    # Only restore the exact recorded inode, and never overwrite a replacement.
    index = {row[0]: row for row in rows}
    for path in STAGE.glob("verified-*.remove"):
        try:
            job = int(path.name.split("-")[1])
            _, source, expected, _ = index[job]
            rel = Path(source).relative_to("/media")
            s = path.lstat()
            if ".." in rel.parts or not stat.S_ISREG(s.st_mode) or identity(s) != expected:
                raise ValueError()
            parent = os.open(LOCAL, os.O_DIRECTORY | os.O_NOFOLLOW)
            try:
                for part in rel.parts[:-1]:
                    child = os.open(part, os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
                    os.close(parent)
                    parent = child
                stage = os.open(STAGE, os.O_DIRECTORY | os.O_NOFOLLOW)
                try:
                    rename(stage, path.name, parent, rel.name)
                finally:
                    os.close(stage)
            finally:
                os.close(parent)
            print(f"restored interrupted job={job}", flush=True)
        except (ValueError, KeyError, OSError):
            print("staged original needs review", flush=True)


def check():
    if not os.path.ismount(MERGED) or STAGE.resolve() != STAGE or STAGE.stat().st_mode & 0o077:
        raise SystemExit("unsafe mount or staging directory")
    with closing(sqlite3.connect(DB, uri=True)) as db:
        rows = db.execute(QUERY + " ORDER BY u.id DESC").fetchall()
    if "--apply" in sys.argv and "--watch" in sys.argv:
        restore_interrupted(rows)
    if "--one" in sys.argv:
        rows = [r for r in rows if r[0] == int(sys.argv[sys.argv.index("--one") + 1])]
    with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
        results = list(pool.map(process, rows))
    if any(results) or "--watch" not in sys.argv:
        print("verified", sum(x > 0 for x in results), "bytes", sum(max(0, x) for x in results),
              "blocked", results.count(-1), flush=True)
    return int(-1 in results)


def watch():
    # Keep the idle path local. A changed upload set triggers verification,
    # including retries of older jobs that finish out of order.
    global DB
    previous = None
    refresh = retry = 0
    while True:
        now = time.monotonic()
        if now >= refresh:
            DB = database()
            refresh = now + 60
        with closing(sqlite3.connect(DB, uri=True)) as db:
            current = (DB, db.execute("""SELECT count(*),max(id),max(finished_at)
                FROM upload_jobs WHERE kind='upload' AND status='uploaded'""").fetchone())
        if current != previous or now >= retry:
            check()
            previous = current
            retry = time.monotonic() + 900
        time.sleep(3)


if __name__ == "__main__":
    lock = open("/run/flix-sweeparr-cleanup.lock", "w")
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    if "--watch" in sys.argv:
        watch()
    else:
        DB = database()
        sys.exit(check())
