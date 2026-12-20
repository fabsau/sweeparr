import { LoadingState } from "../components/LoadingState";
import { SectionHeader } from "../components/SectionHeader";
import { IncomingOperations } from "../components/IncomingOperations";
import { useTablePreference } from "../utils/tablePreferences";
import { useEffect, useState } from "react";
import { Check, RefreshCw, ShieldCheck, Trash2, X } from "lucide-react";
import { useTranslation } from "react-i18next";
import {
  formatItemTitle,
  serverApi,
  serverPath,
  useDebouncedValue,
} from "../api";
import {
  ConfirmModal,
  InfoPopover,
  PaginationBar,
} from "../components/Controls";
import { ActivityOperations } from "../components/ActivityOperations";
import {
  DataTableHead,
  TableTools,
  sortBy,
  useTableLayout,
  useTableText,
} from "../components/DataTable";
import {
  runItemSelectionAction,
  TableSelectionBar,
  useTableSelection,
} from "../components/TableSelection";
import { CAP_DEFS } from "../components/MediaExplorer";
import type {
  EventRow,
  LibrarySummary,
  MediaItem,
  UploadState,
  PendingArrTrigger,
} from "../types";
import { useLocaleFormat } from "../utils/format";

export type ActivityTab = "queue" | "history" | "blocklist" | "logs";

function ActivityRecords({
  serverId,
  view,
  version,
  libraries,
  canScan,
  toast,
  onChanged,
}: {
  serverId: string;
  view: "blocklist" | "logs";
  version: number;
  libraries: LibrarySummary[];
  canScan: boolean;
  toast: (message: string) => void;
  onChanged: () => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtDateTime } = useLocaleFormat();
  const logs = view === "logs";
  const [items, setItems] = useState<MediaItem[]>([]);
  const [events, setEvents] = useState<EventRow[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useTablePreference(
    `${serverId}-${view}.page-size`,
    50,
  );
  const [search, setSearch] = useTablePreference(
    `${serverId}-${view}.search`,
    "",
  );
  const debouncedSearch = useDebouncedValue(search, 200);
  const [since, setSince] = useTablePreference(`${serverId}-${view}.since`, "");
  const defaultSort = logs ? "ts_desc" : "blocklisted_desc";
  const [sort, setSort] = useTablePreference(
    `${serverId}-${view}.sort`,
    defaultSort,
  );
  const [library, setLibrary] = useTablePreference<string[]>(
    `${serverId}-${view}.library`,
    [],
  );
  const [capability, setCapability] = useTablePreference<string[]>(
    `${serverId}-${view}.capability`,
    [],
  );
  const [level, setLevel] = useTablePreference<string[]>(
    `${serverId}-${view}.level`,
    [],
  );
  const [category, setCategory] = useTablePreference<string[]>(
    `${serverId}-${view}.category`,
    [],
  );
  const [error, setError] = useState("");
  const [loaded,setLoaded] = useState(false);
  const [revision, setRevision] = useState(0);
  const [busy, setBusy] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const text = useTableText(() => setPage(1));
  const query = String(
    new URLSearchParams({
      search: debouncedSearch,
      since,
      sort,
      library: library.join(","),
      capability: capability.join(","),
      level: level.join(","),
      category: category.join(","),
      ...text.params(),
    }),
  );
  const endpoint = logs ? "/events" : "/blocklist";
  useEffect(() => {
    let live = true;
    void serverApi<{ items?: MediaItem[]; events?: EventRow[]; total: number }>(
      serverId,
      `${endpoint}?${query}&page=${page}&page_size=${pageSize}`,
    )
      .then((result) => {
        if (live) {
          setItems(result.items || []);
          setEvents(result.events || []);
          setTotal(result.total);
          setError("");
          setLoaded(true);
        }
      })
      .catch((reason) => {
        if (live) setError((reason as Error).message);
      });
    return () => {
      live = false;
    };
  }, [serverId, endpoint, query, page, pageSize, version, revision]);
  const selection = useTableSelection({
    rows: items.map((item) => ({ id: item.key })),
    total,
    scope: serverId + query,
    enabled: !logs && canScan,
    notify: toast,
    loadMatching: async () => {
      const result = await serverApi<{ keys: string[] }>(
        serverId,
        `/blocklist?${query}&selection=true`,
      );
      return result.keys.map((id) => ({ id }));
    },
  });
  function refreshed() {
    setRevision((v) => v + 1);
    onChanged();
  }
  async function unblock(keys: string[]) {
    setBusy(true);
    try {
      await runItemSelectionAction(serverId, keys, "unskip");
      selection.clear();
      toast(t("operation.updated"));
    } catch (reason) {
      toast((reason as Error).message);
    } finally {
      setBusy(false);
      refreshed();
    }
  }
  async function clear() {
    setBusy(true);
    try {
      await serverApi(serverId, `${endpoint}/clear`, "POST");
      setConfirm(false);
      selection.clear();
      setPage(1);
      toast(t("operation.updated"));
    } catch (reason) {
      toast((reason as Error).message);
    } finally {
      setBusy(false);
      refreshed();
    }
  }
  const filter = (
    values: { value: string; label: string }[],
    selected: string[],
    set: (value: string[]) => void,
  ) => ({
    options: values,
    selected,
    onChange: (value: string[]) => {
      set(value);
      setPage(1);
    },
  });
  const table = useTableLayout(view, [
    ...(!logs && canScan ? [selection.column] : []),
    {
      id: "time",
      label: t("logs.col_time"),
      width: 180,
      tablet: true,
      sort: sortBy(logs ? "ts" : "blocklisted", "desc"),
      time: {
        value: since,
        onChange: (value: string) => {
          setSince(value);
          setPage(1);
        },
      },
    },
    ...(logs
      ? [
          {
            id: "level",
            label: t("logs.col_level"),
            width: 140,
            mobile: true,
            sort: sortBy("level"),
            filter: filter(
              ["info", "warning", "error", "debug"].map((value) => ({
                value,
                label: value.toUpperCase(),
              })),
              level,
              setLevel,
            ),
          },
          {
            id: "category",
            label: t("logs.col_category"),
            width: 150,
            sort: sortBy("category"),
            filter: filter(
              [
                "scan",
                "sync",
                "webhook",
                "budget",
                "control",
                "config",
                "auth",
                "upload",
                "arr",
              ].map((value) => ({ value, label: t(`logs.cat.${value}`) })),
              category,
              setCategory,
            ),
          },
          {
            id: "message",
            label: t("queue.col_info"),
            width: 400,
            mobile: true,
            sort: sortBy("message"),
            textFilter: text.filter("message"),
          },
        ]
      : [
          {
            id: "title",
            label: t("explorer.col.title"),
            width: 240,
            mobile: true,
            sort: sortBy("title"),
            textFilter: text.filter("title"),
          },
          {
            id: "library",
            label: t("explorer.col.library"),
            width: 150,
            tablet: true,
            sort: sortBy("library"),
            filter: filter(
              libraries.map((lib) => ({ value: lib.title, label: lib.title })),
              library,
              setLibrary,
            ),
          },
          {
            id: "capability",
            label: t("explorer.col.capabilities"),
            width: 220,
            sort: sortBy("capability"),
            filter: filter(
              CAP_DEFS.map((cap) => ({
                value: cap.id,
                label: t(cap.labelKey),
              })),
              capability,
              setCapability,
            ),
          },
        ]),
    {
      id: "actor",
      label: t("table.actor"),
      width: 140,
      sort: sortBy("actor"),
      textFilter: text.filter("actor"),
    },
    ...(!logs && canScan
      ? [
          {
            id: "actions",
            label: t("explorer.col.actions"),
            width: 125,
            mobile: true,
          },
        ]
      : []),
  ]);
  const filtered = Boolean(
    search ||
      since ||
      sort !== defaultSort ||
      library.length ||
      capability.length ||
      level.length ||
      category.length ||
      text.active,
  );
  if (!loaded) return error ? <p className="err-banner" role="alert">{error}</p> : <LoadingState />;
  return (
    <section className="card form-section">
      <SectionHeader title={t(logs ? "nav.logs" : "queue.tab_blocklist")} help={t(logs ? "logs.entries.tip" : "queue.blocklist.tip")} actions={<>
          <button type="button" className="btn btn-sm" onClick={refreshed}>
            <RefreshCw size={13} />
            {t("logs.refresh")}
          </button>
          {canScan && (
            <button
              type="button"
              className="btn btn-sm btn-danger"
              disabled={!total || busy}
              onClick={() => setConfirm(true)}
            >
              <Trash2 size={13} />
              {t(logs ? "logs.clear" : "queue.clear_blocklist")}
            </button>
          )}
</>} />
      <div className="explorer-toolbar">
        <input
          type="search"
          value={search}
          maxLength={256}
          placeholder={t("explorer.search_placeholder")}
          aria-label={t("explorer.search_placeholder")}
          onChange={(event) => {
            setSearch(event.target.value);
            setPage(1);
          }}
        />
        <TableTools
          layout={table}
          exportURL={(format) =>
            serverPath(serverId, `${endpoint}/export?${query}&format=${format}`)
          }
          reset={{
            active: filtered,
            onReset: () => {
              setSearch("");
              setSince("");
              setSort(defaultSort);
              setLibrary([]);
              setCapability([]);
              setLevel([]);
              setCategory([]);
              text.clear();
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
      {!logs && (
        <TableSelectionBar
          count={selection.selected.size}
          allMatching={selection.allMatching}
          clear={selection.clear}
        >
          <button
            type="button"
            className="btn btn-xs btn-primary"
            disabled={busy}
            onClick={() => void unblock([...selection.selected.keys()])}
          >
            <ShieldCheck size={12} />
            {t("explorer.unskip_selected")}
          </button>
        </TableSelectionBar>
      )}
      <div className="table-wrap table-wrap-filters table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={table}
            sort={sort}
            defaultSort={defaultSort}
            onSort={(value) => {
              setSort(value);
              setPage(1);
            }}
          />
          <tbody>
            {logs
              ? events.map((event) => (
                  <tr key={event.id}>
                    {table.cells({
                      time: <td key="time">{fmtDateTime(event.ts)}</td>,
                      level: (
                        <td key="level">
                          <span
                            className={`badge st-${event.level === "error" ? "exhausted" : event.level === "warning" ? "paused" : "pending"}`}
                          >
                            {event.level.toUpperCase()}
                          </span>
                        </td>
                      ),
                      category: (
                        <td key="category">
                          {t(`logs.cat.${event.category}`, {
                            defaultValue: event.category,
                          })}
                        </td>
                      ),
                      actor: (
                        <td key="actor">
                          {event.username || t("queue.source_system")}
                        </td>
                      ),
                      message: <td key="message">{event.message}</td>,
                    })}
                  </tr>
                ))
              : items.map((item) => (
                  <tr key={item.key} {...selection.rowProps({ id: item.key })}>
                    {table.cells({
                      select: selection.cell(
                        { id: item.key },
                        formatItemTitle(item),
                      ),
                      time: (
                        <td key="time">
                          {fmtDateTime(
                            item.blocklisted_at || item.updated_at || 0,
                          )}
                        </td>
                      ),
                      title: (
                        <td key="title" className="strong">
                          {formatItemTitle(item)}
                        </td>
                      ),
                      library: <td key="library">{item.library}</td>,
                      capability: (
                        <td key="capability">
                          <div className="cap-chip-list">
                            {CAP_DEFS.filter((cap) =>
                              cap.kinds.includes(item.kind),
                            ).map((cap) => (
                              <span
                                className={`cap-chip cap-chip-${item.missing?.includes(cap.id) ? "miss" : "ok"}`}
                                key={cap.id}
                              >
                                {item.missing?.includes(cap.id) ? (
                                  <X size={10} />
                                ) : (
                                  <Check size={10} />
                                )}{" "}
                                {t(cap.labelKey)}
                              </span>
                            ))}
                          </div>
                        </td>
                      ),
                      actor: (
                        <td key="actor">
                          {item.blocklisted_by || t("queue.source_system")}
                        </td>
                      ),
                      actions: (
                        <td key="actions" className="table-action-cell">
                          <button
                            type="button"
                            className="btn btn-xs btn-primary"
                            disabled={busy}
                            onClick={() => void unblock([item.key])}
                          >
                            <ShieldCheck size={12} />
                            {t("explorer.unskip")}
                          </button>
                        </td>
                      ),
                    })}
                  </tr>
                ))}
            {!(logs ? events : items).length && (
              <tr>
                <td className="muted" colSpan={table.visible.length}>
                  {t(logs ? "logs.no_events" : "queue.blocklist_empty")}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      <PaginationBar
        page={page}
        total={total}
        pageSize={pageSize}
        totalPages={Math.max(1, Math.ceil(total / pageSize))}
        unitLabel={t("pagination.items", { count: total })}
        fmtNum={fmtNum}
        onPageChange={setPage}
        onPageSizeChange={(size) => {
          setPageSize(size);
          setPage(1);
        }}
      />
      <ConfirmModal
        open={confirm}
        title={t(
          logs ? "confirm.clear_logs_title" : "confirm.clear_blocklist_title",
        )}
        message={t(
          logs ? "confirm.clear_logs_msg" : "confirm.clear_blocklist_msg",
        )}
        confirmLabel={t(logs ? "logs.clear" : "queue.clear_blocklist")}
        danger
        busy={busy}
        onConfirm={() => void clear()}
        onCancel={() => setConfirm(false)}
      />
    </section>
  );
}

export function QueueView({
  serverId,
  libraries = [],
  catalogVersion = 0,
  version = 0,
  canScan,
  canManage,
  activeTab,
  onTabChange,
  uploadState,
  pendingTriggers = [],
  onConfirmSkip,
  toast,
}: {
  serverId: string;
  libraries?: LibrarySummary[];
  catalogVersion?: number;
  version?: number;
  canScan: boolean;
  canManage: boolean;
  activeTab: ActivityTab;
  onTabChange: (tab: ActivityTab) => void;
  uploadState?: UploadState;
  pendingTriggers?: PendingArrTrigger[];
  onConfirmSkip: () => void;
  toast: (message: string) => void;
}) {
  const { t } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  const [counts, setCounts] = useState<Record<ActivityTab, number> | null>(
    null,
  );
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    let live = true;
    void serverApi<Record<ActivityTab, number>>(serverId, "/activity/counts")
      .then((result) => {
        if (live) setCounts(result);
      })
      .catch((reason) => toast((reason as Error).message));
    return () => {
      live = false;
    };
  }, [serverId, catalogVersion, revision, activeTab]);
  return (
    <div className="page-view unified-page">
      <div className="tab-bar" role="tablist" aria-label={t("nav.queue")}>
        {(["queue", "history", "blocklist", "logs"] as const).map((tab) => (
          <button
            type="button"
            role="tab"
            key={tab}
            aria-selected={activeTab === tab}
            className={`tab-btn ${activeTab === tab ? "active" : ""}`}
            onClick={() => onTabChange(tab)}
          >
            <span>{t(tab === "logs" ? "nav.logs" : `queue.tab_${tab}`)}</span>
            <span className="badge st-pending">
              {counts ? fmtNum(counts[tab]) : "—"}
            </span>
          </button>
        ))}
      </div>
      {activeTab === "queue" && pendingTriggers.length > 0 && (
        <div className="card">
          <IncomingOperations
            triggers={pendingTriggers}
            serverId={serverId}
            canScan={canScan}
            toast={toast}
            onChanged={() => setRevision((v) => v + 1)}
          />
        </div>
      )}
      {activeTab === "queue" || activeTab === "history" ? (
        <ActivityOperations
          key={activeTab}
          serverId={serverId}
          view={activeTab}
          libraries={libraries}
          version={version + revision}
          canScan={canScan}
          canManage={canManage}
          state={uploadState}
          onSkip={onConfirmSkip}
          toast={toast}
          onChanged={() => setRevision((v) => v + 1)}
        />
      ) : (
        <ActivityRecords
          key={activeTab}
          serverId={serverId}
          view={activeTab}
          libraries={libraries}
          version={catalogVersion + revision}
          canScan={canScan}
          toast={toast}
          onChanged={() => setRevision((v) => v + 1)}
        />
      )}
    </div>
  );
}
