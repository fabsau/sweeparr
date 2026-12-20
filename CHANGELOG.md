# Changelog

All notable changes to **Sweeparr** are documented in this file.

This project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html) and uses [Conventional Commits](https://www.conventionalcommits.org/).

## 0.9.5 development
- Integrate Sonarr and Radarr v3+ orchestration: import movies, episodes, quality profiles, Custom Format scores (with batched `/api/v3/moviefile` enrichment), and score cutoffs; display media availability and CF score/cutoff status in the Overview table and a dedicated Arr Stack view (Missing, Cutoff Unmet, Queue Cleaner, History); run configurable round-robin missing and cutoff-unmet search bursts with per-item cooldowns, post-release grace periods, recent grab-history deduplication, live active-queue checks, and smart Sonarr `SeasonSearch` grouping; monitor download queues grouped by `downloadId` (season-pack safe) with configurable stalled, slow, and failed/blocked import strikes (`exclude`/`include` pattern modes), optional safe `ManualImport` for bookkeeping ID/sample blocks, recurring-download loop protection, and remove/change-category/blocklist/redownload via Sonarr/Radarr, with simulated demo coverage.
- **Breaking:** Eliminate configuration split-brain by removing `config.yaml`, secret file config references, and `env_managed`/`config_managed` read-only locks in favor of GUI-first management backed by SQLite under `SWEEPARR_DATA_DIR` (default `/data`). Reduced container configuration to 5 bootstrap env vars (`SWEEPARR_DATA_DIR`, `SWEEPARR_MASTER_KEY_FILE`/`SWEEPARR_MASTER_KEY`, `SWEEPARR_PORT`, `SWEEPARR_PUBLIC_URL`, `SWEEPARR_TRUSTED_PROXIES`) plus `PUID`/`PGID` and `SWEEPARR_DEMO_MODE`, with automatic derivation of `DirectHTTP`, WebAuthn `RPID`/`RPOrigins`, OIDC callback URL, and live CSP origins (OIDC issuer + GUI-editable `external_proxy_auth_origins`). Requires a fresh development database.
- Harden GUI secret storage with HKDF-SHA256 domain separation (`plex`, `arr`, `transfers`, `oidc`, `totp`), AES-256-GCM AAD binding, URL-change secret guards requiring secret re-entry when changing `scheme://host:port`, `MasterKeySource` visibility, and `sweeparr -rotate-master-key`.
- Redesign Settings into 6 logical tabs (**General**, **Connections**, **Scanner**, **Arr Stack**, **Transfers**, **Access**) with global `/api/preferences` display settings (available with zero configured servers), dedicated Download Clients CRUD/test endpoints (`GET/PUT /api/servers/{serverID}/download-clients`, `POST .../download-clients/test`), rclone connectivity testing (`POST .../uploads/test`), and full 5-language localization (`en`, `de`, `es`, `fr`, `it`).

## 0.9.4 development
- Persist rclone account blocks, reasons and pool selection; rotate eligible aliases on upload/account limits, distinguish shared limits, preserve resumed-account attribution and failure retry budgets, and expose live account availability/reset controls in Settings. Extend safe replication/move targets with account aliases.
- Review against rclone 1.76: validate canonical RC performance options, use backend-scoped source checks, confirm cancellation, persist move/replication execution checkpoints, avoid automatic destructive replay, preserve directional bandwidth baselines, and verify real RC contracts with local files.
- Integrate current-file transfer counts and details into flat/grouped Overview and full exports, refresh catalog state after transfers, and color queue icons purple.
- Preserve the durable transfer ledger independently of visible history, snapshot maintenance tasks, and expose typed/filterable file-job details and retry actions. This development ledger schema requires a fresh development database.
- Persist a labelled multi-select for release-note channels; default to Stable, add the GitHub mark and use the shared action style for update checks.
- Share library/queue row ordering, restore clean settings after order changes are reversed, align Activity headers and time labels, and add subtle loading feedback and reset confirmation.
- Persist accepted Arr batches across restarts, retry delayed Arr/Plex import pickup and registration failures, enforce current analysis readiness before transfer, and retain staging when remote cancellation cannot be confirmed. Add per-source upload readiness after analysis or Plex import.
- Verify exactly two runnable container architectures plus branded package/README annotations before release promotion; store provenance separately from the runnable image index.
- Expand the isolated demo with generated credentials for all three roles, editable local authentication/settings, simulated Plex/OIDC/transfers, masked revocable sessions and manual reset.
- Standardize primary action buttons, move engine actions and pause choices to headers, order counters Failed/Completed/Queued/Running, and restore Activity panel titles.

- Redesign the Overview engine with matching Media Analysis/Rclone panels, consistent linked counters and independent pause controls plus Pause all.
- Merge transfer operations into Activity Queue and History; remove the Transfers tab. Use server-side combined search/sort/pagination and full exports, preserving safe operation-specific actions.
- Show analysis/upload stages in catalog status; share column date filters including Added; keep table headers and toolbars on one row and shorten queue prioritization to Next.


- Unify settings categories, user roles/server grants, session details/revocation, API-key timestamps, table controls and responsive row actions. Use one searchable transfer activity table with complete filtered exports.
- Present Plex analysis and rclone transfers through shared operation panels; show offline streams explicitly and remove duplicate mobile stream and failure counters.
- Add safe Plex connection editing, TLS verification and draft connection probes; cancel and wait for replaced workers before reconnecting status streams.
- Expand structured transfer policy with size-triggered batches, per-operation rclone tuning, error cooldown rules, stall detection, source cleanup and bounded remote moves/follow-up tasks. Keep connections and credentials deployment-owned.
- Allow exact proxy-auth CSP origins, expose proxy ownership, add Android/iOS PWA assets, and keep installed-app data network-only.
- Run independent CI jobs in parallel, remove binary attachments, and prepare signed dev/nightly tags and a two-platform image index with separate provenance attestations. CI signing requires a configured registered signing identity.
- **Breaking:** remove `hold_modified_files` and native `rdtclient`/`rdt_download_mibps` configuration. Playback holds use Plex media IDs without local file access; configure compatible torrent clients as `qbittorrent`. Upload source mappings must not overlap.

- Account usernames are editable with fresh credential verification for username, email and password changes; OIDC email matching is opt-in and requires authenticated, explicit linking. Access groups global and SSO factor settings separately.
- Redesign Account around identity details, an explicit password-change action, and separate passkey and TOTP enrollment.
- Move sign-in choices to a global Access policy. Enable direct passkey sign-in by default and configure local TOTP and passkey verification after SSO independently.
- Enforce required enrollment before application access, verify security changes, prevent removal of required credentials, and reject sign-in policy changes that would lock out accounts.
- Require passkey user verification and add persistent TOTP replay protection, expiring challenges, and session revocation after security changes.
- **Breaking:** replace the development authentication schema and remove obsolete account-level policy and duplicate user-access endpoints. Use a fresh development database; no legacy migration is provided. See [Authentication](docs/authentication.md).

## [0.9.3](https://github.com/fabsau/sweeparr/compare/v0.9.2...v0.9.3) (2026-11-30)

- Customize history columns and their order. Smaller screens show fewer columns and provide touch controls for reordering. History errors appear alongside scan status.
- Set the session lifetime and choose whether to stay signed in on this device. Use direct HTTP for trusted networks without a proxy.
- Try the isolated demo with a sample catalog and credentials shown on the sign-in page.
- Set drive budgets in 5 GiB steps, choose server access during user creation, and see what each API key permission grants.
- Reduce SQLite's page cache and cap retained WAL space. Report whether the latest release check succeeded in the sidebar.

## [0.9.2](https://github.com/fabsau/sweeparr/compare/v0.9.1...v0.9.2) (2026-11-25)

### Bug Fixes

- Attach Linux binaries and checksums to a draft release before publishing it.

## [0.9.1](https://github.com/fabsau/sweeparr/compare/v0.9.0...v0.9.1) (2026-11-25)


### Dependencies

* update frontend dependencies and migrate build toolchain ([#8](https://github.com/fabsau/sweeparr/issues/8)) ([f5a877a](https://github.com/fabsau/sweeparr/commit/f5a877ae79335b55a460517bea0f666c2855cf28))

## [0.9.0](https://github.com/fabsau/sweeparr/releases/tag/v0.9.0) (2026-11-25)

### Features

- **Multi-Server & RBAC**: Full multi-server management with per-user server access, per-server and per-library scoped API keys with expiration, consolidated user editing, and session revocation.
- **Authentication & Security**: WebAuthn Passkeys, multi-authenticator TOTP MFA, OIDC/SSO with group-to-role mapping and account linking, IP-bound sessions, CSP hardening, and offline-by-default update checks.
- **Programmatic Scanning & Webhooks**: Native Plex `library.new` webhook ingestion, scheduled delta and full catalog sync, drive transfer budget windows, active playback and recently-modified file holds with path mapping verification, and drag-and-drop queue ordering.
- **Modern UI & Localization**: Light and dark themes with selectable accent colors, responsive desktop/tablet/mobile layouts, CSV/JSON exports across Explorer/History/Blocklist/Logs, and full 5-language support (`en`, `de`, `es`, `fr`, `it`).
