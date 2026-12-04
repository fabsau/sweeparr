# Changelog

All notable changes to **Sweeparr** are documented in this file.

This project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html) and uses [Conventional Commits](https://www.conventionalcommits.org/).

## 0.9.4 development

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
