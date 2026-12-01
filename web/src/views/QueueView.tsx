import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import {
  ArrowUpToLine,
  Check,
  Clock,
  Download,
  GripVertical,
  Loader2,
  RefreshCw,
  RotateCcw,
  ShieldBan,
  ShieldCheck,
  SkipForward,
  Trash2,
  X as XIcon,
} from "lucide-react";
import { formatItemTitle, serverApi, serverPath, useDebouncedValue } from "../api";
import { ConfirmModal, InfoPopover, PaginationBar, SelectMenu } from "../components/Controls";
import { DataTableHead, TableColumnMenu, moveEntry, sortBy, useTableLayout, useTableText, type TableFilter } from "../components/DataTable";
import { runItemSelectionAction, TableSelectionBar, useTableSelection } from "../components/TableSelection";
import { CAP_DEFS } from "../components/MediaExplorer";
import { useLocaleFormat } from "../utils/format";
import type { EventRow, HistoryRow, LibrarySummary, MediaItem, PendingArrTrigger } from "../types";

export type ActivityTab = "queue" | "history" | "blocklist" | "logs";

const canRetryHistory = (status: string) => ["exhausted", "retry", "incomplete"].includes(status);
const historySelectionRow = (row: Pick<HistoryRow, "id" | "item_key" | "status">) =>
  ({ id: String(row.id), key: row.item_key, retry: canRetryHistory(row.status) });

function sinceRangeToUnix(range: string): string {
  if (!range) return "";
  const now = Math.floor(Date.now() / 1000);
  switch (range) {
    case "1h":
      return String(now - 3600);
    case "24h":
      return String(now - 86400);
    case "7d":
      return String(now - 7 * 86400);
    case "30d":
      return String(now - 30 * 86400);
    default:
      return "";
  }
}

function formatDurationMs(ms?: number): string {
  if (!ms || ms <= 0) return "—";
  const secs = Math.max(1, Math.round(ms / 1000));
  if (secs < 60) return `${secs}s`;
  const m = Math.floor(secs / 60);
  const s = secs % 60;
  if (m < 60) return `${m}m ${String(s).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h ${String(m % 60).padStart(2, "0")}m`;
}

function formatClock(secs: number): string {
  const s = Math.max(0, Math.floor(secs));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const rem = s % 60;
  const pad = (x: number) => String(x).padStart(2, "0");
  return h > 0 ? `${pad(h)}:${pad(m)}:${pad(rem)}` : `${pad(m)}:${pad(rem)}`;
}

export function QueueView({
  serverId,
  libraries = [],
  catalogVersion = 0,
  canScan,
  activeTab,
  onTabChange,
  initialHistoryStatus = "",
  onConsumeHistoryStatus,
  currentItemStartedAt = 0,
  pendingTriggers = [],
  onConfirmSkip,
  toast,
}: {
  serverId: string;
  libraries?: LibrarySummary[];
  catalogVersion?: number;
  canScan: boolean;
  dateLocale: string;
  timeFormat?: string;
  activeTab: ActivityTab;
  onTabChange: (tab: ActivityTab) => void;
  initialHistoryStatus?: string;
  onConsumeHistoryStatus?: () => void;
  currentItemStartedAt?: number;
  pendingTriggers?: PendingArrTrigger[];
  onConfirmSkip: () => void;
  toast: (msg: string) => void;
}) {
  const { t } = useTranslation();
  const tab = activeTab;
  const setTab = onTabChange;

  const storageKey = `sweeparr_activity_${serverId}`;
  const loadStored = () => {
    try {
      return JSON.parse(sessionStorage.getItem(storageKey) || "{}") as Record<string, unknown>;
    } catch {
      return {};
    }
  };
  const stored = loadStored();

  // Queue tab state
  const [prio, setPrio] = useState<MediaItem[]>([]);
  const [auto, setAuto] = useState<MediaItem[]>([]);
  const [currentItem, setCurrentItem] = useState<MediaItem | null>(null);
  const [dragKey, setDragKey] = useState<string | null>(null);
  const [dragOverKey, setDragOverKey] = useState<string | null>(null);
  const [queueSearch, setQueueSearch] = useState(String(stored.queueSearch || ""));
  const [queueLibs, setQueueLibs] = useState<string[]>((stored.queueLibs as string[]) || []);
  const [queueStatuses, setQueueStatuses] = useState<string[]>((stored.queueStatuses as string[]) || []);
  const [queueCaps, setQueueCaps] = useState<string[]>((stored.queueCaps as string[]) || []);
  const [autoSort, setAutoSort] = useState(String(stored.autoSort || ""));

  // History tab state
  const [history, setHistory] = useState<HistoryRow[]>([]);
  const [histSearch, setHistSearch] = useState(String(stored.histSearch || ""));
  const debouncedHistSearch = useDebouncedValue(histSearch, 200);
  const [histLibs, setHistLibs] = useState<string[]>((stored.histLibs as string[]) || []);
  const [histStatuses, setHistStatuses] = useState<string[]>((stored.histStatuses as string[]) || []);
  const [histSince, setHistSince] = useState(String(stored.histSince || ""));
  const [histSort, setHistSort] = useState(String(stored.histSort || "finished_desc"));
  const [histPage, setHistPage] = useState(1);
  const [histPageSize, setHistPageSize] = useState(Number(stored.histPageSize) || 50);
  const [histAdded, setHistAdded] = useState<string[]>((stored.histAdded as string[]) || []);
  const [histMissing, setHistMissing] = useState<string[]>((stored.histMissing as string[]) || []);
  const [histTotal, setHistTotal] = useState(0);
  const [histTotalPages, setHistTotalPages] = useState(1);

  // Blocklist tab state
  const [blocklist, setBlocklist] = useState<MediaItem[]>([]);
  const [blockSearch, setBlockSearch] = useState(String(stored.blockSearch || ""));
  const debouncedBlockSearch = useDebouncedValue(blockSearch, 200);
  const [blockLibs, setBlockLibs] = useState<string[]>((stored.blockLibs as string[]) || []);
  const [blockCaps, setBlockCaps] = useState<string[]>((stored.blockCaps as string[]) || []);
  const [blockSince, setBlockSince] = useState(String(stored.blockSince || ""));
  const [blockSort, setBlockSort] = useState(String(stored.blockSort || "blocklisted_desc"));
  const [blockPage, setBlockPage] = useState(1);
  const [blockPageSize, setBlockPageSize] = useState(Number(stored.blockPageSize) || 50);
  const [blockTotal, setBlockTotal] = useState(0);
  const [blockTotalPages, setBlockTotalPages] = useState(1);

  // Logs tab state
  const [events, setEvents] = useState<EventRow[]>([]);
  const [logSearch, setLogSearch] = useState(String(stored.logSearch || ""));
  const debouncedLogSearch = useDebouncedValue(logSearch, 200);
  const [logLevels, setLogLevels] = useState<string[]>((stored.logLevels as string[]) || []);
  const [logCategories, setLogCategories] = useState<string[]>((stored.logCategories as string[]) || []);
  const [logSince, setLogSince] = useState(String(stored.logSince || ""));
  const [logSort, setLogSort] = useState(String(stored.logSort || "ts_desc"));
  const [logPage, setLogPage] = useState(1);
  const [logPageSize, setLogPageSize] = useState(Number(stored.logPageSize) || 50);
  const [logTotal, setLogTotal] = useState(0);
  const [logTotalPages, setLogTotalPages] = useState(1);

  // Confirmation modal state
  const [confirmAction, setConfirmAction] = useState<null | "clear_history" | "retry_all" | "clear_blocklist" | "clear_logs">(null);
  const [confirmBusy, setConfirmBusy] = useState(false);

  // Live elapsed timer for active scan or debouncing *arr triggers
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
  const needsTick = Boolean((currentItem && currentItemStartedAt) || pendingTriggers.length > 0);
  useEffect(() => {
    if (!needsTick) return;
    setNowSec(Math.floor(Date.now() / 1000));
    const iv = window.setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 1000);
    return () => window.clearInterval(iv);
  }, [needsTick]);

  // Consume deep-link status filter from Overview Scanner Engine stat pills
  useEffect(() => {
    if (!initialHistoryStatus) return;
    const mapped = initialHistoryStatus === "failed" ? ["exhausted"] : [initialHistoryStatus];
    setHistStatuses(mapped);
    setHistPage(1);
    onConsumeHistoryStatus?.();
  }, [initialHistoryStatus, onConsumeHistoryStatus]);

  // Persist filters across navigation
  useEffect(() => {
    try {
      sessionStorage.setItem(
        storageKey,
        JSON.stringify({
          queueSearch,
          queueLibs,
          queueStatuses,
          queueCaps,
          autoSort,
          histSearch,
          histLibs,
          histStatuses,

          histSince,
          histSort,
          histPageSize,
          histAdded,
          histMissing,
          blockSearch,
          blockLibs,
          blockCaps,
          blockSince,
          blockSort,
          blockPageSize,
          logSearch,
          logLevels,
          logCategories,
          logSince,
          logSort,
          logPageSize,
        })
      );
    } catch {
      // ignore storage errors
    }
  }, [
    storageKey,
    queueSearch,
    queueLibs,
    queueStatuses,
    queueCaps,
    autoSort,
    histSearch,
    histLibs,
    histStatuses,

    histSince,
    histSort,
    histPageSize,
    histAdded,
    histMissing,
    blockSearch,
    blockLibs,
    blockCaps,
    blockSince,
    blockSort,
    blockPageSize,
    logSearch,
    logLevels,
    logCategories,
    logSince,
    logSort,
    logPageSize,
  ]);

  const { fmtNum, fmtBytes, fmtDateTime } = useLocaleFormat();
  const fmtTime = (ts?: number) => (ts && ts > 0 ? fmtDateTime(ts) : "—");
  const sortedCapDefs = [...CAP_DEFS].sort((a, b) => t(a.labelKey).localeCompare(t(b.labelKey)));
  const timeRangeOptions = [
    { value: "", label: t("filter.time_all") },
    { value: "1h", label: t("filter.time_1h") },
    { value: "24h", label: t("filter.time_24h") },
    { value: "7d", label: t("filter.time_7d") },
    { value: "30d", label: t("filter.time_30d") },
  ];

  const queueText = useTableText();
  const historyText = useTableText(() => setHistPage(1));
  const blockText = useTableText(() => setBlockPage(1));
  const logText = useTableText(() => setLogPage(1));

  async function loadQueue() {
    const r = await serverApi<{
      prioritized: MediaItem[];
      automatic: MediaItem[];
      current_item: MediaItem | null;
    }>(serverId, "/queue?limit=60");
    setPrio(r.prioritized || []);
    setAuto(r.automatic || []);
    setCurrentItem(r.current_item || null);
  }

  const historyParams = () => new URLSearchParams({
    search: debouncedHistSearch,
    library: histLibs.join(","),
    status: histStatuses.filter((status) => status !== "error").join(","),
    info: histStatuses.includes("error") ? "error" : "",
    added_cap: histAdded.join(","),
    missing_cap: histMissing.join(","),
    since: sinceRangeToUnix(histSince),
    ...historyText.params(),
  });
  const blocklistParams = () => new URLSearchParams({
    search: debouncedBlockSearch,
    library: blockLibs.join(","),
    capability: blockCaps.join(","),
    since: sinceRangeToUnix(blockSince),
    ...blockText.params(),
  });

  const historySelection = useTableSelection({
    rows: history.map(historySelectionRow), total: histTotal,
    scope: JSON.stringify([serverId, histSearch, debouncedHistSearch, histSince, histLibs, histStatuses, histAdded, histMissing, historyText.values]),
    enabled: canScan && tab === "history",
    loadMatching: async () => {
      const p = historyParams();
      p.set("selection", "true");
      const result = await serverApi<{ items: Pick<HistoryRow, "id" | "item_key" | "status">[] }>(serverId, `/history?${p}`);
      return (result.items || []).map(historySelectionRow);
    },
    notify: toast,
  });
  const blockSelection = useTableSelection({
    rows: blocklist.map((item) => ({ id: item.key })), total: blockTotal,
    scope: JSON.stringify([serverId, blockSearch, debouncedBlockSearch, blockSince, blockLibs, blockCaps, blockText.values]),
    enabled: canScan && tab === "blocklist",
    loadMatching: async () => {
      const p = blocklistParams();
      p.set("selection", "true");
      const result = await serverApi<{ keys: string[] }>(serverId, `/blocklist?${p}`);
      return (result.keys || []).map((id) => ({ id }));
    },
    notify: toast,
  });
  const [selectionBusy, setSelectionBusy] = useState(false);
  const retryKeys = [...new Set([...historySelection.selected.values()].filter((row) => row.retry && row.key).map((row) => row.key))];

  async function runActivitySelection(action: "retry" | "skip" | "unskip") {
    const keys = action === "retry" ? retryKeys : action === "skip"
      ? [...new Set([...historySelection.selected.values()].map((row) => row.key).filter(Boolean))]
      : [...blockSelection.selected.keys()];
    if (!keys.length || selectionBusy) return;
    setSelectionBusy(true);
    try {
      await runItemSelectionAction(serverId, keys, action);
      if (action === "unskip") blockSelection.clear();
      else historySelection.clear();
    } catch (error) {
      if (error instanceof Error) toast(error.message);
    } finally {
      try {
        await Promise.all([loadQueue(), action === "unskip" ? loadBlocklist() : loadHistory()]);
      } finally {
        setSelectionBusy(false);
      }
    }
  }

  async function loadHistory() {
    const p = historyParams();
    p.set("page", String(histPage));
    p.set("page_size", String(histPageSize));
    p.set("sort", histSort);
    const r = await serverApi<{
      items: HistoryRow[];
      total: number;
      total_pages: number;
    }>(serverId, `/history?${p}`);
    setHistory(r.items || []);
    setHistTotal(r.total || 0);
    setHistTotalPages(r.total_pages || 1);
  }

  async function loadBlocklist() {
    const p = blocklistParams();
    p.set("page", String(blockPage));
    p.set("page_size", String(blockPageSize));
    p.set("sort", blockSort);
    const r = await serverApi<{
      items: MediaItem[];
      total: number;
      total_pages: number;
    }>(serverId, `/blocklist?${p}`);
    setBlocklist(r.items || []);
    setBlockTotal(r.total || 0);
    setBlockTotalPages(r.total_pages || 1);
  }

  async function loadLogs() {
    const p = new URLSearchParams({
      page: String(logPage),
      page_size: String(logPageSize),
      level: logLevels.join(","),
      category: logCategories.join(","),
      search: debouncedLogSearch,
      since: sinceRangeToUnix(logSince),
      sort: logSort,
      ...logText.params(),
    });
    const res = await serverApi<{ events: EventRow[]; total: number; total_pages: number }>(serverId, `/events?${p}`);
    setEvents(res.events || []);
    setLogTotal(res.total || 0);
    setLogTotalPages(res.total_pages || 1);
  }

  useEffect(() => {
    if (tab === "queue") void loadQueue();
  }, [serverId, catalogVersion, tab]);

  useEffect(() => {
    if (tab === "logs") void loadLogs();
  }, [serverId, catalogVersion, tab, debouncedLogSearch, logLevels, logCategories, logSince, logSort, logText.values, logPage, logPageSize]);

  useEffect(() => {
    if (tab === "history") void loadHistory();
  }, [serverId, catalogVersion, tab, debouncedHistSearch, histLibs, histStatuses, histAdded, histMissing, histSince, histSort, historyText.values, histPage, histPageSize]);

  useEffect(() => {
    if (tab === "blocklist") void loadBlocklist();
  }, [serverId, catalogVersion, tab, debouncedBlockSearch, blockLibs, blockCaps, blockSince, blockSort, blockText.values, blockPage, blockPageSize]);

  async function saveOrder(next: MediaItem[]) {
    setPrio(next);
    await serverApi(serverId, "/queue/reorder", "POST", { keys: next.map((x) => x.key) });
    toast("Updated queue order");
  }

  async function executeConfirmAction() {
    if (!confirmAction) return;
    setConfirmBusy(true);
    try {
      if (confirmAction === "clear_history") {
        await serverApi(serverId, "/history/clear", "POST");
        toast("Cleared scan history");
        historySelection.clear();
        setHistPage(1);
        await loadHistory();
      } else if (confirmAction === "retry_all") {
        const r = await serverApi<{ reset: number }>(serverId, "/control/reset-retries", "POST", {});
        toast(`Reset ${r.reset} failed/retry item(s)`);
        await Promise.all([loadHistory(), loadQueue()]);
      } else if (confirmAction === "clear_blocklist") {
        await serverApi(serverId, "/blocklist/clear", "POST");
        toast("Cleared blocklist");
        blockSelection.clear();
        setBlockPage(1);
        await loadBlocklist();
      } else if (confirmAction === "clear_logs") {
        await serverApi(serverId, "/events/clear", "POST");
        toast("Cleared logs");
        setLogPage(1);
        await loadLogs();
      }
      setConfirmAction(null);
    } finally {
      setConfirmBusy(false);
    }
  }

  const capLabel = (c: string) => {
    const k = `cap.${c}`;
    const tr = t(k);
    return tr === k ? c : tr;
  };

  const renderItemCapChips = (it: MediaItem, analyzing = false) => {
    const missingSet = new Set(it.missing || []);
    const libMeta = libraries.find((l) => l.title === it.library);
    const disabledSet = new Set(libMeta?.disabled_caps || []);
    const applicable = sortedCapDefs.filter(
      (c) => c.kinds.includes(it.kind || "movie") && !disabledSet.has(c.id)
    );
    if (!applicable.length) return <span className="muted">—</span>;
    return (
      <div className="cap-chip-list">
        {applicable.map((c) => {
          const isMissing = missingSet.has(c.id);
          const chipClass = isMissing ? (analyzing ? "cap-chip-scanning" : "cap-chip-miss") : "cap-chip-ok";
          return (
            <span
              key={c.id}
              className={`cap-chip ${chipClass}`}
              title={`${t(c.labelKey)}: ${isMissing ? (analyzing ? t("status.active") : t("cap.left")) : t("cap.done")}`}
            >
              {isMissing ? (
                analyzing ? <Loader2 size={10} aria-hidden="true" /> : <XIcon size={10} aria-hidden="true" />
              ) : (
                <Check size={10} aria-hidden="true" />
              )}
              <span>{t(c.labelKey)}</span>
            </span>
          );
        })}
      </div>
    );
  };

  const formatActor = (value?: string) => {
    const actor = (value || "").trim();
    return !actor || /^system(?:[\s:(-]+auto[)]?)?$/i.test(actor) ? t("queue.source_system") : actor;
  };

  const libOptions = libraries.map((l) => ({ value: l.title, label: l.title }));

  // Unified queue: single ordered list
  const unifiedQueue: (MediaItem & { queuePos: number })[] = [];
  const seenQueueKeys = new Set<string>();
  for (const it of [...prio, ...auto]) {
    if (seenQueueKeys.has(it.key)) continue;
    seenQueueKeys.add(it.key);
    unifiedQueue.push({ ...it, queuePos: unifiedQueue.length + 1 });
  }

  const qTokens = queueSearch.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const matchesQueueFilter = (it: MediaItem) => {
    if (queueLibs.length > 0 && !queueLibs.includes(it.library)) return false;
    if (queueStatuses.length && !queueStatuses.includes(it.status)) return false;
    if (queueCaps.length && !queueCaps.some((cap) => it.missing?.includes(cap))) return false;
    const title = queueText.values.title?.toLocaleLowerCase();
    const actor = queueText.values.actor?.toLocaleLowerCase();
    if (title && !formatItemTitle(it).toLocaleLowerCase().includes(title)) return false;
    if (actor && !formatActor(it.queued_by).toLocaleLowerCase().includes(actor)) return false;
    if (qTokens.length === 0) return true;
    const hay = `${formatItemTitle(it)} ${it.library} ${it.status} ${it.queued_by || ""} ${it.queued_reason || ""}`.toLowerCase();
    return qTokens.every((tok) => hay.includes(tok));
  };

  const visibleQueue = [...unifiedQueue.filter(matchesQueueFilter)].sort((a, b) => {
    switch (autoSort) {
      case "title_asc":
        return formatItemTitle(a).localeCompare(formatItemTitle(b));
      case "title_desc":
        return formatItemTitle(b).localeCompare(formatItemTitle(a));
      case "library_asc":
        return a.library.localeCompare(b.library);
      case "library_desc":
        return b.library.localeCompare(a.library);
      case "status_asc":
        return a.status.localeCompare(b.status);
      case "status_desc":
        return b.status.localeCompare(a.status);
      case "position_desc":
        return b.queuePos - a.queuePos;
      case "capability_asc":
        return (a.missing?.length || 0) - (b.missing?.length || 0);
      case "capability_desc":
        return (b.missing?.length || 0) - (a.missing?.length || 0);
      case "actor_asc":
        return formatActor(a.queued_by).localeCompare(formatActor(b.queued_by));
      case "actor_desc":
        return formatActor(b.queued_by).localeCompare(formatActor(a.queued_by));
      case "size_asc":
        return a.bytes - b.bytes;
      case "size_desc":
        return b.bytes - a.bytes;
      default:
        return a.queuePos - b.queuePos;
    }
  });

  const parseHistoryParts = (h: HistoryRow) => {
    const added = [...(h.added_caps || [])];
    const missing = [...(h.missing_caps || [])];
    const errors: string[] = [];
    const raw = (h.detail || "").trim();
    if (raw) {
      const segments = raw.split("|").map((s) => s.trim()).filter(Boolean);
      for (const seg of segments) {
        if (seg.toLowerCase().startsWith("added:")) {
          if (added.length === 0) {
            added.push(...seg.slice(6).split(",").map((c) => c.trim()).filter(Boolean));
          }
        } else if (seg.toLowerCase().startsWith("missing:")) {
          if (missing.length === 0) {
            missing.push(...seg.slice(8).split(",").map((c) => c.trim()).filter(Boolean));
          }
        } else if (seg.toLowerCase().startsWith("still missing capabilities after verification:")) {
          if (missing.length === 0) {
            missing.push(...seg.slice(seg.indexOf(":") + 1).split(",").map((c) => c.trim()).filter(Boolean));
          }
        } else if (seg.toLowerCase().startsWith("error:")) {
          errors.push(seg.slice(6).trim());
        } else if (seg.toLowerCase() !== "dry-run" && h.status !== "complete") {
          errors.push(seg);
        }
      }
    }
    return { added: [...new Set(added)], missing: [...new Set(missing)], errors: [...new Set(errors.filter(Boolean))] };
  };


  const historyExportUrl = (format: "csv" | "json") => {
    const p = historyParams();
    p.set("format", format);
    p.set("sort", histSort);
    return serverPath(serverId, `/history/export?${p}`);
  };

  const blocklistExportUrl = (format: "csv" | "json") => {
    const p = blocklistParams();
    p.set("format", format);
    p.set("sort", blockSort);
    return serverPath(serverId, `/blocklist/export?${p}`);
  };

  const logsExportUrl = (format: "csv" | "json") => {
    const p = new URLSearchParams({
      format,
      level: logLevels.join(","),
      category: logCategories.join(","),
      search: debouncedLogSearch,
      since: sinceRangeToUnix(logSince),
      sort: logSort,
      ...logText.params(),
    });
    return serverPath(serverId, `/events/export?${p}`);
  };

  const activeElapsed =
    currentItem && currentItemStartedAt > 0 ? formatClock(Math.max(0, nowSec - currentItemStartedAt)) : "";

  const confirmCopy = (() => {
    switch (confirmAction) {
      case "clear_history":
        return {
          title: t("confirm.clear_history_title"),
          message: t("confirm.clear_history_msg"),
          label: t("queue.clear_history"),
          danger: true,
        };
      case "retry_all":
        return {
          title: t("confirm.retry_all_title"),
          message: t("confirm.retry_all_msg"),
          label: t("queue.retry_all_failed"),
          danger: false,
        };
      case "clear_blocklist":
        return {
          title: t("confirm.clear_blocklist_title"),
          message: t("confirm.clear_blocklist_msg"),
          label: t("queue.clear_blocklist"),
          danger: true,
        };
      case "clear_logs":
        return {
          title: t("confirm.clear_logs_title"),
          message: t("confirm.clear_logs_msg"),
          label: t("logs.clear"),
          danger: true,
        };
      default:
        return { title: "", message: "", label: "", danger: true };
    }
  })();

  const filter = (options: TableFilter["options"], selected: string[], set: (next: string[]) => void, resetPage?: (page: number) => void): TableFilter => ({
    options, selected, onChange: (next) => { set(next); resetPage?.(1); },
  });
  const statusOptions = (values: string[]) => values.map((value) => ({ value, label: t(`status.${value}`) }));
  const capOptions = sortedCapDefs.map((cap) => ({ value: cap.id, label: t(cap.labelKey) }));
  const timeFilter = (value: string, set: (next: string) => void, resetPage: (page: number) => void): TableFilter => ({
    options: timeRangeOptions.filter((option) => option.value),
    selected: value ? [value] : [],
    single: true,
    onChange: ([next]) => { set(next ?? ""); resetPage(1); },
  });
  const historyLayout = useTableLayout("history", [
    ...(canScan ? [historySelection.column] : []),
    { id: "time", label: t("logs.col_time"), width: 130, tablet: true, sort: sortBy("finished", "desc"), filter: timeFilter(histSince, setHistSince, setHistPage) },
    { id: "title", label: t("explorer.col.title"), width: 170, mobile: true, sort: sortBy("title"), textFilter: historyText.filter("title") },
    { id: "library", label: t("explorer.col.library"), width: 100, tablet: true, sort: sortBy("library"),
      filter: filter(libOptions, histLibs, setHistLibs, setHistPage) },
    { id: "status", label: t("explorer.col.status"), width: 165, mobile: true, sort: sortBy("status"),
      filter: filter([...statusOptions(["complete", "retry", "exhausted"]), { value: "error", label: t("queue.info_error") }], histStatuses, setHistStatuses, setHistPage) },
    { id: "added", label: t("queue.col_added_caps"), width: 140, hidden: true, sort: sortBy("added"),
      filter: filter(capOptions, histAdded, setHistAdded, setHistPage) },
    { id: "missing", label: t("queue.col_missing_caps"), width: 140, mobile: true, sort: sortBy("missing"),
      filter: filter(capOptions, histMissing, setHistMissing, setHistPage) },
    { id: "duration", label: t("queue.col_duration"), width: 85, sort: sortBy("duration","desc") },
    { id: "size", label: t("explorer.col.size"), width: 75, hidden: true, sort: sortBy("size","desc") },
    { id: "source", label: t("table.actor"), width: 115, sort: sortBy("source"), textFilter: historyText.filter("actor") },
    ...(canScan ? [{ id: "actions", label: t("explorer.col.actions"), width: 140, tablet: true }] : []),
  ]);

  const queueLayout = useTableLayout("queue", [
    { id: "position", label: "#", width: 52, tablet: true, sort: sortBy("position") },
    { id: "title", label: t("explorer.col.title"), width: 190, mobile: true, sort: sortBy("title"), textFilter: queueText.filter("title") },
    { id: "library", label: t("explorer.col.library"), width: 105, tablet: true, sort: sortBy("library"),
      filter: filter(libOptions, queueLibs, setQueueLibs) },
    { id: "status", label: t("explorer.col.status"), width: 115, mobile: true, sort: sortBy("status"),
      filter: filter(statusOptions([...new Set(unifiedQueue.map((item) => item.status))].sort()), queueStatuses, setQueueStatuses) },
    { id: "capability", label: t("explorer.col.capabilities"), width: 180, tablet: true, sort: sortBy("capability"),
      filter: filter(capOptions, queueCaps, setQueueCaps) },
    { id: "actor", label: t("table.actor"), width: 105, sort: sortBy("actor"), textFilter: queueText.filter("actor") },
    { id: "size", label: t("explorer.col.size"), width: 80, sort: sortBy("size","desc") },
    ...(canScan ? [{ id: "actions", label: t("explorer.col.actions"), width: 180, tablet: true }] : []),
  ]);
  const blockLayout = useTableLayout("blocklist", [
    ...(canScan ? [blockSelection.column] : []),
    { id: "time", label: t("queue.col_blocklisted_at"), width: 130, tablet: true, sort: sortBy("blocklisted","desc"), filter: timeFilter(blockSince, setBlockSince, setBlockPage) },
    { id: "title", label: t("explorer.col.title"), width: 185, mobile: true, sort: sortBy("title"), textFilter: blockText.filter("title") },
    { id: "library", label: t("explorer.col.library"), width: 120, mobile: true, sort: sortBy("library"),
      filter: filter(libOptions, blockLibs, setBlockLibs, setBlockPage) },
    { id: "capability", label: t("explorer.col.capabilities"), width: 170, tablet: true, sort: sortBy("capability"),
      filter: filter(capOptions, blockCaps, setBlockCaps, setBlockPage) },
    { id: "actor", label: t("table.actor"), width: 115, sort: sortBy("actor"), textFilter: blockText.filter("actor") },
    ...(canScan ? [{ id: "actions", label: t("explorer.col.actions"), width: 120, tablet: true }] : []),
  ]);
  const logLayout = useTableLayout("logs", [
    { id: "time", label: t("logs.col_time"), width: 130, tablet: true, sort: sortBy("ts","desc"), filter: timeFilter(logSince, setLogSince, setLogPage) },
    { id: "level", label: t("logs.col_level"), width: 110, mobile: true, sort: sortBy("level"),
      filter: filter(["info","warning","error","debug"].map((value) => ({ value, label: value.toUpperCase() })), logLevels, setLogLevels, setLogPage) },
    { id: "category", label: t("logs.col_category"), width: 120, tablet: true, sort: sortBy("category"),
      filter: filter(["scan","sync","webhook","budget","control","config","auth","upload"].map((value) => ({ value, label: t(`logs.cat.${value}`) })), logCategories, setLogCategories, setLogPage) },
    { id: "actor", label: t("table.actor"), width: 115, sort: sortBy("actor"), textFilter: logText.filter("actor") },
    { id: "message", label: t("queue.col_info"), width: 340, mobile: true, sort: sortBy("message"), textFilter: logText.filter("message") },
  ]);

  const canDragQueue = canScan && queueLayout.canDrag && !queueText.active && qTokens.length === 0 && queueLibs.length === 0 && queueStatuses.length === 0 && queueCaps.length === 0 && autoSort === "";

  return (
    <div className="page-view unified-page">
      <div className="section-head-row">
        <div className="tab-bar" role="tablist" aria-label={t("nav.queue")}>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "queue"}
            className={`tab-btn ${tab === "queue" ? "active" : ""}`}
            onClick={() => setTab("queue")}
          >
            <span>{t("queue.tab_queue")}</span>
            <span className="badge st-queued">{fmtNum(unifiedQueue.length)}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "history"}
            className={`tab-btn ${tab === "history" ? "active" : ""}`}
            onClick={() => setTab("history")}
          >
            <span>{t("queue.tab_history")}</span>
            <span className="badge st-pending">{fmtNum(histTotal)}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "blocklist"}
            className={`tab-btn ${tab === "blocklist" ? "active" : ""}`}
            onClick={() => setTab("blocklist")}
          >
            <span>{t("queue.tab_blocklist")}</span>
            <span className="badge st-skipped">{fmtNum(blockTotal)}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "logs"}
            className={`tab-btn ${tab === "logs" ? "active" : ""}`}
            onClick={() => setTab("logs")}
          >
            <span>{t("nav.logs")}</span>
            <span className="badge st-pending">{fmtNum(logTotal)}</span>
          </button>
        </div>
      </div>

      {tab === "queue" && (
        <>
          {/* Currently Scanning */}
          <div className="card form-section">
            <div className="section-head-row">
              <div className="field-label-row">
                <h3>{t("queue.active_heading")}</h3>
                <InfoPopover title={t("queue.active_heading")} text={t("queue.active.tip")} />
              </div>
              {canScan && currentItem && (
                <button type="button" className="btn btn-sm btn-primary" onClick={onConfirmSkip}>
                  <SkipForward size={13} aria-hidden="true" />
                  <span>{t("overview.skip_current")}</span>
                </button>
              )}
            </div>
            {!currentItem ? (
              <div className="small muted">{t("queue.no_active")}</div>
            ) : (
              <div className="priority-row" style={{ borderColor: "var(--cyan)", background: "var(--cyan-soft)", flexDirection: "column", alignItems: "stretch", gap: 10 }}>
                <div className="section-head-row">
                  <div className="action-group" style={{ gap: 10 }}>
                    <span className="badge st-active">{t("status.active").toUpperCase()}</span>
                    <div>
                      <div className="strong">{formatItemTitle(currentItem)}</div>
                      <div className="small muted">
                        {currentItem.library} • {fmtBytes(currentItem.bytes)} • {formatActor(currentItem.queued_by)}
                      </div>
                    </div>
                  </div>
                  {activeElapsed && (
                    <span className="badge st-active tabular-nums">
                      <Clock size={12} aria-hidden="true" />
                      <span>{activeElapsed}</span>
                    </span>
                  )}
                </div>
                {renderItemCapChips(currentItem, true)}
              </div>
            )}
          </div>

          {/* Incoming *arr Auto-Scan Triggers (Season / Album Coalescing) */}
          {pendingTriggers.length > 0 && (
            <div className="card form-section">
              <div className="section-head-row">
                <div className="field-label-row">
                  <h3>{t("arr.pending_heading")} ({fmtNum(pendingTriggers.length)})</h3>
                  <InfoPopover title={t("arr.pending_heading")} text={t("arr.pending.tip")} />
                </div>
                {canScan && (
                  <button
                    type="button"
                    className="btn btn-sm btn-primary"
                    onClick={async () => {
                      await serverApi(serverId, "/arr-triggers/flush", "POST");
                      toast(t("arr.flushed_toast"));
                    }}
                  >
                    <RefreshCw size={13} aria-hidden="true" />
                    <span>{t("arr.flush_now")}</span>
                  </button>
                )}
              </div>
              {pendingTriggers.map((tr) => {
                const rem = Math.max(0, tr.fires_at - nowSec);
                return (
                  <div key={tr.id} className="priority-row">
                    <div className="action-group" style={{ gap: 8, flexWrap: "wrap" }}>
                      <span className="badge st-queued">{tr.source}</span>
                      <strong>{tr.library}</strong>
                      <span className="small muted">{tr.dir}</span>
                      <span className="badge st-pending">
                        {fmtNum(tr.file_count)} {tr.file_count === 1 ? t("arr.file_one") : t("arr.file_many")}
                      </span>
                    </div>
                    <span className={`badge tabular-nums ${tr.state === "debouncing" ? "st-paused" : "st-active"}`}>
                      {tr.state === "debouncing"
                        ? `${t("arr.state_debouncing")} ${formatClock(rem)}`
                        : tr.state === "refreshing_plex"
                          ? t("arr.state_refreshing")
                          : t("arr.state_syncing")}
                    </span>
                  </div>
                );
              })}
            </div>
          )}

          {/* Unified Queue */}
          <div className="card form-section">
            <div className="section-head-row">
              <div className="field-label-row">
                <h3>{t("queue.tab_queue")} ({fmtNum(visibleQueue.length)})</h3>
                <InfoPopover title={t("queue.tab_queue")} text={t("queue.list.tip")} />
              </div>
            </div>
            <div className="explorer-toolbar" style={{ marginBottom: 4 }}>
              <input
                type="search"
                aria-label={t("explorer.search_placeholder")}
                placeholder={t("explorer.search_placeholder")}
                value={queueSearch}
                onChange={(e) => setQueueSearch(e.target.value)}
              />
              <TableColumnMenu layout={queueLayout} />
              {(queueSearch !== "" || queueText.active || queueLibs.length > 0 || queueStatuses.length > 0 || queueCaps.length > 0 || autoSort !== "") && (
                <button
                  type="button"
                  className="btn btn-sm btn-ghost"
                  onClick={() => {
                    setQueueSearch("");
                    queueText.clear();
                    setQueueLibs([]);
                    setQueueStatuses([]);
                    setQueueCaps([]);
                    setAutoSort("");
                  }}
                >
                  {t("explorer.reset_filters")}
                </button>
              )}
            </div>
            <div className="table-wrap table-wrap-filters table-wrap-paged">
              <table className="media-table data-table">
                <DataTableHead layout={queueLayout} sort={autoSort} defaultSort="" onSort={setAutoSort} />
                <tbody>
                  {!visibleQueue.length ? (
                    <tr>
                      <td colSpan={queueLayout.visible.length} className="muted">
                        {t("queue.auto_empty")}
                      </td>
                    </tr>
                  ) : (
                    visibleQueue.map((it) => {
                      const fromIdx = dragKey ? unifiedQueue.findIndex((x) => x.key === dragKey) : -1;
                      const overIdx = dragOverKey === it.key ? unifiedQueue.findIndex((x) => x.key === it.key) : -1;
                      const dropClass =
                        dragKey && dragKey !== it.key && overIdx >= 0
                          ? fromIdx < overIdx
                            ? "drop-after"
                            : "drop-before"
                          : "";
                      return (
                        <tr
                          key={it.key}
                          draggable={canDragQueue}
                          className={`${dragKey === it.key ? "dragging" : ""} ${dropClass} ${canDragQueue ? "row-draggable" : ""}`}
                          onDragStart={(e) => {
                            setDragKey(it.key);
                            e.dataTransfer.effectAllowed = "move";
                            e.dataTransfer.setData("text/plain", it.key);
                          }}
                          onDragOver={(e) => {
                            if (!canDragQueue || !dragKey) return;
                            e.preventDefault();
                            e.dataTransfer.dropEffect = "move";
                            if (dragOverKey !== it.key) setDragOverKey(it.key);
                          }}
                          onDrop={(e) => {
                            e.preventDefault();
                            setDragOverKey(null);
                            if (!dragKey || dragKey === it.key) {
                              setDragKey(null);
                              return;
                            }
                            const from = unifiedQueue.findIndex((x) => x.key === dragKey);
                            const to = unifiedQueue.findIndex((x) => x.key === it.key);
                            if (from < 0 || to < 0) {
                              setDragKey(null);
                              return;
                            }
                            const next = moveEntry(unifiedQueue, unifiedQueue[from], unifiedQueue[to]);
                            setDragKey(null);
                            void saveOrder(next);
                          }}
                          onDragEnd={() => {
                            setDragKey(null);
                            setDragOverKey(null);
                          }}
                        >
                          {queueLayout.cells({
                            position: <td key="position" className="tabular-nums">
                              <span className="action-group" style={{ gap: 4 }}>
                                {canDragQueue && <GripVertical size={13} className="muted" aria-hidden="true" />}
                                <span>{fmtNum(it.queuePos)}</span>
                              </span>
                            </td>,
                            title: <td key="title" className="strong cell-ellipsis" title={formatItemTitle(it)}>
                              {formatItemTitle(it)}
                            </td>,
                            library: <td key="library" className="cell-ellipsis">{it.library}</td>,
                            status: <td key="status">
                              <span className={`badge st-${it.status}`}>{t(`status.${it.status}`)}</span>
                            </td>,
                            capability: <td key="capability">{renderItemCapChips(it)}</td>,
                            actor: <td key="actor" className="cell-ellipsis" title={formatActor(it.queued_by)}>
                              {formatActor(it.queued_by)}
                            </td>,
                            size: <td key="size" className="tabular-nums">{fmtBytes(it.bytes)}</td>,
                            actions: <td key="actions">
                              <div className="action-group">
                                {it.queuePos > 1 && (
                                  <button
                                    type="button"
                                    className="btn btn-xs btn-primary"
                                    title={t("queue.move_to_top")}
                                    onClick={async () => {
                                      await serverApi(serverId, "/queue/move-top", "POST", { key: it.key });
                                      toast(`Moved ${it.title} to top`);
                                      void loadQueue();
                                    }}
                                  >
                                    <ArrowUpToLine size={12} aria-hidden="true" />
                                    <span>{t("queue.move_to_top")}</span>
                                  </button>
                                )}
                                <button
                                  type="button"
                                  className="btn btn-xs btn-primary"
                                  onClick={async () => {
                                    await serverApi(serverId, "/items/skip", "POST", { key: it.key, skip: true });
                                    toast(`Blocklisted ${it.title}`);
                                    void loadQueue();
                                    void loadBlocklist();
                                  }}
                                >
                                  <ShieldBan size={12} aria-hidden="true" />
                                  <span>{t("explorer.skip")}</span>
                                </button>
                              </div>
                            </td>,
                          })}
                        </tr>
                      );
                    })
                  )}
                </tbody>
              </table>
            </div>
          </div>
        </>
      )}

      {tab === "history" && (
        <div className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("queue.history_heading", { count: fmtNum(histTotal) })}</h3>
              <InfoPopover title={t("queue.tab_history")} text={t("queue.history.tip")} />
            </div>
            {canScan && (
              <div className="action-group">
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  onClick={() => setConfirmAction("retry_all")}
                >
                  <RotateCcw size={13} aria-hidden="true" />
                  <span>{t("queue.retry_all_failed")}</span>
                </button>
                <button
                  type="button"
                  className="btn btn-sm btn-danger"
                  disabled={histTotal === 0}
                  onClick={() => setConfirmAction("clear_history")}
                >
                  <Trash2 size={13} aria-hidden="true" />
                  <span>{t("queue.clear_history")}</span>
                </button>
              </div>
            )}
          </div>
          <div className="explorer-toolbar" style={{ marginBottom: 4 }}>
            <input
              type="search"
              aria-label={t("explorer.search_placeholder")}
              placeholder={t("explorer.search_placeholder")}
              value={histSearch}
              onChange={(e) => {
                setHistSearch(e.target.value);
                setHistPage(1);
              }}
            />
            <div style={{ width: 150 }}>
              <SelectMenu
                compact
                ariaLabel={t("filter.time_range")}
                value={histSince}
                options={timeRangeOptions}
                onChange={(v) => {
                  setHistSince(v);
                  setHistPage(1);
                }}
              />
            </div>
            <div className="action-group">
              {(histSearch !== "" || historyText.active || histLibs.length > 0 || histStatuses.length > 0 || histAdded.length > 0 || histMissing.length > 0 || histSince !== "" || histSort !== "finished_desc") && (
                <button
                  type="button"
                  className="btn btn-sm btn-ghost"
                  onClick={() => {
                    setHistSearch("");
                    historyText.clear();
                    setHistLibs([]);
                    setHistStatuses([]);
                    setHistAdded([]);
                    setHistMissing([]);
                    setHistSince("");
                    setHistSort("finished_desc");
                    setHistPage(1);
                  }}
                >
                  {t("explorer.reset_filters")}
                </button>
              )}
              <a className="btn btn-sm btn-ghost" href="/uploads?history=1">{t("upload.history_link")}</a>
              <a className="btn btn-sm btn-ghost" href={historyExportUrl("csv")} style={{ textDecoration: "none" }}>
                <Download size={13} aria-hidden="true" />
                <span>CSV</span>
              </a>
              <a className="btn btn-sm btn-ghost" href={historyExportUrl("json")} style={{ textDecoration: "none" }}>
                <Download size={13} aria-hidden="true" />
                <span>JSON</span>
              </a>
              <TableColumnMenu layout={historyLayout} />
            </div>
          </div>
          <TableSelectionBar count={historySelection.selected.size} allMatching={historySelection.allMatching} clear={historySelection.clear}>
            <button type="button" className="btn btn-xs btn-primary" disabled={selectionBusy || !retryKeys.length} onClick={() => void runActivitySelection("retry")}>
              <RotateCcw size={12} aria-hidden="true" />
              <span>{t("explorer.retry_selected")}</span>
            </button>
            <button type="button" className="btn btn-xs" disabled={selectionBusy} onClick={() => void runActivitySelection("skip")}>
              <ShieldBan size={12} aria-hidden="true" />
              <span>{t("explorer.skip_selected")}</span>
            </button>
          </TableSelectionBar>
          <div className="table-wrap table-wrap-filters table-wrap-paged history-table-wrap">
            <table className="media-table data-table history-column-table">
              <DataTableHead layout={historyLayout} sort={histSort} defaultSort="finished_desc" onSort={(next) => { setHistSort(next); setHistPage(1); }} />
              <tbody>
                {!history.length ? (
                  <tr>
                    <td colSpan={historyLayout.visible.length} className="muted">
                      {t("queue.history_empty")}
                    </td>
                  </tr>
                ) : (
                  history.map((h) => {
                    const row = historySelectionRow(h);
                    const canRetry = row.retry;
                    const { added, missing, errors } = parseHistoryParts(h);
                    const cells: Record<string, ReactNode> = {
                      select: historySelection.cell(row, h.title),
                      time: <td className="tabular-nums" key="time">{fmtTime(h.finished_at)}</td>,
                      title: <td className="strong history-title-cell" title={h.title} key="title">{h.title}</td>,
                      library: <td className="cell-ellipsis" key="library">{h.library}</td>,
                      status: <td className="history-status-cell" key="status">
                        <div className="field-label-row">
                          <span className={`badge st-${h.status === "complete" ? "complete" : h.status === "retry" ? "retry" : "exhausted"}`}>
                            {t(`status.${h.status}`, { defaultValue: h.status })}
                          </span>
                          {errors.length > 0 && <InfoPopover title={t("queue.info_error")} text={errors.join("\n\n")} />}
                        </div>
                        {h.status === "retry" && (
                          <span className="scan-detail small muted">{errors[0] || t("queue.retry_missing")}</span>
                        )}
                      </td>,
                      added: <td key="added">
                        {added.length > 0 ? (
                          <div className="cap-chip-list">
                            {added.map((c) => (
                              <span key={`a-${c}`} className="cap-chip cap-chip-ok">
                                <Check size={10} aria-hidden="true" />
                                <span>{capLabel(c)}</span>
                              </span>
                            ))}
                          </div>
                        ) : (
                          <span className="muted small">{t("queue.none_added")}</span>
                        )}
                      </td>,
                      missing: <td key="missing">
                        {missing.length > 0 ? (
                          <div className="cap-chip-list">
                            {missing.map((c) => (
                              <span key={`m-${c}`} className="cap-chip cap-chip-miss">
                                <XIcon size={10} aria-hidden="true" />
                                <span>{capLabel(c)}</span>
                              </span>
                            ))}
                          </div>
                        ) : (
                          <span className="muted">—</span>
                        )}
                      </td>,
                      duration: <td className="tabular-nums" key="duration">{formatDurationMs(h.duration_ms)}</td>,
                      size: <td className="tabular-nums" key="size">{h.bytes ? fmtBytes(h.bytes) : "—"}</td>,
                      source: <td className="cell-ellipsis" title={formatActor(h.queued_by)} key="source">{formatActor(h.queued_by)}</td>,
                      actions: <td key="actions">
                        <div className="action-group" style={{ gap: 6 }}>
                          {canRetry && (
                            <button
                              type="button"
                              className="btn btn-xs btn-primary"
                              onClick={async () => {
                                await serverApi(serverId, "/control/reset-retries", "POST", { keys: [h.item_key] });
                                await serverApi(serverId, "/items/enqueue", "POST", { keys: [h.item_key], front: true });
                                toast(`Retrying ${h.title}`);
                                void loadQueue();
                              }}
                            >
                              <RotateCcw size={12} aria-hidden="true" />
                              <span>{t("explorer.retry")}</span>
                            </button>
                          )}
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            onClick={async () => {
                              await serverApi(serverId, "/items/skip", "POST", { key: h.item_key, skip: true });
                              toast(`Blocklisted ${h.title}`);
                              void loadBlocklist();
                              void loadQueue();
                            }}
                          >
                            <ShieldBan size={12} aria-hidden="true" />
                            <span>{t("explorer.skip")}</span>
                          </button>
                        </div>
                      </td>,
                    };
                    return <tr key={h.id} {...historySelection.rowProps(row)}>{historyLayout.cells(cells)}</tr>;
                  })
                )}
              </tbody>
            </table>
          </div>
          <PaginationBar
            page={histPage}
            totalPages={histTotalPages}
            pageSize={histPageSize}
            total={histTotal}
            unitLabel={t("pagination.items")}
            fmtNum={fmtNum}
            onPageChange={setHistPage}
            onPageSizeChange={setHistPageSize}
          />
        </div>
      )}

      {tab === "blocklist" && (
        <div className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("queue.blocklist_heading", { count: fmtNum(blockTotal) })}</h3>
              <InfoPopover title={t("queue.tab_blocklist")} text={t("queue.blocklist.tip")} />
            </div>
            {canScan && blockTotal > 0 && (
              <button
                type="button"
                className="btn btn-sm btn-danger"
                onClick={() => setConfirmAction("clear_blocklist")}
              >
                <Trash2 size={13} aria-hidden="true" />
                <span>{t("queue.clear_blocklist")}</span>
              </button>
            )}
          </div>
          <div className="explorer-toolbar" style={{ marginBottom: 4 }}>
            <input
              type="search"
              aria-label={t("explorer.search_placeholder")}
              placeholder={t("explorer.search_placeholder")}
              value={blockSearch}
              onChange={(e) => {
                setBlockSearch(e.target.value);
                setBlockPage(1);
              }}
            />
            <div style={{ width: 150 }}>
              <SelectMenu
                compact
                ariaLabel={t("filter.time_range")}
                value={blockSince}
                options={timeRangeOptions}
                onChange={(v) => {
                  setBlockSince(v);
                  setBlockPage(1);
                }}
              />
            </div>
            <div className="action-group">
              {(blockSearch !== "" || blockText.active || blockLibs.length > 0 || blockCaps.length > 0 || blockSince !== "" || blockSort !== "blocklisted_desc") && (
                <button
                  type="button"
                  className="btn btn-sm btn-ghost"
                  onClick={() => {
                    setBlockSearch("");
                    blockText.clear();
                    setBlockLibs([]);
                    setBlockCaps([]);
                    setBlockSince("");
                    setBlockSort("blocklisted_desc");
                    setBlockPage(1);
                  }}
                >
                  {t("explorer.reset_filters")}
                </button>
              )}
              <TableColumnMenu layout={blockLayout} />
              <a className="btn btn-sm btn-ghost" href={blocklistExportUrl("csv")} style={{ textDecoration: "none" }}>
                <Download size={13} aria-hidden="true" />
                <span>CSV</span>
              </a>
              <a className="btn btn-sm btn-ghost" href={blocklistExportUrl("json")} style={{ textDecoration: "none" }}>
                <Download size={13} aria-hidden="true" />
                <span>JSON</span>
              </a>
            </div>
          </div>
          <TableSelectionBar count={blockSelection.selected.size} allMatching={blockSelection.allMatching} clear={blockSelection.clear}>
            <button type="button" className="btn btn-xs btn-primary" disabled={selectionBusy} onClick={() => void runActivitySelection("unskip")}>
              <ShieldCheck size={12} aria-hidden="true" />
              <span>{t("explorer.unskip_selected")}</span>
            </button>
          </TableSelectionBar>
          <div className="table-wrap table-wrap-filters table-wrap-paged">
            <table className="media-table data-table">
              <DataTableHead layout={blockLayout} sort={blockSort} defaultSort="blocklisted_desc" onSort={(next) => { setBlockSort(next); setBlockPage(1); }} />
              <tbody>
                {!blocklist.length ? (
                  <tr>
                    <td colSpan={blockLayout.visible.length} className="muted">
                      {t("queue.blocklist_empty")}
                    </td>
                  </tr>
                ) : (
                  blocklist.map((it) => (
                    <tr key={it.key} {...blockSelection.rowProps({ id: it.key })}>
                      {blockLayout.cells({
                        select: blockSelection.cell({ id: it.key }, formatItemTitle(it)),
                        time: <td key="time" className="tabular-nums">{fmtTime(it.blocklisted_at || it.updated_at || it.added_at)}</td>,
                        title: <td key="title" className="strong cell-ellipsis" title={formatItemTitle(it)}>
                          {formatItemTitle(it)}
                        </td>,
                        library: <td key="library" className="cell-ellipsis">{it.library}</td>,
                        capability: <td key="capability">{renderItemCapChips(it)}</td>,
                        actor: <td key="actor" className="cell-ellipsis">{formatActor(it.blocklisted_by)}</td>,
                        actions: <td key="actions">
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            onClick={async () => {
                              await serverApi(serverId, "/items/skip", "POST", { key: it.key, skip: false });
                              toast(`Unblocked ${it.title}`);
                              void loadBlocklist();
                              void loadQueue();
                            }}
                          >
                            <ShieldCheck size={12} aria-hidden="true" />
                            <span>{t("explorer.unskip")}</span>
                          </button>
                        </td>,
                      })}
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </div>
          <PaginationBar
            page={blockPage}
            totalPages={blockTotalPages}
            pageSize={blockPageSize}
            total={blockTotal}
            unitLabel={t("pagination.items")}
            fmtNum={fmtNum}
            onPageChange={setBlockPage}
            onPageSizeChange={setBlockPageSize}
          />
        </div>
      )}

      {tab === "logs" && (
        <div className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("logs.entries_heading", { count: fmtNum(logTotal) })}</h3>
              <InfoPopover title={t("nav.logs")} text={t("logs.entries.tip")} />
            </div>
            <div className="action-group">
              <button type="button" className="btn btn-sm btn-primary" onClick={() => void loadLogs()}>
                <RefreshCw size={13} aria-hidden="true" />
                <span>{t("logs.refresh")}</span>
              </button>
              {canScan && logTotal > 0 && (
                <button
                  type="button"
                  className="btn btn-sm btn-danger"
                  onClick={() => setConfirmAction("clear_logs")}
                >
                  <Trash2 size={13} aria-hidden="true" />
                  <span>{t("logs.clear")}</span>
                </button>
              )}
            </div>
          </div>
          <div className="explorer-toolbar" style={{ marginBottom: 4 }}>
            <input
              type="search"
              aria-label={t("logs.search_placeholder")}
              placeholder={t("logs.search_placeholder")}
              value={logSearch}
              onChange={(e) => {
                setLogSearch(e.target.value);
                setLogPage(1);
              }}
            />
            <div style={{ width: 150 }}>
              <SelectMenu
                compact
                ariaLabel={t("filter.time_range")}
                value={logSince}
                options={timeRangeOptions}
                onChange={(v) => {
                  setLogSince(v);
                  setLogPage(1);
                }}
              />
            </div>
            <div className="action-group">
              {(logSearch !== "" || logText.active || logLevels.length > 0 || logCategories.length > 0 || logSince !== "" || logSort !== "ts_desc") && (
                <button
                  type="button"
                  className="btn btn-sm btn-ghost"
                  onClick={() => {
                    setLogSearch("");
                    logText.clear();
                    setLogLevels([]);
                    setLogCategories([]);
                    setLogSince("");
                    setLogSort("ts_desc");
                    setLogPage(1);
                  }}
                >
                  {t("explorer.reset_filters")}
                </button>
              )}
              <TableColumnMenu layout={logLayout} />
              <a className="btn btn-sm btn-ghost" href={logsExportUrl("csv")} style={{ textDecoration: "none" }}>
                <Download size={13} aria-hidden="true" />
                <span>CSV</span>
              </a>
              <a className="btn btn-sm btn-ghost" href={logsExportUrl("json")} style={{ textDecoration: "none" }}>
                <Download size={13} aria-hidden="true" />
                <span>JSON</span>
              </a>
            </div>
          </div>
          <div className="table-wrap table-wrap-filters table-wrap-paged">
            <table className="media-table data-table">
              <DataTableHead layout={logLayout} sort={logSort} defaultSort="ts_desc" onSort={(next) => { setLogSort(next); setLogPage(1); }} />
              <tbody>
                {!events.length ? (
                  <tr>
                    <td colSpan={logLayout.visible.length} className="muted">
                      {t("logs.no_events")}
                    </td>
                  </tr>
                ) : (
                  events.map((ev) => {
                    const lvlClass =
                      ev.level === "error" ? "st-exhausted" : ev.level === "warning" ? "st-paused" : "st-active";
                    return (
                      <tr key={ev.id}>
                        {logLayout.cells({
                          time: <td key="time" className="tabular-nums">{fmtTime(ev.ts)}</td>,
                          level: <td key="level">
                            <span className={`badge ${lvlClass}`}>{ev.level.toUpperCase()}</span>
                          </td>,
                          category: <td key="category">{ev.category}</td>,
                          actor: <td key="actor" className="cell-ellipsis">{formatActor(ev.username)}</td>,
                          message: <td key="message" style={{ wordBreak: "break-word" }}>{ev.message}</td>,
                        })}
                      </tr>
                    );
                  })
                )}
              </tbody>
            </table>
          </div>
          <PaginationBar
            page={logPage}
            totalPages={logTotalPages}
            pageSize={logPageSize}
            total={logTotal}
            unitLabel={t("pagination.events")}
            fmtNum={fmtNum}
            onPageChange={setLogPage}
            onPageSizeChange={setLogPageSize}
          />
        </div>
      )}

      <ConfirmModal
        open={confirmAction !== null}
        title={confirmCopy.title}
        message={confirmCopy.message}
        confirmLabel={confirmCopy.label}
        danger={confirmCopy.danger}
        busy={confirmBusy}
        onConfirm={() => void executeConfirmAction()}
        onCancel={() => setConfirmAction(null)}
      />
    </div>
  );
}
