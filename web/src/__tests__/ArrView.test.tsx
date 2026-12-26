import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi, beforeEach } from "vitest";
import { I18nextProvider } from "react-i18next";
import i18n from "../i18n";
import { LocaleFormatProvider } from "../utils/format";
import { ArrView } from "../views/ArrView";
import { serverApi } from "../api";
import type { ArrStateSummary } from "../types";

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return {
    ...actual,
    serverApi: vi.fn(),
    serverPath: (sid: string, p: string) => `/api/servers/${sid}${p}`,
    useDebouncedValue: <T,>(v: T) => v,
  };
});

function wrap(ui: React.ReactNode) {
  return (
    <I18nextProvider i18n={i18n}>
      <LocaleFormatProvider numberLocale="en-US" dateLocale="en-US" timeFormat="24h">
        {ui}
      </LocaleFormatProvider>
    </I18nextProvider>
  );
}

const arrState: ArrStateSummary = {
  enabled: true,
  paused: false,
  syncing: false,
  hunting: false,
  cleaning: false,
  hunter_enabled: true,
  cleaner_enabled: true,
  last_sync_at: 1700000000,
  last_hunt_missing_at: 0,
  last_hunt_cutoff_at: 0,
  last_cleaner_at: 0,
  counts: {
    total: 10,
    present: 7,
    missing: 3,
    cutoff_met: 5,
    cutoff_unmet: 2,
    in_queue: 1,
    strikes: 1,
    queue_total: 1,
    actions: 2,
  },
  instances: [{ name: "Radarr", kind: "radarr", library: "Movies", enabled: true, connected: true, version: "5.14.0" }],
};

describe("ArrView", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(serverApi).mockImplementation(async (_sid, path, method) => {
      if (path === "/arr/counts") return arrState.counts;
      if (path.startsWith("/arr/items?") && (!method || method === "GET")) {
        return {
          items: [
            {
              server_id: "s1",
              instance_name: "Radarr",
              instance_kind: "radarr",
              external_id: 42,
              series_id: 0,
              kind: "movie",
              library: "Movies",
              title: "Blade Runner 2049",
              grandparent_title: "",
              parent_title: "",
              parent_index: 0,
              item_index: 0,
              year: 2017,
              monitored: true,
              has_file: false,
              released: true,
              release_at: 0,
              file_path: "",
              mapped_path: "",
              plex_item_key: "",
              quality_profile: "UHD",
              quality_name: "",
              upgrade_allowed: true,
              custom_format_score: 0,
              cutoff_format_score: 1500,
              min_format_score: 0,
              quality_cutoff_met: false,
              score_cutoff_met: false,
              cutoff_met: false,
              custom_formats: [],
              size_bytes: 0,
              in_queue: false,
              last_searched_at: 0,
              search_count: 0,
              last_search_reason: "",
              updated_at: 0,
            },
          ],
          total: 1,
          total_pages: 1,
        };
      }
      if (path === "/arr/hunt") return { searched: 1, mode: "missing" };
      if (path === "/arr/cleaner/queue") {
        return {
          items: [
            {
              server_id: "s1",
              instance_name: "Radarr",
              instance_kind: "radarr",
              queue_id: 99,
              download_id: "dl-99",
              title: "Stuck.Movie.2024.mkv",
              protocol: "torrent",
              download_client: "qBittorrent",
              tracked_status: "warning",
              tracked_state: "importBlocked",
              status_message: "No video files found",
              size_bytes: 4_000_000_000,
              size_left_bytes: 0,
              last_size_left_bytes: 0,
              speed_bps: 0,
              eta_seconds: 0,
              stalled_strikes: 0,
              slow_strikes: 0,
              import_strikes: 2,
              last_strike_reason: "No video files found",
              last_strike_kind: "import_failed",
              ignored: false,
              first_seen_at: 1700000000,
              last_checked_at: 1700000100,
              last_progress_at: 1700000000,
            },
          ],
          limits: {
            stalled_max_strikes: 3,
            slow_max_strikes: 3,
            import_failed_max_strikes: 3,
            remove_from_client: true,
            blocklist_release: true,
            trigger_redownload: true,
            dry_run: false,
          },
        };
      }
      if (path === "/arr/cleaner/remove") return { removed: true };
      if (path === "/arr/cleaner/reset") return { reset: true };
      if (path.startsWith("/arr/actions")) {
        return {
          items: [
            {
              id: 1,
              server_id: "s1",
              instance_name: "Radarr",
              instance_kind: "radarr",
              action_type: "hunt_missing",
              title: "Blade Runner 2049",
              library: "Movies",
              status: "complete",
              detail: "Triggered",
              actor: "admin",
              created_at: 1700000000,
            },
          ],
          total: 1,
          total_pages: 1,
        };
      }
      return {};
    });
  });

  it("renders Missing tab and triggers Search Missing Burst", async () => {
    const toast = vi.fn();
    render(
      wrap(
        <ArrView
          serverId="s1"
          arrState={arrState}
          canScan={true}
          activeTab="missing"
          onTabChange={vi.fn()}
          onRefreshStatus={vi.fn()}
          toast={toast}
        />,
      ),
    );
    await waitFor(() => expect(screen.getByText("Blade Runner 2049 (2017)")).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "Search Missing Burst" }));
    await waitFor(() => expect(serverApi).toHaveBeenCalledWith("s1", "/arr/hunt", "POST", { mode: "missing" }));
  });

  it("renders Queue Cleaner strikes and removes via confirmation modal", async () => {
    const toast = vi.fn();
    render(
      wrap(
        <ArrView
          serverId="s1"
          arrState={arrState}
          canScan={true}
          activeTab="cleaner"
          onTabChange={vi.fn()}
          onRefreshStatus={vi.fn()}
          toast={toast}
        />,
      ),
    );
    await waitFor(() => expect(screen.getByText("Stuck.Movie.2024.mkv")).toBeInTheDocument());
    expect(screen.getByText("Import 2/3")).toBeInTheDocument();

    const removeButtons = screen.getAllByRole("button", { name: "Remove & Redownload" });
    fireEvent.click(removeButtons[0]);

    const dialog = screen.getByRole("dialog", { name: "Remove via Sonarr/Radarr" });
    expect(dialog).toBeInTheDocument();
    const confirmBtn = screen.getAllByRole("button", { name: "Remove & Redownload" }).at(-1);
    expect(confirmBtn).toBeDefined();
    if (confirmBtn) fireEvent.click(confirmBtn);

    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith("s1", "/arr/cleaner/remove", "POST", {
        instance_name: "Radarr",
        download_id: "dl-99",
        remove_from_client: true,
        change_category: false,
        blocklist_release: true,
        trigger_redownload: true,
      }),
    );
  });
});
