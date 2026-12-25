// Public offline UI. Translations are generated from the same five app locales.
const translations = __TRANSLATIONS__;
const language =
  (navigator.languages || [navigator.language]).map((lang) => lang.split("-")[0]).find((lang) => translations[lang]) ||
  "en";
document.documentElement.lang = language;
for (const node of document.querySelectorAll("[data-text]"))
  node.textContent = translations[language][node.dataset.text];
document.title = translations[language].title + " · Sweeparr";
let timer,
  controller,
  attempts = 0,
  generation = 0;
function stop() {
  generation++;
  clearTimeout(timer);
  controller?.abort();
}
async function reconnect() {
  stop();
  if (document.visibilityState !== "visible" || !navigator.onLine || attempts >= 10) return;
  const current = generation;
  const pending = new AbortController();
  controller = pending;
  const timeout = setTimeout(() => pending.abort(), 5000);
  try {
    const response = await fetch("/manifest.webmanifest", {
      method: "HEAD",
      cache: "no-store",
      credentials: "omit",
      redirect: "error",
      signal: pending.signal,
    });
    if (response.ok && response.headers.get("content-type")?.includes("manifest+json")) {
      location.reload();
      return;
    }
  } catch {
    /* Server, VPN or network remains unavailable. */
  } finally {
    clearTimeout(timeout);
  }
  if (current !== generation) return;
  if (document.visibilityState === "visible" && navigator.onLine)
    timer = setTimeout(reconnect, Math.min(30000, 2000 * 2 ** attempts++));
}
for (const name of ["online", "pageshow"])
  window.addEventListener(name, () => {
    attempts = 0;
    void reconnect();
  });
window.addEventListener("offline", stop);
window.addEventListener("pagehide", stop);
document.addEventListener("visibilitychange", () => {
  attempts = 0;
  if (document.visibilityState === "visible") void reconnect();
  else stop();
});
void reconnect();
