import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { I18nextProvider } from "react-i18next";
import i18n from "../i18n";
import { ConnectionsSettingsView } from "../views/ConnectionsSettingsView";
import { serverApi } from "../api";
import type { ServerStatus, ServerSummary, User } from "../types";

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return {
    ...actual,
    serverApi: vi.fn(),
  };
});

vi.mock("../components/SecurityVerification", () => ({
  useSecurityVerification: () => ({ verify: vi.fn().mockResolvedValue(true), dialog: null }),
}));

const adminUser = {
  id: "1",
  username: "admin",
  display_name: "Admin",
  email: "",
  role: "admin",
  totp_enabled: false,
  created_at: 0,
} as User;

const baseArrSettings = {
  enabled: true,
  sync_interval_minutes: 15,
  instances: [
    {
      name: "Radarr",
      kind: "radarr",
      url: "http://radarr:7878",
      has_api_key: true,
      ssl_verify: true,
      enabled: true,
      library: "Movies",
      path_mappings: [],
    },
  ],
  hunter: { enabled: true },
  cleaner: { enabled: true },
};

describe("ConnectionsSettingsView", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(serverApi).mockImplementation(async (_sid, path, method, body) => {
      if (path === "/arr/settings" && (!method || method === "GET")) return { settings: baseArrSettings };
      if (path === "/download-clients" && (!method || method === "GET")) return { clients: [] };
      if (path === "/arr/test") return { ok: true, app_name: "Radarr", version: "5.14.0" };
      if (path === "/download-clients/test") return { ok: true, download_limit_bps: 10240 * 1024 };
      if (path === "/arr/settings" && method === "PUT") return { settings: body };
      if (path === "/download-clients" && method === "PUT") return body;
      return {};
    });
  });

  it("manages Arr instances and Download clients including Test Connection and Save", async () => {
    const server = {
      id: "s1",
      name: "Main Plex",
      kind: "plex",
      url: "https://plex.local:32400",
      ssl_verify: true,
      enabled: true,
      connected: true,
      server_name: "Main Plex",
      version: "1.43",
    } as ServerSummary;
    const status = {
      libraries: [{ title: "Movies", kind: "movie" }],
      config: { path_mappings: [] },
    } as unknown as ServerStatus;

    render(
      <I18nextProvider i18n={i18n}>
        <ConnectionsSettingsView
          serverId="s1"
          servers={[server]}
          status={status}
          isAdmin={true}
          canScan={true}
          user={adminUser}
          onSelectServer={vi.fn()}
          onServersChanged={vi.fn().mockResolvedValue(undefined)}
          onDirtyChange={vi.fn()}
          toast={vi.fn()}
        />
      </I18nextProvider>,
    );

    await waitFor(() => expect(screen.getByDisplayValue("http://radarr:7878")).toBeInTheDocument());

    const testButtons = screen.getAllByRole("button", { name: "Test Connection" });
    fireEvent.click(testButtons[testButtons.length - 1]);
    await waitFor(() => expect(screen.getByText("Radarr 5.14.0")).toBeInTheDocument());

    fireEvent.click(screen.getByRole("button", { name: "Add Sonarr" }));
    fireEvent.click(screen.getByRole("button", { name: "Save Arr Instances" }));

    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith(
        "s1",
        "/arr/settings",
        "PUT",
        expect.objectContaining({
          instances: expect.arrayContaining([
            expect.objectContaining({ name: "Radarr" }),
            expect.objectContaining({ kind: "sonarr" }),
          ]),
        }),
      ),
    );

    fireEvent.click(screen.getByRole("button", { name: "Add Download Client" }));
    fireEvent.click(screen.getByRole("button", { name: "Save Download Clients" }));
    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith(
        "s1",
        "/download-clients",
        "PUT",
        expect.objectContaining({
          clients: expect.arrayContaining([expect.objectContaining({ kind: "qbittorrent" })]),
        }),
      ),
    );
  });
});
