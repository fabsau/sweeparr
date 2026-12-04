# Sweeparr

**Sweeparr** is a self-hosted, security-hardened media analysis orchestrator and webhook-driven library scanner for Plex Media Server.

It inspects your Plex libraries for missing media capabilities — **loudness, voice activity, intro & credits markers, chapter thumbnails, video preview thumbnails, ad markers, deep media analysis, and music sonic analysis** — and schedules them safely within a rolling disk transfer budget, playback pauses, and quiet hours. When Sonarr, Radarr, or Lidarr imports new media, Sweeparr coalesces full seasons or albums, triggers a targeted Plex directory refresh (replacing tools like Autoscan or Autopulse), waits for pickup, and automatically queues only the missing capability scans.

---

## Key Features

- **Native `Arr` Auto-Scan**: Built-in webhooks for **Sonarr, Radarr, Lidarr**, and custom scripts (so you don't need separate tools like Autoscan or Autopulse) with per-folder season/album coalescing, targeted Plex directory refresh (`GET /library/sections/{id}/refresh?path=...`), and automatic capability scanning once picked up.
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

1. **Create directories and secrets** (never store secrets in plaintext YAML or env vars):

   ```bash
   mkdir -p sweeparr/state sweeparr/secrets
   chmod 700 sweeparr/secrets

   # 32-byte hex AES-256-GCM master key
   openssl rand -hex 32 > sweeparr/secrets/sweeparr_master_key.txt

   # Initial admin password (>= 10 characters)
   printf '%s' 'ChangeMeToAStrongPassword!' > sweeparr/secrets/sweeparr_admin_password.txt

   # Your Plex X-Plex-Token
   printf '%s' 'YOUR_PLEX_TOKEN' > sweeparr/secrets/plex_token.txt

   chmod 600 sweeparr/secrets/*.txt
   ```

2. **Copy and customize the sample files**:
   - [`docker-compose.example.yml`](docker-compose.example.yml) → `sweeparr/docker-compose.yml`
   - [`config.example.yaml`](config.example.yaml) → `sweeparr/config.yaml` (every field is documented inline)

3. **Validate configuration and start**:

   ```bash
   cd sweeparr
   docker compose run --rm sweeparr -validate-config
   docker compose up -d
   ```

4. **Put Sweeparr behind an HTTPS reverse proxy** (Traefik, Caddy, Nginx) matching `server.public_url` (or `SWEEPARR_PUBLIC_URL`) — Secure cookies and WebAuthn Passkeys (`rp_id` & `rp_origins`) are configured automatically from it.

### Direct HTTP on a trusted network

For an installation without a reverse proxy, publish port 8080 on your LAN, set `server.public_url` to your HTTP address (for example, `http://192.168.1.10:8080`), and set `server.direct_http: true`. The equivalent environment variables are `SWEEPARR_PUBLIC_URL` and `SWEEPARR_DIRECT_HTTP=true`. Password sign-in and TOTP work over HTTP. Browsers require HTTPS or localhost for passkeys. Direct HTTP exposes credentials and session cookies to anyone who can observe that connection.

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

## Webhook Configuration

1. In Sweeparr, go to **Access → API Keys** and create a key with the **`webhook`** scope (optionally restricted to a specific server and/or libraries).
2. Copy the ready-to-use URL from **API Docs** (automatically prefilled with your active server ID):

### Sonarr / Radarr / Lidarr (Native `Arr` Auto-Scan)
In **Settings → Connect → Add → Webhook**:
- **URL**: `https://sweeparr.example.com/api/v1/servers/<serverID>/webhooks/arr?api_key=swp_...`
- **Method**: `POST`
- **Notification Triggers**: Enable **On Import**, **On Upgrade**, and **On Rename**.
- Click **Test** — Sweeparr returns `200 OK` immediately.
- If your `Arr` container mount paths differ from Plex's library root paths (e.g. `/data/tv` vs `/media/tv`), add the mapping under **Settings → Webhooks & File Protection → `Arr` → Plex Path Mappings**.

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

Configure the upload worker under `servers[].scanner.uploads` in YAML. Run an authenticated, dedicated rclone RC service on a private network. Give rclone and Sweeparr access to the same staging directory at the same path and with the same UID. Keep staging private and on the source filesystem. A staging directory inside a source mount is excluded from uploads. Sweeparr stages uploads with hard links, so the file is stored only once locally.

```yaml
scanner:
  uploads:
    enabled: true
    rclone_url: http://rclone-uploads:5572
    rclone_user: sweeparr
    rclone_password_file: /run/secrets/rclone-uploads-password
    staging_dir: /media/upload-staging
    minimum_age_seconds: 900
    mappings:
      - source: /media/local/movies
        remote: media
        destination: Movies
        service_accounts: [media-account-1, media-account-2]
        exclude: ["*.tmp", "*.partial"]
    stream_limits:
      - streams: 0
        upload_kibps: 12288
      - streams: 1
        upload_kibps: 1024
        download_kibps: 4096
        torrent_upload_kibps: 512
    download_clients:
      - name: usenet
        kind: sabnzbd
        url: http://sabnzbd:8080
        secret_file: /run/secrets/sabnzbd-api-key
```

Set `arr_path_mappings` for webhook-to-Plex paths and `path_mappings` for Plex-to-local paths. A local file must match both a mapping and the imported Plex media part. Sweeparr holds an advisory lock during refresh and analysis. Software that writes to the same volume must respect that lock for it to coordinate writes.

Each service-account entry names a remote in the rclone configuration that points to the same destination using another credential. The worker rotates to the next remote on quota errors and retries after the cooldown. Account credentials stay in rclone.

Uploads retain the local file by default. To remove it after a verified copy, set `verified_remote_mount` on the mapping to the root of the corresponding cloud-only mount. Sweeparr verifies the full contents through that mount before removing the locked local file. Give this option a separate mount with a direct view of the destination. Mount verification reads the uploaded file and can consume download bandwidth.

Download clients are optional. qBittorrent, Transmission and Deluge support both download and upload limits. For qBittorrent, supply a Web API key or set a username and point the secret file to its Web UI password. Transmission uses RPC credentials and Deluge uses its Web UI password. SABnzbd uses its full API key and supports download limits. Configure RDTClient and Decypharr as `kind: qbittorrent`, using their qBittorrent-compatible endpoints. Bandwidth management requires support for the qBittorrent transfer-limit endpoints; unsupported endpoints are reported as integration failures. When streams fall below the configured tiers, Sweeparr restores its previous client limits. Use a single Sweeparr server configuration to control each download client and rclone instance.

Use **Queue local backlog** to check existing catalog items against the same source mappings. Only files present on the configured local mount are eligible. Incomplete items go through the scanner before upload. Set `active_hours` with `from_hour` and `until_hour` to limit when new transfers start, using the server's local time.

Optional `maintenance` jobs run on the configured rclone instance and appear in Activity → Transfers and transfer history. Each job has a unique `name`, a `kind`, and `targets` with an rclone `remote` and non-root `prefix`. Set `every_minutes` to schedule a task or queue it from Activity → Transfers.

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

The **Settings → Transfers** forms edit source mappings, service-account rotation order, exclusions, verified removal mounts, age/retry policy, stream-count rate tiers, active hours, and scheduled replication/whiteout tasks. Activity → Transfers uses a single searchable, sortable table for all operations. A task interval of `0` disables its schedule; it can still be queued manually. Mirroring and whiteout deletion require an explicit deletion limit; new tasks start in dry-run mode.

YAML owns rclone connection credentials, secret-file paths, download-client connections and container mounts. The UI shows those inputs read-only and stores transfer policy overrides locally. Mount the sources and private staging directory at the same paths in Sweeparr and rclone, on the same filesystem; use matching UID/GID. Use the existing path-access diagnostic to check translated media paths. Plex scanning and active-playback holds do not require media mounts.

The native transfer engine runs Cloudplow-style uploads, account rotation, remote copies/mirrors/moves and UnionFS whiteout cleanup on your configured rclone services. It does not provision cloud VMs or send external notifications.

Each source mapping can set `start_size_gib` (0 starts immediately), `check_interval_minutes` (0 uses one minute), `unthrottled`, `remove_empty_dir_depth` (0 disables cleanup), and an `after_upload_task`. Size thresholds count known pending local media in the upload queue, without walking entire filesystems. Once a size-triggered batch starts, it drains even as the remaining size falls. Source mappings must not overlap. Local empty-directory cleanup runs only after verified local file removal and always retains the source root.

`error_rules` match returned job errors using `pattern`, `count`, `window_seconds` and `cooldown_minutes`. A matching account cooldown persists across restarts, while other accounts can continue. `quota_cooldown_minutes` controls ordinary quota errors; `stall_timeout_seconds: 0` disables progress-stall detection. Paused streams are excluded from bandwidth tiers; `ignore_local_streams` optionally excludes local playback too.

Mappings and maintenance tasks accept `rclone_options` using global option names from `rclone rc options/get blocks=main` (for example `Transfers`, `Checkers`, `BufferSize`, `TPSLimit`). The forms provide key/value editing. Verification, immutable destinations, deletion limits and secret/log-dump settings cannot be overridden. Configure backend-specific flags, credentials and service-account remote aliases in the dedicated rclone deployment. Current transfers retain their starting policy; edits apply to later operations.

### Direct HTTP, proxies and installed apps

On a trusted network, set `server.public_url` to the HTTP address and `server.direct_http: true` (or `SWEEPARR_PUBLIC_URL` and `SWEEPARR_DIRECT_HTTP=true`). Password sign-in works without a proxy. Browsers require a secure context for passkeys, service workers and PWA installation, except for supported localhost development.

Set `server.trusted_proxies` / `SWEEPARR_TRUSTED_PROXIES` to only the immediate proxy addresses or CIDRs, including IPv6 where applicable. Other peers cannot supply forwarding headers. Client IPs in sessions follow the trusted chain from the connection peer to the first untrusted hop. Settings → System displays these deployment-owned inputs.

For forward-auth proxies, exempt public static resources (`/manifest.webmanifest`, `/sw.js`, `/assets/*`, and icons) from authentication redirects; API routes must retain authentication. If an identity-provider redirect needs a CSP exception, list exact origins in `server.proxy_auth_origins` / `SWEEPARR_PROXY_AUTH_ORIGINS`. Only manifest and connection destinations are extended; executable resources remain local. The installed app includes Android maskable and iOS touch icons and a network-only service worker with an offline message; authenticated data is not cached.

**Breaking development configuration:** `hold_modified_files` and native `rdtclient`/`rdt_download_mibps` settings were removed. Keep `hold_playing_items` for playback protection and `webhook_hold_seconds` for import settling. Use `kind: qbittorrent` for compatible RDTClient/Decypharr APIs. Update YAML before restarting; no compatibility layer is provided.

### Analysis and transfer activity

The Overview engine has independent Media Analysis and Rclone Transfers controls. **Pause all** pauses both on the selected media server; running operations finish safely. Each section can also be paused or resumed independently. Status counters open the matching Queue or History filter.

Activity uses one Queue for pending and running operations and one History for results, including uploads, replication, moves and whiteout cleanup. The Operation column distinguishes their work; transfer retries retain their verification and administrator checks. Filtering and sorting happen before pagination, and CSV/JSON exports include every matching operation. Clearing History removes analysis and finished transfer records without stopping pending jobs or deleting media files.

Catalog status distinguishes analysis from upload results. A failed or pending file transfer remains visible alongside completed analysis. Date filters live in the table columns, including Added in the catalog; the shared toolbar stays on one row.
