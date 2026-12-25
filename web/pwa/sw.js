// Only the public offline screen is cached. Never cache navigation responses,
// account data, API responses, credentials or identity-provider redirects.
const CACHE = "sweeparr-offline-__BUILD__";
const FILES = ["/offline.html", "/offline.js"];
self.addEventListener("install", (event) => {
  event.waitUntil(
    (async () => {
      const responses = await Promise.all(
        FILES.map(async (path) => {
          const response = await fetch(path, { cache: "reload", credentials: "omit", redirect: "error" });
          const type = response.headers.get("content-type") || "";
          if (
            !response.ok ||
            (response.url && new URL(response.url).origin !== self.location.origin) ||
            !(path.endsWith(".html") ? type.includes("text/html") : /javascript/.test(type))
          )
            throw new Error("Offline assets unavailable");
          if (path.endsWith(".html") && !(await response.clone().text()).includes("data-sweeparr-offline"))
            throw new Error("Unexpected offline document");
          return response;
        }),
      );
      const cache = await caches.open(CACHE);
      await Promise.all(FILES.map((path, i) => cache.put(path, responses[i])));
      await self.skipWaiting();
    })(),
  );
});
self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      await Promise.all(
        (await caches.keys())
          .filter((key) => key.startsWith("sweeparr-offline-") && key !== CACHE)
          .map((key) => caches.delete(key)),
      );
      await self.clients.claim();
    })(),
  );
});
self.addEventListener("fetch", (event) => {
  const url = new URL(event.request.url);
  if (url.origin !== self.location.origin || event.request.method !== "GET") return;
  if (FILES.includes(url.pathname) && !url.search) {
    event.respondWith(
      caches.open(CACHE).then(async (cache) => (await cache.match(url.pathname)) || fetch(event.request)),
    );
    return;
  }
  if (
    event.request.mode !== "navigate" ||
    url.pathname === "/api" ||
    url.pathname.startsWith("/api/") ||
    url.pathname === "/healthz"
  )
    return;
  event.respondWith(
    (async () => {
      try {
        const response = await fetch(event.request);
        if (response.status < 500) return response; // includes normal auth redirects
        const cache = await caches.open(CACHE);
        return (await cache.match("/offline.html")) || response;
      } catch {
        const cache = await caches.open(CACHE);
        return (await cache.match("/offline.html")) || Response.error();
      }
    })(),
  );
});
