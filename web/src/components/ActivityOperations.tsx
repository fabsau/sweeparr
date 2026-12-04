import { useTablePreference } from "../utils/tablePreferences";
import { useEffect, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  ArrowUpToLine,
  Check,
  GripVertical,
  RotateCcw,
  ShieldBan,
  SkipForward,
  Trash2,
  X,
} from "lucide-react";
import { useTranslation } from "react-i18next";
import {
  formatItemTitle,
  serverApi,
  serverPath,
  useDebouncedValue,
} from "../api";
import { ConfirmModal, InfoPopover, PaginationBar } from "./Controls";
import {
  DataTableHead,
  TableTools,
  moveEntry,
  sortBy,
  useTableLayout,
  useTableText,
} from "./DataTable";
import {
  runItemSelectionAction,
  TableSelectionBar,
  useTableSelection,
} from "./TableSelection";
import { CAP_DEFS } from "./MediaExplorer";
import { OperationStatus } from "./OperationStatus";
import type { ActivityRow, LibrarySummary, UploadState } from "../types";
import { useLocaleFormat } from "../utils/format";

const operations = ["analysis", "upload", "replication", "move", "whiteout"];
export function ActivityOperations({
  serverId,
  view,
  version,
  libraries,
  canScan,
  canManage,
  state,
  onSkip,
  toast,
  onChanged,
}: {
  serverId: string;
  view: "queue" | "history";
  version: number;
  libraries: LibrarySummary[];
  canScan: boolean;
  canManage: boolean;
  state?: UploadState;
  onSkip: () => void;
  toast: (message: string) => void;
  onChanged: () => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtBytes, fmtDateTime } = useLocaleFormat();
  const initial = new URLSearchParams(location.search);
  const deepLink = initial.has("operation") || initial.has("status");
  const [rows, setRows] = useState<ActivityRow[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useTablePreference(
    `${serverId}-${view}.page-size`,
    50,
  );
  const [search, setSearch] = useTablePreference(
    `${serverId}-${view}.search`,
    "",
    deepLink,
  );
  const debouncedSearch = useDebouncedValue(search, 200);
  const [sort, setSort] = useTablePreference(
    `${serverId}-${view}.sort`,
    "",
    deepLink,
  );
  const [since, setSince] = useTablePreference(
    `${serverId}-${view}.since`,
    "",
    deepLink,
  );
  const [status, setStatus] = useTablePreference<string[]>(
    `${serverId}-${view}.status`,
    initial.get("status")?.split(",").filter(Boolean) || [],
    deepLink,
  );
  const [operation, setOperation] = useTablePreference<string[]>(
    `${serverId}-${view}.operation`,
    initial.get("operation")?.split(",").filter(Boolean) || [],
    deepLink,
  );
  const [libs, setLibs] = useTablePreference<string[]>(
    `${serverId}-${view}.libraries`,
    [],
    deepLink,
  );
  const [caps, setCaps] = useTablePreference<string[]>(
    `${serverId}-${view}.capabilities`,
    [],
    deepLink,
  );
  const [confirmClear, setConfirmClear] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [revision, setRevision] = useState(0);
  const [drag, setDrag] = useState<string | null>(null);
  const [over, setOver] = useState<string | null>(null);
  const text = useTableText(() => setPage(1));
  const params = new URLSearchParams({
    view,
    search: debouncedSearch,
    status: status.join(","),
    operation: operation.join(","),
    library: libs.join(","),
    capability: caps.join(","),
    since,
    sort,
    ...text.params(),
  });
  const query = String(params);
  useEffect(() => {
    let live = true;
    const p = new URLSearchParams(query);
    p.set("page", String(page));
    p.set("page_size", String(pageSize));
    void serverApi<{ items: ActivityRow[]; total: number }>(
      serverId,
      `/activity/operations?${p}`,
    )
      .then((result) => {
        if (live) {
          setRows(result.items);
          setTotal(result.total);
          setError("");
        }
      })
      .catch((reason) => {
        if (live) setError((reason as Error).message);
      });
    return () => {
      live = false;
    };
  }, [serverId, query, page, pageSize, version, revision]);
  const selection = useTableSelection({
    rows,
    total,
    scope: serverId + query,
    enabled: canScan,
    notify: toast,
    loadMatching: async () => {
      const p = new URLSearchParams(query);
      p.set("selection", "true");
      return (
        await serverApi<{ items: ActivityRow[] }>(
          serverId,
          `/activity/operations?${p}`,
        )
      ).items;
    },
  });
  function refreshed() {
    setRevision((v) => v + 1);
    onChanged();
  }
  async function action(path: string, body?: object) {
    setBusy(true);
    try {
      await serverApi(serverId, path, "POST", body);
      toast(t("operation.updated"));
      refreshed();
      return true;
    } catch (reason) {
      toast((reason as Error).message);
      return false;
    } finally {
      setBusy(false);
    }
  }
  const canRetry = (row: ActivityRow) =>
    row.can_retry &&
    (row.operation === "analysis" || row.operation === "upload" || canManage);
  async function bulk(retry: boolean) {
    setBusy(true);
    try {
      const selected = [...selection.selected.values()];
      const analyses = [
        ...new Set(
          selected
            .filter(
              (row) =>
                row.operation === "analysis" && (!retry || row.can_retry),
            )
            .map((row) => row.item_key),
        ),
      ];
      if (analyses.length)
        await runItemSelectionAction(
          serverId,
          analyses,
          retry ? "retry" : "skip",
        );
      const transfers = retry
        ? selected.filter(
            (row) => row.operation !== "analysis" && canRetry(row),
          )
        : [];
      // Bound concurrent requests when a selection includes transfer jobs.
      let index = 0;
      const results = await Promise.allSettled(
        Array.from({ length: Math.min(3, transfers.length) }, async () => {
          while (index < transfers.length) {
            const row = transfers[index++];
            await serverApi(
              serverId,
              `/uploads/${row.record_id}/retry`,
              "POST",
            );
          }
        }),
      );
      const failure = results.find((result) => result.status === "rejected");
      if (failure?.status === "rejected") throw failure.reason;
      selection.clear();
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
  const capOptions = CAP_DEFS.map((cap) => ({
    value: cap.id,
    label: t(cap.labelKey),
  }));
  const table = useTableLayout(`activity-${view}`, [
    ...(canScan ? [selection.column] : []),
    ...(view === "queue"
      ? [{ id: "position", label: "#", width: 56, sort: sortBy("position") }]
      : []),
    {
      id: "time",
      label: t(view === "history" ? "logs.col_time" : "explorer.col.added"),
      width: 150,
      hidden: view === "queue",
      sort: sortBy("time", "desc"),
      time: {
        value: since,
        onChange: (value: string) => {
          setSince(value);
          setPage(1);
        },
      },
    },
    {
      id: "title",
      label: t("explorer.col.title"),
      width: 200,
      mobile: true,
      sort: sortBy("title"),
      textFilter: text.filter("title"),
    },
    {
      id: "operation",
      label: t("upload.operation"),
      width: 165,
      tablet: true,
      sort: sortBy("operation"),
      filter: filter(
        operations.map((value) => ({
          value,
          label: t(`operation.kind.${value}`),
        })),
        operation,
        setOperation,
      ),
    },
    {
      id: "library",
      label: t("explorer.col.library"),
      width: 140,
      hidden: true,
      sort: sortBy("library"),
      filter: filter(
        libraries.map((lib) => ({ value: lib.title, label: lib.title })),
        libs,
        setLibs,
      ),
    },
    {
      id: "status",
      label: t("explorer.col.status"),
      width: 134,
      mobile: true,
      sort: sortBy("status"),
      filter: filter(
        (view === "queue"
          ? ["waiting", "queued", "active", "retry"]
          : ["complete", "retry", "failed", "skipped"]
        ).map((value) => ({ value, label: t(`operation.status.${value}`) })),
        status,
        setStatus,
      ),
    },
    {
      id: "capability",
      label: t("explorer.col.capabilities"),
      width: 190,
      hidden: view === "queue",
      filter: filter(
        view === "history"
          ? capOptions.flatMap((cap) => [
              { value: `added:${cap.value}`, label: `+ ${cap.label}` },
              { value: `missing:${cap.value}`, label: `× ${cap.label}` },
            ])
          : capOptions,
        caps,
        setCaps,
      ),
    },
    {
      id: "actor",
      label: t("table.actor"),
      width: 135,
      hidden: true,
      sort: sortBy("actor"),
      textFilter: text.filter("actor"),
    },
    {
      id: "size",
      label: t("explorer.col.size"),
      width: 90,
      hidden: true,
      sort: sortBy("size", "desc"),
    },
    ...(canScan
      ? [
          {
            id: "actions",
            label: t("explorer.col.actions"),
            width: 140,
            tablet: true,
          },
        ]
      : []),
  ]);
  const activeFilters = Boolean(
    search ||
      since ||
      status.length ||
      operation.length ||
      libs.length ||
      caps.length ||
      text.active ||
      sort,
  );
  const manual = rows.filter(
    (row) =>
      row.operation === "analysis" &&
      row.priority > 0 &&
      row.status !== "active",
  );
  const canReorder =
    view === "queue" &&
    canScan &&
    !activeFilters &&
    page === 1 &&
    manual.length > 1;
  async function reorder(from: string, to: string) {
    const next = moveEntry(
      manual,
      manual.find((row) => row.id === from)!,
      manual.find((row) => row.id === to)!,
    );
    if (next.some((row) => !row)) return;
    await action("/queue/reorder", {
      keys: [
        ...rows.filter(
          (row) =>
            row.operation === "analysis" &&
            row.priority > 0 &&
            row.status === "active",
        ),
        ...next,
      ].map((row) => row.item_key),
    });
  }
  const title = (row: ActivityRow) =>
    row.operation === "analysis" ? formatItemTitle(row) : row.title;
  function rowActions(row: ActivityRow) {
    return (
      <div className="action-group">
        {row.operation === "analysis" &&
          view === "queue" &&
          row.status !== "active" && (
            <button
              type="button"
              className="btn btn-xs btn-primary"
              disabled={busy}
              title={t("queue.move_to_top")}
              aria-label={`${t("queue.prioritize")} · ${title(row)}`}
              onClick={() =>
                void action("/queue/move-top", { key: row.item_key })
              }
            >
              <ArrowUpToLine size={12} />
              <span>{t("queue.prioritize")}</span>
            </button>
          )}
        {row.operation === "analysis" && row.status === "active" && (
          <button type="button" className="btn btn-xs btn-primary" onClick={onSkip}>
            <SkipForward size={12} />
            {t("overview.skip_current")}
          </button>
        )}
        {canRetry(row) && (
          <button
            type="button"
            className="btn btn-xs btn-primary"
            disabled={busy}
            aria-label={`${t("explorer.retry")} · ${title(row)}`}
            onClick={() =>
              void action(
                row.operation === "analysis"
                  ? "/control/reset-retries"
                  : `/uploads/${row.record_id}/retry`,
                row.operation === "analysis"
                  ? { keys: [row.item_key] }
                  : undefined,
              )
            }
          >
            <RotateCcw size={12} />
            {t("explorer.retry")}
          </button>
        )}
        {row.operation === "analysis" && (
          <button
            type="button"
            className="btn btn-xs btn-primary"
            disabled={busy}
            aria-label={`${t("explorer.skip")} · ${title(row)}`}
            onClick={() =>
              void action("/items/skip", { key: row.item_key, skip: true })
            }
          >
            <ShieldBan size={12} />
            <span>{t("explorer.skip")}</span>
          </button>
        )}
      </div>
    );
  }
  return (
    <section
      className="card form-section"
      aria-label={t(view === "queue" ? "queue.tab_queue" : "queue.tab_history")}
    >
      <div className="section-head-row"><div className="field-label-row"><h3>{t(view==="history"?"queue.tab_history":"queue.tab_queue")}</h3><InfoPopover text={t(view==="history"?"operation.history_help":"queue.list.tip")}/></div>
        {view==="history" && canScan && <button type="button" className="btn btn-sm btn-danger" disabled={busy || !total} onClick={()=>setConfirmClear(true)}><Trash2 size={13}/>{t("queue.clear_history")}</button>}
      </div>
      <div className="explorer-toolbar">
        <input
          type="search"
          value={search}
          maxLength={256}
          aria-label={t("explorer.search_placeholder")}
          placeholder={t("explorer.search_placeholder")}
          onChange={(event) => {
            setSearch(event.target.value);
            setPage(1);
          }}
        />
        <TableTools
          layout={table}
          exportURL={(format) => {
            const p = new URLSearchParams(query);
            p.set("format", format);
            return serverPath(serverId, `/activity/operations/export?${p}`);
          }}
          reset={{
            active: activeFilters,
            onReset: () => {
              window.history.replaceState(
                window.history.state,
                "",
                window.location.pathname,
              );
              setSearch("");
              setSince("");
              setStatus([]);
              setOperation([]);
              setLibs([]);
              setCaps([]);
              text.clear();
              setSort("");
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
      <TableSelectionBar
        count={selection.selected.size}
        allMatching={selection.allMatching}
        clear={selection.clear}
      >
        <button
          type="button"
          className="btn btn-xs btn-primary"
          disabled={busy || ![...selection.selected.values()].some(canRetry)}
          onClick={() => void bulk(true)}
        >
          <RotateCcw size={12} />
          {t("explorer.retry_selected")}
        </button>
        <button
          type="button"
          className="btn btn-xs btn-primary"
          disabled={
            busy ||
            ![...selection.selected.values()].some(
              (row) => row.operation === "analysis",
            )
          }
          onClick={() => void bulk(false)}
        >
          <ShieldBan size={12} />
          {t("explorer.skip_selected")}
        </button>
      </TableSelectionBar>
      <div className="table-wrap table-wrap-filters table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={table}
            sort={sort}
            defaultSort=""
            onSort={(value) => {
              setSort(value);
              setPage(1);
            }}
          />
          <tbody>
            {rows.map((row) => {
              const draggable =
                canReorder &&
                table.canDrag &&
                row.priority > 0 &&
                row.status !== "active";
              const active =
                row.operation !== "analysis" &&
                state?.active?.id === row.record_id
                  ? state.active
                  : undefined;
              const pct = active?.total_bytes
                ? Math.min(
                    100,
                    Math.round((active.bytes * 100) / active.total_bytes),
                  )
                : undefined;
              const manualIndex = manual.findIndex(
                (item) => item.id === row.id,
              );
              return (
                <tr
                  key={row.id}
                  {...selection.rowProps(row)}
                  draggable={draggable}
                  className={`${selection.rowProps(row).className || ""} ${draggable ? "row-draggable" : ""} ${over === row.id ? "drop-before" : ""}`}
                  onDragStart={(event) => {
                    if (!draggable) return;
                    setDrag(row.id);
                    event.dataTransfer.effectAllowed = "move";
                    event.dataTransfer.setData("text/plain", row.id);
                  }}
                  onDragOver={(event) => {
                    if (drag && draggable) {
                      event.preventDefault();
                      setOver(row.id);
                    }
                  }}
                  onDragEnd={() => {
                    setDrag(null);
                    setOver(null);
                  }}
                  onDrop={(event) => {
                    if (drag && draggable) {
                      event.preventDefault();
                      void reorder(drag, row.id);
                    }
                    setDrag(null);
                    setOver(null);
                  }}
                >
                  {table.cells({
                    select: selection.cell(row, title(row)),
                    position: (
                      <td key="position">
                        <span className="field-label-row">
                          {draggable && <GripVertical size={12} />}{" "}
                          {row.priority || "—"}
                          {canReorder && manualIndex >= 0 && (
                            <span className="queue-order-buttons">
                              <button
                                type="button"
                                disabled={busy || manualIndex === 0}
                                aria-label={t("operation.move_up", {
                                  title: title(row),
                                })}
                                onClick={() =>
                                  void reorder(
                                    row.id,
                                    manual[manualIndex - 1].id,
                                  )
                                }
                              >
                                <ArrowUp size={12} />
                              </button>
                              <button
                                type="button"
                                disabled={
                                  busy || manualIndex === manual.length - 1
                                }
                                aria-label={t("operation.move_down", {
                                  title: title(row),
                                })}
                                onClick={() =>
                                  void reorder(
                                    row.id,
                                    manual[manualIndex + 1].id,
                                  )
                                }
                              >
                                <ArrowDown size={12} />
                              </button>
                            </span>
                          )}
                        </span>
                      </td>
                    ),
                    time: (
                      <td key="time" className="tabular-nums">
                        {row.time ? fmtDateTime(row.time) : "—"}
                      </td>
                    ),
                    title: (
                      <td key="title">
                        <strong className="activity-row-title">
                          {title(row)}
                        </strong>
                        <span className="activity-row-stage">
                          {table.visible.some((col) => col.id === "operation")
                            ? row.library
                            : t(`operation.kind.${row.operation}`)}
                        </span>
                        {canScan &&
                          !table.visible.some(
                            (col) => col.id === "actions",
                          ) && (
                            <div className="activity-inline-actions">
                              {rowActions(row)}
                            </div>
                          )}
                      </td>
                    ),
                    operation: (
                      <td key="operation">
                        {t(`operation.kind.${row.operation}`)}
                      </td>
                    ),
                    library: <td key="library">{row.library || "—"}</td>,
                    status: (
                      <td key="status">
                        <div className="field-label-row">
                          <OperationStatus status={row.status} />
                          {row.detail && (
                            <InfoPopover
                              title={t("queue.col_info")}
                              text={row.detail}
                              warning={
                                row.status === "failed" ||
                                row.status === "retry"
                              }
                            />
                          )}
                        </div>
                        {row.status === "waiting" && (
                          <span className="activity-row-stage">
                            {t("operation.waiting_analysis")}
                          </span>
                        )}
                        {active && (
                          <div className="activity-progress">
                            <div
                              className="progress-track"
                              role="progressbar"
                              aria-label={t("upload.progress")}
                              aria-valuenow={pct}
                              aria-valuemin={0}
                              aria-valuemax={100}
                            >
                              <div
                                className="progress-fill progress-green"
                                style={{ width: `${pct ?? 100}%` }}
                              />
                            </div>
                            <span className="small muted">
                              {pct != null ? `${pct}% · ` : ""}
                              {fmtBytes(active.speed)}/s
                            </span>
                          </div>
                        )}
                        {row.status === "retry" && row.next_at > 0 && (
                          <span className="activity-row-stage">
                            {fmtDateTime(row.next_at)}
                          </span>
                        )}
                      </td>
                    ),
                    capability: (
                      <td key="capability">
                        <div className="cap-chip-list">
                          {row.operation !== "analysis" ? (
                            <span className="muted">—</span>
                          ) : (
                            <>
                              {row.added_caps.map((cap) => (
                                <span
                                  className="cap-chip cap-chip-ok"
                                  key={`add:${cap}`}
                                >
                                  <Check size={10} />+ {t(`cap.${cap}`)}
                                </span>
                              ))}
                              {[
                                ...new Set(
                                  (
                                    row.detail.match(
                                      /removed:\s*([^|]+)/i,
                                    )?.[1] || ""
                                  )
                                    .split(",")
                                    .map((cap) => cap.trim())
                                    .filter(Boolean),
                                ),
                              ].map((cap) => (
                                <span
                                  className="cap-chip cap-chip-removed"
                                  key={`removed:${cap}`}
                                >
                                  <X size={10} />− {t(`cap.${cap}`)}
                                </span>
                              ))}
                              {row.missing_caps.map((cap) => (
                                <span
                                  className="cap-chip cap-chip-miss"
                                  key={cap}
                                >
                                  <X size={10} />
                                  {t(`cap.${cap}`)}
                                </span>
                              ))}
                            </>
                          )}
                        </div>
                      </td>
                    ),
                    actor: (
                      <td key="actor">
                        {row.actor || t("queue.source_system")}
                      </td>
                    ),
                    size: <td key="size">{fmtBytes(row.bytes)}</td>,
                    actions: (
                      <td key="actions" className="table-action-cell">
                        {rowActions(row)}
                      </td>
                    ),
                  })}
                </tr>
              );
            })}
            {!rows.length && (
              <tr>
                <td className="muted" colSpan={table.visible.length}>
                  {t("operation.empty")}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      <ConfirmModal
        open={confirmClear}
        title={t("confirm.clear_history_title")}
        message={t("operation.clear_history_help")}
        confirmLabel={t("queue.clear_history")}
        danger
        busy={busy}
        onConfirm={() => {
          void action("/activity/history/clear").then((success) => {
            if (!success) return;
            setConfirmClear(false);
            setPage(1);
            selection.clear();
          });
        }}
        onCancel={() => setConfirmClear(false)}
      />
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
    </section>
  );
}
