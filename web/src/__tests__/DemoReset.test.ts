import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "../api";
import { resetDemo } from "../components/DemoResetButton";

vi.mock("../api", () => ({ api: vi.fn() }));

afterEach(() => {
  vi.useRealTimers();
  vi.resetAllMocks();
});

describe("demo reset", () => {
  it("waits through the server restart and an old response before reloading", async () => {
    vi.useFakeTimers();
    const request = vi.mocked(api);
    request
      .mockResolvedValueOnce({ reset_at: 100 })
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce({ demo_credentials: { reset_at: 100, accounts: [{}] } })
      .mockResolvedValueOnce({ demo_credentials: { reset_at: 200, accounts: [{}, {}, {}] } });
    let ready = false;
    const reset = resetDemo().then(() => {
      ready = true;
    });
    await vi.advanceTimersByTimeAsync(1000);
    expect(ready).toBe(false);
    await vi.advanceTimersByTimeAsync(500);
    await reset;
    expect(ready).toBe(true);
    expect(request).toHaveBeenNthCalledWith(1, "/api/demo/reset", "POST", {});
    expect(request).toHaveBeenCalledTimes(4);
  });

  it("stops waiting if a fresh demo never becomes available", async () => {
    vi.useFakeTimers();
    vi.mocked(api).mockResolvedValueOnce({ reset_at: 100 }).mockResolvedValue({});
    const failure = expect(resetDemo()).rejects.toThrow("Demo reset timed out");
    await vi.advanceTimersByTimeAsync(10000);
    await failure;
  });
});
