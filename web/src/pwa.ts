let registration: Promise<void> | undefined;

export function enableInstalledApp() {
  if (!window.isSecureContext || !("serviceWorker" in navigator)) return;
  registration ??= (async () => {
    // Check the manifest before linking it. A forwarding login portal may
    // redirect unauthenticated static requests to a different origin.
    const response = await fetch("/manifest.webmanifest", { redirect: "error", cache: "no-cache" });
    if (!response.ok || !(response.headers.get("content-type") ?? "").includes("manifest+json")) return;
    if (!document.querySelector('link[rel="manifest"]')) {
      const manifest = document.createElement("link");
      manifest.rel = "manifest";
      manifest.href = "/manifest.webmanifest";
      document.head.append(manifest);
    }
    await navigator.serviceWorker.register("/sw.js", { scope: "/" });
  })().catch(() => { registration = undefined; });
}
