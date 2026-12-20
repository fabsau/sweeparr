#!/usr/bin/env python3
"""Read-only, bounded FLIX health snapshot. Output contains no paths or log text."""

import collections
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import time


def docker(*args):
    return subprocess.check_output(
        ["docker", *args], text=True, timeout=15, stderr=subprocess.STDOUT,
    )


def snapshot():
    now = int(time.time())
    cutoff = now - 900
    containers = {}
    for name in ("sweeparr", "plex", "sweeparr-upload", "rclone", "sonarr", "radarr"):
        try:
            state = json.loads(docker("inspect", "-f", "{{json .State}}", name))
            containers[name] = state.get("Health", {}).get("Status", state["Status"]) if state["Running"] else "stopped"
        except (ValueError, subprocess.SubprocessError):
            containers[name] = "unknown"
    mounts = json.loads(docker("inspect", "-f", "{{json .Mounts}}", "sweeparr"))
    root = Path(next(m["Source"] for m in mounts if m["Destination"] == "/data"))
    db = sqlite3.connect((root / "sweeparr.db").as_uri() + "?mode=ro", uri=True, timeout=4)
    db.execute("PRAGMA query_only=ON")

    def query(sql, *args):
        return db.execute(sql, args).fetchall()

    def count(sql, *args):
        return query(sql, *args)[0][0]

    counts = dict(query("SELECT status,count(*) FROM upload_jobs WHERE kind='upload' GROUP BY status"))
    scans = dict(query("SELECT status,count(*) FROM scan_history WHERE finished_at>=? GROUP BY status", cutoff))
    pending = query("""SELECT i.status,i.missing_json,u.id FROM upload_jobs u
        LEFT JOIN items i USING(server_id,item_key) WHERE u.kind='upload'
        AND u.status='waiting_scan' ORDER BY u.id LIMIT 10000""")
    missing = collections.Counter()
    parked = []
    for state, raw, job in pending:
        missing.update(json.loads(raw or "[]") or [])
        if state in ("exhausted", "blocked", None):
            parked.append(job)
    errors = collections.Counter()
    # Docker logs start over on recreation. Retain the application warning
    # counts across that boundary without double counting the same event.
    persisted = collections.Counter()
    aggregate = "sum(occurrences)" if any(r[1] == "occurrences" for r in query("PRAGMA table_info(events)")) else "count(*)"
    for category, total in query(f"""SELECT category,{aggregate} FROM events
            WHERE ts>=? AND level IN ('warning','error') GROUP BY category""", cutoff):
        persisted[category if category in {"scan", "webhook", "arr", "sync", "upload"} else "service"] += total
    for name in ("sweeparr", "rclone", "sweeparr-upload"):
        try:
            lines = docker("logs", "--since", "15m", "--tail", "3000", name).splitlines()
        except subprocess.SubprocessError:
            errors[name + "_logs_unavailable"] += 1
            continue
        for line in lines:
            if name != "sweeparr":
                if " ERROR " in line:
                    errors[name + ("_name_too_long" if "file name too long" in line else "_error")] += 1
                continue
            try:
                event = json.loads(line)
            except ValueError:
                errors["unparsed"] += 1
                continue
            message = event.get("msg", "").lower()
            if event.get("level") in {"ERROR", "WARN"}:
                category = event.get("category", "service")
                errors[category if category in {"scan", "webhook", "arr", "sync", "upload"} else "service"] += 1
            if message == "http request" and str(event.get("status", "")).startswith("5"):
                errors["http_5xx"] += 1
    errors |= persisted
    issues = [name for name, state in containers.items() if state not in {"running", "healthy"}]
    pressure = Path("/proc/pressure/io")
    full = 0
    if pressure.exists():
        for line in pressure.read_text().splitlines():
            if line.startswith("full "):
                full = float(line.split()[2].split("=")[1])
    if full >= 20:
        issues.append("high_io_stall")
    if parked:
        issues.append("parked")
    if errors:
        issues.append("logs")
    if count("""SELECT count(*) FROM upload_jobs WHERE kind='upload' AND status='uploaded'
                AND finished_at>=? AND (analysis_verified=0 OR verified_part_key='')
                AND (source_path LIKE '/media/series/%' OR source_path LIKE '/media/movies/%')""", cutoff):
        issues.append("unverified_copy")
    if count("SELECT count(*) FROM upload_jobs WHERE status='failed' AND finished_at>=?", cutoff):
        issues.append("new_failure")
    if count("SELECT count(*) FROM arr_actions WHERE status='failed' AND created_at>=?", cutoff):
        issues.append("arr_failure")
    next_check = count("""SELECT min(last_attempt+21600) FROM (
        SELECT max(h.finished_at) AS last_attempt FROM upload_jobs u JOIN items i USING(server_id,item_key)
        JOIN scan_history h USING(server_id,item_key) WHERE u.status='waiting_scan'
        AND i.status='exhausted' AND h.status='exhausted' GROUP BY u.id)""")
    if next_check and next_check < now - 1200:
        issues.append("overdue_recheck")
    playback_hold = False
    if pending:
        cfg = json.loads(count("SELECT config_json FROM servers WHERE id='saunaflix'"))
        if cfg.get("pause_on_active_streams"):
            try:
                # The Plex credential stays inside the Plex process namespace.
                # Only two counts leave the container.
                command = """
import json, urllib.request, xml.etree.ElementTree as ET
token = ET.parse('/config/Preferences.xml').getroot().get('PlexOnlineToken')
req = urllib.request.Request('http://127.0.0.1:32400/status/sessions', headers={'Accept':'application/json','X-Plex-Token':token})
with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(req, timeout=5) as response:
    sessions = json.load(response)['MediaContainer'].get('Metadata', [])
print(json.dumps([len(sessions), sum(bool(s.get('TranscodeSession')) for s in sessions)]))
"""
                active, transcodes = json.loads(docker("exec", "--user", "3001:3001", "plex", "python3", "-B", "-c", command))
                playback_hold = (transcodes if cfg.get("pause_on_transcodes_only") else active) >= cfg["max_active_streams"]
            except (ValueError, KeyError, subprocess.SubprocessError):
                issues.append("playback_check_unavailable")
    if not playback_hold and len(pending)>len(parked) and not count("SELECT count(*) FROM scan_history WHERE finished_at>=?", now - 3600):
        issues.append("no_scan_progress_check_pauses")
    if not counts.get('uploading') and count("SELECT count(*) FROM upload_jobs WHERE status='queued' AND next_at<? AND created_at<?", now - 3600, now - 3600) and not count("SELECT count(*) FROM upload_jobs WHERE status='uploaded' AND finished_at>?", now - 3600):
        issues.append("delayed_queue_check_policy")
    pending_webhooks = json.loads(count("SELECT coalesce((SELECT value FROM app_settings WHERE key='arr_pending:saunaflix'),'[]')")) or []
    if any(entry["attempts"] >= 8 for entry in pending_webhooks):
        issues.append("delayed_import")
    # Only inspect local folders. Never traverse the merged or remote filesystems.
    expected = dict(query("""SELECT source_path,identity FROM upload_jobs WHERE kind='upload' ORDER BY id"""))
    completed = {(p, i) for p, i in query("""SELECT source_path,identity FROM upload_jobs
        WHERE kind='upload' AND status='uploaded' AND finished_at<?""", cutoff)}
    overdue_cleanup = 0
    multiple = {"/media/" + path[3:] for path, in query("""
        SELECT json_extract(p.value,'$.path') FROM items i,json_each(i.file_parts_json) p
        WHERE json_array_length(i.file_parts_json)>1""") if path and path.startswith("/0/")}
    unmatched = changed = ambiguous = 0
    for library in ("movies", "series"):
        base = Path("/0/local") / library
        if not base.is_dir():
            issues.append("missing_" + library)
            continue
        for directory, _, files in os.walk(base):
            for name in files:
                if Path(name).suffix.lower() not in {".mkv", ".mp4", ".m4v", ".avi", ".mov", ".ts", ".webm", ".m2ts", ".wmv"}:
                    continue
                path = Path(directory) / name
                try:
                    stat = path.lstat()
                except FileNotFoundError:
                    continue
                if stat.st_ctime > now - 900 or path.is_symlink():
                    continue
                version = f"{stat.st_dev}:{stat.st_ino}:{stat.st_size}:{stat.st_mtime_ns}"
                source = "/media/" + str(path.relative_to("/0/local"))
                recorded = expected.get(source)
                if (source, version) in completed:
                    overdue_cleanup += 1
                if source in multiple:
                    ambiguous += 1
                    continue
                if recorded is None:
                    unmatched += 1
                elif recorded != version:
                    changed += 1
    long_names = sum(any(len(os.fsencode(piece)) > 255 for piece in Path(name).parts)
        for name, in query("""SELECT json_extract(p.value,'$.path') FROM items i,json_each(i.file_parts_json) p
            WHERE length(cast(json_extract(p.value,'$.path') AS blob))>255""") if name)
    if overdue_cleanup:
        issues.append("overdue_local_cleanup")
    for claim in Path("/0/local/.sweeparr-staging/jobs").glob("verified-*.remove"):
        try:
            if claim.lstat().st_ctime < now - 900:
                issues.append("check_cleanup_staging")
                break
        except FileNotFoundError:
            continue
    if long_names:
        issues.append("oversized_path_component")
    if ambiguous:
        issues.append("multiple_plex_parts")
    if unmatched or changed:
        issues.append("missing_or_changed_import")
    # Plex internal counters are diagnostic only. Never authorize a transfer
    # or assume a missing marker means successful analysis from these values.
    markers = {}
    keys = [str(int(k)) for k, in query("""SELECT DISTINCT i.rating_key FROM items i
        JOIN upload_jobs u USING(server_id,item_key) WHERE u.status='waiting_scan'
        AND (i.missing_json LIKE '%"intro"%' OR i.missing_json LIKE '%"credits"%')
        AND json_array_length(i.file_parts_json)=1 LIMIT 128""") if k.isascii() and k.isdecimal() and len(k)<=18]
    if keys:
        try:
            sql = """SELECT count(*),
                sum(CASE WHEN cast(json_extract(p.extra_data,'$."pv:creditsDetectionErrorCount"') as integer)>0
                    AND coalesce(json_extract(p.extra_data,'$."pv:credits"'),'')='' THEN 1 ELSE 0 END),
                sum(CASE WHEN json_extract(p.extra_data,'$."pv:intros"')='' THEN 1 ELSE 0 END)
                FROM media_items i JOIN media_parts p ON p.media_item_id=i.id
                WHERE i.metadata_item_id IN (""" + ",".join(keys) + ")"
            raw = docker("exec", "--user", "3001:3001", "plex", "/app/bin/usr/lib/plexmediaserver/Plex SQLite",
                "-readonly", "/config/Plug-in Support/Databases/com.plexapp.plugins.library.db", sql)
            total, failed, empty = map(int, raw.strip().split("|"))
            markers = dict(parts=total, credit_errors=failed, empty_intros=empty)
        except (ValueError, subprocess.SubprocessError):
            issues.append("marker_diagnostics_unavailable")
    return dict(at=now, overdue_cleanup=overdue_cleanup, playback_hold=playback_hold, markers=markers, next_check=next_check, long_names=long_names, image=docker("inspect", "-f", "{{.Config.Image}}", "sweeparr").strip(),
                issues=issues, io_full60=full, uploads=counts, scans15m=scans, missing=missing, untracked=unmatched,
                changed=changed, ambiguous=ambiguous, imports=len(pending_webhooks), parked=len(parked), sample=parked[:4],
                uploaded15m=count("SELECT count(*) FROM upload_jobs WHERE kind='upload' AND status='uploaded' AND finished_at>=?", cutoff),
                errors=errors)


if __name__ == "__main__":
    try:
        print(json.dumps(snapshot(), separators=(",", ":")))
    except Exception as exc:
        print(json.dumps({"at": int(time.time()), "issues": ["audit_failed"], "type": type(exc).__name__}))
        sys.exit(1)
