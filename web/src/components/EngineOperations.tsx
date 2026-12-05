import { IncomingOperations } from "./IncomingOperations";
import { useEffect, useState, type ReactNode } from "react";
import {
  Activity,
  CheckCircle2,
  ChevronRight,
  ChevronDown,
  Clock3,
  CloudUpload,
  Inbox,
  Pause,
  Play,
  RefreshCw,
  RotateCcw,
  ShieldBan,
  SkipForward,
  Square,
  TriangleAlert,
} from "lucide-react";
import { useTranslation } from "react-i18next";
import type { ServerStatus } from "../types";
import { formatItemTitle, serverApi } from "../api";
import { useLocaleFormat } from "../utils/format";
import { ActionMenu } from "./ActionMenu";
import { InfoPopover } from "./Controls";
import { OperationStatus } from "./OperationStatus";

export type ActivityDestination = (
  tab: "queue" | "history",
  operation?: string,
  status?: string,
) => void;

function EngineMetric({
  count,
  label,
  tone,
  icon,
  onClick,
}: {
  count: number;
  label: string;
  tone: string;
  icon: ReactNode;
  onClick: () => void;
}) {
  const { fmtNum } = useLocaleFormat();
  return (
    <button
      type="button"
      className={`engine-metric engine-metric-${tone}`}
      aria-label={`${fmtNum(count)} ${label}`}
      onClick={onClick}
    >
      <span className="engine-metric-icon" aria-hidden="true">
        {icon}
      </span>
      <strong>{fmtNum(count)}</strong>
      <span className="engine-metric-label">{label}</span>
      <ChevronRight size={12} aria-hidden="true" />
    </button>
  );
}
function EnginePanel({
  title,
  icon,
  state,
  detail,
  controls,
  metrics,
  children,
}: {
  title: string;
  icon: ReactNode;
  state: string;
  detail?: string;
  controls?: ReactNode;
  metrics: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="engine-panel" aria-label={title}>
      <header className="engine-panel-head">
        <h3>
          {icon}
          {title}
        </h3>
        <div className="field-label-row">
          <OperationStatus status={state} />
          {detail && <InfoPopover text={detail} />}
          {controls}
        </div>
      </header>
      <div className="engine-panel-content">{children}</div>
      <div className="engine-metrics">{metrics}</div>
    </section>
  );
}
export function EngineOperations({
  status,
  serverId,
  canScan,
  canManage,
  elapsed,
  pauseCountdown,
  onSkip,
  onBlock,
  onInterrupt,
  onSync,
  onNavigate,
  onRefresh,
  toast,
}: {
  status: ServerStatus;
  serverId: string;
  canScan: boolean;
  canManage: boolean;
  elapsed: string;
  pauseCountdown: string;
  onSkip: () => void;
  onBlock: () => void;
  onInterrupt: () => void;
  onSync: () => void;
  onNavigate: ActivityDestination;
  onRefresh: () => void;
  toast: (message: string) => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtBytes, fmtFixed, fmtPct } = useLocaleFormat();
  const [busy, setBusy] = useState(false);
  const [tasks, setTasks] = useState<string[]>([]);
  const { daemon, plex, uploads, totals, drive_budget: budget } = status;
  const summary = uploads?.summary;
  const current = daemon.current_item;
  const transfersEnabled = Boolean(uploads?.enabled || uploads?.demo);
  const allPaused = daemon.paused && (!transfersEnabled || uploads?.paused);
  const analysisState = !plex.connected
    ? "disconnected"
    : daemon.paused
      ? "paused"
      : current || daemon.state === "scanning" || plex.activities > 0
        ? "active"
        : ["budget_wait", "quiet_hours", "paused_streams", "starting"].includes(
              daemon.state,
            )
          ? daemon.state
          : "idle";
  const active = uploads?.active;
  const progress = active?.total_bytes
    ? Math.min(100, Math.round((active.bytes * 100) / active.total_bytes))
    : undefined;
  const scans = daemon.scan_summary || { completed: 0, retries: 0, failed: 0 };
  async function act(path: string, body?: object) {
    setBusy(true);
    try {
      await serverApi(serverId, path, "POST", body);
      toast(t("operation.updated"));
      onRefresh();
    } catch (reason) {
      toast((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    if (!canManage || !transfersEnabled) return;
    let live = true;
    void serverApi<{ names: string[] }>(serverId, "/uploads/maintenance")
      .then((result) => {
        if (live) setTasks(result.names);
      })
      .catch((reason) => {
        if (live) toast((reason as Error).message);
      });
    return () => {
      live = false;
    };
  }, [serverId, canManage, transfersEnabled]);
  const metric = (
    count: number,
    label: string,
    tone: string,
    icon: ReactNode,
    tab: "queue" | "history",
    operation: string,
    state: string,
  ) => (
    <EngineMetric
      count={count}
      label={t(label)}
      tone={tone}
      icon={icon}
      onClick={() => onNavigate(tab, operation, state)}
    />
  );
  return (
    <>
      <header className="engine-header">
        <div className="field-label-row">
          <h2>{t("overview.scanner_engine")}</h2>
          <InfoPopover text={t("operation.pause_all_help")} />
        </div>
        {canScan && (
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={busy}
            onClick={() =>
              void act("/control/pause-all", { paused: !allPaused })
            }
          >
            {allPaused ? <Play size={14} /> : <Pause size={14} />}{" "}
            {t(allPaused ? "operation.resume_all" : "operation.pause_all")}
          </button>
        )}
      </header>
      <div
        className={`engine-panels ${!transfersEnabled ? "engine-panels-single" : ""}`}
      >
        <EnginePanel
          title={t("operation.analysis")}
          icon={<Activity size={18} />}
          state={analysisState}
          detail={daemon.detail}
          metrics={
            <>
              {metric(
                scans.failed,
                "overview.stat_failed",
                "failed",
                <TriangleAlert size={15} />,
                "history",
                "analysis",
                "failed",
              )}
              {metric(
                scans.completed,
                "overview.stat_completed",
                "complete",
                <CheckCircle2 size={15} />,
                "history",
                "analysis",
                "complete",
              )}
              {metric(
                Math.max(0, totals.pending + totals.retry - (current ? 1 : 0)),
                "operation.queued",
                "queued",
                <Inbox size={15} />,
                "queue",
                "analysis",
                "queued,retry",
              )}
              {metric(
                Math.max(current ? 1 : 0, plex.activities),
                "operation.running",
                "active",
                <Activity size={15} />,
                "queue",
                "analysis",
                "active",
              )}
            </>
          }
          controls={
            canScan && (
              <ActionMenu label={t("operation.analysis_actions")}>
                {(close) => (
                  <>
                    {daemon.paused ? (
                      <button
                        type="button"
                        role="menuitem"
                        className="dropdown-item menu-icon-item"
                        disabled={busy}
                        onClick={() => {
                          close();
                          void act("/control/resume");
                        }}
                      >
                        <Play size={13} />
                        {t("operation.resume_analysis")}
                      </button>
                    ) : (
                      <>
                        <div className="dropdown-title field-label-row">
                          <Pause size={13} />
                          {t("overview.pause_duration")}
                        </div>
                        <div className="pause-quick-row">
                          {[15, 60, 240, 1440, 0].map((minutes) => (
                            <button
                              type="button"
                              role="menuitem"
                              className="btn btn-xs"
                              key={minutes}
                              disabled={busy}
                              aria-label={
                                minutes === 0
                                  ? t("operation.pause_analysis")
                                  : undefined
                              }
                              onClick={() => {
                                close();
                                void act("/control/pause", {
                                  duration_minutes: minutes,
                                });
                              }}
                            >
                              {minutes === 0
                                ? "∞"
                                : minutes < 60
                                  ? `${minutes}m`
                                  : `${minutes / 60}h`}
                            </button>
                          ))}
                        </div>
                      </>
                    )}
                    <div className="menu-divider" />
                    <button
                      type="button"
                      role="menuitem"
                      className="dropdown-item menu-icon-item"
                      onClick={() => {
                        close();
                        onSync();
                      }}
                    >
                      <RefreshCw size={13} />
                      {t("overview.refresh_libs")}
                    </button>
                    <button
                      type="button"
                      role="menuitem"
                      className="dropdown-item menu-icon-item"
                      disabled={busy || !(totals.exhausted + totals.retry)}
                      onClick={() => {
                        close();
                        void act("/control/reset-retries", {});
                      }}
                    >
                      <RotateCcw size={13} />
                      {t("queue.retry_all_failed")}
                    </button>
                    {plex.activities > 0 && (
                      <button
                        type="button"
                        role="menuitem"
                        className="dropdown-item menu-icon-item menu-danger"
                        onClick={() => {
                          close();
                          onInterrupt();
                        }}
                      >
                        <Square size={13} />
                        {t("overview.interrupt")}
                      </button>
                    )}
                  </>
                )}
              </ActionMenu>
            )
          }
        >
          <div className="engine-current">
            <span className="engine-eyebrow">
              {t(
                current || analysisState === "active"
                  ? "operation.current"
                  : "operation.no_active",
              )}
            </span>
            <strong className="engine-current-title">
              {current
                ? formatItemTitle(current)
                : t(
                    plex.connected
                      ? daemon.paused
                        ? "operation.analysis_paused"
                        : analysisState !== "idle"
                          ? `operation.status.${analysisState}`
                          : totals.pending > 0
                            ? "operation.ready_analysis"
                            : "overview.all_caught_up"
                      : "modal.streams_offline",
                  )}
            </strong>
            <div className="engine-current-meta">
              {current && <span>{current.library}</span>}
              {elapsed && (
                <span className="field-label-row tabular-nums">
                  <Clock3 size={12} />
                  {elapsed}
                </span>
              )}
              {pauseCountdown && (
                <span>
                  {t("operation.resumes_in", { time: pauseCountdown })}
                </span>
              )}
            </div>
            {current && canScan && (
              <div className="action-group">
                <button
                  type="button"
                  className="btn btn-xs btn-primary"
                  onClick={onSkip}
                >
                  <SkipForward size={13} />
                  {t("overview.skip_current")}
                </button>
                <button
                  type="button"
                  className="btn btn-xs btn-primary"
                  onClick={onBlock}
                >
                  <ShieldBan size={13} />
                  {t("overview.ignore_current")}
                </button>
              </div>
            )}
          </div>
          {daemon.next_up && (
            <div className="engine-next">
              <span>{t("overview.up_next")}</span>
              <strong>{formatItemTitle(daemon.next_up)}</strong>
            </div>
          )}
          <IncomingOperations
            triggers={daemon.pending_triggers || []}
            serverId={serverId}
            canScan={canScan}
            onChanged={onRefresh}
            toast={toast}
          />
          <div className="engine-detail">
            <div className="section-head-row">
              <span className="field-label-row">
                {t("overview.drive_budget")}
                <InfoPopover text={t("overview.drive_budget.tip")} />
              </span>
              <span className="tabular-nums">
                {fmtFixed(budget.used_gib, 1)} / {fmtNum(budget.budget_gib)} GiB
              </span>
            </div>
            <div
              className="progress-track"
              role="progressbar"
              aria-label={t("overview.drive_budget")}
              aria-valuenow={Math.round(Math.min(100, budget.percent))}
              aria-valuemin={0}
              aria-valuemax={100}
            >
              <div
                className="progress-fill progress-amber"
                style={{ width: `${Math.min(100, budget.percent)}%` }}
              />
            </div>
          </div>
          {daemon.indexing && (
            <div className="engine-detail">
              <span>
                {t("overview.indexing_lib", {
                  library: daemon.index_progress.library,
                })}
              </span>
              <span>
                {fmtNum(daemon.index_progress.done)} /{" "}
                {fmtNum(daemon.index_progress.total)}
              </span>
            </div>
          )}
          {plex.activity_list?.map((activity) => (
            <div className="engine-detail" key={activity.uuid}>
              <div className="section-head-row">
                <span>
                  {activity.title} {activity.subtitle}
                </span>
                <span>
                  {activity.progress < 0
                    ? t("status.active")
                    : fmtPct(activity.progress, 0)}
                </span>
              </div>
              <div className="progress-track">
                <div
                  className="progress-fill progress-green"
                  style={{
                    width: `${activity.progress < 0 ? 100 : activity.progress}%`,
                  }}
                />
              </div>
            </div>
          ))}
        </EnginePanel>
        {transfersEnabled && (
          <EnginePanel
            title={t("operation.transfers")}
            icon={<CloudUpload size={18} />}
            state={uploads?.paused ? "paused" : active ? "active" : "idle"}
            metrics={
              <>
                {metric(
                  summary?.failed || 0,
                  "overview.stat_failed",
                  "failed",
                  <TriangleAlert size={15} />,
                  "history",
                  "upload,replication,move,whiteout",
                  "failed",
                )}
                {metric(
                  summary?.completed || 0,
                  "overview.stat_completed",
                  "complete",
                  <CheckCircle2 size={15} />,
                  "history",
                  "upload,replication,move,whiteout",
                  "complete",
                )}
                {metric(
                  (summary?.waiting || 0) + (summary?.pending || 0),
                  "operation.queued",
                  "queued",
                  <Inbox size={15} />,
                  "queue",
                  "upload,replication,move,whiteout",
                  "waiting,queued,retry",
                )}
                {metric(
                  summary?.active || 0,
                  "operation.running",
                  "active",
                  <Activity size={15} />,
                  "queue",
                  "upload,replication,move,whiteout",
                  "active",
                )}
              </>
            }
            controls={
              canScan && (
                <ActionMenu label={t("operation.transfer_actions")}>
                  {(close) => (
                    <>
                      <button
                        type="button"
                        role="menuitem"
                        className="dropdown-item menu-icon-item"
                        disabled={busy}
                        onClick={() => {
                          close();
                          void act("/uploads/pause", {
                            paused: !uploads?.paused,
                          });
                        }}
                      >
                        {uploads?.paused ? (
                          <Play size={13} />
                        ) : (
                          <Pause size={13} />
                        )}{" "}
                        {t(
                          uploads?.paused
                            ? "operation.resume_transfers"
                            : "operation.pause_transfers",
                        )}
                      </button>
                      {canManage && (
                        <>
                          <div className="menu-divider" />
                          <button
                            type="button"
                            role="menuitem"
                            className="dropdown-item menu-icon-item"
                            disabled={busy || uploads?.backfill}
                            onClick={() => {
                              close();
                              void act("/uploads/backlog");
                            }}
                          >
                            <Inbox size={13} />
                            {t(
                              uploads?.backfill
                                ? "upload.backlog_running"
                                : "upload.backlog",
                            )}
                          </button>
                          {tasks.length > 0 && (
                            <details className="engine-task-menu">
                              <summary
                                role="menuitem"
                                className="dropdown-item menu-icon-item"
                              >
                                <Play size={13} />
                                {t("upload.queue_task")}
                                <ChevronDown size={13} />
                              </summary>
                              <div>
                                {tasks.map((name) => (
                                  <button
                                    type="button"
                                    role="menuitem"
                                    className="dropdown-item menu-icon-item"
                                    disabled={busy}
                                    key={name}
                                    onClick={() => {
                                      close();
                                      void act(
                                        `/uploads/maintenance/${encodeURIComponent(name)}`,
                                      );
                                    }}
                                  >
                                    <Play size={12} />
                                    {name}
                                  </button>
                                ))}
                              </div>
                            </details>
                          )}
                        </>
                      )}
                    </>
                  )}
                </ActionMenu>
              )
            }
          >
            <div className="engine-current">
              <span className="engine-eyebrow">
                {t(active ? "operation.current" : "operation.no_active")}
              </span>
              <strong className="engine-current-title">
                {active
                  ? active.title || t(`upload.kind.${active.kind || "upload"}`)
                  : t(
                      uploads?.paused
                        ? "operation.transfers_paused"
                        : summary?.pending || summary?.waiting
                          ? "operation.ready_transfer"
                          : "overview.all_caught_up",
                    )}
              </strong>
              {active && (
                <>
                  <div className="engine-current-meta">
                    <span>{t(`upload.kind.${active.kind || "upload"}`)}</span>
                    {active.account&&<span>{t("transfers.account")}: {active.account}</span>}
                    <span className="tabular-nums">
                      {progress != null ? `${progress}% · ` : ""}
                      {fmtBytes(active.speed)}/s
                    </span>
                  </div>
                  <div
                    className="progress-track"
                    role="progressbar"
                    aria-label={t("upload.progress")}
                    aria-valuenow={progress}
                    aria-valuemin={0}
                    aria-valuemax={100}
                  >
                    <div
                      className="progress-fill progress-green"
                      style={{ width: `${progress ?? 100}%` }}
                    />
                  </div>
                </>
              )}
            </div>
            {summary && (
              <div className="engine-detail section-head-row">
                <span className="field-label-row">{t("operation.status.waiting")}<InfoPopover text={t("operation.waiting_analysis")} /></span>
                <span className="tabular-nums">{fmtNum(summary.waiting)}</span>
              </div>
            )}
          </EnginePanel>
        )}
      </div>
    </>
  );
}
