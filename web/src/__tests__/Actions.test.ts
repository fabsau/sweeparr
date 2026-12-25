import { describe, it, expect, vi } from "vitest";
import { withFeedback } from "../utils/actions";
describe("action feedback", () => {
  it("reports rejected actions once and resolves the React event handler", async () => {
    const notify = vi.fn();
    await expect(
      withFeedback(async () => {
        throw new Error("Server unreachable");
      }, notify)(),
    ).resolves.toBeUndefined();
    expect(notify).toHaveBeenCalledExactlyOnceWith("Server unreachable", "error");
  });
  it("passes event arguments and leaves successful feedback to the action", async () => {
    const notify = vi.fn();
    const action = vi.fn(async (value: string) => value);
    await withFeedback(action, notify)("item");
    expect(action).toHaveBeenCalledWith("item");
    expect(notify).not.toHaveBeenCalled();
  });
});
