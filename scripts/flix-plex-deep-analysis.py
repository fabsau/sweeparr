#!/usr/bin/env python3
"""Run Plex's native deep scanner for exact, analysis-gated FLIX imports.

This runs on FLIX, outside the Sweeparr container. Sweeparr still verifies Plex
metadata before it releases the transfer. The helper never writes its database.
"""

import argparse
import datetime
import fcntl
import json
import os
from pathlib import Path
import sqlite3
import stat
import subprocess
import time


PLEX_HOST = "plex.sauna.re"
PLEX_NETWORK = "flix-plex-sweeparr"
LOCAL_ROOT = Path("/0/local")
TOKEN_FILE = Path("/docker/sweeparr/.secrets/sweeparr_plex_token")
PLEX_DIR = "/app/bin/usr/lib/plexmediaserver"


def docker_object(container, field):
    return json.loads(subprocess.check_output(
        ["docker", "inspect", "--format", "{{json " + field + "}}", container], text=True,
    ))


def plex_read(ip, path):
    options = {
        "url": f"https://{PLEX_HOST}:32400{path}",
        "resolve": f"{PLEX_HOST}:32400:{ip}",
        "header": "X-Plex-Token: " + TOKEN_FILE.read_text().strip(),
    }
    config = "".join(f"{key} = {json.dumps(value)}\n" for key, value in options.items())
    config += 'header = "Accept: application/json"\n'
    response = subprocess.run(
        ["curl", "--fail", "--silent", "--show-error", "--connect-timeout", "4", "--max-time", "25", "--config", "-"],
        input=config, text=True, capture_output=True, check=True,
    )
    return json.loads(response.stdout)["MediaContainer"]


def pending_imports():
    mounts = docker_object("sweeparr", ".Mounts")
    state = next(Path(mount["Source"]) for mount in mounts if mount["Destination"] == "/data")
    with sqlite3.connect(f"{(state / 'sweeparr.db').as_uri()}?mode=ro", uri=True) as db:
        cfg = json.loads(db.execute("SELECT config_json FROM servers WHERE id='saunaflix' AND enabled=1").fetchone()[0])
        if cfg["paused"] or cfg["dry_run"]:
            return cfg, []
        hour = datetime.datetime.now(datetime.timezone.utc).hour
        if cfg.get("quiet_hours_enabled"):
            start, end = cfg["quiet_hours_start"], cfg["quiet_hours_end"]
            in_quiet_hours = (start <= hour < end) if start <= end else (hour >= start or hour < end)
            if in_quiet_hours:
                return cfg, []
        rows = db.execute("""
            SELECT i.rating_key, u.source_path, u.identity
            FROM upload_jobs u JOIN items i USING(server_id,item_key)
            WHERE u.server_id='saunaflix' AND u.kind='upload' AND u.status='waiting_scan'
              AND i.skipped=0 AND (i.status IN ('retry','exhausted') OR (
                  i.status='pending' AND EXISTS (
                      SELECT 1 FROM analysis_progress p
                      WHERE p.server_id=i.server_id AND p.item_key=i.item_key
                        AND json_extract(p.state,'$.caps.deep_analysis.requested') BETWEEN 1 AND unixepoch()-180
                        AND substr(json_extract(p.state,'$.version'),66)=u.identity
                  )))
              AND i.library IN ('Movies','Series') AND i.attempts>0
              AND EXISTS(SELECT 1 FROM json_each(i.missing_json) WHERE value='deep_analysis')
            ORDER BY u.id LIMIT 128
        """).fetchall()
        return cfg, rows


def local_import_path(source):
    source_path = Path(source)
    if not source_path.is_relative_to("/media"):
        return None
    relative = source_path.relative_to("/media")
    if len(relative.parts) < 2 or relative.parts[0] not in ("movies", "series") or ".." in relative.parts:
        return None
    local = LOCAL_ROOT / relative
    if local.resolve() != local:
        return None
    return local, str(Path("/0") / relative)


def run():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state", type=Path, default=Path("/var/lib/sweeparr-plex-deep/attempts.json"))
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    cfg, imports = pending_imports()
    if not imports:
        return
    ip = docker_object("plex", ".NetworkSettings.Networks")[PLEX_NETWORK]["IPAddress"]
    sessions = plex_read(ip, "/status/sessions").get("Metadata", [])
    active = sessions
    if cfg.get("pause_on_transcodes_only"):
        active = [session for session in sessions if session.get("TranscodeSession")]
    if cfg.get("pause_on_active_streams") and len(active) >= cfg["max_active_streams"]:
        return
    playing = {str(session.get("ratingKey")) for session in sessions}

    now = time.time()
    saved = json.loads(args.state.read_text()) if args.state.exists() else {}
    attempts = {identity: timestamp for identity, timestamp in saved.items() if now - timestamp < 3600}

    # Rotate ties so stale catalog entries cannot monopolize the metadata budget.
    offset = int(now // 60) * 5 % len(imports)
    imports = imports[offset:] + imports[:offset]
    imports.sort(key=lambda row: attempts.get(f"{row[0]}:{row[2]}", 0))
    inspected = 0
    for rating_key, source, identity in imports:
        if inspected >= 5:
            return
        if not rating_key.isascii() or not rating_key.isdecimal() or len(rating_key) > 18:
            continue
        if cfg.get("hold_playing_items") and rating_key in playing:
            continue
        attempt_key = f"{rating_key}:{identity}"
        if now - attempts.get(attempt_key, 0) < 900:
            continue
        paths = local_import_path(source)
        if paths is None:
            continue
        local, plex_path = paths
        try:
            fd = os.open(local, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
        except FileNotFoundError:
            continue
        with os.fdopen(fd, "rb") as file:
            try:
                fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                continue
            info = os.fstat(file.fileno())
            file_identity = f"{info.st_dev}:{info.st_ino}:{info.st_size}:{info.st_mtime_ns}"
            if not stat.S_ISREG(info.st_mode) or file_identity != identity:
                continue
            inspected += 1
            metadata = plex_read(ip, f"/library/metadata/{rating_key}?includeBandwidths=1").get("Metadata", [])
            parts = [part for item in metadata for medium in item.get("Media", []) for part in medium.get("Part", [])]
            if len(parts) != 1 or parts[0].get("file") != plex_path or parts[0].get("size") != info.st_size:
                continue
            if parts[0].get("deepAnalysisVersion") or parts[0].get("requiredBandwidths"):
                continue
            if args.dry_run:
                print(f"Plex item {rating_key} would receive native deep analysis", flush=True)
                return
            _, still_pending = pending_imports()
            if (rating_key, source, identity) not in still_pending:
                continue
            attempts[attempt_key] = now
            temporary = args.state.with_suffix(".tmp")
            temporary.write_text(json.dumps(attempts))
            temporary.replace(args.state)
            print(f"Starting native Plex deep analysis for item {rating_key}", flush=True)
            subprocess.run(
                ["docker", "exec", "--user", "3001:3001",
                 "--env", "PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR=/app/config",
                 "--env", f"PLEX_MEDIA_SERVER_HOME={PLEX_DIR}", "--env", "TMPDIR=/config/Temp",
                 "plex", "timeout", "1200", "ionice", "-c", "3", "nice", "-n", "10", f"{PLEX_DIR}/Plex Media Scanner",
                 "--analyze-deeply", "--item", rating_key, "--log-file-suffix", " Sweeparr Deep Analysis"],
                check=True,
            )
            return


if __name__ == "__main__":
    try:
        run()
    except (OSError, sqlite3.Error, subprocess.SubprocessError, KeyError, ValueError, TypeError) as err:
        # A curl exception can include arguments. Keep credentials and Plex metadata out of the service log.
        raise SystemExit(f"FLIX Plex deep analysis could not run ({type(err).__name__})") from None
