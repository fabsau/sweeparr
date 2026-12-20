# FLIX scan and upload audit

Checked Saunaflix after the December 14–15 cutover on Sweeparr `0.9.4-dev.49` (`b805ae902`). Times are Europe/Vienna. Evidence comes from the live Sonarr, Radarr and Sweeparr databases, Plex media paths, rclone transfer logs and Google Drive file stats. Live settings were inspected only.

## Plex pickup

- All nine distinct video imports recorded by Sonarr and Radarr after 23:54 on December 14 were visible in Plex, comprising one movie and eight episodes.
- Across all completed Movie and Series move receipts, Plex and Sweeparr had exact catalog matches for 22 of 23 video paths checked. One Series path was unmatched within the recent lookup. Sweeparr logged 63 targeted Plex refresh requests, only two Arr refresh completions, and 44 scheduled retries reading the refreshed catalog. Some imports exhausted the retry limit even though Plex pickup was working.

## Capability analysis stalled

- The fresh Sweeparr scan history contained 107 attempts, with 75 retries and 32 exhausted results. No attempt finished with all requested capabilities verified. Some attempts added loudness, voice, intro or credits before retrying.
- Plex deep-analysis requests timed out waiting for response headers. At 04:12:11 on December 15, five consecutive server errors tripped Sweeparr’s circuit breaker. The scanner was still paused at the audit. Capture the underlying Plex response and queue state before adjusting retry limits. Keep the specific catalog read error in Arr retry logs so a Plex timeout and a parse failure can be distinguished.

## Google Drive moves bypassed analysis readiness

- Sweeparr’s completed scheduled move receipts contained three movies and 20 episodes. Rclone logged new copies for 22 of those 23 paths. None had a recorded successful capability scan before the copy. Four episodes had recorded partial progress before copying. The seven sampled copies were present on Google Drive with the expected sizes.
- **Enola Holmes 2** copied at 00:42:36 with no scan history. Sweeparr still listed all six configured movie capabilities as missing. **Schitt’s Creek S03E04** added loudness, voice and credits at 00:40:10 and copied at 01:15:41 while intro, previews and deep analysis were still missing.
- The scheduled directory mover applies a file-age filter and rclone copy checks. It has no dependency on the exact file’s analysis result or the scanner’s pause state. Empty move plans also appear as `uploaded`, so the count of successful maintenance runs overstates the number of transfers.
- The import-driven uploader cannot serve as the gate in this build. Plex returns both `Media.Part.file` and `Media.Part.key`, but the parser fills `MediaItem.Parts` with the playback key such as `/library/parts/…/file.mkv`. The upload matcher compares that value with the local path from Arr. Preserve the Plex playback key and the filesystem path separately. Match upload eligibility to the exact file version and a verified capability result. Cover paused, timed-out, partially analyzed and replaced files in the end-to-end tests, and show empty maintenance runs independently from uploads.

## 0.9.5 changes

- Plex playback keys remain available for analysis budget accounting. Exact import matching and local file checks use Plex's filesystem path and file size. For FLIX, scanner paths map `/0` to `/media`. Arr retries inspect recent Plex catalog pages, hydrate exact matches and report the underlying Plex error.
- The item time budget applies to analysis requests and activity polling. Preview and credit analysis use the corresponding Plex endpoints. A timeout or incomplete result keeps the import waiting. Bulk catalog sync runs independently of the scan queue.
- Analysis-required mappings start with a waiting transfer for the locked local file. Sweeparr checks the local identity, pathname and Plex part before granting upload readiness. Multi-file items stay blocked when Plex only exposes item-wide capability results. A paused scanner defers new analysis-required transfers.
- Scheduled moves skip primary media by default. A task can explicitly allow unanalyzed media outside an analysis-required destination. FLIX routes Movies and Series through analysis-required mappings and keeps explicit move tasks for Music, Aurral and Sports. Empty moves appear as **No transfer**.
- FLIX initially retained Movie and Series uploads because the merged Plex mount can serve local files. The December 17 cleanup service below handles those originals independently.
- FLIX uses Sweeparr for failed Sonarr and Radarr imports. It blocklists failed releases and requests a replacement after seven strikes while preserving the original in the downloader. Cleanuparr still handles its remaining queue rules and download retention.
- The 0.9.5 development build uses `SWEEPARR_DATA_DIR` and domain-separated encryption for Plex and transfer credentials. The FLIX cutover used a database copy and re-encrypted the deployment's stored credentials offline. A fresh development database requires entering credentials again.

Plex on FLIX accepted the HTTP analysis request without populating deep-analysis metadata. The FLIX host runs `scripts/flix-plex-deep-analysis.py` for local, locked imports already waiting on a deep-analysis retry. It calls Plex's native scanner and leaves Plex and Sweeparr to record and verify the result. Plex video previews are configured to generate when media is added as well as during scheduled maintenance.

## FLIX deployment

The live development image is `sweeparr:0.9.5-flix.4`. Its database is mounted from `/docker/sweeparr/state-095-20261215T074805Z`. The original Compose definition and rollback snapshots are under `/docker/sweeparr/pre-095-20261215T074805Z`.

The `sweeparr-plex-deep.timer` is enabled on FLIX. For rollback to the old pipeline, restore the saved Compose definition and its original state mount, disable the timer, restore the saved Plex preview mode, and restore the Cleanuparr failed-import rule from the saved database. The failed-import rule was the only Cleanuparr setting changed in this cutover.

FLIX reclassified 167 historical move receipts whose saved plans were empty. This left the receipts for actual moves intact.

## Live verification on December 15

- Sonarr and Radarr passed their configured notification tests. Replaying a recorded import from each app produced a targeted refresh and an exact Plex catalog match. The Sonarr replay used *Only Murders in the Building* S06E03, which was already on Drive.
- The Radarr import for *I Play Rocky* stayed untransferred while the scanner was paused and after its first incomplete attempt. Plex stored the deep-analysis and preview results, and Sweeparr recorded a complete scan at 09:09:52 with zero missing capabilities. The upload finished at 09:13:31 on its first attempt. The Drive file was 1,846,808,532 bytes, and rclone cryptcheck reported one match and zero differences.
- Both Arr queues were empty during the live cleaner checks. The configured seven-strike removal path passed the automated Arr tests.

### Failed-download cleanup handoff

The follow-up build `0.9.5-flix.5` is live on FLIX. In **Settings → Arr Stack → Queue Cleaner**, **Remove download and delete its files** is enabled. Sonarr or Radarr passes that request to the configured download client. Disabling the option leaves the download and its files with the client when Sweeparr removes the Arr queue entry. The separate torrent category option also retains the download.

The cleaner checks every five minutes. It acts on a terminal download failure at the next pass. Failed imports use seven strikes and stalled transfers use three. Arr can report SABnzbd’s Checking queue as downloading. For Usenet, inferred stalls and slow transfers require partial progress and a positive ETA. Waiting clears old transfer strikes. Explicit stalls and terminal failures retain their own handling. Blocklisting and replacement searches apply to matched titles. Grab and failure webhooks are acknowledged without requesting a Plex refresh.

The Cleanuparr container was stopped. Its data and Compose definition remain available. On the live build, both Arr notification tests passed, both queues were empty, and a cleaner pass completed successfully. Live test events for a grab, a failed download and a failed import were ignored by the scan handler.

## December 17 follow-up on FLIX

The first recovery build (0.9.5-flix.6) registered 87 jobs, including replacement files. The first 52 completed uploads after the switch totaled 108.94 GiB. Separate encrypted Drive listings confirmed the expected path and byte count for all 52. This check does not establish a content hash. Local originals stayed in place.

### Scanning and transfers

- The scanner reads fresh metadata before requesting a missing capability. It saves attempts per file version and operation. An accepted request stays in the waiting state until Plex publishes evidence. Parked imports are eligible for another cycle after six hours. The FLIX helper checks the local identity, playback state and Plex part again before native deep analysis. An outstanding deep request must be at least three minutes old for a pending item to qualify.
- Required remains the default. Best effort is an explicit per-library choice for a capability that has already been attempted. FLIX keeps the strict setting. For Matroska files a bounded structural check can establish that no chapter element exists. Incomplete or ambiguous evidence cannot clear the requirement. An independent ffprobe sample found zero chapters in 46 of 46 flagged imports.
- Automatic reconciliation runs at startup, after sync and on the ten-minute schedule for enabled libraries with retained, analysis-required copies and no follow-up task. Set uploads.webhook_only to true to disable automatic backfill. Registration requires stable file observations at least 30 seconds apart. The new tables are additive on the existing 0.9.5 test database.
- Multiple Plex parts still prevent automatic release. Two House of the Dragon season three episodes have two real versions each. A matching local size does not establish which version produced item-level results. Do not remove an alternate or mark an item verified to clear this warning.
- Retained copies use a direct rclone destination stat. A failed transfer, source replacement, metadata timeout or unresolved capability cannot trigger local removal. A long encrypted Drive filename for The Eminence in Shadow S02E11 was shortened in place. Drive retained the same object ID and size, Sonarr rescanned the episode and Plex returned the shorter name.

### Recurring checks

Install scripts/flix-sweeparr-audit.py as /usr/local/sbin/flix-sweeparr-audit and the matching service and timer in /etc/systemd/system on FLIX. Reload systemd, enable and start flix-sweeparr-audit.timer, then start the oneshot service once to verify it. Each quarter hour the service emits one JSON record to the journal. It uses read-only SQLite access, recent bounded Docker logs and local file stats. It does not walk the merged mount. Full I/O pressure is the share of time all non-idle tasks were stalled on I/O over the last minute. Inspect sustained pressure alongside Plex latency.

Run python3 scripts/flix-sweeparr-review.py on the workstation. It reads two hours of samples through the current SSH multiplex socket linked at ~/.local/state/sweeparr/flix-control or the local flix.jsonl cache in the same private directory. It exits unsuccessfully for missing, failed or stale samples. The initial local journal reader has a 24-hour limit. The FLIX timer runs independently. No persistent login credentials are installed. Compare deltas and timestamps before treating a historical failure as a new incident. Manual snapshots can overlap timer windows, so the review does not sum counters.

At the 0.9.5-flix.8 switch, 53 new uploads totaling 116.88 GiB had verified analysis and independent remote path and size checks. The queue was paused through the application while job 310 finished, then resumed after health verification. Job 514 started next. All 14 older failed records had a newer job for the same path. Eight replacements had uploaded and six were waiting on analysis at the check. The audit uses the higher of the Docker and persisted warning counts by category to preserve evidence across recreation without summing duplicate messages.

## December 17 evening verification

Build `0.9.5-flix.10` is a private FLIX test build from the 0.9.5 working tree. The prior Compose configuration and SQLite snapshot were saved before each switch. The release remains under evaluation.

### Inventory and blocked transfers

A direct Drive comparison before build 9 covered 147 local videos. Of those, 122 matched remote names and byte counts, 23 were waiting for markers and two upgrades had no registration. The two upgrades registered automatically as jobs 14635 and 14636 after separate stability observations. The multiple versions remain separate on disk. A matching size on one part does not identify which version generated an item-wide Plex marker.

The 14 missing credits results all had nonzero Plex credit detection error counts (6–10 per part). Eleven intro fields were empty. Two items belonged to both groups. An empty field does not prove that the show lacks an intro. The host audit reads counts from Plex SQLite in read-only mode for at most 128 waiting keys. It neither writes Plex data nor grants upload permission. The aggregate query is specific to the installed Plex database format. The app itself uses the HTTP API. The audit also checks the configured playback pause, expected recheck time and length of catalog path components. The remaining catalog contained no components over 255 bytes.

Use the on-demand `scripts/flix-sweeparr-inventory.py` on FLIX with read access to the state and Docker. It groups local videos by folder and compares directly with the configured encrypted Drive remote. A failed listing is distinct from an absent path. This operation is intentionally separate from the quarter-hour audit.

### Controls and diagnostics

- Transfer settings expose a file stability window of 5–3600 seconds, default 30. The minimum age for copying is a separate control. The manual backlog action estimates new files and bytes, busy files and ambiguous items before queueing. It does not update the stability observations. A subsequent run repeats eligibility checks.
- The cleaner defaults to 20 removal attempts per instance per pass, configurable from 1–100. It saves the next download ID before removal, fetches a fresh queue for each pass and rotates the starting position. A timeout does not authorize removal. At the evening check 1,716 tracked downloads reported OK and downloading, with zero import strikes. A strike record alone is not a deletion candidate.
- Verification gets priority over discovery, then catalog hydration. Health and session requests bypass that queue. Generation requests are serialized per client. After a successful intro request, sibling requests in the same season wait three minutes while each episode still needs its own evidence. A failed scan inspection pauses new bulk pages for a minute.
- New analysis receipts appear under each transfer and describe the last inspection for that file version. Unknown means inspection could not be trusted. Failed can mean the retry budget ended with required evidence still missing. A request accepted by Plex is not verification. Older receipts cannot reconstruct missing historical steps.
- Repeated identical warnings and errors within a minute are counted by user, server and category. The log cap retains recent occurrences. The transfer tooltip distinguishes waiting for stability or Plex, minimum age, eligible queue times and unresolved failures. Overview also reports recent metadata latency, remote verification and cleanup.
- Concurrent Sweeparr workers using the same rclone endpoint share the most restrictive active upload limit. The final worker restores the baseline. Before changing builds, drain active copies and verify no previous bandwidth lease is outstanding.

### Acceptance scope

A local HTTP Plex fixture returned 503 before recovery. Automatic catalog reconciliation without a webhook, a worker restart, per-file verification and real rclone copies succeeded for three episodes and a movie. Separate tests exercised an upgrade with two editions, wrong-size and equal-size wrong-content destinations, checksum-protected cleanup, cancellation, stream holds and a shared bandwidth baseline. The live Plex server continued playing during the Sweeparr restart. A range request on the previously repaired remote-only episode returned HTTP 206 with a Matroska header and the expected 3,535,348,412-byte total. This checks access to the beginning of that file. No live Plex restart, synthetic media insertion, forced marker acceptance or deletion of local library data was performed.


## Verified local cleanup on FLIX, December 17

FLIX uses `scripts/flix-sweeparr-cleanup.py` as a host service. Install the script at `/usr/local/sbin/flix-sweeparr-cleanup` and the matching unit under `/etc/systemd/system`. Run `systemctl daemon-reload` and `systemctl enable --now flix-sweeparr-cleanup.service`. Keep the app's verified mount empty for automatic backfill. Never set it to the merged mount.

The worker checks for new completed uploads every three seconds when idle and rechecks the backlog every 15 minutes. It requires the latest exact local identity, a required-analysis upload to the matching movies or series destination, both verification flags, a Plex part key and a complete scan within the job lifetime with no missing capabilities. It compares a unique Drive object before and after an explicit encrypted checksum match through the upload container. It uses no Drive delete operation.

After an atomic no-replace rename into private staging, the worker forgets the individual union cache entry and checks the merged size and opening bytes before unlinking the staged inode. An error restores the original if the name is free. Interrupted claims are recovered on restart. A conflicting new file is never overwritten. Inspect `journalctl -u flix-sweeparr-cleanup.service` for job IDs and failure phases. The read-only audit flags overdue originals and stale claims. Stop the worker before running a manual check. Omitting `--apply` verifies only.

## Partial Arr imports on FLIX, December 18

Build `0.9.5-flix.11` processes stable files in a coalesced directory independently. A growing or locked file, a stale Plex size and a missing Plex entry stay pending. After the ready files are registered and queued, only the unresolved paths remain in the durable batch. A verified sibling can therefore leave local storage without preventing a later retry.

Stability retries back off to five minutes at most. When a file settles, Plex gets a fresh pickup window. The analysis and cleanup checks are unchanged. The regression test covers a four-file batch and reloads the pending paths from SQLite.

## Multiple versions and Arr ownership, December 18

Build `0.9.5-flix.12` uses each enabled Sonarr or Radarr instance's own file mapping. Configure distinct names under Arr settings. Where two instances use the same source path for different Plex roots, send the matching `instanceName` in the webhook. Ambiguous mappings require a named instance.

Sweeparr uses the synced catalog to find candidate instance IDs, then reads the live episode and episode file or movie record. A matching mapped path and byte count are required for an Arr-managed library. Transfer startup checks ownership again. A missing catalog record, an unavailable API or a file changed during an upgrade can delay verification.

For separate Plex Media entries, Sweeparr checks the local identity, Plex part key and capability evidence for each version. A verified sibling can proceed independently. A multi-part Media entry or an item-wide intro or credits marker cannot prove a particular file was analyzed. Required evidence that Plex only reports at title level can therefore keep a version waiting. Duplicate detection does not grant permission to delete other editions.

On FLIX, Sonarr still tracked the Drive copies of House of the Dragon S03E02 and S03E03. The two untracked local variants were removed after direct checks. Sweeparr rechecked Sonarr and closed jobs 14635 and 14636 as no transfer. The earlier build 9 inventory is historical.

### December 19 — import strikes on large queues

Sonarr returned 2,384 rows for 2,133 downloads. All 32 completed downloads with warnings were past the previous 2,000-row cutoff. Truncation also made the strike pruner discard live entries. Build 0.9.5-flix.13 reads the complete queue before grouping downloads. A missing page, changing total, repeated row or queue over 30,000 rows rejects that snapshot and preserves prior strikes. The next check reads a fresh queue.

Build 0.9.5-flix.14 recognizes explicit English quality and custom-format non-upgrade reasons for completed Sonarr and Radarr downloads. Every original row must identify content and contain only recognized rejection reasons. The cleaner respects enabled rules, patterns, dry runs, client removal settings and per-instance limits. It skips replacement searches for these rejections. Partial packs, mixed or unfamiliar warnings and temporarily missing files follow the normal import threshold. A healthy pending import receives no strike.

FLIX checks five minutes after the preceding pass finishes, with a 30-second scheduler tick. This deployment uses seven import strikes, three stall strikes and up to 20 removal attempts per instance per pass. After an individual removal timeout, the cleaner defers further removals for that instance and continues recording strikes while the pass is active. The next queue snapshot determines whether the timed-out download is still present. An accepted Arr deletion alone does not establish that the client removed all files.

### December 19 — follow-up verification

On 0.9.5-flix.16 all 32 original rejected downloads had left Sonarr and all 32 local download paths were absent. One separate encrypted remote folder remained visible through the union. RDTClient has only the local downloads mount. Do not treat successful client removal as proof that an independent remote object was removed.

The cleaner allows up to 40 seconds per removal within the existing two-minute pass. A read-only check avoids taking the SQLite writer lock on idle upload polls, and the actual claim still uses an atomic conditional update. A missing webhook batch can retire after eight retries if a single matching Arr instance confirms every old path was deleted for an upgrade, each current file has a verified upload receipt for its exact path and size, and the old files are absent. The two superseded Dexter paths retired automatically on FLIX. Missing files without that proof remain pending.
