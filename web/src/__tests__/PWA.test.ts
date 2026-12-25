// @vitest-environment node
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

let page: EventTarget & { isSecureContext: boolean; matchMedia: ReturnType<typeof vi.fn> };
let display: EventTarget & { matches: boolean };
let register: ReturnType<typeof vi.fn>;
let update: ReturnType<typeof vi.fn>;
beforeEach(() => {
  vi.resetModules();
  display = Object.assign(new EventTarget(), { matches: false });
  page = Object.assign(new EventTarget(), { isSecureContext: true, matchMedia: vi.fn(() => display) });
  update = vi.fn().mockResolvedValue(undefined);
  register = vi.fn().mockResolvedValue({ update });
  vi.stubGlobal("window", page);
  vi.stubGlobal("navigator", { onLine: true, serviceWorker: { register } });
  vi.stubGlobal("document", Object.assign(new EventTarget(), { readyState: "complete", visibilityState: "visible" }));
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("PWA lifecycle", () => {
  it("registers once before sign-in and only checks again on a throttled resume", async () => {
    vi.useFakeTimers();
    const pwa = await import("../pwa");
    pwa.initializePWA();
    pwa.initializePWA();
    await Promise.resolve();
    expect(register).toHaveBeenCalledExactlyOnceWith("/sw.js", { scope: "/", updateViaCache: "none" });
    document.dispatchEvent(new Event("visibilitychange"));
    expect(update).not.toHaveBeenCalled();
    vi.setSystemTime(Date.now() + 3600001);
    document.dispatchEvent(new Event("visibilitychange"));
    document.dispatchEvent(new Event("visibilitychange"));
    expect(update).toHaveBeenCalledTimes(1);
  });
  it("captures a browser offer but prompts only on request, and consumes it once", async () => {
    const pwa = await import("../pwa");
    pwa.initializePWA();
    const prompt = vi.fn().mockResolvedValue(undefined);
    const offer = Object.assign(new Event("beforeinstallprompt", { cancelable: true }), {
      prompt,
      userChoice: Promise.resolve({ outcome: "accepted" }),
    });
    page.dispatchEvent(offer);
    expect(offer.defaultPrevented).toBe(true);
    expect(pwa.getPWAState().canInstall).toBe(true);
    expect(prompt).not.toHaveBeenCalled();
    await pwa.promptInstallation();
    await pwa.promptInstallation();
    expect(prompt).toHaveBeenCalledTimes(1);
    expect(pwa.getPWAState()).toMatchObject({ canInstall: false, installed: false, busy: false });
    page.dispatchEvent(new Event("appinstalled"));
    expect(pwa.getPWAState().installed).toBe(true);
  });
  it("detects installed display mode changes and iOS standalone windows", async () => {
    Object.assign(navigator, { standalone: true });
    const pwa = await import("../pwa");
    pwa.initializePWA();
    expect(pwa.getPWAState().standalone).toBe(true);
    Object.assign(navigator, { standalone: false });
    display.matches = true;
    display.dispatchEvent(new Event("change"));
    expect(pwa.getPWAState().standalone).toBe(true);
    display.matches = false;
    display.dispatchEvent(new Event("change"));
    expect(pwa.getPWAState().standalone).toBe(false);
  });
  it("keeps basic access working when installation is unsupported or dismissed", async () => {
    page.isSecureContext = false;
    const pwa = await import("../pwa");
    pwa.initializePWA();
    expect(register).not.toHaveBeenCalled();
    await pwa.promptInstallation();
    expect(pwa.getPWAState().failed).toBe(false);
  });
});
