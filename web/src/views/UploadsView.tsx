import { useEffect, useState } from "react";
import { Pause, Play, RotateCcw } from "lucide-react";
import { useTranslation } from "react-i18next";
import { serverApi, serverPath } from "../api";
import { Checkbox, InfoPopover, PaginationBar, SelectMenu } from "../components/Controls";
import { DataTableHead, TableTools, sortBy, useTableLayout, useTableText } from "../components/DataTable";
import type { UploadJob, UploadState } from "../types";
import { useLocaleFormat } from "../utils/format";

const statuses = ["waiting_scan", "queued", "uploading", "retry", "uploaded", "failed"];
const operationKinds = ["upload", "replication", "whiteout"];
const badgeClass: Record<string, string> = {
  waiting_scan: "pending", queued: "queued", uploading: "active", retry: "retry", uploaded: "complete", failed: "exhausted",
};

export function UploadsView({ serverId, state, version, canScan, canManage, toast }: {
  serverId: string;
  state?: UploadState;
  version?: number;
  canScan: boolean;
  canManage: boolean;
  toast: (message: string) => void;
}) {
  const { t } = useTranslation();
  const { fmtBytes, fmtDateTime, fmtNum } = useLocaleFormat();
  const [jobs, setJobs] = useState<UploadJob[]>([]);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(25);
  const [total, setTotal] = useState(0);
  const [sort, setSort] = useState("created_desc");
  const [status, setStatus] = useState<string[]>([]);
  const [kinds, setKinds] = useState<string[]>([]);
  const [section, setSection] = useState<"uploader" | "syncer">("uploader");
  const [since, setSince] = useState("");
  const applicableKinds = section === "uploader" ? ["upload"] : operationKinds.filter((kind) => kind !== "upload");
  const [maintenance, setMaintenance] = useState<string[]>([]);
  const [task, setTask] = useState("");
  const [history, setHistory] = useState(() => new URLSearchParams(location.search).get("history") === "1");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const textFilter = useTableText(() => setPage(1));
  const table = useTableLayout("uploads", [
    { id: "title", label: t("explorer.col.title"), width: 180, mobile: true, sort: sortBy("title"), textFilter: textFilter.filter("title") },
    { id: "status", label: t("explorer.col.status"), width: 150, mobile: true, sort: sortBy("status"),
      filter: { selected: status, options: statuses.map((value) => ({ value, label: t(`upload.status.${value}`) })),
        onChange: (value) => { setStatus(value); setPage(1); } } },
    { id: "kind", label: t("upload.operation"), width: 130, tablet: true, sort: sortBy("kind"),
      filter: { selected: kinds, options: applicableKinds.map((value) => ({ value, label: t(`upload.kind.${value}`) })),
        onChange: (value) => { setKinds(value); setPage(1); } } },
    { id: "path", label: t("upload.path"), width: 190, sort: sortBy("path"), textFilter: textFilter.filter("path") },
    { id: "size", label: t("explorer.col.size"), width: 90, tablet: true, sort: sortBy("size", "desc") },
    { id: "created", label: t("upload.received"), width: 145, sort: sortBy("created", "desc") },
    { id: "finished", label: t("upload.finished"), width: 145, tablet: true, sort: sortBy("finished", "desc") },
    ...(canScan ? [{ id: "actions", label: t("explorer.col.actions"), width: 95, tablet: true }] : []),
  ]);

  const seconds = { "1h": 3600, "24h": 86400, "7d": 604800, "30d": 2592000 }[since];
  const queryParams = new URLSearchParams({
    ...textFilter.params(), page: String(page), page_size: String(pageSize),
    sort, status: status.join(","), kind: (kinds.length ? kinds : applicableKinds).join(","), finished: String(history),
    since: seconds ? String(Math.floor(Date.now() / 1000 / 60) * 60 - seconds) : "",
  });
  const query = queryParams.toString();
  const exportURL = (format: "csv" | "json") => {
    const params = new URLSearchParams(queryParams);
    params.set("format", format);
    return serverPath(serverId, `/uploads/export?${params}`);
  };

  useEffect(() => {
    let current = true;
    void serverApi<{items: UploadJob[]; total: number}>(serverId, `/uploads?${query}`).then((result) => {
      if (!current) return;
      setJobs(result.items);
      setTotal(result.total);
      setError("");
    }).catch((failure: Error) => {
      if (current) setError(failure.message);
    });
    return () => { current = false; };
  }, [serverId, query, version, busy]);

  useEffect(() => {
    if (!canManage || !(state?.enabled || state?.demo)) return;
    let current = true;
    void serverApi<{ names: string[] }>(serverId, "/uploads/maintenance").then(({ names }) => {
      if (current) setMaintenance(names);
    }).catch((failure: Error) => {
      if (current) toast(failure.message);
    });
    return () => { current = false; };
  }, [serverId, canManage, state?.enabled, state?.demo]);

  async function queueMaintenance() {
    if (!task) return;
    setBusy(true);
    try {
      await serverApi(serverId, `/uploads/maintenance/${encodeURIComponent(task)}`, "POST");
      setTask("");
    } catch (failure) {
      if (failure instanceof Error) toast(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function retry(id: number) {
    setBusy(true);
    try {
      await serverApi(serverId, `/uploads/${id}/retry`, "POST");
    } catch (failure) {
      if (failure instanceof Error) toast(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function queueBacklog() {
    setBusy(true);
    try {
      await serverApi(serverId, "/uploads/backlog", "POST");
    } catch (failure) {
      if (failure instanceof Error) toast(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function togglePause() {
    setBusy(true);
    try {
      await serverApi(serverId, "/uploads/pause", "POST", { paused: !state?.paused });
    } catch (failure) {
      if (failure instanceof Error) toast(failure.message);
    } finally {
      setBusy(false);
    }
  }

  const actionsVisible = table.visible.some(({ id }) => id === "actions");
  function retryAction(job: UploadJob, compact = false) {
    if (!canScan || (job.kind !== "upload" && !canManage) || (!state?.enabled && !state?.demo) || !["failed", "retry"].includes(job.status)) return null;
    return (
      <button type="button" className="btn btn-xs" title={t("explorer.retry")} aria-label={t("explorer.retry")}
        disabled={busy || !job.can_retry} onClick={() => void retry(job.id)}>
        <RotateCcw size={12} aria-hidden="true" />{!compact && t("explorer.retry")}
      </button>
    );
  }

  return (
    <div className="page-view unified-page">
      <section className="card form-section">
        <div className="section-head-row">
          <div className="field-label-row">
            <h3>{t("nav.uploads")}</h3>
            <InfoPopover title={t("nav.uploads")} text={t("upload.help")} />
          </div>
          <div className="action-group">
            {canScan && (state?.enabled || state?.demo) && (
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void togglePause()}>
                {state.paused ? <Play size={14} aria-hidden="true" /> : <Pause size={14} aria-hidden="true" />}
                {t(state.paused ? "upload.resume" : "upload.pause")}
              </button>
            )}
            {canManage && state?.enabled && !state.demo && (
              <button type="button" className="btn btn-sm" disabled={busy || state.backfill} onClick={() => void queueBacklog()}>
                {t(state.backfill ? "upload.backlog_running" : "upload.backlog")}
              </button>
            )}
          </div>
        </div>
        <div className="section-head-row">
          <div className="tab-bar" role="tablist" aria-label={t("transfers.heading")}>
            {(["uploader", "syncer"] as const).map((pane) => <button key={pane} type="button" role="tab"
              aria-selected={section === pane} className={`tab-btn ${section === pane ? "active" : ""}`}
              onClick={() => { setSection(pane); setKinds([]); setStatus([]); setPage(1); }}>
              {t(`transfers.${pane}`)}
            </button>)}
          </div>
          {canManage && <a className="btn btn-sm" href="/settings/transfers">{t("nav.settings")}</a>}
        </div>
        <div className="section-head-row">
          <Checkbox checked={history} label={t("upload.history")} onChange={(value) => { setHistory(value); setPage(1); }} />
          <TableTools layout={table} exportURL={exportURL}
            time={{ value: since, onChange: (value) => { setSince(value); setPage(1); } }}
            reset={{ active: Boolean(history || since || status.length || kinds.length || textFilter.active || sort !== "created_desc"), onReset: () => {
              setHistory(false);
              setStatus([]);
              setKinds([]);
              setSince("");
              textFilter.clear();
              setSort("created_desc");
              setPage(1);
            } }} />
        </div>
        {state?.demo && <p className="muted small">{t("upload.demo")}</p>}
        {state && !state.enabled && !state.demo && <p className="muted small">{t("upload.disabled")}</p>}
        {state?.summary && (
          <div className="engine-stat-pills">
            <span className="badge st-pending">{t("upload.status.waiting_scan")} · {fmtNum(state.summary.waiting)}</span>
            <span className="badge st-queued">{t("upload.status.queued")} · {fmtNum(state.summary.pending)}</span>
            <span className="badge st-active">{t("upload.status.uploading")} · {fmtNum(state.summary.active)}</span>
            <span className="badge st-complete">{t("upload.status.uploaded")} · {fmtNum(state.summary.completed)}</span>
          </div>
        )}
        {section === "syncer" && canManage && maintenance.length > 0 && (
          <div className="action-group">
            <SelectMenu compact ariaLabel={t("upload.maintenance")} value={task} onChange={setTask}
              options={[{ value: "", label: t("upload.maintenance") }, ...maintenance.map((name) => ({ value: name, label: name }))]} />
            <button type="button" className="btn btn-sm" disabled={!task || busy || state?.demo} onClick={() => void queueMaintenance()}>
              {t("upload.queue_task")}
            </button>
          </div>
        )}
        {error && <p className="err-banner" role="alert">{error}</p>}
        <div className="table-wrap table-wrap-filters table-wrap-paged">
          <table className="media-table data-table upload-table">
            <DataTableHead layout={table} sort={sort} defaultSort="created_desc" onSort={(next) => { setSort(next); setPage(1); }} />
            <tbody>
              {jobs.map((job) => {
                const active = state?.active?.id === job.id ? state.active : undefined;
                const pct = Math.min(100, Math.floor(100 * (active?.bytes ?? 0) / Math.max(1, job.bytes)));
                return (
                  <tr key={job.id}>
                    {table.cells({
                      title: <td key="title" className="strong">{job.title}</td>,
                      status: <td key="status">
                        <div className="field-label-row">
                          <span className={`badge st-${badgeClass[job.status] || "pending"}`}>{t(job.status === "uploaded" && job.kind !== "upload" ? "upload.completed" : `upload.status.${job.status}`)}</span>
                          {job.error && <InfoPopover title={t("queue.info_error")} text={job.error} warning />}
                          {!actionsVisible && retryAction(job, true)}
                        </div>
                        {active && <div className="small">
                          <progress value={pct} max={100} aria-label={t("upload.progress")} />
                          <span>{pct}% · {fmtBytes(active.speed)}/s</span>
                          {active.eta != null && <span> · {t("upload.eta", { time: fmtDateTime(Math.floor(Date.now() / 1000 + active.eta)) })}</span>}
                        </div>}
                        {job.status === "retry" && job.next_at && <span className="small muted">{fmtDateTime(job.next_at)}</span>}
                      </td>,
                      kind: <td key="kind">{t(`upload.kind.${job.kind}`)}</td>,
                      path: <td key="path" className="cell-ellipsis" title={job.kind === "upload" ? job.path : undefined}>{job.kind === "upload" ? job.path : "—"}</td>,
                      size: <td key="size">{fmtBytes(job.bytes)}</td>,
                      created: <td key="created">{fmtDateTime(job.created_at)}</td>,
                      finished: <td key="finished">{job.finished_at ? fmtDateTime(job.finished_at) : "—"}</td>,
                      actions: <td key="actions">{retryAction(job)}</td>,
                    })}
                  </tr>
                );
              })}
              {jobs.length === 0 && <tr><td className="muted" colSpan={table.visible.length}>{t("upload.empty")}</td></tr>}
            </tbody>
          </table>
        </div>
        <PaginationBar page={page} total={total} pageSize={pageSize} totalPages={Math.max(1, Math.ceil(total / pageSize))}
          unitLabel={t("pagination.items", { count: total })} fmtNum={fmtNum} onPageChange={setPage}
          onPageSizeChange={(size) => { setPageSize(size); setPage(1); }} />
      </section>
    </div>
  );
}
