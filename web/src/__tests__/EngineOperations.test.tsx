import { IncomingOperations } from "../components/IncomingOperations";
import type { PendingArrTrigger } from "../types";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { EngineOperations } from "../components/EngineOperations";
import { DataTableHead, useTableLayout } from "../components/DataTable";
import type { ServerStatus } from "../types";
import { serverApi } from "../api";
vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string) => key,
    i18n: { resolvedLanguage: "en" },
  }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
vi.mock("../api", () => ({
  serverApi: vi.fn().mockResolvedValue({ names: [] }),
  formatItemTitle: (item: { title: string }) => item.title,
}));
const status = {
  daemon: {
    paused: false,
    state: "idle",
    current_item: null,
    next_up: null,
    scan_summary: { completed: 7, retries: 2, failed: 1 },
  },
  plex: { connected: true, activities: 0, activity_list: [] },
  uploads: {
    enabled: true,
    paused: false,
    summary: { waiting: 2, pending: 3, active: 0, failed: 1, completed: 8 },
  },
  totals: { pending: 5, retry: 2, exhausted: 1 },
  drive_budget: { used_gib: 0, budget_gib: 100, percent: 0 },
} as unknown as ServerStatus;
const callbacks = () => ({
  onSkip: vi.fn(),
  onBlock: vi.fn(),
  onInterrupt: vi.fn(),
  onSync: vi.fn(),
  onNavigate: vi.fn(),
  onRefresh: vi.fn(),
  toast: vi.fn(),
});
describe("engine control boundaries", () => {
  it("pauses both engines only with Pause all and pauses analysis independently", async () => {
    const props = callbacks();
    render(
      <EngineOperations
        {...props}
        status={status}
        serverId="test"
        canScan
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "operation.pause_all" }),
    );
    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith(
        "test",
        "/control/pause-all",
        "POST",
        { paused: true },
      ),
    );
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "operation.analysis_actions" }),
      ).toBeEnabled(),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "operation.analysis_actions" }),
    );
    fireEvent.click(
      screen.getByRole("menuitem", { name: "operation.pause_analysis" }),
    );
    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith("test", "/control/pause", "POST", {
        duration_minutes: 0,
      }),
    );
  });
  it("counter links keep analysis and transfer histories separate within the same Activity view", () => {
    const props = callbacks();
    render(
      <EngineOperations
        {...props}
        status={status}
        serverId="test"
        canScan={false}
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    const panels = screen.getAllByRole("region");
    fireEvent.click(
      within(panels[0]).getByRole("button", {
        name: /7 overview.stat_completed/,
      }),
    );
    expect(props.onNavigate).toHaveBeenCalledWith(
      "history",
      "analysis",
      "complete",
    );
    fireEvent.click(
      within(panels[1]).getByRole("button", {
        name: /8 overview.stat_completed/,
      }),
    );
    expect(props.onNavigate).toHaveBeenCalledWith(
      "history",
      "upload,replication,move,whiteout",
      "complete",
    );
  });
  it("shows Resume all only when both engines are paused", () => {
    render(
      <EngineOperations
        {...callbacks()}
        status={{
          ...status,
          daemon: { ...status.daemon, paused: true },
          uploads: { ...status.uploads!, paused: false },
        }}
        serverId="test"
        canScan
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    expect(
      screen.getByRole("button", { name: "operation.pause_all" }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "operation.resume_all" }),
    ).not.toBeInTheDocument();
  });
});
describe("shared column filters", () => {
  it("uses the same filter control for date and text columns; date filters support clearing", () => {
    const onChange = vi.fn();
    function Header() {
      const layout = useTableLayout("time-test", [
        {
          id: "added",
          label: "Added",
          width: 120,
          mobile: true,
          time: { value: "", onChange },
        },
        {
          id: "title",
          label: "Title",
          width: 150,
          mobile: true,
          textFilter: { value: "", onChange: vi.fn() },
        },
      ]);
      return (
        <table>
          <DataTableHead
            layout={layout}
            sort=""
            defaultSort=""
            onSort={() => {}}
          />
        </table>
      );
    }
    render(<Header />);
    const buttons = screen.getAllByRole("button", { name: "table.filter" });
    expect(buttons).toHaveLength(2);
    expect(buttons[0]).toHaveClass("multiselect-btn-compact");
    expect(buttons[1]).toHaveClass("multiselect-btn-compact");
    fireEvent.click(buttons[0]);
    fireEvent.click(screen.getByRole("checkbox", { name: "filter.time_24h" }));
    expect(onChange).toHaveBeenCalledWith("24h");
  });
});

describe("active and incoming operations", () => {
  it("keeps skip and blocklist tied to the current media item", () => {
    const props = callbacks();
    const active = {
      ...status,
      daemon: {
        ...status.daemon,
        current_item: {
          title: "Current movie",
          library: "Movies",
        } as ServerStatus["daemon"]["current_item"],
      },
    };
    render(
      <EngineOperations
        {...props}
        status={active}
        serverId="test"
        canScan
        canManage={false}
        elapsed="00:42"
        pauseCountdown=""
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "overview.skip_current" }),
    );
    expect(props.onSkip).toHaveBeenCalledOnce();
    fireEvent.click(
      screen.getByRole("button", { name: "overview.ignore_current" }),
    );
    expect(props.onBlock).toHaveBeenCalledOnce();
  });
  it("recognizes externally running media analysis", () => {
    const props = callbacks();
    render(
      <EngineOperations
        {...props}
        status={{ ...status, plex: { ...status.plex, activities: 1 } }}
        serverId="test"
        canScan={false}
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    const analysis = screen.getByRole("region", { name: "operation.analysis" });
    expect(within(analysis).getByText("operation.current")).toBeInTheDocument();
    expect(
      within(analysis).getAllByText("operation.status.active").length,
    ).toBeGreaterThan(0);
  });
  it("preserves the incoming webhook flush action", async () => {
    const onChanged = vi.fn();
    const toast = vi.fn();
    const trigger = {
      id: "incoming",
      source: "sonarr",
      library: "TV Shows",
      dir: "/media/show",
      file_count: 2,
      fires_at: Date.now() / 1000 + 60,
      state: "debouncing",
    } as PendingArrTrigger;
    render(
      <IncomingOperations
        triggers={[trigger]}
        serverId="test"
        canScan
        onChanged={onChanged}
        toast={toast}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "arr.flush_now" }));
    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce());
    expect(serverApi).toHaveBeenCalledWith(
      "test",
      "/arr-triggers/flush",
      "POST",
    );
  });
});

describe("engine overview hierarchy", () => {
  it("orders both engines Failed, Completed, Queued, Running and includes analysis retries in Queue", () => {
    const props = callbacks();
    render(
      <EngineOperations
        {...props}
        status={status}
        serverId="test"
        canScan={false}
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    const panels = screen.getAllByRole("region");
    for (const panel of panels) {
      const metrics = within(panel)
        .getAllByRole("button")
        .filter((button) => button.classList.contains("engine-metric"));
      expect(
        metrics.map((button) => button.textContent?.replace(/^\d+/, "")),
      ).toEqual([
        "overview.stat_failed",
        "overview.stat_completed",
        "operation.queued",
        "operation.running",
      ]);
    }
    fireEvent.click(
      within(panels[0]).getByRole("button", { name: "7 operation.queued" }),
    );
    expect(props.onNavigate).toHaveBeenCalledWith(
      "queue",
      "analysis",
      "queued,retry",
    );
  });
  it("places yellow Actions in the panel header and hides pause durations until the menu opens", () => {
    render(
      <EngineOperations
        {...callbacks()}
        status={status}
        serverId="test"
        canScan
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    const actions = screen.getByRole("button", {
      name: "operation.analysis_actions",
    });
    expect(actions.closest("header")).toHaveClass("engine-panel-head");
    expect(actions).toHaveClass("btn-primary");
    expect(
      screen.getByRole("button", { name: "operation.pause_all" }),
    ).toHaveClass("btn-primary");
    expect(
      screen.queryByRole("menuitem", { name: "operation.pause_analysis" }),
    ).not.toBeInTheDocument();
    fireEvent.click(actions);
    expect(
      screen.getByRole("menuitem", { name: "operation.pause_analysis" }),
    ).toBeInTheDocument();
  });
});

describe("arr automation panel", () => {
  it("renders Arr Automation panel counters and dispatches hunt action", async () => {
    const props = callbacks();
    const onNavigateArr = vi.fn();
    const withArr = {
      ...status,
      arr: {
        enabled: true,
        paused: false,
        syncing: false,
        hunting: false,
        cleaning: false,
        hunter_enabled: true,
        cleaner_enabled: true,
        last_sync_at: 1,
        last_hunt_missing_at: 0,
        last_hunt_cutoff_at: 0,
        last_cleaner_at: 0,
        counts: { total: 12, present: 8, missing: 4, cutoff_met: 5, cutoff_unmet: 3, in_queue: 1, strikes: 2, queue_total: 2, actions: 1 },
        instances: [{ name: "Radarr", kind: "radarr", library: "Movies", enabled: true, connected: true, version: "5.14.0" }],
      },
    } as unknown as ServerStatus;
    render(
      <EngineOperations
        {...props}
        onNavigateArr={onNavigateArr}
        status={withArr}
        serverId="test"
        canScan
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    expect(screen.getByText("arr.panel.title")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "2 arr.metric.strikes" }));
    expect(onNavigateArr).toHaveBeenCalledWith("cleaner");
    fireEvent.click(screen.getByRole("button", { name: "arr.panel.actions" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "arr.action.hunt_missing" }));
    await waitFor(() =>
      expect(serverApi).toHaveBeenCalledWith("test", "/arr/hunt", "POST", { mode: "missing" }),
    );
  });

  it("shows waiting analysis slot provider and reason without marking it running", () => {
    const props = callbacks();
    const waitingStatus = {
      ...status,
      daemon: {
        ...status.daemon,
        state: "scanning",
        detail: "Accepted by Plex; awaiting activity appearance",
        analysis_slot: {
          operation_id: "op-1",
          provider: "mpg",
          capability: "previews",
          subject_kind: "item",
          subject_key: "Movies:1",
          item_key: "Movies:1",
          library: "Movies",
          attempt: 1,
          lifecycle: "submitted",
          queue_reason: "webhook",
          external_job_id: "mpg-42",
        },
      },
    } as unknown as ServerStatus;
    render(
      <EngineOperations
        {...props}
        status={waitingStatus}
        serverId="test"
        canScan={false}
        canManage={false}
        elapsed=""
        pauseCountdown=""
      />,
    );
    const [analysisPanel] = screen.getAllByRole("region");
    expect(within(analysisPanel).getAllByText("operation.status.waiting").length).toBeGreaterThanOrEqual(1);
    expect(within(analysisPanel).getByText("operation.no_active")).toBeInTheDocument();
    expect(within(analysisPanel).queryByText("operation.status.active")).not.toBeInTheDocument();
    expect(within(analysisPanel).getByText("previews")).toBeInTheDocument();
    expect(within(analysisPanel).getByText("Movies:1")).toBeInTheDocument();
    expect(within(analysisPanel).getByText("webhook")).toBeInTheDocument();
    expect(within(analysisPanel).getByText("mpg-42")).toBeInTheDocument();
  });
});
