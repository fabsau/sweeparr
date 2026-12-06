# Installing Sweeparr

Sweeparr uses a stable app identity and root scope with `display: standalone`.
Install it from the Sweeparr origin, then launch its installed icon. A browser tab
or bookmark shortcut continues to show browser controls. System status/navigation
bars and desktop window controls can remain; installation does not invoke or
require the Fullscreen API.

The sidebar's **Install app** action offers the browser's native installation
prompt when available and platform instructions otherwise. It never prompts
without a user action, infers installation from accepting a prompt, or requires
installation to use the service. In an installed standalone window it is hidden.

| Platform | Installation | Expected experience / limitation |
| --- | --- | --- |
| Android: Chrome / Edge | Install app in Sweeparr or the browser menu | Launch the installed app icon for a standalone window. A bookmark shortcut is different. |
| Android: other browsers | Use the browser's supported install/home-screen menu | Packaging, standalone behavior and menu wording depend on the browser; an in-app browser may require opening the site in the full browser first. |
| iPhone / iPad | Safari → Share → Add to Home Screen; leave Open as Web App enabled when shown | Launch from Home Screen. Browsers do not provide the Chromium install event. |
| Windows: Chrome / Edge | Address-bar install icon or app-install menu | Separate app window, with normal operating-system window controls. |
| Windows: Firefox | Address-bar web-app button, when available | Firefox's web-app window retains its read-only address bar; browser behavior cannot be removed by the manifest. |
| macOS: Safari | File → Add to Dock on supported macOS | Safari web app with its own storage/session; signing in again may be necessary. |
| macOS / Linux: Chrome or Edge; ChromeOS: Chrome | Address-bar install icon or app-install menu | Separate app window. Other browsers may only offer bookmarks. |

If an old Android icon still opens an ordinary tab, remove that shortcut and
install again from the updated site. Keep the existing app ID `/`: changing it
would create duplicate installations. Devices control when manifest/icon updates
are applied; Sweeparr cannot silently convert a shortcut into an installed app.

## Authentication and deployment

Serve HTTPS with a trusted certificate. Supported localhost connections are for
development; remote plain HTTP does not support service workers/normal PWA install.
The manifest is linked directly in the initial HTML, including the sign-in page,
with `crossorigin="use-credentials"`. Service worker registration starts before
application sign-in and does not depend on API or media-server availability.

Forward-auth proxies must allow GET/HEAD requests for these public static files
without redirecting to a login page:

- `/manifest.webmanifest`, `/sw.js`, `/offline.html`, `/offline.js`
- `/assets/*`, `/favicon.svg`, `/favicon-16.png`, `/favicon-32.png`
- `/apple-touch-icon.png`, `/pwa-192.png`, `/pwa-512.png`, `/pwa-maskable-512.png`

Keep app/API authentication and deployment IP restrictions. These exceptions
contain only application code, branding and a generic offline screen. Do not
allowlist identity providers broadly in CSP to work around an intercepted manifest.

External OIDC/forward-auth sign-in can temporarily display the browser's secure
out-of-scope UI. A return to Sweeparr's origin is in scope. Sweeparr does not put
identity providers inside its scope or remove their browser security controls.

## Updates and offline behavior

Manifest, worker and offline resources revalidate; fingerprinted build assets
remain immutable. Every build changes the worker revision. An installed window
checks for worker updates on a visible resume/online event, at most hourly. Worker
activation never reloads an active page or discards unsaved forms. Reloading or
reopening gets the current app code; personalized navigation is always network-only.

Only `/offline.html` and `/offline.js` are precached. Installation rejects redirects,
unexpected MIME types and login HTML. API responses, accounts, media data, tokens,
authentication pages and mutations never enter the service-worker cache. Activation
removes only Sweeparr's superseded offline caches, leaving other storage intact.

A failed navigation or server gateway error shows a responsive, translated offline
screen. Retry is explicit, and reconnection checks are bounded to ten attempts with
backoff, pause when hidden/offline and resume on visibility/network events. There
is no background sync, push permission, queued mutation or replay of an action.

## Verification

Automated checks cover early registration, one-use native prompts, standalone
recognition, cache boundaries, rejected login responses, auth redirect passthrough,
server errors, resource MIME/cache headers and missing build assets. Chromium's
manifest parsing, mobile layouts and a real offline/reconnect cycle
are checked with the isolated demo. A desktop browser audit does not replace
physical Android/iOS installation acceptance.

Platform references:
[MDN installability](https://developer.mozilla.org/en-US/docs/Web/Progressive_web_apps/Guides/Making_PWAs_installable),
[Google installation](https://web.dev/learn/pwa/installation),
[Google window and authorization behavior](https://web.dev/learn/pwa/windows),
[Apple iPhone guide](https://support.apple.com/en-my/guide/iphone/iphea86e5236/27/ios/27),
[Apple Mac web apps](https://support.apple.com/en-us/104996),
[Mozilla Windows web apps](https://support.mozilla.org/en-US/kb/web-apps-firefox-windows).
