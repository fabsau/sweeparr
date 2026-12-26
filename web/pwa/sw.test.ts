// @vitest-environment node
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import { describe, expect, it, vi } from "vitest";

function worker() {
  const handlers: Record<string, (event: unknown) => void> = {};
  const storage = new Map<string, Response>();
  const cache = {
    put: vi.fn(async (key: string, value: Response) => {
      storage.set(key, value);
    }),
    match: vi.fn(async (key: string) => storage.get(key)?.clone()),
  };
  const caches = {
    open: vi.fn(async () => cache),
    keys: vi.fn(async () => ["unrelated-cache", "sweeparr-offline-old", "sweeparr-offline-test"]),
    delete: vi.fn(async () => true),
  };
  const fetch = vi.fn(async (request: string | { url: string }) => {
    const url = typeof request === "string" ? request : request.url;
    return new Response(url.endsWith("offline.html") ? "<html data-sweeparr-offline>" : "// offline reconnect", {
      headers: { "content-type": url.endsWith(".html") ? "text/html" : "text/javascript" },
    });
  });
  const self = {
    location: { origin: "https://scan.test" },
    addEventListener: (type: string, handler: (event: unknown) => void) => {
      handlers[type] = handler;
    },
    skipWaiting: vi.fn(),
    clients: { claim: vi.fn() },
  };
  runInNewContext(readFileSync(new URL("./sw.js", import.meta.url), "utf8").replace("__BUILD__", "test"), {
    self,
    caches,
    fetch,
    URL,
    Response,
  });
  const install = () => {
    let task: Promise<void> | undefined;
    handlers.install({
      waitUntil: (value: Promise<void>) => {
        task = value;
      },
    });
    if (!task) throw new Error("install did not register a waitUntil task");
    return task;
  };
  const request = (path: string, mode = "navigate", method = "GET") => {
    let result: Promise<Response> | undefined;
    handlers.fetch({
      request: { url: new URL(path, "https://scan.test").href, mode, method },
      respondWith: (response: Promise<Response>) => {
        result = response;
      },
    });
    return result;
  };
  return { handlers, storage, caches, fetch, self, install, request };
}

describe("service worker privacy and offline contract", () => {
  it("precaches only public offline assets without credentials or redirects", async () => {
    const w = worker();
    await w.install();
    expect([...w.storage.keys()]).toEqual(["/offline.html", "/offline.js"]);
    expect(w.fetch).toHaveBeenCalledWith("/offline.html", { cache: "reload", credentials: "omit", redirect: "error" });
    expect(w.self.skipWaiting).toHaveBeenCalledTimes(1);
  });
  it("rejects a login page masquerading as an offline resource", async () => {
    const w = worker();
    w.fetch.mockResolvedValue(new Response("<html>Sign in</html>", { headers: { "content-type": "text/html" } }));
    await expect(w.install()).rejects.toThrow();
    expect(w.storage.size).toBe(0);
    expect(w.self.skipWaiting).not.toHaveBeenCalled();
  });
  it("leaves APIs, external origins and mutations entirely outside the worker", () => {
    const w = worker();
    expect(w.request("/api/auth/me")).toBeUndefined();
    expect(w.request("/healthz")).toBeUndefined();
    expect(w.request("https://id.test/authorize")).toBeUndefined();
    expect(w.request("/account", "navigate", "POST")).toBeUndefined();
    expect(w.fetch).not.toHaveBeenCalled();
  });
  it("passes through login redirects and live pages without caching them", async () => {
    const w = worker();
    await w.install();
    const redirect = new Response(null, { status: 302, headers: { location: "https://id.test/authorize" } });
    w.fetch.mockResolvedValue(redirect);
    expect(await w.request("/account")).toBe(redirect);
    w.fetch.mockResolvedValue(new Response("private account data"));
    const accountRes = await w.request("/account");
    expect(accountRes).toBeDefined();
    expect(await accountRes?.text()).toBe("private account data");
    expect(w.storage.size).toBe(2);
  });
  it("shows the offline screen for unreachable servers and gateway errors", async () => {
    const w = worker();
    await w.install();
    w.fetch.mockRejectedValue(new Error("offline"));
    expect(await (await w.request("/settings"))?.text()).toContain("data-sweeparr-offline");
    expect(await (await w.request("/offline.js", "cors"))?.text()).toContain("offline reconnect");
    w.fetch.mockResolvedValue(new Response("bad gateway", { status: 502 }));
    expect(await (await w.request("/settings"))?.text()).toContain("data-sweeparr-offline");
  });
  it("cleans only this application's superseded offline caches", async () => {
    const w = worker();
    let task: Promise<void> | undefined;
    w.handlers.activate({
      waitUntil: (value: Promise<void>) => {
        task = value;
      },
    });
    await task;
    expect(w.caches.delete).toHaveBeenCalledExactlyOnceWith("sweeparr-offline-old");
    expect(w.self.clients.claim).toHaveBeenCalledTimes(1);
  });
});
