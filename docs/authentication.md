# Authentication

Account manages your identity and credentials. Settings → Access manages sign-in rules for the instance.

## Development breaking change

Sweeparr `0.9.5` drops `config.yaml` and environment-managed overrides (`env_managed` / `config_managed`) completely in favor of GUI-first encrypted configuration stored under `SWEEPARR_DATA_DIR` (default `/data`). A **fresh development database** is recommended for `0.9.5` development testing; no legacy YAML or pre-0.9.5 secret migration is provided.

Secrets across all 5 storage domains (Plex tokens, Sonarr/Radarr API keys, Transfer/Download Client passwords, OIDC client secrets, and TOTP seeds) use HKDF-SHA256 domain separation and AES-256-GCM AAD binding, and enforce a URL-change secret guard requiring re-entry whenever an integration URL's `scheme://host:port` changes. Use `sweeparr -rotate-master-key` to re-encrypt all stored secrets under a new master key.

## Account

The account page lets you edit your username, display name and email address. Username and email changes require recent verification. Once the five-minute verification window expires, the shared dialog verifies your enabled password and every enrolled factor type. Display-name-only edits do not require credential verification. Usernames remain unique without regard to case. Changing a username preserves the account ID, credentials, permissions and SSO link. Email is profile information, not a recovery mechanism; Sweeparr does not send password-reset emails.

Use **Change password** to open the password form. An SSO or passkey account can use **Set password** when the global policy allows password sign-in. Password changes require identity verification, confirm the new password twice in the UI, and end existing sessions.

The same Account card contains the password action. Contextual explanations use the shared information tooltips.

Passkeys and TOTP authenticators have separate enrollment and removal actions. They do not carry account-specific switches for disabling passwords or choosing direct passkey sign-in.

## Link an existing account to SSO

Configure the identity provider in Access, then open Account → SSO and choose **Link account**. Verify your existing account credentials before continuing to the provider. The callback attaches the provider’s issuer and subject to the same Sweeparr account; it does not create another account or replace your editable profile fields. A provider identity cannot belong to two accounts, and an existing link cannot be silently replaced.

Use the SSO button on the sign-in page afterward. The linked Sweeparr account keeps its username; its role follows the configured provider group mapping. The optional local TOTP and passkey requirements still apply.

**Unlink SSO** requires fresh verification and another allowed sign-in method. It ends the account’s sessions, while retaining the local account and its remaining credentials. If the provider is unavailable, the link action remains visible with an explanatory tooltip.

## Email matching

**Match Existing Accounts by Email** is configured in **Settings → Access** under OIDC / Single Sign-On (off by default). With matching enabled, a new SSO identity must supply a valid email address with the signed boolean claim `email_verified: true`. Matching is case-insensitive. If an account has that email, sign-in returns to Account with instructions to sign into the existing account and explicitly link SSO there. The match does not create a session, bind an identity or change a role. This also handles ambiguous duplicate emails without selecting a target account.

Without a match, the automatic-user-creation setting decides whether a separate account may be created. With matching disabled, email is never used to find an existing account; automatic creation may create a separate account with the same profile email. A username collision always fails rather than attaching the provider identity to that user. Once linked, all later SSO sign-ins use the provider issuer and subject, regardless of changes to username or email.

## Global policy

The Authentication Policy card sits below User Management. SSO-specific factor options are in the OIDC / Single Sign-On card under SSO Verification. Each form saves only its own fields using `PATCH /api/admin/authentication-policy`, so an older browser snapshot cannot reset the other section.

These settings apply to administrators and other accounts. Direct passkey sign-in and password sign-in are enabled by default; additional requirements are off by default.

| Setting | Behavior |
| --- | --- |
| Allow password sign-in | Enables passwords for accounts that have one. Turning it off retains password hashes; turning it on makes those passwords usable again. |
| Allow direct passkey sign-in | Allows a passkey to start a sign-in without a password. Passkeys can still verify password sign-in when this option is off. |
| Require MFA (TOTP) after passkey sign-in | Accounts with passkeys must enroll TOTP and provide a code. Password sign-in cannot bypass that requirement. |
| Require TOTP for every account | Requires a local TOTP code after password, passkey or SSO sign-in. |
| Require a passkey for every account | Requires a passkey after password or SSO sign-in, or allows direct passkey sign-in when enabled. |
| Require TOTP after SSO | Adds a local TOTP prompt specifically to SSO sign-in, independently of requirements for other methods. |
| Require a passkey after SSO | Adds a local passkey prompt specifically to SSO sign-in. Enable both SSO options to require a passkey followed by TOTP. |

Per-account **Enforce MFA** and **Enforce Passkey** add requirements to the instance-wide minimum. They cannot relax a global rule. SSO-specific options add requirements to SSO; requirements for every account still apply.

An administrator can set requirements before users enroll. After verifying their existing credentials, users who lack a required factor can only complete account setup. They cannot use scanner routes, administer users, or create API keys until enrollment is complete.

Turning off a primary sign-in route is rejected if any account would have no remaining route. A passkey registration that has only started does not count. An SSO link counts only when it matches the configured, available provider. Disabling or changing the provider is subject to the same check.

## Sign-in combinations

| Entry point | Default behavior | Additional requirements |
| --- | --- | --- |
| Password | Password alone when no second factor is enrolled. Otherwise, verify an enrolled TOTP authenticator or passkey. | A required passkey must be verified first. A required TOTP code must also be verified. |
| Direct passkey | Verify the passkey with a PIN or biometrics. | TOTP when required by the global or account policy. |
| SSO | The configured identity provider signs the user in. | Local passkey and/or TOTP prompts selected in Access, plus global and account requirements. |

The SSO options allow provider-only sign-in, SSO plus TOTP, SSO plus passkey, or SSO plus both. Enabling OIDC does not automatically disable local verification.

New passkeys require discoverable credentials and user verification. The optional username on a passkey-only sign-in screen also supports a named credential lookup. WebAuthn requires HTTPS, except for browser-supported localhost development.

## Security changes and recovery

Username and email edits, enrollment, password changes and administrator account changes share a five-minute, session-bound verification window. A completed password or passkey sign-in counts as recent verification, including any required second factors. Pending MFA never does. The UI checks the server before prompting, so testing and saving a Plex connection, or enrolling a required authenticator immediately after sign-in, do not ask for the same proof again. After expiry, confirm your enabled password and each enrolled factor type. An account whose only primary method is SSO must complete a fresh provider sign-in; enrolled TOTP is still verified. Calling the verification endpoint cannot extend that provider proof indefinitely.

TOTP codes are accepted once per time step, atomically in SQLite, including across concurrent sessions and restarts. When the verification window expires, use a fresh authenticator code. Incomplete MFA sessions expire within ten minutes; completed sessions use the configured session lifetime. Enrollment and passkey challenges expire and cannot be reused.

Saving the global authentication policy ends all browser sessions, including the administrator’s current session, so everyone signs in through the new policy. Changing account access or resetting credentials ends that account’s sessions. Removing a required final authenticator or the last allowed primary method is blocked. Administrative resets retain requirements, so the next sign-in must enroll replacements before application access resumes.

Enroll a spare passkey before relying on passkey-only access. Another administrator can assist with replacement credentials when a permitted recovery route remains. There is no email recovery or automatic bypass of the configured requirements.

API keys keep their explicit role, permission, server and library scopes for integrations. They cannot enroll browser credentials or change the global authentication policy. The public demo uses isolated sample data and simulated integrations; local credential changes never affect a real account.

### Forward-auth proxy and PWA resources

Only configured `SWEEPARR_TRUSTED_PROXIES` may provide forwarding headers (`DirectHTTP` mode and WebAuthn `rp_id` / `rp_origins` are derived automatically from `SWEEPARR_PUBLIC_URL` + `SWEEPARR_PORT`). Use exact proxy addresses or CIDRs; IPv4 and IPv6 are supported. Sessions record the first untrusted hop in the validated chain. Direct HTTP mode ignores proxy headers.

For an authentication outpost, keep public static assets outside forwarding login redirects: `/manifest.webmanifest`, `/sw.js`, `/offline.html`, `/offline.js`, `/assets/*`, and icons. This does not exempt API routes from authentication. If an external identity-provider origin must be allowed for manifest or connection redirects, configure **External Proxy Auth Origins (CSP)** under **Settings → Access** with exact HTTP(S) origins; `Content-Security-Policy` updates immediately without restarting, and configured OIDC issuers are allowed automatically. Wildcards, paths and arbitrary CSP directives are rejected; scripts remain local. **Settings → General** displays read-only deployment facts (`/data`, master key source, `Public URL`, `WebAuthn RP ID`, `Direct HTTP`, and `Trusted proxies`).

The manifest is linked before sign-in with credentials enabled. Only the generic offline screen is precached; account, media and authentication responses remain network-only. External sign-in may temporarily show the browser’s out-of-scope UI. See [PWA installation and platform behavior](pwa.md).

## Recovery codes and onboarding

Initial setup offers a passkey, TOTP, or both. After the first enrollment, save the ten recovery codes before continuing. Account offers the same recovery-code controls for existing accounts. Replacing the set immediately invalidates all older codes. Codes are displayed once, with a local text download and explicit acknowledgement; they are never returned by status endpoints or stored in browser storage.

Each code contains 128 random bits from Go's `crypto/rand`. SQLite stores only a user-bound SHA-256 digest. Generation requires a recently verified browser session and an enrolled TOTP authenticator or passkey. Recovery requests use the authentication rate limiter and generic invalid-credential errors. Code consumption, session/API-key revocation, and lost-factor reset are one SQLite transaction, so concurrent reuse cannot recover an account twice.

Choose **Use a recovery code** on either sign-in screen. Recovery revokes all browser sessions and API keys, resets TOTP and passkeys, retains account permissions and SSO links, and requires replacement enrollment. Existing factor requirements are retained; previously enrolled factor types become required for replacement. A recovery code replaces a lost second factor after password or fresh primary SSO/passkey authentication. A pending primary login is reused without asking for the same password again. The existing password is preserved. Keep an allowed password or configured SSO link for recovery; passkey-only accounts without either need a spare passkey or administrator assistance. Remaining unused recovery codes remain valid until replaced. Recovery is recorded in the local security event log; no email service or internet access is required.

This follows the single-use backup-code pattern in the [OWASP MFA Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Multifactor_Authentication_Cheat_Sheet.html) and high-entropy hashed look-up secrets in [NIST SP 800-63B-4](https://pages.nist.gov/800-63-4/sp800-63b.html). TOTP remains implemented with `pquerna/otp`; passkeys remain implemented with `go-webauthn`.
