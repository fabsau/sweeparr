import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { I18nextProvider } from "react-i18next";
import i18n from "../i18n";
import { ArrSettingsView } from "../views/ArrSettingsView";
import { serverApi } from "../api";
import type { User } from "../types";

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

const baseSettings = {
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
  hunter: {
    enabled: true,
    missing_enabled: true,
    missing_interval_minutes: 60,
    missing_burst_count: 5,
    cutoff_enabled: true,
    cutoff_interval_minutes: 120,
    cutoff_burst_count: 5,
    cooldown_hours: 72,
    recent_grab_window_hours: 24,
    post_release_grace_hours: 6,
    sonarr_search_mode: "smart",
    monitored_only: true,
    skip_unreleased: true,
    max_queue_items: 50,
    search_delay_seconds: 5,
    respect_quiet_hours: false,
  },
  cleaner: {
    enabled: true,
    interval_minutes: 5,
    stalled_enabled: true,
    stalled_max_strikes: 3,
    stalled_min_progress_delta_bytes: 0,
    slow_enabled: true,
    slow_max_strikes: 3,
    slow_min_speed_kibps: 100,
    slow_max_eta_minutes: 1440,
    import_failed_enabled: true,
    import_failed_max_strikes: 3,
    import_pattern_mode: "exclude",
    ignore_patterns: ["sample"],
    process_no_content_id: false,
    auto_force_import: false,
    reset_strikes_on_progress: true,
    remove_from_client: true,
    change_category: false,
    blocklist_release: true,
    trigger_redownload: true,
    dry_run: false,
  },
};

describe("ArrSettingsView", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(serverApi).mockImplementation(async (_sid, path, method, body) => {
      if (path === "/arr/settings" && (!method || method === "GET")) {
        return { settings: baseSettings };
      }
      if (path === "/arr/settings" && method === "PUT") {
        return { settings: body };
      }
      return {};
    });
  });

  it("loads automation policies, shows connected instance pill linking to Connections, and saves", async () => {
    const toast = vi.fn();
    const openConnections = vi.fn();
    render(
      <I18nextProvider i18n={i18n}>
        <ArrSettingsView
          serverId="s1"
          isAdmin={true}
          user={adminUser}
          onDirtyChange={vi.fn()}
          onOpenConnections={openConnections}
          toast={toast}
        />
      </I18nextProvider>,
    );

    await waitFor(() => expect(screen.getByText(/Radarr \(radarr\)/)).toBeInTheDocument());

    const saveBtn = screen.getByRole("button", { name: "Save Settings" });
    expect(saveBtn).toBeDisabled();

    fireEvent.click(screen.getByRole("button", { name: "Manage in Connections" }));
    expect(openConnections).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByLabelText("Pause bursts during scanner quiet hours"));
    expect(saveBtn).toBeEnabled();
    fireEvent.click(saveBtn);

    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith(
        "s1",
        "/arr/settings",
        "PUT",
        expect.objectContaining({
          instances: expect.arrayContaining([expect.objectContaining({ name: "Radarr" })]),
          hunter: expect.objectContaining({ respect_quiet_hours: true }),
        }),
      ),
    );
  });

  it("stays clean when server returns null arrays", async () => {
    vi.mocked(serverApi).mockResolvedValueOnce({
      settings: {
        ...baseSettings,
        instances: [{ ...baseSettings.instances[0], path_mappings: null as unknown as [] }],
        cleaner: {
          ...baseSettings.cleaner,
          ignore_patterns: null as unknown as string[],
        },
      },
    });
    const onDirtyChange = vi.fn();
    render(
      <I18nextProvider i18n={i18n}>
        <ArrSettingsView serverId="s1" isAdmin={true} user={adminUser} onDirtyChange={onDirtyChange} toast={vi.fn()} />
      </I18nextProvider>,
    );

    await waitFor(() => expect(screen.getByText(/Radarr \(radarr\)/)).toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Save Settings" })).toBeDisabled();
    expect(onDirtyChange).not.toHaveBeenCalledWith(true);
  });
});
