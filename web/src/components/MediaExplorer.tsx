import { LoadingState } from "./LoadingState";
import { ArrAvailabilityBadge, ArrScoreBadge } from "./ArrScoreBadge";
import { MediaTransferStatus } from "./MediaTransferStatus";
import { OperationStatus } from "./OperationStatus";
import { withFeedback } from "../utils/actions";
import { useEffect, useRef, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import {
  Check,
  Play,
  RotateCcw,
  ShieldBan,
  ShieldCheck,
  X as XIcon,
} from "lucide-react";
import {
  formatItemTitle,
  serverApi,
  serverPath,
  useDebouncedValue,
} from "../api";
import { useLocaleFormat } from "../utils/format";
import { stripControlChars } from "../utils/sanitize";
import { InfoPopover, PaginationBar } from "./Controls";
import { ScanFailurePopover } from "./ScanFailurePopover";
import {
  DataTableHead,
  TableTools,
  sortBy,
  useTableLayout,
  useTableText,
  type TableFilter,
} from "./DataTable";
import {
  runItemSelectionAction,
  TableSelectionBar,
  useTableSelection,
} from "./TableSelection";
import type { GroupRow, LibrarySummary, MediaItem } from "../types";

export const CAP_DEFS: {
  id: string;
  labelKey: string;
  tipKey: string;
  kinds: string[];
}[] = [
  {
    id: "ads",
    labelKey: "cap.ads",
    tipKey: "cap.ads.tip",
    kinds: ["movie", "episode"],
  },
  {
    id: "chapters",
    labelKey: "cap.chapters",
    tipKey: "cap.chapters.tip",
    kinds: ["movie", "episode"],
  },
  {
    id: "credits",
    labelKey: "cap.credits",
    tipKey: "cap.credits.tip",
    kinds: ["movie", "episode"],
  },
  {
    id: "deep_analysis",
    labelKey: "cap.deep_analysis",
    tipKey: "cap.deep_analysis.tip",
    kinds: ["movie", "episode"],
  },
  {
    id: "intro",
    labelKey: "cap.intro",
    tipKey: "cap.intro.tip",
    kinds: ["episode"],
  },
  {
    id: "loudness",
    labelKey: "cap.loudness",
    tipKey: "cap.loudness.tip",
    kinds: ["movie", "episode", "track"],
  },
  {
    id: "previews",
    labelKey: "cap.previews",
    tipKey: "cap.previews.tip",
    kinds: ["movie", "episode"],
  },
  {
    id: "sonic",
    labelKey: "cap.sonic",
    tipKey: "cap.sonic.tip",
    kinds: ["track"],
  },
  {
    id: "voice",
    labelKey: "cap.voice",
    tipKey: "cap.voice.tip",
    kinds: ["movie", "episode"],
  },
];

const STATUS_DEFS: { value: string; labelKey: string }[] = [
  { value: "active", labelKey: "status.active" },
  { value: "pending", labelKey: "status.pending" },
  { value: "retry", labelKey: "status.retry" },
  { value: "exhausted", labelKey: "status.exhausted" },
  { value: "skipped", labelKey: "status.skipped" },
  { value: "complete", labelKey: "status.complete" },
];

export function MediaExplorer({
  serverId,
  libraries,
  libraryCapabilities,
  catalogVersion,
  defaultPageSize,
  dateLocale,
  timeFormat = "24h",
  canScan,
  explorerRef,
  statusFilters,
  setStatusFilters,
  viewMode,
  setViewMode,
  fmtNum,
  onRefreshStatus,
  toast,
}: {
  serverId: string;
  libraries: LibrarySummary[];
  libraryCapabilities?: Record<string, string[]>;
  catalogVersion: number;
  defaultPageSize: number;
  dateLocale: string;
  timeFormat?: string;
  canScan: boolean;
  explorerRef: RefObject<HTMLElement | null>;
  statusFilters: string[];
  setStatusFilters: (next: string[]) => void;
  viewMode: "flat" | "grouped";
  setViewMode: (next: "flat" | "grouped") => void;
  fmtNum: (n: number) => string;
  onRefreshStatus: () => void;
  toast: (msg: string) => void;
}) {
  const { t } = useTranslation();
  const { fmtBytes } = useLocaleFormat();
  const storageKey = `sweeparr_explorer_${serverId}`;
  const loadStored = () => {
    try {
      return JSON.parse(sessionStorage.getItem(storageKey) || "{}") as {
        search?: string;
        libFilters?: string[];
        capFilters?: string[];
        arrFilters?: string[];
        sort?: string;
        pageSize?: number;
      };
    } catch {
      return {};
    }
  };
  const initialStored = loadStored();
  const [search, setSearch] = useState(initialStored.search || "");
  const debouncedSearch = useDebouncedValue(search, 200);
  const [libFilters, setLibFilters] = useState<string[]>(
    initialStored.libFilters || [],
  );
  const [capFilters, setCapFilters] = useState<string[]>(
    initialStored.capFilters || [],
  );
  const [arrFilters, setArrFilters] = useState<string[]>(
    initialStored.arrFilters || [],
  );
  const [addedSince, setAddedSince] = useState("");
  const [sort, setSort] = useState(initialStored.sort || "season_first");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(
    initialStored.pageSize || defaultPageSize || 50,
  );

  useEffect(() => {
    try {
      sessionStorage.setItem(
        storageKey,
        JSON.stringify({ search, libFilters, capFilters, arrFilters, sort, pageSize }),
      );
    } catch {
      // ignore storage errors
    }
  }, [storageKey, search, libFilters, capFilters, arrFilters, sort, pageSize]);
  const [items, setItems] = useState<MediaItem[]>([]);
  const [groups, setGroups] = useState<GroupRow[]>([]);
  const [total, setTotal] = useState(0);
  const [totalPages, setTotalPages] = useState(1);

  const statusParam = statusFilters.join(",");
  const libParam = libFilters.join(",");
  const capParam = capFilters.join(",");
  const arrParam = arrFilters.join(",");

  const sortedCapDefs = [...CAP_DEFS].sort((a, b) =>
    t(a.labelKey).localeCompare(t(b.labelKey)),
  );

  const columnText = useTableText(() => setPage(1));
  const textParams = columnText.params(viewMode === "flat" ? ["subtitle"] : []);

  const [loaded,setLoaded]=useState(false);
  const [loadError,setLoadError]=useState("");
  const requestVersion=useRef(0);
  async function loadExplorer() {
    const request=++requestVersion.current;
    const p = new URLSearchParams({
      search: debouncedSearch,
      status: statusParam,
      arr_status: arrParam,
      library: libParam,
      capability: capParam,
      added_since: addedSince,
      sort,
      ...textParams,
      page: String(page),
      page_size: String(pageSize),
    });
    if (viewMode === "grouped") {
      const res = await serverApi<{
        groups: GroupRow[];
        total: number;
        total_pages: number;
      }>(serverId, `/groups?${p}`);
      if(request!==requestVersion.current)return;
      setGroups(res.groups || []);
      setTotal(res.total || 0);
      setTotalPages(res.total_pages || 1);
    } else {
      const res = await serverApi<{
        items: MediaItem[];
        total: number;
        total_pages: number;
      }>(serverId, `/items?${p}`);
      if(request!==requestVersion.current)return;
      setItems(res.items || []);
      setTotal(res.total || 0);
      setTotalPages(res.total_pages || 1);
    }
    setLoaded(true);setLoadError("");
  }

  useEffect(() => {
    void loadExplorer().catch((reason:Error)=>setLoadError(reason.message));
    return ()=>{requestVersion.current++;};
  }, [
    serverId,
    viewMode,
    debouncedSearch,
    statusParam,
    arrParam,
    libParam,
    capParam,
    sort,
    page,
    pageSize,
    catalogVersion,
    columnText.values,
    addedSince,
  ]);

  function exportUrl(format: "csv" | "json") {
    const p = new URLSearchParams({
      format,
      search,
      status: statusParam,
      arr_status: arrParam,
      library: libParam,
      capability: capParam,
      added_since: addedSince,
      sort,
      ...textParams,
    });
    return serverPath(serverId, `/export?${p}`);
  }

  const formatDate = (ts?: number) => {
    if (!ts || ts <= 0) return "—";
    try {
      return new Date(ts * 1000).toLocaleDateString(dateLocale || "de-DE", {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
      });
    } catch {
      return "—";
    }
  };

  const formatDateTime = (ts?: number) => {
    if (!ts || ts <= 0) return "—";
    try {
      return new Date(ts * 1000).toLocaleString(dateLocale || "de-DE", {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: timeFormat === "12h",
      });
    } catch {
      return "—";
    }
  };

  const matchParams = new URLSearchParams({
    search: debouncedSearch,
    status: statusParam,
    arr_status: arrParam,
    library: libParam,
    capability: capParam,
    added_since: addedSince,
    ...textParams,
  });
  const selection = useTableSelection({
    rows: items.map((item) => ({ id: item.key })),
    total,
    scope: JSON.stringify([serverId, viewMode, search, String(matchParams)]),
    enabled: canScan && viewMode === "flat",
    loadMatching: async () => {
      const result = await serverApi<{ keys: string[] }>(
        serverId,
        `/items/keys?${matchParams}`,
      );
      return (result.keys || []).map((id) => ({ id }));
    },
    notify: toast,
  });

  const [selectionBusy, setSelectionBusy] = useState(false);
  async function runSelectionAction(action: "scan" | "skip") {
    if (selectionBusy) return;
    const keys = [...selection.selected.keys()];
    setSelectionBusy(true);
    try {
      await runItemSelectionAction(serverId, keys, action);
      selection.clear();
    } catch (error) {
      if (error instanceof Error) toast(error.message);
    } finally {
      try {
        await loadExplorer();
        onRefreshStatus();
      } finally {
        setSelectionBusy(false);
      }
    }
  }

  const setColumnSort = (next: string) => {
    setSort(next);
    setPage(1);
  };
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
  const titleColumn = {
    id: "title",
    label: t("explorer.col.title"),
    width: 220,
    mobile: true,
    sort: { asc: "alphabetical", desc: "alphabetical_desc" },
    textFilter: columnText.filter("title"),
  };
  const libraryColumn = {
    id: "library",
    label: t("explorer.col.library"),
    width: 110,
    tablet: true,
    sort: sortBy("library"),
    filter: filter(
      libraries.map((l) => ({ value: l.title, label: l.title })),
      libFilters,
      setLibFilters,
    ),
  };
  const sizeColumn = {
    id: "size",
    label: t("explorer.col.size"),
    width: 84,
    sort: {
      asc: "smallest_first",
      desc: "largest_first",
      first: "desc" as const,
    },
  };
  const actionColumn = {
    id: "actions",
    label: t("explorer.col.actions"),
    width: 140,
    tablet: true,
  };
  const statusFilter = filter(
    [
      ...STATUS_DEFS.map((s) => ({
        value: s.value,
        label: `${t("operation.analysis")} · ${t(s.labelKey)}`,
      })),
      ...[
        "waiting_scan",
        "queued",
        "uploading",
        "retry",
        "uploaded",
        "failed",
      ].map((value) => ({
        value: `transfer:${value}`,
        label: `${t("operation.kind.upload")} · ${t(`upload.status.${value}`)}`,
      })),
    ],
    statusFilters,
    setStatusFilters,
  );
  const capabilitiesFilter = filter(
    sortedCapDefs.map((cap) => ({ value: cap.id, label: t(cap.labelKey) })),
    capFilters,
    setCapFilters,
  );
  const arrFilter = filter(
    [
      { value: "present", label: t("arr.status.present") },
      { value: "missing", label: t("arr.status.missing") },
      { value: "downloading", label: t("arr.status.downloading") },
      { value: "cutoff_met", label: t("arr.cutoff.met") },
      { value: "cutoff_unmet", label: t("arr.cutoff.unmet") },
      { value: "unlinked", label: t("arr.score.unlinked") },
    ],
    arrFilters,
    setArrFilters,
  );
  const groupLayout = useTableLayout("catalog-groups", [
    titleColumn,
    {
      id: "season",
      label: t("explorer.col.season_album"),
      width: 155,
      tablet: true,
      sort: sortBy("sub"),
      textFilter: columnText.filter("subtitle"),
    },
    libraryColumn,
    {
      id: "progress",
      label: t("explorer.col.progress"),
      width: 140,
      mobile: true,
      sort: sortBy("progress", "desc"),
      filter: statusFilter,
    },
    sizeColumn,
    ...(canScan ? [actionColumn] : []),
  ]);
  const itemLayout = useTableLayout("catalog-items", [
    ...(canScan ? [selection.column] : []),
    titleColumn,
    libraryColumn,
    {
      id: "status",
      label: t("explorer.col.status"),
      width: 110,
      mobile: true,
      sort: sortBy("status"),
      filter: statusFilter,
    },
    {
      id: "availability",
      label: t("arr.col.availability"),
      width: 120,
      tablet: true,
      sort: sortBy("cutoff"),
      filter: arrFilter,
    },
    {
      id: "cf_score",
      label: t("arr.col.score_cutoff"),
      width: 155,
      tablet: true,
      sort: sortBy("score", "desc"),
      filter: arrFilter,
    },
    {
      id: "capability",
      label: t("explorer.col.capabilities"),
      width: 180,
      tablet: true,
      sort: sortBy("capability"),
      filter: capabilitiesFilter,
    },
    sizeColumn,
    {
      id: "added",
      label: t("explorer.col.added"),
      width: 110,
      time: {
        value: addedSince,
        onChange: (value: string) => {
          setAddedSince(value);
          setPage(1);
        },
      },
      sort: { asc: "oldest_first", desc: "newest_first", first: "desc" },
    },
    ...(canScan ? [actionColumn] : []),
  ]);

  if (!loaded) return loadError ? <p className="err-banner" role="alert">{loadError}</p> : <LoadingState />;
  return (
    <section className="card" ref={explorerRef} aria-label="Media Explorer">
      <div className="section-head-row catalog-view-controls">
        <div className="action-group">
          <button
            type="button"
            className={`btn btn-sm ${viewMode === "flat" ? "btn-primary" : ""}`}
            onClick={() => {
              setViewMode("flat");
              setPage(1);
            }}
          >
            {t("explorer.flat")}
          </button>
          <button
            type="button"
            className={`btn btn-sm ${viewMode === "grouped" ? "btn-primary" : ""}`}
            onClick={() => {
              setViewMode("grouped");
              setPage(1);
            }}
          >
            {t("explorer.grouped")}
          </button>
          <InfoPopover
            title={t("explorer.view_tip.title")}
            text={t("explorer.view_tip.text")}
          />
        </div>
      </div>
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
          layout={viewMode === "grouped" ? groupLayout : itemLayout}
          exportURL={exportUrl}
          reset={{
            active:
              Boolean(addedSince) ||
              libFilters.length > 0 ||
              statusFilters.length > 0 ||
              arrFilters.length > 0 ||
              capFilters.length > 0 ||
              columnText.active ||
              search !== "" ||
              sort !== "season_first",
            onReset: () => {
              setAddedSince("");
              setSearch("");
              columnText.clear();
              setLibFilters([]);
              setStatusFilters([]);
              setArrFilters([]);
              setCapFilters([]);
              setSort("season_first");
              setPage(1);
            },
          }}
        />
      </div>

      {canScan && viewMode === "flat" && (
        <TableSelectionBar
          count={selection.selected.size}
          allMatching={selection.allMatching}
          clear={selection.clear}
        >
          <button
            type="button"
            className="btn btn-xs btn-primary"
            disabled={selectionBusy}
            onClick={() => void runSelectionAction("scan")}
          >
            <Play size={12} aria-hidden="true" />
            <span>{t("explorer.scan_selected")}</span>
          </button>
          <button
            type="button"
            className="btn btn-xs"
            disabled={selectionBusy}
            onClick={() => void runSelectionAction("skip")}
          >
            <ShieldBan size={12} aria-hidden="true" />
            <span>{t("explorer.skip_selected")}</span>
          </button>
        </TableSelectionBar>
      )}

      <div className="table-wrap table-wrap-filters table-wrap-paged">
        {viewMode === "grouped" ? (
          <table className="media-table data-table">
            <caption className="sr-only">{t("explorer.grouped")}</caption>
            <DataTableHead
              layout={groupLayout}
              sort={sort}
              defaultSort="season_first"
              onSort={setColumnSort}
            />
            <tbody>
              {!groups.length ? (
                <tr>
                  <td colSpan={groupLayout.visible.length} className="muted">
                    {t("explorer.no_groups")}
                  </td>
                </tr>
              ) : (
                groups.map((g, idx) => (
                  <tr
                    key={`${g.library}:${g.group_title}:${g.sub_title}:${idx}`}
                  >
                    {groupLayout.cells({
                      title: (
                        <td key="title" className="strong cell-ellipsis">
                          {g.group_title}
                        </td>
                      ),
                      season: (
                        <td key="season" className="cell-ellipsis">
                          {g.sub_title || "—"}
                        </td>
                      ),
                      library: <td key="library">{g.library}</td>,
                      progress: (
                        <td key="progress" className="tabular-nums">
                          {fmtNum(g.complete)} / {fmtNum(g.total)} (
                          {fmtNum(g.remaining)} {t("cap.left")})
                          {g.arr && (
                            <div className="operation-status-detail" style={{ marginTop: 4 }}>
                              <span className={`badge ${g.arr.unmet > 0 ? "st-paused" : "st-complete"}`}>
                                {fmtNum(g.arr.cutoff_met)}/{fmtNum(g.arr.present)} {t("arr.cutoff.met")}
                              </span>
                            </div>
                          )}
                          {g.transfer && <MediaTransferStatus state={g.transfer} serverId={serverId} canScan={canScan} onChanged={()=>{void loadExplorer();onRefreshStatus();}}/>}
                        </td>
                      ),
                      size: (
                        <td key="size" className="tabular-nums">
                          {fmtBytes(g.bytes)}
                        </td>
                      ),
                      actions: (
                        <td key="actions" className="table-action-cell">
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            disabled={g.remaining === 0}
                            onClick={withFeedback(async () => {
                              const r = await serverApi<{ queued: number }>(
                                serverId,
                                "/items/enqueue-group",
                                "POST",
                                {
                                  library: g.library,
                                  grandparent_title: g.group_title,
                                  parent_title: g.sub_title,
                                },
                              );
                              toast(`Queued ${r.queued} item(s)`);
                              onRefreshStatus();
                            }, toast)}
                          >
                            {g.kind === "track"
                              ? t("explorer.add_album")
                              : g.kind === "movie"
                                ? t("explorer.scan")
                                : t("explorer.add_season")}
                          </button>
                        </td>
                      ),
                    })}
                  </tr>
                ))
              )}
            </tbody>
          </table>
        ) : (
          <table className="media-table data-table">
            <caption className="sr-only">{t("explorer.flat")}</caption>
            <DataTableHead
              layout={itemLayout}
              sort={sort}
              defaultSort="season_first"
              onSort={setColumnSort}
            />
            <tbody>
              {!items.length ? (
                <tr>
                  <td colSpan={itemLayout.visible.length} className="muted">
                    {t("explorer.no_items")}
                  </td>
                </tr>
              ) : (
                items.map((it) => {
                  const row = { id: it.key };
                  const statusKey = it.queued
                    ? "status.queued"
                    : `status.${it.status}`;
                  const missingSet = new Set(it.missing || []);
                  const libMeta = libraries.find((l) => l.title === it.library);
                  const disabledCapsSet = new Set(libMeta?.disabled_caps || []);
                  const configuredLibCaps = libraryCapabilities?.[it.library];
                  const applicableCaps = sortedCapDefs.filter((c) => {
                    if (!c.kinds.includes(it.kind || "movie")) return false;
                    if (disabledCapsSet.has(c.id)) return false;
                    if (
                      Array.isArray(configuredLibCaps) &&
                      !configuredLibCaps.includes(c.id)
                    )
                      return false;
                    return true;
                  });
                  const hasRetryInfo =
                    (it.status === "retry" || it.status === "exhausted") &&
                    (it.attempts > 0 || it.last_error);

                  const actions = (
                    <>
                      {it.status === "complete" ? (
                        <span className="small muted">—</span>
                      ) : it.status === "exhausted" ? (
                        <div className="action-group">
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            onClick={withFeedback(async () => {
                              await serverApi(
                                serverId,
                                "/control/reset-retries",
                                "POST",
                                { keys: [it.key] },
                              );
                              await serverApi(
                                serverId,
                                "/items/enqueue",
                                "POST",
                                { keys: [it.key], front: true },
                              );
                              toast(`Retrying ${it.title}`);
                              void loadExplorer();
                              onRefreshStatus();
                            }, toast)}
                          >
                            <RotateCcw size={12} aria-hidden="true" />
                            <span>{t("explorer.retry")}</span>
                          </button>
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            onClick={withFeedback(async () => {
                              await serverApi(serverId, "/items/skip", "POST", {
                                key: it.key,
                                skip: true,
                              });
                              toast(`Blocklisted ${it.title}`);
                              void loadExplorer();
                              onRefreshStatus();
                            }, toast)}
                          >
                            <ShieldBan size={12} aria-hidden="true" />
                            <span>{t("explorer.skip")}</span>
                          </button>
                        </div>
                      ) : (
                        <div className="action-group">
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            onClick={withFeedback(async () => {
                              await serverApi(
                                serverId,
                                "/items/enqueue",
                                "POST",
                                { keys: [it.key], front: true },
                              );
                              toast(`Queued ${it.title}`);
                              void loadExplorer();
                              onRefreshStatus();
                            }, toast)}
                          >
                            <Play size={12} aria-hidden="true" />
                            <span>{t("explorer.scan")}</span>
                          </button>
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            onClick={withFeedback(async () => {
                              await serverApi(serverId, "/items/skip", "POST", {
                                key: it.key,
                                skip: !it.skipped,
                              });
                              toast(
                                it.skipped
                                  ? `Unblocked ${it.title}`
                                  : `Blocklisted ${it.title}`,
                              );
                              void loadExplorer();
                              onRefreshStatus();
                            }, toast)}
                          >
                            {it.skipped ? (
                              <ShieldCheck size={12} aria-hidden="true" />
                            ) : (
                              <ShieldBan size={12} aria-hidden="true" />
                            )}
                            <span>
                              {it.skipped
                                ? t("explorer.unskip")
                                : t("explorer.skip")}
                            </span>
                          </button>
                        </div>
                      )}
                    </>
                  );
                  return (
                    <tr key={it.key} {...selection.rowProps(row)}>
                      {itemLayout.cells({
                        select: selection.cell(row, formatItemTitle(it)),
                        title: (
                          <td
                            key="title"
                            className="row-title-cell cell-ellipsis"
                          >
                            <div
                              className="strong cell-ellipsis"
                              title={formatItemTitle(it)}
                            >
                              {formatItemTitle(it)}
                            </div>
                            {canScan &&
                              !itemLayout.visible.some(
                                (col) => col.id === "actions",
                              ) && (
                                <div className="activity-inline-actions">
                                  {actions}
                                </div>
                              )}
                          </td>
                        ),
                        library: (
                          <td key="library" className="cell-ellipsis">
                            {it.library}
                          </td>
                        ),
                        status: (
                          <td key="status">
                            <div className="media-pipeline-status">
                              <div>
                                <span className="activity-row-stage">
                                  {t("operation.analysis")}
                                </span>
                                <div className="operation-status-detail">
                                  <OperationStatus status={it.status} />
                                  {it.status !== "complete" &&
                                    it.last_error && (
                                      <ScanFailurePopover
                                        serverId={serverId}
                                        itemKey={it.key}
                                        error={it.last_error}
                                        finishedAt={it.updated_at}
                                        nextRetryAt={it.next_retry_at}
                                      />
                                    )}
                                </div>
                              </div>
                              {it.transfer && (
                                <div>
                                  <span className="activity-row-stage">
                                    {t("operation.kind.upload")}
                                  </span>
                                  <MediaTransferStatus state={it.transfer} serverId={serverId} itemKey={it.key} canScan={canScan} onChanged={()=>{void loadExplorer();onRefreshStatus();}}/>
                                </div>
                              )}
                            </div>
                          </td>
                        ),
                        availability: (
                          <td key="availability">
                            <ArrAvailabilityBadge
                              hasFile={it.arr ? it.arr.has_file : true}
                              inQueue={it.arr?.in_queue}
                              monitored={it.arr?.monitored}
                              linked={Boolean(it.arr)}
                            />
                          </td>
                        ),
                        cf_score: (
                          <td key="cf_score">
                            <ArrScoreBadge info={it.arr} />
                          </td>
                        ),
                        capability: (
                          <td key="capability">
                            <div className="cap-chip-list">
                              {applicableCaps.map((c) => {
                                const isMissing = missingSet.has(c.id);
                                return (
                                  <span
                                    key={c.id}
                                    className={`cap-chip ${isMissing ? "cap-chip-miss" : "cap-chip-ok"}`}
                                    title={`${t(c.labelKey)}: ${isMissing ? t("cap.left") : t("cap.done")}`}
                                  >
                                    {isMissing ? (
                                      <XIcon size={10} aria-hidden="true" />
                                    ) : (
                                      <Check size={10} aria-hidden="true" />
                                    )}
                                    <span>{t(c.labelKey)}</span>
                                  </span>
                                );
                              })}
                            </div>
                          </td>
                        ),
                        size: (
                          <td key="size" className="tabular-nums">
                            {fmtBytes(it.bytes)}
                          </td>
                        ),
                        added: (
                          <td key="added" className="tabular-nums">
                            {formatDate(it.added_at)}
                          </td>
                        ),
                        actions: (
                          <td
                            key="actions"
                            className="table-action-cell"
                            onClick={(e) => e.stopPropagation()}
                          >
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
        )}
      </div>

      <PaginationBar
        page={page}
        totalPages={totalPages}
        pageSize={pageSize}
        total={total}
        unitLabel={t(
          viewMode === "grouped" ? "pagination.groups" : "pagination.items",
          { count: total },
        )}
        fmtNum={fmtNum}
        onPageChange={setPage}
        onPageSizeChange={setPageSize}
      />
    </section>
  );
}
