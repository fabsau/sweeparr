import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, it, expect, vi } from "vitest";
import { TransferAccounts } from "../components/TransferAccounts";
import { serverApi } from "../api";
vi.mock("../api", () => ({ serverApi: vi.fn() }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { resolvedLanguage: "en" } }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
const result = {
  pools: [
    {
      id: "pool",
      label: "/media",
      active: "b",
      blocked_until: 0,
      reason: "",
      accounts: [
        {
          remote: "a",
          blocked_until: Math.floor(Date.now() / 1000) + 3600,
          reason: "upload_quota",
          failures: 1,
          updated_at: 100,
        },
        { remote: "b", blocked_until: 0, reason: "", failures: 0, updated_at: 0 },
      ],
    },
  ],
};
describe("rclone account availability", () => {
  it("shows selected and blocked accounts and resets only the requested account", async () => {
    vi.mocked(serverApi).mockImplementation(async (_server, _path, method) =>
      method === "POST" ? { reset: true } : result,
    );
    render(<TransferAccounts serverId="server" revision={1} />);
    expect(await screen.findByText("transfers.account_blocked")).toBeInTheDocument();
    expect(screen.getByText("transfers.account_available")).toBeInTheDocument();
    expect(screen.getByText("transfers.account_reason.upload_quota")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "transfers.reset_cooldown · a" }));
    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith("server", "/uploads/accounts/reset", "POST", {
        pool: "pool",
        remote: "a",
      }),
    );
  });
  it("refreshes when the account revision changes", async () => {
    vi.mocked(serverApi).mockResolvedValue(result);
    const view = render(<TransferAccounts serverId="server" revision={1} />);
    await screen.findByText("transfers.account_blocked");
    vi.mocked(serverApi).mockResolvedValue({
      pools: [
        { ...result.pools[0], accounts: result.pools[0].accounts.map((account) => ({ ...account, blocked_until: 0 })) },
      ],
    });
    view.rerender(<TransferAccounts serverId="server" revision={2} />);
    await waitFor(() => expect(screen.queryByText("transfers.account_blocked")).not.toBeInTheDocument());
  });
});
