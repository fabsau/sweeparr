// Install prompts belong to the browser. Capture availability before React/auth
// loads, but only prompt in direct response to the user's install button.
interface InstallPromptEvent extends Event {
  prompt(): Promise<void>;
  userChoice: Promise<{ outcome: "accepted" | "dismissed" }>;
}
const displayQuery = "(display-mode: standalone), (display-mode: fullscreen), (display-mode: window-controls-overlay)";
let promptEvent: InstallPromptEvent | undefined;
let started = false;
let snapshot = { standalone: false, canInstall: false, installed: false, busy: false, failed: false };
const listeners = new Set<() => void>();
function publish(patch: Partial<typeof snapshot>) {
  snapshot = { ...snapshot, ...patch };
  for (const listener of listeners) {
    listener();
  }
}
export function subscribePWA(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
export function getPWAState() {
  return snapshot;
}

export function initializePWA() {
  if (started) return;
  started = true;
  const display = window.matchMedia?.(displayQuery);
  const updateDisplay = () =>
    publish({
      standalone: Boolean(display?.matches || (navigator as Navigator & { standalone?: boolean }).standalone),
    });
  updateDisplay();
  display?.addEventListener("change", updateDisplay);
  window.addEventListener("beforeinstallprompt", (event) => {
    event.preventDefault();
    promptEvent = event as InstallPromptEvent;
    publish({ canInstall: true, failed: false });
  });
  window.addEventListener("appinstalled", () => {
    promptEvent = undefined;
    publish({ installed: true, canInstall: false, busy: false });
  });
  if (!window.isSecureContext || !("serviceWorker" in navigator)) return;
  const register = async () => {
    try {
      const worker = await navigator.serviceWorker.register("/sw.js", { scope: "/", updateViaCache: "none" });
      // Resume checks are event-driven and throttled, including installed apps
      // left open for days. Never reload an active form to apply an update.
      let checkedAt = Date.now();
      const check = () => {
        if (document.visibilityState !== "visible" || !navigator.onLine || Date.now() - checkedAt < 60 * 60 * 1000)
          return;
        checkedAt = Date.now();
        void worker.update().catch(() => {
          /* Keep the working offline worker. */
        });
      };
      document.addEventListener("visibilitychange", check);
      window.addEventListener("online", check);
    } catch {
      /* Installation remains optional when workers are unsupported/blocked. */
    }
  };
  if (document.readyState === "complete") void register();
  else
    window.addEventListener(
      "load",
      () => {
        void register();
      },
      { once: true },
    );
}

export async function promptInstallation() {
  if (!promptEvent || snapshot.busy) return;
  const event = promptEvent;
  promptEvent = undefined;
  publish({ busy: true, canInstall: false, failed: false });
  try {
    await event.prompt();
    await event.userChoice;
    // Acceptance is not proof of installation; appinstalled confirms completion.
  } catch {
    publish({ failed: true });
  } finally {
    publish({ busy: false });
  }
}
