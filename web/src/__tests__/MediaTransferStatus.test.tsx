import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { MediaTransferStatus } from "../components/MediaTransferStatus";
import { serverApi } from "../api";
import type { MediaItem } from "../types";
vi.mock("../api", () => ({ serverApi: vi.fn() }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { resolvedLanguage: "en" } }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
const state: NonNullable<MediaItem["transfer"]> = {
  status: "retry",
  total: 3,
  completed: 1,
  queued: 1,
  waiting: 0,
  running: 0,
  retrying: 1,
  failed: 0,
  bytes: 600,
  completed_bytes: 100,
  retry_at: 2000000000,
};
describe("Overview media transfer details", () => {
  it("shows all file states and retries a verified job without leaving Overview", async () => {
    vi.mocked(serverApi).mockImplementation(async (_server, _path, method) =>
      method === "POST"
        ? {}
        : {
            items: [
              {
                id: 7,
                evidence: [
                  {
                    name: "credits",
                    state: "failed",
                    requested: 123,
                    next: 2000000000,
                    checked: 234,
                    attempts: 3,
                    error: "Detection failed",
                  },
                ],
                item_key: "movie",
                kind: "upload",
                title: "Movie",
                path: "/media/part-2.mkv",
                status: "retry",
                bytes: 300,
                attempts: 2,
                created_at: 100,
                next_at: 2000000000,
                error: "Remote unavailable",
                can_retry: true,
              },
            ],
            total: 1,
          },
    );
    const changed = vi.fn();
    render(<MediaTransferStatus state={state} serverId="server" itemKey="movie" canScan onChanged={changed} />);
    expect(screen.getByText("1/3")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /^transfers.media_files/ }));
    const popup = screen.getByRole("dialog", { name: "transfers.media_files" });
    expect(await within(popup).findByText("/media/part-2.mkv")).toBeInTheDocument();
    fireEvent.click(within(popup).getByText("evidence.title"));
    expect(within(popup).getByText("cap.credits")).toBeInTheDocument();
    expect(within(popup).getByText("Detection failed")).toBeInTheDocument();
    expect(within(popup).getByText("Remote unavailable")).toBeInTheDocument();
    fireEvent.click(within(popup).getByRole("button", { name: "explorer.retry" }));
    await waitFor(() => expect(serverApi).toHaveBeenCalledWith("server", "/uploads/7/retry", "POST"));
    await waitFor(() => expect(changed).toHaveBeenCalledOnce());
  });
  it("keeps retry controls unavailable to viewers", async () => {
    vi.mocked(serverApi).mockResolvedValue({
      items: [{ id: 1, path: "/media/file", status: "failed", bytes: 1, attempts: 1, can_retry: true }],
      total: 1,
    });
    render(<MediaTransferStatus state={state} serverId="server" itemKey="movie" canScan={false} onChanged={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: /^transfers.media_files/ }));
    await screen.findByText("/media/file");
    expect(screen.queryByRole("button", { name: "explorer.retry" })).not.toBeInTheDocument();
  });
  it("refreshes an open file detail when the catalog transfer completes", async () => {
    vi.mocked(serverApi).mockResolvedValue({
      items: [{ id: 1, path: "/media/live-file", status: "uploading", bytes: 1, attempts: 1, can_retry: false }],
      total: 1,
    });
    const changed = vi.fn();
    const view = render(
      <MediaTransferStatus
        state={{ ...state, status: "uploading", running: 1, retrying: 0 }}
        serverId="server"
        itemKey="movie"
        canScan
        onChanged={changed}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /^transfers.media_files/ }));
    await screen.findByText("/media/live-file");
    const popup = screen.getByRole("dialog", { name: "transfers.media_files" });
    expect(within(popup).getByText("operation.status.active")).toBeInTheDocument();
    vi.mocked(serverApi).mockResolvedValue({
      items: [{ id: 1, path: "/media/live-file", status: "uploaded", bytes: 1, attempts: 1, can_retry: false }],
      total: 1,
    });
    view.rerender(
      <MediaTransferStatus
        state={{ ...state, status: "uploaded", running: 0, retrying: 0, completed: 3 }}
        serverId="server"
        itemKey="movie"
        canScan
        onChanged={changed}
      />,
    );
    await waitFor(() => expect(within(popup).queryByText("operation.status.active")).not.toBeInTheDocument());
  });
});
