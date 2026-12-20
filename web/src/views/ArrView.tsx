import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Play,
  RefreshCw,
  RotateCcw,
  Search,
  Sparkles,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { serverApi, serverPath, useDebouncedValue } from "../api";
import { ArrAvailabilityBadge, ArrScoreBadge } from "../components/ArrScoreBadge";
import {
  Checkbox,
  ConfirmModal,
  InfoPopover,
  PaginationBar,
} from "../components/Controls";
import {
  DataTableHead,
  TableTools,
  sortBy,
  useTableLayout,
  useTableText,
  type TableFilter,
} from "../components/DataTable";
import { LoadingState } from "../components/LoadingState";
import { SectionHeader } from "../components/SectionHeader";
import { TableSelectionBar, useTableSelection } from "../components/TableSelection";
import type {
  ArrAction,
  ArrCounts,
  ArrItem,
  ArrQueueStrike,
  ArrStateSummary,
  LibrarySummary,
} from "../types";
import { useLocaleFormat } from "../utils/format";
import { stripControlChars } from "../utils/sanitize";

export type ArrTab = "missing" | "upgrades" | "cleaner" | "history";

function formatArrTitle(it: ArrItem): string {
  if (it.kind === "episode" && it.grandparent_title) {
    const s = String(it.parent_index).padStart(2, "0");
    const e = String(it.item_index).padStart(2, "0");
    return `${it.grandparent_title} — S${s}E${e} · ${it.title}`;
  }
  return it.year ? `${it.title} (${it.year})` : it.title;
}

function itemKeyOf(it: { instance_name: string; kind: string; external_id: number }): string {
  return `${it.instance_name}\x00${it.kind}\x00${it.external_id}`;
}

function parseItemKey(key: string): { instance_name: string; kind: string; external_id: number } {
  const [instance_name, kind, ext] = key.split("\x00");
  return { instance_name, kind, external_id: Number(ext) };
}

function formatDurationShort(sec: number): string {
  if (!sec || sec <= 0) return "—";
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  return `${Math.max(1, m)}m`;
}

function ArrCatalogTable({
  serverId,
  mode,
  libraries,
  instances,
  version,
  canScan,
  onChanged,
  toast,
}: {
  serverId: string;
  mode: "missing" | "cutoff";
  libraries: LibrarySummary[];
  instances: string[];
  version: number;
  canScan: boolean;
  onChanged: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtDateTime } = useLocaleFormat();
  const [search, setSearch] = useState("");
  const debouncedSearch = useDebouncedValue(search, 200);
  const [instFilters, setInstFilters] = useState<string[]>([]);
  const [libFilters, setLibFilters] = useState<string[]>([]);
  const [kindFilters, setKindFilters] = useState<string[]>([]);
  const [monitoredFilter, setMonitoredFilter] = useState<string[]>([]);
  const [sort, setSort] = useState("default");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(50);
  const [items, setItems] = useState<ArrItem[]>([]);
  const [total, setTotal] = useState(0);
  const [totalPages, setTotalPages] = useState(1);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [rev, setRev] = useState(0);
  const reqRef = useRef(0);
  const text = useTableText(() => setPage(1));

  const queryParams = new URLSearchParams({
    mode,
    search: debouncedSearch,
    instance: instFilters.join(","),
    library: libFilters.join(","),
    kind: kindFilters.join(","),
    monitored: monitoredFilter.length === 1 ? monitoredFilter[0] : "",
    sort: sort === "default" ? "" : sort,
    ...text.params(),
  });

  useEffect(() => {
    const req = ++reqRef.current;
    void serverApi<{ items: ArrItem[]; total: number; total_pages: number }>(
      serverId,
      `/arr/items?${queryParams}&page=${page}&page_size=${pageSize}`,
    )
      .then((res) => {
        if (req !== reqRef.current) return;
        setItems(res.items || []);
        setTotal(res.total || 0);
        setTotalPages(res.total_pages || 1);
        setError("");
        setLoaded(true);
      })
      .catch((err: Error) => {
        if (req === reqRef.current) setError(err.message);
      });
  }, [
    serverId,
    mode,
    debouncedSearch,
    instFilters,
    libFilters,
    kindFilters,
    monitoredFilter,
    sort,
    page,
    pageSize,
    version,
    rev,
    text.values,
  ]);

  const selection = useTableSelection({
    rows: items.map((it) => ({ id: itemKeyOf(it) })),
    total,
    scope: `${serverId}:${mode}:${String(queryParams)}`,
    enabled: canScan,
    notify: toast,
    loadMatching: async () => {
      const res = await serverApi<{
        items: { instance_name: string; kind: string; external_id: number }[];
      }>(serverId, `/arr/items?${queryParams}&selection=true`);
      return (res.items || []).map((id) => ({ id: itemKeyOf(id) }));
    },
  });

  async function searchSelected(keys: string[]) {
    if (busy || !keys.length) return;
    setBusy(true);
    try {
      const res = await serverApi<{ searched: number }>(
        serverId,
        "/arr/items/search",
        "POST",
        { items: keys.map(parseItemKey) },
      );
      selection.clear();
      toast(t("arr.toast.searched", { count: res.searched }), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  async function runBurst() {
    if (busy) return;
    setBusy(true);
    try {
      const res = await serverApi<{ searched: number }>(
        serverId,
        "/arr/hunt",
        "POST",
        { mode },
      );
      toast(t("arr.toast.burst_done", { count: res.searched }), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  async function syncNow() {
    if (busy) return;
    setBusy(true);
    try {
      const res = await serverApi<{ synced: number }>(
        serverId,
        "/arr/sync",
        "POST",
      );
      toast(t("arr.toast.synced", { count: res.synced }), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  const filter = (
    options: TableFilter["options"],
    selected: string[],
    set: (v: string[]) => void,
  ): TableFilter => ({
    options,
    selected,
    onChange: (next) => {
      set(next);
      setPage(1);
    },
  });

  const layout = useTableLayout(`arr-${mode}`, [
    ...(canScan ? [selection.column] : []),
    {
      id: "title",
      label: t("explorer.col.title"),
      width: 240,
      mobile: true,
      sort: sortBy("title"),
      textFilter: text.filter("title"),
    },
    {
      id: "instance",
      label: t("arr.col.instance"),
      width: 110,
      tablet: true,
      sort: sortBy("instance"),
      filter: filter(
        instances.map((n) => ({ value: n, label: n })),
        instFilters,
        setInstFilters,
      ),
    },
    {
      id: "library",
      label: t("explorer.col.library"),
      width: 110,
      sort: sortBy("library"),
      filter: filter(
        libraries.map((l) => ({ value: l.title, label: l.title })),
        libFilters,
        setLibFilters,
      ),
    },
    {
      id: "availability",
      label: t("arr.col.availability"),
      width: 150,
      mobile: true,
      filter: filter(
        [
          { value: "true", label: t("arr.status.monitored") },
          { value: "false", label: t("arr.status.unmonitored") },
        ],
        monitoredFilter,
        setMonitoredFilter,
      ),
    },
    {
      id: "score",
      label: t("arr.col.score_cutoff"),
      width: 165,
      tablet: true,
      sort: sortBy("score", "desc"),
    },
    {
      id: "searched",
      label: t("arr.col.last_searched"),
      width: 145,
      sort: sortBy("searched", "desc"),
    },
    ...(canScan
      ? [
          {
            id: "actions",
            label: t("explorer.col.actions"),
            width: 120,
            tablet: true,
          },
        ]
      : []),
  ]);

  const filtered = Boolean(
    search ||
      instFilters.length ||
      libFilters.length ||
      kindFilters.length ||
      monitoredFilter.length ||
      text.active ||
      sort !== "default",
  );

  if (!loaded) {
    return error ? (
      <p className="err-banner" role="alert">
        {error}
      </p>
    ) : (
      <LoadingState />
    );
  }

  return (
    <section className="card form-section">
      <SectionHeader
        title={t(mode === "missing" ? "arr.tab.missing" : "arr.tab.upgrades")}
        help={t(
          mode === "missing" ? "arr.missing.tip" : "arr.upgrades.tip",
        )}
        actions={
          canScan && (
            <>
              <button
                type="button"
                className="btn btn-sm"
                disabled={busy}
                onClick={() => void syncNow()}
              >
                <RefreshCw size={13} aria-hidden="true" />
                {t("arr.action.sync_now")}
              </button>
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={busy}
                onClick={() => void runBurst()}
              >
                {mode === "missing" ? (
                  <Search size={13} aria-hidden="true" />
                ) : (
                  <Sparkles size={13} aria-hidden="true" />
                )}
                {t(
                  mode === "missing"
                    ? "arr.action.hunt_missing"
                    : "arr.action.hunt_cutoff",
                )}
              </button>
            </>
          )
        }
      />

      <div className="explorer-toolbar">
        <input
          type="search"
          aria-label={t("explorer.search_placeholder")}
          placeholder={t("explorer.search_placeholder")}
          maxLength={256}
          value={search}
          onChange={(e) => {
            setSearch(stripControlChars(e.target.value, 256));
            setPage(1);
          }}
        />
        <TableTools
          layout={layout}
          exportURL={(format) =>
            serverPath(
              serverId,
              `/arr/items/export?${queryParams}&format=${format}`,
            )
          }
          reset={{
            active: filtered,
            onReset: () => {
              setSearch("");
              setInstFilters([]);
              setLibFilters([]);
              setKindFilters([]);
              setMonitoredFilter([]);
              text.clear();
              setSort("default");
              setPage(1);
            },
          }}
        />
      </div>

      {error && (
        <div role="alert" className="err-banner">
          {error}
        </div>
      )}

      {canScan && (
        <TableSelectionBar
          count={selection.selected.size}
          allMatching={selection.allMatching}
          clear={selection.clear}
        >
          <button
            type="button"
            className="btn btn-xs btn-primary"
            disabled={busy}
            onClick={() => void searchSelected([...selection.selected.keys()])}
          >
            <Search size={12} aria-hidden="true" />
            {t("arr.action.search_selected")}
          </button>
        </TableSelectionBar>
      )}

      <div className="table-wrap table-wrap-filters table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={layout}
            sort={sort}
            defaultSort="default"
            onSort={(next) => {
              setSort(next);
              setPage(1);
            }}
          />
          <tbody>
            {!items.length ? (
              <tr>
                <td colSpan={layout.visible.length} className="muted">
                  {t(
                    mode === "missing"
                      ? "arr.missing.empty"
                      : "arr.upgrades.empty",
                  )}
                </td>
              </tr>
            ) : (
              items.map((it) => {
                const key = itemKeyOf(it);
                const row = { id: key };
                const title = formatArrTitle(it);
                const actionBtn = (
                  <button
                    type="button"
                    className="btn btn-xs btn-primary"
                    disabled={busy || it.in_queue}
                    onClick={() => void searchSelected([key])}
                  >
                    <Search size={12} aria-hidden="true" />
                    {t("arr.action.search_now")}
                  </button>
                );
                return (
                  <tr key={key} {...selection.rowProps(row)}>
                    {layout.cells({
                      select: selection.cell(row, title),
                      title: (
                        <td
                          key="title"
                          className="row-title-cell cell-ellipsis"
                        >
                          <div className="strong cell-ellipsis" title={title}>
                            {title}
                          </div>
                          {canScan &&
                            !layout.visible.some((c) => c.id === "actions") && (
                              <div className="activity-inline-actions">
                                {actionBtn}
                              </div>
                            )}
                        </td>
                      ),
                      instance: (
                        <td key="instance">
                          <span className="badge st-pending">
                            {it.instance_name}
                          </span>
                        </td>
                      ),
                      library: <td key="library">{it.library || "—"}</td>,
                      availability: (
                        <td key="availability">
                          <ArrAvailabilityBadge
                            hasFile={it.has_file}
                            inQueue={it.in_queue}
                            monitored={it.monitored}
                            released={it.released}
                          />
                        </td>
                      ),
                      score: (
                        <td key="score">
                          <ArrScoreBadge info={it} />
                        </td>
                      ),
                      searched: (
                        <td key="searched" className="tabular-nums small">
                          {it.last_searched_at > 0
                            ? `${fmtDateTime(it.last_searched_at)} (${fmtNum(it.search_count)}×)`
                            : t("arr.never_searched")}
                        </td>
                      ),
                      actions: (
                        <td
                          key="actions"
                          className="table-action-cell"
                          onClick={(e) => e.stopPropagation()}
                        >
                          {actionBtn}
                        </td>
                      ),
                    })}
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>

      <PaginationBar
        page={page}
        total={total}
        pageSize={pageSize}
        totalPages={totalPages}
        unitLabel={t("pagination.items", { count: total })}
        fmtNum={fmtNum}
        onPageChange={setPage}
        onPageSizeChange={(size) => {
          setPageSize(size);
          setPage(1);
        }}
      />
    </section>
  );
}

function ArrCleanerTable({
  serverId,
  version,
  canScan,
  onChanged,
  toast,
}: {
  serverId: string;
  version: number;
  canScan: boolean;
  onChanged: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtBytes, fmtNum, fmtDateTime } = useLocaleFormat();
  const [items, setItems] = useState<ArrQueueStrike[]>([]);
  const [limits, setLimits] = useState({
    stalled_max_strikes: 3,
    slow_max_strikes: 3,
    import_failed_max_strikes: 3,
    remove_from_client: true,
    change_category: false,
    blocklist_release: true,
    trigger_redownload: true,
    dry_run: false,
  });
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [rev, setRev] = useState(0);
  const [removeTarget, setRemoveTarget] = useState<ArrQueueStrike | null>(null);
  const [optClient, setOptClient] = useState(true);
  const [optChangeCategory, setOptChangeCategory] = useState(false);
  const [optBlocklist, setOptBlocklist] = useState(true);
  const [optRedownload, setOptRedownload] = useState(true);

  useEffect(() => {
    let live = true;
    void serverApi<{
      items: ArrQueueStrike[];
      limits: typeof limits;
    }>(serverId, "/arr/cleaner/queue")
      .then((res) => {
        if (!live) return;
        setItems(res.items || []);
        if (res.limits) setLimits(res.limits);
        setError("");
        setLoaded(true);
      })
      .catch((err: Error) => {
        if (live) setError(err.message);
      });
    return () => {
      live = false;
    };
  }, [serverId, version, rev]);

  async function runCleaner() {
    setBusy(true);
    try {
      const res = await serverApi<{
        checked: number;
        struck: number;
        removed: number;
      }>(serverId, "/arr/cleaner/run", "POST");
      toast(
        t("arr.toast.cleaner_done", {
          checked: res.checked,
          struck: res.struck,
          removed: res.removed,
        }),
        "success",
      );
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  async function resetStrikes(instanceName = "", downloadId = "") {
    setBusy(true);
    try {
      await serverApi(serverId, "/arr/cleaner/reset", "POST", {
        instance_name: instanceName,
        download_id: downloadId,
      });
      toast(t("arr.toast.strikes_reset"), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  async function confirmRemove() {
    if (!removeTarget) return;
    setBusy(true);
    try {
      await serverApi(serverId, "/arr/cleaner/remove", "POST", {
        instance_name: removeTarget.instance_name,
        download_id: removeTarget.download_id,
        remove_from_client: optChangeCategory ? false : optClient,
        change_category: optChangeCategory,
        blocklist_release: optBlocklist,
        trigger_redownload: optRedownload,
      });
      setRemoveTarget(null);
      toast(t("arr.toast.removed"), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  const layout = useTableLayout("arr-cleaner", [
    { id: "title", label: t("explorer.col.title"), width: 220, mobile: true },
    { id: "instance", label: t("arr.col.instance"), width: 95, tablet: true },
    { id: "progress", label: t("explorer.col.progress"), width: 135, tablet: true },
    { id: "strikes", label: t("arr.col.strikes"), width: 165, mobile: true },
    { id: "checked", label: t("arr.col.last_checked"), width: 125 },
    ...(canScan
      ? [{ id: "actions", label: t("explorer.col.actions"), width: 225, tablet: true }]
      : []),
  ]);

  if (!loaded) {
    return error ? (
      <p className="err-banner" role="alert">
        {error}
      </p>
    ) : (
      <LoadingState />
    );
  }

  return (
    <section className="card form-section">
      <SectionHeader
        title={t("arr.tab.cleaner")}
        help={t("arr.cleaner.tip")}
        actions={
          <>
            <button
              type="button"
              className="btn btn-sm"
              disabled={busy}
              onClick={() => setRev((v) => v + 1)}
            >
              <RefreshCw size={13} aria-hidden="true" />
              {t("logs.refresh")}
            </button>
            {canScan && (
              <>
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={busy || !items.length}
                  onClick={() => void resetStrikes()}
                >
                  <RotateCcw size={13} aria-hidden="true" />
                  {t("arr.cleaner.reset_all")}
                </button>
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={busy}
                  onClick={() => void runCleaner()}
                >
                  <Play size={13} aria-hidden="true" />
                  {t("arr.action.run_cleaner")}
                </button>
              </>
            )}
          </>
        }
      />

      {error && (
        <div role="alert" className="err-banner">
          {error}
        </div>
      )}

      <div className="table-wrap table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={layout}
            sort=""
            defaultSort=""
            onSort={() => {}}
          />
          <tbody>
            {!items.length ? (
              <tr>
                <td colSpan={layout.visible.length} className="muted">
                  {t("arr.cleaner.empty")}
                </td>
              </tr>
            ) : (
              items.map((s) => {
                const doneBytes = Math.max(0, s.size_bytes - s.size_left_bytes);
                const pct =
                  s.size_bytes > 0
                    ? Math.min(100, Math.round((doneBytes * 100) / s.size_bytes))
                    : 0;
                const totalStrikes =
                  s.stalled_strikes + s.slow_strikes + s.import_strikes;
                const actions = (
                  <div className="action-group">
                    {totalStrikes > 0 && (
                      <button
                        type="button"
                        className="btn btn-xs"
                        disabled={busy}
                        onClick={() =>
                          void resetStrikes(s.instance_name, s.download_id)
                        }
                      >
                        <RotateCcw size={12} aria-hidden="true" />
                        {t("arr.cleaner.reset")}
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn btn-xs btn-danger"
                      disabled={busy}
                      onClick={() => {
                        const isTorrent = (s.protocol || "").toLowerCase() === "torrent";
                        const useCat = Boolean(limits.change_category && isTorrent);
                        setOptChangeCategory(useCat);
                        setOptClient(useCat ? false : limits.remove_from_client);
                        setOptBlocklist(limits.blocklist_release);
                        setOptRedownload(limits.trigger_redownload);
                        setRemoveTarget(s);
                      }}
                    >
                      <Trash2 size={12} aria-hidden="true" />
                      {t("arr.cleaner.remove")}
                    </button>
                  </div>
                );
                return (
                  <tr key={`${s.instance_name}:${s.download_id}`}>
                    {layout.cells({
                      title: (
                        <td key="title" className="row-title-cell">
                          <div className="strong cell-ellipsis" title={s.title}>
                            {s.title}
                          </div>
                          <div className="small muted">
                            {[s.download_client, s.protocol, s.tracked_state]
                              .filter(Boolean)
                              .join(" · ")}
                          </div>
                          {canScan &&
                            !layout.visible.some((c) => c.id === "actions") && (
                              <div className="activity-inline-actions">
                                {actions}
                              </div>
                            )}
                        </td>
                      ),
                      instance: (
                        <td key="instance">
                          <span className="badge st-pending">
                            {s.instance_name}
                          </span>
                        </td>
                      ),
                      progress: (
                        <td key="progress" className="tabular-nums small">
                          <div>
                            {pct}% · {fmtBytes(s.size_left_bytes)}{" "}
                            {t("cap.left")}
                          </div>
                          <div className="muted">
                            {s.speed_bps > 0
                              ? `${fmtBytes(s.speed_bps)}/s`
                              : "0 B/s"}
                            {s.eta_seconds > 0
                              ? ` · ETA ${formatDurationShort(s.eta_seconds)}`
                              : ""}
                          </div>
                        </td>
                      ),
                      strikes: (
                        <td key="strikes">
                          <div className="operation-status-detail">
                            {s.ignored ? (
                              <span className="badge st-skipped">
                                {t("arr.cleaner.ignored")}
                              </span>
                            ) : totalStrikes === 0 ? (
                              <span className="badge st-complete">
                                {t("arr.cleaner.healthy")}
                              </span>
                            ) : (
                              <>
                                {s.stalled_strikes > 0 && (
                                  <span
                                    className={`badge ${s.stalled_strikes >= limits.stalled_max_strikes ? "st-exhausted" : "st-paused"}`}
                                  >
                                    <TriangleAlert size={11} aria-hidden="true" />
                                    {t("arr.cleaner.stalled")}{" "}
                                    {fmtNum(s.stalled_strikes)}/
                                    {fmtNum(limits.stalled_max_strikes)}
                                  </span>
                                )}
                                {s.slow_strikes > 0 && (
                                  <span
                                    className={`badge ${s.slow_strikes >= limits.slow_max_strikes ? "st-exhausted" : "st-paused"}`}
                                  >
                                    <TriangleAlert size={11} aria-hidden="true" />
                                    {t("arr.cleaner.slow")}{" "}
                                    {fmtNum(s.slow_strikes)}/
                                    {fmtNum(limits.slow_max_strikes)}
                                  </span>
                                )}
                                {s.import_strikes > 0 && (
                                  <span
                                    className={`badge ${s.import_strikes >= limits.import_failed_max_strikes ? "st-exhausted" : "st-paused"}`}
                                  >
                                    <TriangleAlert size={11} aria-hidden="true" />
                                    {t("arr.cleaner.import")}{" "}
                                    {fmtNum(s.import_strikes)}/
                                    {fmtNum(limits.import_failed_max_strikes)}
                                  </span>
                                )}
                              </>
                            )}
                            {(s.last_strike_reason || s.status_message) && (
                              <InfoPopover
                                title={t("arr.cleaner.reason_title")}
                                text={s.status_message || s.last_strike_reason}
                              />
                            )}
                          </div>
                        </td>
                      ),
                      checked: (
                        <td key="checked" className="tabular-nums small">
                          {fmtDateTime(s.last_checked_at)}
                        </td>
                      ),
                      actions: (
                        <td key="actions" className="table-action-cell">
                          {actions}
                        </td>
                      ),
                    })}
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>

      {removeTarget && (
        <div
          className="modal-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label={t("arr.cleaner.remove_confirm_title")}
          onClick={() => !busy && setRemoveTarget(null)}
        >
          <div className="modal" onClick={(e) => e.stopPropagation()}>
            <h3 style={{ marginTop: 0 }}>
              {t("arr.cleaner.remove_confirm_title")}
            </h3>
            <p className="small muted">{removeTarget.title}</p>
            <p className="small">
              {t("arr.cleaner.remove_confirm_msg", {
                instance: removeTarget.instance_name,
              })}
            </p>
            <div className="form-section" style={{ gap: 8 }}>
              <Checkbox
                checked={optClient}
                disabled={optChangeCategory}
                label={t("arr.settings.remove_from_client")}
                onChange={setOptClient}
              />
              {(removeTarget.protocol || "").toLowerCase() === "torrent" && (
                <Checkbox
                  checked={optChangeCategory}
                  label={t("arr.settings.change_category")}
                  onChange={(checked) => {
                    setOptChangeCategory(checked);
                    if (checked) setOptClient(false);
                  }}
                />
              )}
              <Checkbox
                checked={optBlocklist}
                label={t("arr.settings.blocklist_release")}
                onChange={setOptBlocklist}
              />
              <Checkbox
                checked={optRedownload}
                label={t("arr.settings.trigger_redownload")}
                onChange={setOptRedownload}
              />
            </div>
            <div className="modal-actions" style={{ marginTop: 14 }}>
              <button
                type="button"
                className="btn"
                disabled={busy}
                onClick={() => setRemoveTarget(null)}
              >
                {t("common.cancel")}
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={busy}
                onClick={() => void confirmRemove()}
              >
                <Trash2 size={14} aria-hidden="true" />
                {t("arr.cleaner.remove")}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}

function ArrHistoryTable({
  serverId,
  instances,
  version,
  canScan,
  onChanged,
  toast,
}: {
  serverId: string;
  instances: string[];
  version: number;
  canScan: boolean;
  onChanged: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtDateTime } = useLocaleFormat();
  const [search, setSearch] = useState("");
  const debouncedSearch = useDebouncedValue(search, 200);
  const [instFilters, setInstFilters] = useState<string[]>([]);
  const [typeFilters, setTypeFilters] = useState<string[]>([]);
  const [since, setSince] = useState("");
  const [sort, setSort] = useState("time_desc");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(50);
  const [items, setItems] = useState<ArrAction[]>([]);
  const [total, setTotal] = useState(0);
  const [totalPages, setTotalPages] = useState(1);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirmClear, setConfirmClear] = useState(false);
  const [rev, setRev] = useState(0);

  const query = new URLSearchParams({
    search: debouncedSearch,
    instance: instFilters.join(","),
    action_type: typeFilters.join(","),
    since,
    sort,
  });

  useEffect(() => {
    let live = true;
    void serverApi<{ items: ArrAction[]; total: number; total_pages: number }>(
      serverId,
      `/arr/actions?${query}&page=${page}&page_size=${pageSize}`,
    )
      .then((res) => {
        if (!live) return;
        setItems(res.items || []);
        setTotal(res.total || 0);
        setTotalPages(res.total_pages || 1);
        setError("");
        setLoaded(true);
      })
      .catch((err: Error) => {
        if (live) setError(err.message);
      });
    return () => {
      live = false;
    };
  }, [
    serverId,
    debouncedSearch,
    instFilters,
    typeFilters,
    since,
    sort,
    page,
    pageSize,
    version,
    rev,
  ]);

  async function clearHistory() {
    setBusy(true);
    try {
      await serverApi(serverId, "/arr/actions/clear", "POST");
      setConfirmClear(false);
      setRev((v) => v + 1);
      onChanged();
      toast(t("operation.updated"), "success");
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  const filter = (
    options: TableFilter["options"],
    selected: string[],
    set: (v: string[]) => void,
  ): TableFilter => ({
    options,
    selected,
    onChange: (next) => {
      set(next);
      setPage(1);
    },
  });

  const layout = useTableLayout("arr-history", [
    {
      id: "time",
      label: t("logs.col_time"),
      width: 165,
      tablet: true,
      sort: sortBy("time", "desc"),
      time: {
        value: since,
        onChange: (v: string) => {
          setSince(v);
          setPage(1);
        },
      },
    },
    {
      id: "type",
      label: t("arr.col.action"),
      width: 140,
      mobile: true,
      sort: sortBy("type"),
      filter: filter(
        [
          "hunt_missing",
          "hunt_cutoff",
          "manual_search",
          "force_import",
          "strike",
          "cleanup_remove",
          "manual_remove",
        ].map((v) => ({ value: v, label: t(`arr.action_type.${v}`) })),
        typeFilters,
        setTypeFilters,
      ),
    },
    {
      id: "instance",
      label: t("arr.col.instance"),
      width: 110,
      tablet: true,
      sort: sortBy("instance"),
      filter: filter(
        instances.map((n) => ({ value: n, label: n })),
        instFilters,
        setInstFilters,
      ),
    },
    {
      id: "title",
      label: t("explorer.col.title"),
      width: 220,
      mobile: true,
      sort: sortBy("title"),
    },
    { id: "status", label: t("explorer.col.status"), width: 105, sort: sortBy("status") },
    { id: "detail", label: t("queue.col_info"), width: 280 },
    { id: "actor", label: t("table.actor"), width: 110 },
  ]);

  if (!loaded) {
    return error ? (
      <p className="err-banner" role="alert">
        {error}
      </p>
    ) : (
      <LoadingState />
    );
  }

  return (
    <section className="card form-section">
      <SectionHeader
        title={t("arr.tab.history")}
        help={t("arr.history.tip")}
        actions={
          <>
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => setRev((v) => v + 1)}
            >
              <RefreshCw size={13} aria-hidden="true" />
              {t("logs.refresh")}
            </button>
            {canScan && (
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={!total || busy}
                onClick={() => setConfirmClear(true)}
              >
                <Trash2 size={13} aria-hidden="true" />
                {t("arr.history.clear")}
              </button>
            )}
          </>
        }
      />

      <div className="explorer-toolbar">
        <input
          type="search"
          aria-label={t("explorer.search_placeholder")}
          placeholder={t("explorer.search_placeholder")}
          maxLength={256}
          value={search}
          onChange={(e) => {
            setSearch(stripControlChars(e.target.value, 256));
            setPage(1);
          }}
        />
        <TableTools
          layout={layout}
          exportURL={(format) =>
            serverPath(serverId, `/arr/actions/export?${query}&format=${format}`)
          }
          reset={{
            active: Boolean(
              search ||
                instFilters.length ||
                typeFilters.length ||
                since ||
                sort !== "time_desc",
            ),
            onReset: () => {
              setSearch("");
              setInstFilters([]);
              setTypeFilters([]);
              setSince("");
              setSort("time_desc");
              setPage(1);
            },
          }}
        />
      </div>

      <div className="table-wrap table-wrap-filters table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={layout}
            sort={sort}
            defaultSort="time_desc"
            onSort={(v) => {
              setSort(v);
              setPage(1);
            }}
          />
          <tbody>
            {!items.length ? (
              <tr>
                <td colSpan={layout.visible.length} className="muted">
                  {t("arr.history.empty")}
                </td>
              </tr>
            ) : (
              items.map((a) => (
                <tr key={a.id}>
                  {layout.cells({
                    time: (
                      <td key="time" className="tabular-nums small">
                        {fmtDateTime(a.created_at)}
                      </td>
                    ),
                    type: (
                      <td key="type">
                        <span className="badge st-pending">
                          {t(`arr.action_type.${a.action_type}`, {
                            defaultValue: a.action_type,
                          })}
                        </span>
                      </td>
                    ),
                    instance: <td key="instance">{a.instance_name}</td>,
                    title: (
                      <td key="title" className="strong cell-ellipsis">
                        {a.title}
                      </td>
                    ),
                    status: (
                      <td key="status">
                        <span
                          className={`badge st-${a.status === "failed" ? "exhausted" : a.status === "warning" || a.status === "dry_run" ? "paused" : "complete"}`}
                        >
                          {a.status}
                        </span>
                      </td>
                    ),
                    detail: (
                      <td key="detail" className="small">
                        {a.detail}
                      </td>
                    ),
                    actor: <td key="actor">{a.actor}</td>,
                  })}
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>

      <PaginationBar
        page={page}
        total={total}
        pageSize={pageSize}
        totalPages={totalPages}
        unitLabel={t("pagination.items", { count: total })}
        fmtNum={fmtNum}
        onPageChange={setPage}
        onPageSizeChange={(size) => {
          setPageSize(size);
          setPage(1);
        }}
      />

      <ConfirmModal
        open={confirmClear}
        title={t("arr.history.clear_title")}
        message={t("arr.history.clear_msg")}
        confirmLabel={t("arr.history.clear")}
        danger
        busy={busy}
        onConfirm={() => void clearHistory()}
        onCancel={() => setConfirmClear(false)}
      />
    </section>
  );
}

export function ArrView({
  serverId,
  libraries = [],
  arrState,
  version = 0,
  canScan,
  activeTab,
  onTabChange,
  onOpenSettings,
  onRefreshStatus,
  toast,
}: {
  serverId: string;
  libraries?: LibrarySummary[];
  arrState?: ArrStateSummary;
  version?: number;
  canScan: boolean;
  activeTab: ArrTab;
  onTabChange: (tab: ArrTab) => void;
  onOpenSettings?: () => void;
  onRefreshStatus: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  const [counts, setCounts] = useState<ArrCounts | null>(
    arrState?.counts || null,
  );
  const [rev, setRev] = useState(0);

  useEffect(() => {
    let live = true;
    void serverApi<ArrCounts>(serverId, "/arr/counts")
      .then((res) => {
        if (live) setCounts(res);
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [serverId, version, rev, activeTab]);

  const instances = (arrState?.instances || []).map((i) => i.name);

  const badgeCount = (tab: ArrTab) => {
    if (!counts) return "—";
    switch (tab) {
      case "missing":
        return fmtNum(counts.missing);
      case "upgrades":
        return fmtNum(counts.cutoff_unmet);
      case "cleaner":
        return fmtNum(counts.queue_total);
      case "history":
        return fmtNum(counts.actions);
    }
  };

  return (
    <div className="page-view unified-page">
      {!arrState?.enabled && !arrState?.demo && (
        <div className="card" style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}>
          <span className="small muted">{t("arr.configure_prompt")}</span>
          {onOpenSettings && (
            <button type="button" className="btn btn-sm btn-primary" onClick={onOpenSettings}>
              {t("arr.open_settings")}
            </button>
          )}
        </div>
      )}
      <div className="tab-bar" role="tablist" aria-label={t("nav.arr")}>
        {(["missing", "upgrades", "cleaner", "history"] as const).map((tab) => (
          <button
            type="button"
            role="tab"
            key={tab}
            aria-selected={activeTab === tab}
            className={`tab-btn ${activeTab === tab ? "active" : ""}`}
            onClick={() => onTabChange(tab)}
          >
            <span>{t(`arr.tab.${tab}`)}</span>
            <span
              className={`badge ${tab === "cleaner" && (counts?.strikes || 0) > 0 ? "st-paused" : "st-pending"}`}
            >
              {badgeCount(tab)}
            </span>
          </button>
        ))}
      </div>

      {activeTab === "missing" && (
        <ArrCatalogTable
          key="missing"
          serverId={serverId}
          mode="missing"
          libraries={libraries}
          instances={instances}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
      {activeTab === "upgrades" && (
        <ArrCatalogTable
          key="cutoff"
          serverId={serverId}
          mode="cutoff"
          libraries={libraries}
          instances={instances}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
      {activeTab === "cleaner" && (
        <ArrCleanerTable
          serverId={serverId}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
      {activeTab === "history" && (
        <ArrHistoryTable
          serverId={serverId}
          instances={instances}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
    </div>
  );
}
