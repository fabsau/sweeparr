# Sweeparr

**Sweeparr** is a self-hosted, security-hardened media analysis orchestrator and webhook-driven library scanner for Plex Media Server.

It inspects your Plex libraries for missing media capabilities — **loudness, voice activity, intro & credits markers, chapter thumbnails, video preview thumbnails, ad markers, deep media analysis, and music sonic analysis** — and schedules them safely within a rolling disk transfer budget, playback pauses, and quiet hours. When Sonarr, Radarr, or Lidarr imports new media, Sweeparr coalesces full seasons or albums, triggers a targeted Plex directory refresh (replacing tools like Autoscan or Autopulse), waits for pickup, and automatically queues only the missing capability scans.

---

## Key Features

- **Native `Arr` Auto-Scan**: Built-in webhooks for **Sonarr, Radarr, Lidarr**, and custom scripts (so you don't need separate tools like Autoscan or Autopulse) with per-folder season/album coalescing, targeted Plex directory refresh (`GET /library/sections/{id}/refresh?path=...`), and automatic capability scanning once picked up.
- **Sonarr & Radarr Stack Orchestration**: Imports movies, episodes, quality profiles, Custom Format scores, and score cutoffs into Sweeparr; displays media availability and Custom Format score/cutoff status in the Overview table and a dedicated **Arr Stack** view; runs configurable round-robin missing and cutoff-unmet search bursts with per-item cooldowns; and monitors download queues with configurable stalled, slow, and failed/blocked import strikes to remove, blocklist, and trigger redownloads via Sonarr/Radarr.
- **Native Plex Webhook**: Instant `library.new` ingestion directly from Plex Webhooks.
- **Targeted Capability Control**: Only invokes the exact Plex analysis endpoints missing on each item (`triggersForItem`), respecting both per-library and server-wide Plex preferences.
- **Drive & Playback Protection**: Rolling GiB transfer budget, active stream & transcode pausing, quiet hours, currently-playing item holds, and recently-modified file holds with path mapping verification.
- **Multi-Server & RBAC**: Manage multiple Plex servers with role-based access (`admin`, `operator`, `viewer`), per-user server scoping, and server/library-scoped API keys with expiration.
- **Security Hardened**:
  - WebAuthn **Passkeys**, multi-authenticator **TOTP MFA**, and **OIDC / SSO** with group-to-role mapping and account linking. Configure global sign-in requirements and optional local verification after SSO in Access; see [Authentication](docs/authentication.md).
  - **AES-256-GCM** encryption at rest for tokens and secrets, `SameSite=Strict` + IP-bound sessions, progressive login rate limiting, non-root / read-only container support, and strict CSP (`default-src 'self'`).
  - **Zero external resources**: All UI code, icons, styles, and translations are bundled into the Go binary (no CDNs, fonts, or telemetry). Update checks are **disabled by default** — outbound traffic goes to configured media servers and any integrations you enable (OIDC, uploads, download clients, and GitHub update checks). Inbound traffic serves the Web UI and webhooks (`Arr`, Plex, scripts).
- **Modern UI & Exports**: Light and dark themes with selectable accent colors, responsive desktop/tablet/mobile layouts, drag-and-drop queue ordering, CSV/JSON exports, interactive OpenAPI docs, and 5 languages (`en`, `de`, `es`, `fr`, `it`).

---

## Quick Setup (Hardened Docker Compose)

1. **Create your persistent `/data` directory and master key secret**:

   ```bash
   mkdir -p sweeparr/data sweeparr/secrets
   chmod 700 sweeparr/secrets

   # 32-byte hex AES-256-GCM master key (or pass via SWEEPARR_MASTER_KEY)
   openssl rand -hex 32 > sweeparr/secrets/sweeparr_master_key.txt
   chmod 600 sweeparr/secrets/sweeparr_master_key.txt
   ```

2. **Configure minimal bootstrap environment variables** (Sweeparr has **no `config.yaml`** — all servers, Arr instances, download clients, transfers, OIDC, and scanner settings are managed securely through the Web UI and encrypted at rest in SQLite):
   - `SWEEPARR_DATA_DIR` (default `/data`) — persistent directory for `sweeparr.db`
   - `SWEEPARR_MASTER_KEY_FILE` (or `SWEEPARR_MASTER_KEY`) — 32-byte hex key used with HKDF-SHA256 domain separation & AES-256-GCM AAD to encrypt secrets at rest
   - `SWEEPARR_PORT` (default `8080`) — HTTP listen port
   - `SWEEPARR_PUBLIC_URL` — external `https://` (or `http://`) origin; automatically derives WebAuthn `rp_id`/`rp_origins`, `direct_http`, and OIDC callback URLs
   - `SWEEPARR_TRUSTED_PROXIES` — reverse-proxy IPs/CIDRs trusted for `X-Forwarded-*` headers
   - `PUID` / `PGID` (or `SWEEPARR_UID` / `SWEEPARR_GID`) — non-root user/group ID for privilege drop

3. **Start Sweeparr and complete setup in the Web UI**:

   ```bash
   cd sweeparr
   docker compose up -d
   ```

   Open the Web UI to create the initial administrator account, add your Plex servers, Sonarr/Radarr instances, and download clients under **Settings → Connections**, and configure automated workflows across the 6 Settings tabs (**General**, **Connections**, **Scanner**, **Arr Stack**, **Transfers**, **Access**).

4. **Master key rotation**: Stop the container and run `sweeparr -rotate-master-key` with `SWEEPARR_OLD_MASTER_KEY` (or `_FILE`) and the new `SWEEPARR_MASTER_KEY` (or `_FILE`) to re-encrypt all Plex, Arr, Transfer, OIDC, and TOTP secrets atomically across every HKDF domain.

### Direct HTTP on a trusted network

When `SWEEPARR_PUBLIC_URL` uses `http://` or is omitted for local development, Sweeparr automatically enables Direct HTTP mode (`direct_http`) so browser sessions do not require TLS. Password sign-in and TOTP work over HTTP; browsers still require HTTPS or `localhost` for WebAuthn passkeys. Always put Sweeparr behind an HTTPS reverse proxy matching `SWEEPARR_PUBLIC_URL` before exposing it beyond a trusted LAN.

---

## Release channels

Use `ghcr.io/fabsau/sweeparr:latest` for approved stable releases. Version branch builds publish to `dev` and merged dependency updates publish to `nightly`. Pin an exact prerelease from GitHub Releases, such as `0.9.4-dev.42` or `0.9.4-nightly.43`. Nightly images carry the `io.github.fabsau.sweeparr.nightly=true` label.

Images support **linux/amd64** and **linux/arm64**. Docker selects the correct platform automatically. Releases publish container images and notes; standalone binaries are not attached. The image links to this README through its OCI documentation annotation. [GHCR limits package descriptions to 512 characters of plain text](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry#labelling-container-images), so the package uses a short description and links here for the full documentation. Build provenance is published as a separate registry attestation so the runnable image index contains only the two supported platforms.

## Demo

Run `docker run --rm -p 127.0.0.1:8080:8080 -e SWEEPARR_DEMO_MODE=true ghcr.io/fabsau/sweeparr:latest` and open `http://localhost:8080`. The sign-in page lists separately generated Admin, Operator and Viewer credentials, with a fill button for each role. Passwords rotate at every reset. Local account, credential, policy and path settings are editable; role permissions still apply. Plex connections, OIDC discovery and rclone jobs are simulated without external requests or media filesystem access. State stays in memory and resets every 15 minutes, or immediately with Reset above Workspace in the sidebar (also available at sign-in). Entered replacement passwords are never published: the affected fill card becomes unavailable until reset. No volumes or real integration credentials are needed. Set `SWEEPARR_PUBLIC_URL` to the demo’s HTTPS origin when testing passkeys on a deployed hostname.

---

## Recommended Plex Server Settings

To let Sweeparr orchestrate analysis cleanly without Plex's background jobs hammering your drives at the same time:

### 1. Plex Library Settings (*Manage → Libraries → Edit Library → Advanced*)
Enable the capabilities you actually want Plex to generate, and set their triggers to **Scheduled Tasks** (or **Never** where Sweeparr triggers them on demand) rather than *"as a scheduled task and when media is added"* — Sweeparr handles the on-import trigger programmatically:
- **Movies / TV Shows**: Enable *Generate video preview thumbnails*, *Generate chapter thumbnails*, *Generate intro video markers* (TV), *Generate credits video markers*, *Generate ad video markers* (optional), *Analyze audio tracks for loudness*, and *Voice activity detection* as desired.
- **Music**: Enable *Loudness analysis* and *Sonic analysis* as desired.
- Keep **Respect Plex Library Settings** enabled in Sweeparr so disabled Plex capabilities are automatically skipped.

### 2. Plex Scheduled Tasks (*Settings → Scheduled Tasks*)
- Keep **Backup database**, **Optimize database**, and **Remove old bundles/cache** enabled.
- Disable or narrow heavy media analysis tasks (such as *Generate intro video markers*, *Generate credits markers*, *Perform extensive media analysis*, *Analyze audio tracks for loudness/sonic*) if you want **Sweeparr** to be the sole controller of disk I/O via its rolling transfer budget and playback pauses.

### 3. Plex Library Auto-Scan (*Settings → Library*)
- When using Sweeparr's `Arr` Auto-Scan webhooks (e.g. instead of Autoscan/Autopulse), you can disable *"Scan my library automatically"* and *"Run a partial scan when changes are detected"* in Plex to avoid redundant inotify/FUSE scans on network mounts (NFS/SMB/MergerFS).

---

## Scanner libraries and queue priority

Under **Settings → Scanner**, clear a library checkbox and save to remove its catalog, scan queue, blocklist entries and pending imports from Sweeparr. Select it again to rebuild from Plex. This leaves media files, Plex libraries, transfer receipts and history intact. Transfers already running can finish. Scheduled rclone maintenance tasks have separate settings.

A successful sync retires deleted Plex libraries and clears stale entries from empty sections. Disabled sections remain available in Scanner settings. Full sync and webhooks respect the selection. **Breaking change** for configuration clients — include `enabled_libraries` on every scanner settings update. An empty list disables all libraries. The existing database can be used.

Due imports awaiting scan verification take priority over the cloud catalog. Sweeparr checks ready files first, alternates preview publication checks with scans and favors imports with fewer remaining capabilities. A download listed in Arr is insufficient to identify a local Plex file. A transfer retry stays with the uploader.

### Scans that find no markers

A required intro, credit or DVR ad check can finish without a marker. Sweeparr must observe progress on a matching Plex detector, see it end, wait for metadata to settle and inspect the same file again. Plex does not report an explicit negative result. **Checked without a marker** describes the observed run, without claiming the file contains no intro, credits or ads. A request alone, elapsed time, ambiguous activity, errors and invalid marker offsets cannot satisfy the check, even under Best effort.

Sweeparr remembers checks for the same Plex part and local file identity. Intro checks also depend on unchanged season membership. Before upload it checks Plex and the local version again. Other required analysis still needs its own evidence. The external preview generator still requires positive marker evidence from Plex.

Existing exhausted local imports get a metadata recheck after 24 hours. An unchanged local file at the native retry limit can receive one additional request per missing capability after a day without a request. Intro recovery sends one forced request per season. Later checks only inspect metadata until the version changes or you explicitly retry.

## Webhook Configuration

1. In Sweeparr, go to **Access → API Keys** and create a key with the **`webhook`** scope (optionally restricted to a specific server and/or libraries).
2. Copy the ready-to-use URL from **API Docs** (automatically prefilled with your active server ID):

### Sonarr / Radarr / Lidarr (Native `Arr` Auto-Scan)
In **Settings → Connect → Add → Webhook**:
- **URL**: `https://sweeparr.example.com/api/v1/servers/<serverID>/webhooks/arr?api_key=swp_...`
- **Method**: `POST`
- **Notification Triggers**: Enable **On Import**, **On Upgrade**, and **On Rename**.
- Click **Test** — Sweeparr returns `200 OK` immediately.
- If your `Arr` container mount paths differ from Plex's library root paths (e.g. `/data/tv` vs `/media/tv`), configure per-instance path mappings under **Settings → Connections → Sonarr & Radarr Instances**.

### Native Plex Webhook (Optional)
In **Plex Settings → Webhooks → Add Webhook**:
- **URL**: `https://sweeparr.example.com/api/v1/servers/<serverID>/webhooks/plex?api_key=swp_...`
- Whenever Plex emits `library.new`, Sweeparr inspects that exact item and queues it for capability analysis immediately.

---

## Security & License

- **Reporting vulnerabilities**: Please report security issues privately via [GitHub Security Advisories](https://github.com/fabsau/sweeparr/security/advisories/new) instead of opening a public issue.
- **License**: MIT — see [`LICENSE`](LICENSE).

## Uploads after an import

Sweeparr can queue exact local files from Sonarr, Radarr, and other supported import webhooks after Plex verifies them. Uploads are opt-in per media server. Activity → Transfers shows the queue, progress, ETA, and finished transfers. It also lets operators pause the queue and retry eligible jobs.

Configure transfers per server under **Settings → Transfers**, and manage download clients under **Settings → Connections**. Both screens provide built-in **Test Connection** checks, and credentials are encrypted at rest with domain-separated HKDF-SHA256 keys (requiring re-entry if an integration URL's scheme, host, or port changes). Run an authenticated, dedicated rclone RC service on a private network. Give rclone and Sweeparr access to the same staging directory at the same path and with the same UID (`PUID`/`PGID`). Keep staging private and on the source filesystem. A staging directory inside a source mount is excluded from uploads. Sweeparr stages uploads with hard links, so the file is stored only once locally.

Set Arr → Plex path mappings per instance and Plex → local path mappings under **Settings → Connections**. A local file must match both a mapping and the imported Plex media part. Sweeparr holds an advisory lock during refresh and analysis. Software that writes to the same volume must respect that lock for it to coordinate writes.

Each source mapping has an `analysis_mode`: `required` (default) waits for all enabled media capabilities; `none` makes files eligible after Plex imports them, without waiting for capability analysis. Set **Upload readiness** in Settings → Transfers for each source. Both modes retain the exact imported file identity, exclusive locks, minimum age, retry limits and remote verification before optional local removal. A policy change to require analysis rechecks queued jobs before transfer. Changing to import-only releases waiting jobs for that source.

Accepted Arr batches are saved in SQLite before the webhook is acknowledged and are restored after a service restart. Arr imports trigger a targeted Plex directory refresh. Sweeparr retries transient refresh/catalog failures and delayed exact-file pickup with bounded backoff, then reports an actionable error if pickup fails. Webhooks queue analysis without clearing an explicit scanner pause. Failed, interrupted or incomplete analysis never releases a waiting upload. If a remote stop cannot be confirmed after a transfer error, its staged hard link is retained so a retry can reconnect safely.

Each `service_accounts` entry is a configured rclone remote alias for the **same destination root and encoding**, using independently authorized credentials. Aliases are initially tried in listed order, followed by the primary `remote`. The last healthy selection remains preferred until blocked. Cooldowns, reasons and selections are saved in SQLite and scoped to the configured rclone endpoint; a restart or another mapping using the same alias does not forget an account block. Actual credential files remain in rclone.

For Google Drive, enable `stop_on_upload_limit = true` on the underlying Drive remotes (including those wrapped by crypt/alias), or start the dedicated service with `--drive-stop-on-upload-limit`. Rclone then reports upload-limit errors promptly instead of repeatedly pacing them inside the backend. Rclone supports changing a Drive service-account file, but Sweeparr uses separate aliases so it never changes credentials used by other jobs or mounts. Shared project, storage, folder or download limits cannot reliably be resolved by switching identities.

Sweeparr distinguishes account upload quota, short per-account rate limits, authentication failures, shared request/project limits and destination/source limits. Account blocks select another eligible alias; shared limits hold the destination pool. Generic 403 errors are not automatically treated as quota errors. `quota_cooldown_minutes` defaults to 1440, `account_error_cooldown_minutes` to 60, and `request_cooldown_seconds` to 60. These retry times are estimates, not provider-reported reset guarantees: Google upload-limit detection itself relies on undocumented message wording. Configured error rules can recognize other provider failures without storing raw provider messages.

If every alias is blocked, the job waits for the earliest eligibility time without spending its ordinary failure retry budget. The selected alias and remote group/job/process IDs are saved before submission, so a resumed job is attributed to the account that actually ran it. Settings → Transfers → Account rotation shows pool availability, block reasons, estimated retry times and the last selected alias. Reset cooldown wakes account waits without clearing unrelated failure backoff. The current alias also appears with the active Overview transfer and file-job details. Administrator API clients can read `/api/servers/{serverID}/uploads/accounts` and reset a configured cooldown with `POST /api/servers/{serverID}/uploads/accounts/reset` using `{"pool":"<pool id>","remote":"<alias>"}`; an empty remote resets that pool's shared hold.

Replication and bounded move targets accept their own `service_accounts` lists, with the same logical-destination requirement. Safe copies/moves can rotate target credentials while preserving completed checkpoints. Source credentials remain fixed; ambiguous authentication errors hold the pool for inspection. Mirrors select an eligible account before starting, but an unsuccessful/uncertain mirror still requires intervention before another task so a switch cannot restart its deletion budget. Whiteout deletion targets do not rotate credentials.

Uploads retain the local file by default. To remove it after a verified copy, set `verified_remote_mount` on the mapping to the root of the corresponding cloud-only mount. Sweeparr verifies the full contents through that mount before removing the locked local file. Give this option a separate mount with a direct view of the destination. Mount verification reads the uploaded file and can consume download bandwidth.

Download clients are optional. qBittorrent, Transmission and Deluge support both download and upload limits. For qBittorrent, supply a Web API key or set a username and point the secret file to its Web UI password. Transmission uses RPC credentials and Deluge uses its Web UI password. SABnzbd uses its full API key and supports download limits. Configure RDTClient and Decypharr as `kind: qbittorrent`, using their qBittorrent-compatible endpoints. Bandwidth management requires support for the qBittorrent transfer-limit endpoints; unsupported endpoints are reported as integration failures. When streams fall below the configured tiers, Sweeparr restores its previous client limits. Use a single Sweeparr server configuration to control each download client and rclone instance.

Use **Queue local backlog** to check existing catalog items against the same source mappings. Only files present on the configured local mount are eligible. Incomplete items go through the scanner before upload. Set `active_hours` with `from_hour` and `until_hour` to limit when new transfers start, using the server's local time.

Optional `maintenance` jobs run on the configured rclone instance and appear in Activity → Queue and History. Each job has a unique `name`, a `kind`, and `targets` with an rclone `remote` and non-root `prefix`. Set `every_minutes` to schedule a task or queue it from Overview → Rclone Transfers → Actions.

- `replication` requires a `source` remote and prefix. It copies additions and changes. Set `mirror: true` and a bounded `max_deletes` to also remove extra destination files.
- `move` requires exactly one destination and a bounded `max_deletes`. It snapshots a validated file list before moving each file through rclone. New files cannot expand an in-progress move.
- `whiteout` requires a `marker_dir` and a bounded `max_deletes`. It processes empty UnionFS markers ending in `_HIDDEN~`. A marker is removed only after its target is absent from every configured remote. Directory markers require `allow_tree_deletes: true`, and their files count against the same deletion limit.
- Use `dry_run: true` on a maintenance job to review its behavior before enabling writes.

Reverse proxy client addresses are trusted only when the immediate proxy is listed in `server.trusted_proxies` or `SWEEPARR_TRUSTED_PROXIES` as IP addresses or CIDRs. Configure the exact proxy network. Direct HTTP uses connection peer addresses.

Transfer mappings, service account remotes, exclusions and replication or whiteout tasks can be reviewed and edited under Settings → Transfers. Credential files and shared mounts must exist in the deployment. Advanced task configuration uses validated JSON.

## Development publication

Development remains on `codex/<version>`. An explicitly authorized branch push builds `<version>-dev.<run number>` and the `dev` image channel. Checked Dependabot merges build `<version>-nightly.<run number>` and `nightly`. Stable publication requires Fabio’s approval and a verified signed SemVer tag on main; only approved stable releases move `latest`.

Prerelease tags are signed before any image is published. Configure a dedicated release signing identity in repository Actions settings: `RELEASE_SIGNING_KEY` (armored private signing key), optional `RELEASE_SIGNING_PASSPHRASE`, and the repository variable `RELEASE_SIGNING_EMAIL`. Register that public key and verify the matching email on the owning GitHub account. Publication stops if GitHub does not verify the signature. These are CI credentials, separate from a developer’s hardware signing key. Never export a hardware private key for CI.

## Transfers and deployment ownership

The **Settings → Transfers** forms edit source mappings, service-account rotation order, exclusions, verified removal mounts, age/retry policy, stream-count rate tiers, active hours, and scheduled replication/whiteout tasks. Transfers appear alongside media analysis in the Activity queue, history, and failure views, with file details in the Overview table. A task interval of `0` disables its schedule; it can still be queued manually. Mirroring and whiteout deletion require an explicit deletion limit; new tasks start in dry-run mode.

YAML owns rclone connection credentials, secret-file paths, download-client connections and container mounts. The UI shows those inputs read-only and stores transfer policy overrides locally. Mount the sources and private staging directory at the same paths in Sweeparr and rclone, on the same filesystem; use matching UID/GID. Use the existing path-access diagnostic to check translated media paths. Plex scanning and active-playback holds do not require media mounts.

Administrators can enable transfers in **Settings → Transfers** without an `uploads` YAML block. Set the authenticated rclone RC URL, username, password, staging directory and source mappings, then save. Passwords and saved policy are encrypted with the instance master key; an empty password retains the current credential or deployment secret file. GUI settings persist across restarts and override YAML defaults. Shared container mounts and rclone backend remotes still belong to the deployment. Changing a connection while a transfer is active is rejected; finish the active operation first. Existing plaintext development transfer-policy state requires a fresh development database.

The native transfer engine runs Cloudplow-style uploads, account rotation, remote copies/mirrors/moves and UnionFS whiteout cleanup on your configured rclone services. It does not provision cloud VMs or send external notifications.

Each source mapping can set `start_size_gib` (0 starts immediately), `check_interval_minutes` (0 uses one minute), `unthrottled`, `remove_empty_dir_depth` (0 disables cleanup), and an `after_upload_task`. Size thresholds count known pending local media in the upload queue, without walking entire filesystems. Once a size-triggered batch starts, it drains even as the remaining size falls. Source mappings must not overlap. Local empty-directory cleanup runs only after verified local file removal and always retains the source root.

`error_rules` match returned job errors using `pattern`, `count`, `window_seconds` and `cooldown_minutes`. A matching account cooldown persists across restarts, while other accounts can continue. `quota_cooldown_minutes` controls ordinary quota errors; `stall_timeout_seconds: 0` disables progress-stall detection. Paused streams are excluded from bandwidth tiers; `ignore_local_streams` optionally excludes local playback too.

Mappings and maintenance tasks accept `rclone_options` using global option names from `rclone rc options/get blocks=main` (for example `Transfers`, `Checkers`, `BufferSize`, `UseListR`). The forms provide key/value editing. Verification, immutable destinations, deletion limits and secret/log-dump settings cannot be overridden. Configure backend-specific flags, credentials and service-account remote aliases in the dedicated rclone deployment. Current transfers retain their starting policy; edits apply to later operations.

### Direct HTTP, proxies and installed apps

On a trusted network, set `server.public_url` to the HTTP address and `server.direct_http: true` (or `SWEEPARR_PUBLIC_URL` and `SWEEPARR_DIRECT_HTTP=true`). Password sign-in works without a proxy. Browsers require a secure context for passkeys, service workers and PWA installation, except for supported localhost development.

Set `server.trusted_proxies` / `SWEEPARR_TRUSTED_PROXIES` to only the immediate proxy addresses or CIDRs, including IPv6 where applicable. Other peers cannot supply forwarding headers. Client IPs in sessions follow the trusted chain from the connection peer to the first untrusted hop. Settings → System displays these deployment-owned inputs.

For forward-auth proxies, exempt public static resources (`/manifest.webmanifest`, `/sw.js`, `/offline.html`, `/offline.js`, `/assets/*`, and icons) from authentication redirects; API routes must retain authentication. If an external identity-provider redirect needs a CSP exception, configure **External Proxy Auth Origins (CSP)** under **Settings → Access** (`Content-Security-Policy` updates immediately without restarting; configured OIDC issuers are allowed automatically). Only manifest and connection destinations are extended; executable resources remain local. The installed app includes Android maskable and iOS touch icons, platform installation guidance, and a public offline/reconnect screen. Account and media data are never cached by the worker. See [PWA installation and platform behavior](docs/pwa.md).

**Breaking development configuration:** `hold_modified_files` and native `rdtclient`/`rdt_download_mibps` settings were removed. Keep `hold_playing_items` for playback protection and `webhook_hold_seconds` for import settling. Use `kind: qbittorrent` for compatible RDTClient/Decypharr APIs. Update YAML before restarting; no compatibility layer is provided.

### Analysis and transfer activity

The Overview engine has independent Media Analysis and Rclone Transfers controls. **Pause all** pauses both on the selected media server; running operations finish safely. Each section can also be paused or resumed independently. Status counters open the matching Queue or History filter.

Activity uses one Queue for pending and running operations and one History for results, including uploads, replication, moves and whiteout cleanup. The Operation column distinguishes their work; transfer retries retain their verification and administrator checks. Filtering and sorting happen before pagination, and CSV/JSON exports include every matching operation. Clearing History removes analysis history and hides finished transfers while preserving their durable receipts, pending jobs and media files.

Catalog status distinguishes analysis from upload results. A failed or pending file transfer remains visible alongside completed analysis. Date filters live in the table columns, including Added in the catalog; the shared toolbar stays on one row.

### Container package metadata

New release workflows require exactly `linux/amd64` and `linux/arm64` in the runnable index. Provenance is stored separately as a registry referrer. The release workflow checks architectures, branding, version, license and repository/documentation annotations before release promotion. GitHub Container Registry uses a short text description and the linked repository for the full README. Existing published image digests retain their original metadata; correcting one requires republishing its index and re-signing that new digest.

### Development transfer ledger change

This 0.9.4 development revision requires a fresh development SQLite database: transfer jobs now retain queued maintenance definitions, remote execution checkpoints, bounded move plans, account-wait associations and separate ledger records from visible history; dedicated tables store account cooldowns and pool selections. Stop the development instance and use a new state directory; do not remove a production database. No compatibility migration is included.

The Overview catalog shows current file versions and their upload counts in both Flat and Grouped views. Open the transfer tooltip on a media row for all file-job records, attempts, retry times, errors and eligible retry actions. Transfers notify the catalog when their state changes. Catalog JSON/CSV exports include transfer state without a preview limit. Activity retains all operation types, including jobs whose media has left the catalog. Clearing or aging out visible history preserves receipts, deduplication and pending jobs. Failed source-identity checks require a fresh import rather than repeatedly retrying stale files.

SQLite preserves queued jobs, retry deadlines, attempt counts, per-account cooldowns, imported-file identities and maintenance definitions. On restart, interrupted jobs return to retry and reconnect to stable rclone job groups. Transient remote failures use bounded backoff; stall detection remains active if progress requests fail; exhausted or changed-source failures remain visible for intervention. Configuring a task differently affects new jobs; already queued jobs keep their saved definition.

### Rclone execution and tuning

Use rclone **1.76 or newer** with a dedicated authenticated RC instance for each Sweeparr media server. The integration is tested against 1.76.0 with real local copy, conflicting destinations, replication, bounded moves, mirror deletion limits and directional bandwidth changes. Remote credentials and backend settings stay in rclone. Keep its RC endpoint private. Do not share the instance with unrelated transfers or another Sweeparr worker: bandwidth limits are process-wide. Set long-lived deployment/backend options in rclone, and choose a finished-job retention such as `--rc-job-expire-duration 1h` so restarts can reconcile recent work. Sweeparr retains its own durable ledger regardless of that retention.

Async operations use the process `executeId` and job ID together, stable groups scoped to the saved file/task identity, and persisted maintenance checkpoints. Discovery failures do not count as an empty queue. An unfinished older Sweeparr group blocks new submissions instead of allowing an unconfirmed cancellation to create overlapping transfers. Cancellation waits for the remote group to finish; unconfirmed file cancellation keeps the staged hard link. Uploads and ordinary copies can retry with backoff. Immutable destination conflicts stop for a manual retry after the remote conflict is resolved, rather than consuming automatic retries. Moves retain their original bounded file/metadata snapshot and completed-file checkpoint; new arrivals are left for a later job. Completed replication targets are not repeated. If the remote has forgotten a completed move, Sweeparr checks the saved source metadata before attempting it again and stops for intervention if the source is missing or changed. Keep existing source paths quiescent during remote moves: the RC move API has no atomic compare-and-move precondition for concurrent replacements.

Mirrors always delete after successful copying, preserve excluded destination files, enforce `MaxDelete`, and refuse automatic replay after an unsuccessful or ambiguous submission/result. Inspect the rclone log and queue a new task after resolving the cause. Whiteout failures likewise retain remaining markers and require a new task, so automatic retries cannot restart their deletion budget. A deletion limit is not a transaction or rollback: earlier allowed deletions may already have happened.

Stream tiers adjust upload bandwidth only, respect a stricter pre-existing cap, preserve the download direction, and restore the prior upload cap afterward. The lease is saved before changing rclone and reconciled after a crash. A detected manual limit change is respected. Rclone bandwidth timetables are process-wide: put dynamic stream policy in Sweeparr rather than combining it with a separate rclone timetable.

`rclone_options` accepts validated canonical performance keys: `Transfers`, `Checkers`, `LowLevelRetries`, `MultiThreadStreams`, `MaxBacklog`, `BufferSize`, `MultiThreadChunkSize`, `MultiThreadCutoff`, `MultiThreadWriteBufferSize`, `UseListR`, `CheckFirst`, `NoTraverse`, `ServerSideAcrossConfigs`, and `OrderBy`. Unknown names, CLI aliases such as `FastList`, process-wide options and safety overrides are rejected rather than silently ignored. Rclone performs low-level request/chunk retries; Sweeparr owns durable operation retries, so the CLI `Retries` option is not accepted here.

Start with rclone's concurrency defaults. `Transfers` controls parallel files in a directory copy/sync; a single media upload uses `MultiThreadStreams` and backend multipart settings instead. Higher concurrency may increase provider throttling, memory use and local disk pressure. Set `--tpslimit`/`--tpslimit-burst` in the rclone deployment for provider request limits and `--max-buffer-memory` to bound its process-wide buffer pool. `--use-mmap`, connection limits and network timeouts also belong in the deployment: cached backends/transports and process initialization prevent reliable per-call changes. If setting `--max-connections`, follow rclone's connection/checker/transfer relationship to avoid deadlocks. `UseListR` can reduce listing requests but may increase memory and can be slower; leave it off unless measurements on the configured backend justify it. Checksum comparison stays enabled; a backend without a common checksum can fall back to size comparison, so use the verified remote mount option when local removal requires a full-content check. No cloud throughput improvement is claimed from the local contract tests.

Reference: [Remote Control API](https://rclone.org/rc/), [rclone options and performance](https://rclone.org/docs/), [sync behavior](https://rclone.org/commands/rclone_sync/), [Drive upload-limit detection](https://rclone.org/drive/#drive-stop-on-upload-limit), [Google Drive error reasons](https://developers.google.com/workspace/drive/api/guides/handle-errors).

### Server names and API paths

Set `name: "Main Plex"` in a `servers` YAML entry, or enter **Main Plex** in the GUI. A new server uses `/api/servers/main-plex` (and `/api/v1/servers/main-plex`) instead of an opaque ID. Names normalize to lowercase ASCII slugs; controls, empty slugs, reserved names, overlong slugs and normalized duplicates are rejected. YAML can specify an explicit `id` to pin an API path independently of its display name; duplicate IDs are rejected without regard to case. GUI display-name changes preserve the existing API ID, which is shown in the connection editor. Existing server IDs are unchanged. Environment-based initial setup accepts `PLEX_NAME` (default: `Plex`).

New GUI servers discover their libraries and Plex capability settings before saving, selecting all libraries and all applicable capabilities that Plex has enabled. Failed discovery reports an actionable error without saving a partial server. YAML and environment servers discover selections on first catalog sync when no explicit library selection is supplied; an explicit empty YAML selection is preserved. Empty discovered libraries remain visible in settings.
