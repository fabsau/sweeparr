import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Play, RefreshCw, RotateCcw, Trash2, TriangleAlert } from "lucide-react";
import { serverApi } from "../../api";
import { Checkbox, InfoPopover } from "../Controls";
import { DataTableHead, useTableLayout } from "../DataTable";
import { LoadingState } from "../LoadingState";
import { SectionHeader } from "../SectionHeader";
import type { ArrQueueStrike } from "../../types";
import { useLocaleFormat } from "../../utils/format";
import { formatDurationShort } from "./arrHelpers";

export function ArrCleanerTable({
  serverId,
  version: _version,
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
  const [_rev, setRev] = useState(0);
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
  }, [serverId]);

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
    ...(canScan ? [{ id: "actions", label: t("explorer.col.actions"), width: 225, tablet: true }] : []),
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
            <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setRev((v) => v + 1)}>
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
          <DataTableHead layout={layout} sort="" defaultSort="" onSort={() => {}} />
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
                const pct = s.size_bytes > 0 ? Math.min(100, Math.round((doneBytes * 100) / s.size_bytes)) : 0;
                const totalStrikes = s.stalled_strikes + s.slow_strikes + s.import_strikes;
                const actions = (
                  <div className="action-group">
                    {totalStrikes > 0 && (
                      <button
                        type="button"
                        className="btn btn-xs"
                        disabled={busy}
                        onClick={() => void resetStrikes(s.instance_name, s.download_id)}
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
                            {[s.download_client, s.protocol, s.tracked_state].filter(Boolean).join(" · ")}
                          </div>
                          {canScan && !layout.visible.some((c) => c.id === "actions") && (
                            <div className="activity-inline-actions">{actions}</div>
                          )}
                        </td>
                      ),
                      instance: (
                        <td key="instance">
                          <span className="badge st-pending">{s.instance_name}</span>
                        </td>
                      ),
                      progress: (
                        <td key="progress" className="tabular-nums small">
                          <div>
                            {pct}% · {fmtBytes(s.size_left_bytes)} {t("cap.left")}
                          </div>
                          <div className="muted">
                            {s.speed_bps > 0 ? `${fmtBytes(s.speed_bps)}/s` : "0 B/s"}
                            {s.eta_seconds > 0 ? ` · ETA ${formatDurationShort(s.eta_seconds)}` : ""}
                          </div>
                        </td>
                      ),
                      strikes: (
                        <td key="strikes">
                          <div className="operation-status-detail">
                            {s.ignored ? (
                              <span className="badge st-skipped">{t("arr.cleaner.ignored")}</span>
                            ) : totalStrikes === 0 ? (
                              <span className="badge st-complete">{t("arr.cleaner.healthy")}</span>
                            ) : (
                              <>
                                {s.stalled_strikes > 0 && (
                                  <span
                                    className={`badge ${s.stalled_strikes >= limits.stalled_max_strikes ? "st-exhausted" : "st-paused"}`}
                                  >
                                    <TriangleAlert size={11} aria-hidden="true" />
                                    {t("arr.cleaner.stalled")} {fmtNum(s.stalled_strikes)}/
                                    {fmtNum(limits.stalled_max_strikes)}
                                  </span>
                                )}
                                {s.slow_strikes > 0 && (
                                  <span
                                    className={`badge ${s.slow_strikes >= limits.slow_max_strikes ? "st-exhausted" : "st-paused"}`}
                                  >
                                    <TriangleAlert size={11} aria-hidden="true" />
                                    {t("arr.cleaner.slow")} {fmtNum(s.slow_strikes)}/{fmtNum(limits.slow_max_strikes)}
                                  </span>
                                )}
                                {s.import_strikes > 0 && (
                                  <span
                                    className={`badge ${s.import_strikes >= limits.import_failed_max_strikes ? "st-exhausted" : "st-paused"}`}
                                  >
                                    <TriangleAlert size={11} aria-hidden="true" />
                                    {t("arr.cleaner.import")} {fmtNum(s.import_strikes)}/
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
            <h3 style={{ marginTop: 0 }}>{t("arr.cleaner.remove_confirm_title")}</h3>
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
              <Checkbox checked={optBlocklist} label={t("arr.settings.blocklist_release")} onChange={setOptBlocklist} />
              <Checkbox
                checked={optRedownload}
                label={t("arr.settings.trigger_redownload")}
                onChange={setOptRedownload}
              />
            </div>
            <div className="modal-actions" style={{ marginTop: 14 }}>
              <button type="button" className="btn" disabled={busy} onClick={() => setRemoveTarget(null)}>
                {t("common.cancel")}
              </button>
              <button type="button" className="btn btn-danger" disabled={busy} onClick={() => void confirmRemove()}>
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
