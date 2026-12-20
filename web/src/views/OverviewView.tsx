import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Play } from "lucide-react";
import { InfoPopover } from "../components/Controls";
import {
  EngineOperations,
  type ActivityDestination,
  type ArrDestination,
} from "../components/EngineOperations";
import { CAP_DEFS, MediaExplorer } from "../components/MediaExplorer";
import { useLocaleFormat } from "../utils/format";
import type { CapStat, DisplayPreferences, ServerStatus } from "../types";

function CapBreakdown({
  capStats,
  kind,
}: {
  capStats: Record<string, CapStat>;
  kind?: string;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtPct } = useLocaleFormat();
  const active = CAP_DEFS.filter((c) => {
    if (kind && !c.kinds.includes(kind)) return false;
    return (capStats?.[c.id]?.total || 0) > 0;
  }).sort((a, b) => t(a.labelKey).localeCompare(t(b.labelKey)));
  if (!active.length)
    return <span className="small muted">{t("cap.all_complete")}</span>;
  return (
    <div className="cap-breakdown-grid">
      {active.map((c) => {
        const s = capStats[c.id];
        const pct = Math.round(s.pct);
        const label = t(c.labelKey);
        return (
          <div className="cap-stat-row" key={c.id}>
            <div className="cap-stat-top">
              <span className="cap-stat-name">
                <span>{label}</span>
                <InfoPopover title={label} text={t(c.tipKey)} />
              </span>
              <span className="cap-stat-pct">{fmtPct(pct, 0)}</span>
            </div>
            <div
              className="cap-mini-bar"
              role="progressbar"
              aria-label={label}
              aria-valuenow={pct}
              aria-valuemin={0}
              aria-valuemax={100}
            >
              <div className="cap-mini-fill" style={{ width: `${pct}%` }} />
            </div>
            <div className="cap-stat-vals">
              <span className="cap-stat-ok">{fmtNum(s.have)}</span>{" "}
              {t("cap.done")} •{" "}
              <span className={s.missing > 0 ? "cap-stat-miss" : "cap-stat-ok"}>
                {fmtNum(s.missing)}
              </span>{" "}
              {t("cap.left")} • {fmtNum(s.total)} {t("cap.total")}
            </div>
          </div>
        );
      })}
    </div>
  );
}

export function OverviewView({
  serverId,
  status,
  displayPrefs,
  canScan,
  canManage,
  onOpenSync,
  onConfirmSkip,
  onConfirmIgnoreCurrent,
  onConfirmInterrupt,
  onConfirmScanLib,
  onNavigateActivity,
  onNavigateArr,
  onRefreshStatus,
  toast,
}: {
  serverId: string;
  status: ServerStatus;
  displayPrefs: DisplayPreferences;
  canScan: boolean;
  canManage: boolean;
  onOpenSync: () => void;
  onConfirmSkip: () => void;
  onConfirmIgnoreCurrent: () => void;
  onConfirmInterrupt: () => void;
  onConfirmScanLib: (lib: string) => void;
  onNavigateActivity: ActivityDestination;
  onNavigateArr: ArrDestination;
  onRefreshStatus: () => void;
  toast: (msg: string) => void;
}) {
  const { t } = useTranslation();

  const [viewMode, setViewMode] = useState<"flat" | "grouped">("flat");
  const [statusFilters, setStatusFilters] = useState<string[]>([]);
  const explorerRef = useRef<HTMLElement>(null);

  const { fmtNum, fmtPct } = useLocaleFormat();

  const { daemon, totals, libraries } = status;

  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
  const needsTick = Boolean(
    (daemon.paused && daemon.paused_until && daemon.paused_until > 0) ||
      (daemon.current_item &&
        daemon.current_item_started_at &&
        daemon.current_item_started_at > 0),
  );
  useEffect(() => {
    if (!needsTick) return;
    setNowSec(Math.floor(Date.now() / 1000));
    const iv = window.setInterval(
      () => setNowSec(Math.floor(Date.now() / 1000)),
      1000,
    );
    return () => window.clearInterval(iv);
  }, [needsTick]);

  const formatDurationClock = (secs: number) => {
    const s = Math.max(0, Math.floor(secs));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const rem = s % 60;
    const pad = (x: number) => String(x).padStart(2, "0");
    return h > 0 ? `${pad(h)}:${pad(m)}:${pad(rem)}` : `${pad(m)}:${pad(rem)}`;
  };

  const pauseCountdown = (() => {
    if (!daemon.paused || !daemon.paused_until || daemon.paused_until <= 0)
      return "";
    const rem = Math.max(0, Math.floor(daemon.paused_until - nowSec));
    return rem > 0 ? formatDurationClock(rem) : "";
  })();

  const activeElapsed = (() => {
    if (
      !daemon.current_item ||
      !daemon.current_item_started_at ||
      daemon.current_item_started_at <= 0
    )
      return "";
    return formatDurationClock(
      Math.max(0, nowSec - daemon.current_item_started_at),
    );
  })();

  return (
    <div className="page-view">
      <section className="hero-grid" aria-label={t("overview.scanner_engine")}>
        <article className="card hero-card engine-card">
          <EngineOperations
            status={status}
            serverId={serverId}
            canScan={canScan}
            canManage={canManage}
            elapsed={activeElapsed}
            pauseCountdown={pauseCountdown}
            onSkip={onConfirmSkip}
            onBlock={onConfirmIgnoreCurrent}
            onInterrupt={onConfirmInterrupt}
            onSync={onOpenSync}
            onNavigate={onNavigateActivity}
            onNavigateArr={onNavigateArr}
            onRefresh={onRefreshStatus}
            toast={toast}
          />
        </article>

        {/* All Libraries */}
        <article className="card hero-card library-summary-card">
          <div className="card-head">
            <div className="engine-head-left">
              <span className="card-label">{t("overview.all_libraries")}</span>
              <InfoPopover
                title={t("overview.completeness.title")}
                text={t("overview.completeness.tip")}
              />
            </div>
            {canScan && (
              <div className="action-group">
                <button
                  type="button"
                  className="btn btn-xs btn-primary"
                  onClick={() => onConfirmScanLib("")}
                >
                  <Play size={12} aria-hidden="true" />
                  <span>{t("overview.scan_all_libs")}</span>
                </button>
              </div>
            )}
          </div>

          <div style={{ display: "flex", alignItems: "baseline", gap: 10 }}>
            <span style={{ fontSize: 28, fontWeight: 700 }}>
              {fmtPct(Math.round(totals.pct), 0)}
            </span>
            <span className="small muted">
              {t("overview.complete_summary", {
                complete: fmtNum(totals.complete),
                total: fmtNum(totals.total),
              })}
            </span>
          </div>

          <div className="progress-wrap">
            <div
              className="progress-track"
              role="progressbar"
              aria-label={t("overview.all_libraries")}
              aria-valuenow={Math.round(totals.pct)}
              aria-valuemin={0}
              aria-valuemax={100}
            >
              <div
                className="progress-fill progress-green"
                style={{ width: `${totals.pct}%` }}
              />
            </div>
            <div className="progress-caption">
              <span>
                {t("overview.pending_summary", {
                  pending: fmtNum(totals.pending),
                })}
              </span>
            </div>
          </div>

          <CapBreakdown capStats={totals.cap_stats} />
        </article>
      </section>

      {/* Per-Library Cards */}
      <section className="libraries-grid" aria-label={t("explorer.libraries")}>
        {libraries.map((lib) => (
          <article className="card lib-card" key={lib.title}>
            <div className="card-head">
              <div className="field-label-row">
                <strong>{lib.title}</strong>
                <InfoPopover
                  title={lib.title}
                  text={
                    lib.kind === "track"
                      ? t("overview.lib_tip.track")
                      : lib.kind === "episode"
                        ? t("overview.lib_tip.episode")
                        : t("overview.lib_tip.movie")
                  }
                />
              </div>
              {canScan && (
                <button
                  type="button"
                  className="btn btn-xs btn-primary"
                  onClick={() => onConfirmScanLib(lib.title)}
                >
                  <Play size={12} aria-hidden="true" />
                  <span>{t("overview.scan_lib")}</span>
                </button>
              )}
            </div>
            <div
              className="progress-track"
              role="progressbar"
              aria-label={lib.title}
              aria-valuenow={Math.round(lib.pct)}
              aria-valuemin={0}
              aria-valuemax={100}
            >
              <div
                className="progress-fill progress-green"
                style={{ width: `${lib.pct}%` }}
              />
            </div>
            <div className="small muted">
              {fmtPct(Math.round(lib.pct), 0)} (
              {t("overview.complete_summary", {
                complete: fmtNum(lib.complete),
                total: fmtNum(lib.total),
              })}{" "}
              •{" "}
              {t("overview.pending_summary", { pending: fmtNum(lib.pending) })})
            </div>
            <CapBreakdown capStats={lib.cap_stats} kind={lib.kind} />
          </article>
        ))}
      </section>

      <MediaExplorer
        serverId={serverId}
        libraries={libraries}
        libraryCapabilities={status.config.library_capabilities}
        catalogVersion={status.catalog_version}
        defaultPageSize={displayPrefs.default_page_size || 50}
        dateLocale={displayPrefs.datetime_locale || "de-DE"}
        timeFormat={displayPrefs.time_format || "24h"}
        canScan={canScan}
        explorerRef={explorerRef}
        statusFilters={statusFilters}
        setStatusFilters={setStatusFilters}
        viewMode={viewMode}
        setViewMode={setViewMode}
        fmtNum={fmtNum}
        onRefreshStatus={onRefreshStatus}
        toast={toast}
      />
    </div>
  );
}
