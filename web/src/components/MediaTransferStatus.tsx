import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { RotateCcw } from "lucide-react";
import { serverApi } from "../api";
import type { MediaItem, UploadJob } from "../types";
import { useLocaleFormat } from "../utils/format";
import { InfoPopover } from "./Controls";
import { OperationStatus } from "./OperationStatus";

type TransferStatusProps = {
  state: NonNullable<MediaItem["transfer"]>;
  serverId: string;
  itemKey?: string;
  canScan: boolean;
  onChanged: () => void;
};

export function MediaTransferStatus({ state, serverId, itemKey, canScan, onChanged }: TransferStatusProps) {
  const { t } = useTranslation();
  const { fmtNum, fmtBytes, fmtDateTime } = useLocaleFormat();
  const [jobs, setJobs] = useState<UploadJob[]>([]);
  const [page, setPage] = useState(0);
  const [total, setTotal] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [open, setOpen] = useState(false);

  const load = useCallback(async (next = 1) => {
    if (!itemKey) return;
    setBusy(true);
    setError("");
    try {
      const result = await serverApi<{ items: UploadJob[]; total: number }>(
        serverId,
        `/uploads?item_key=${encodeURIComponent(itemKey)}&include_hidden=true&page=${next}&page_size=20`,
      );
      setJobs((old) => next === 1 ? result.items : [...old, ...result.items]);
      setTotal(result.total);
      setPage(next);
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }, [serverId, itemKey]);

  useEffect(() => {
    if (open) void load();
  }, [open, load, state.status, state.completed, state.waiting, state.queued, state.running, state.retrying, state.failed, state.retry_at]);

  async function retry(id: number) {
    setBusy(true);
    setError("");
    try {
      await serverApi(serverId, `/uploads/${id}/retry`, "POST");
      await load();
      onChanged();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }

  const rows = [
    { label: t("overview.stat_completed"), value: `${fmtNum(state.completed)} / ${fmtNum(state.total)}` },
    { label: t("operation.queued"), value: fmtNum(state.waiting + state.queued + state.retrying) },
    { label: t("operation.running"), value: fmtNum(state.running) },
    { label: t("overview.stat_failed"), value: fmtNum(state.failed) },
    { label: t("explorer.col.size"), value: `${fmtBytes(state.completed_bytes)} / ${fmtBytes(state.bytes)}` },
    ...(state.retry_at ? [{ label: t("explorer.next_retry"), value: fmtDateTime(state.retry_at) }] : []),
  ];

  return (
    <div className="operation-status-detail media-transfer-state">
      <OperationStatus status={state.status} />
      {state.failed > 0 && state.status !== "failed" && (
        <span className="badge st-exhausted">{fmtNum(state.failed)} {t("overview.stat_failed")}</span>
      )}
      <span className="small muted tabular-nums">{fmtNum(state.completed)}/{fmtNum(state.total)}</span>
      <InfoPopover title={t("transfers.media_files")} rows={rows} onOpenChange={setOpen}>
        {error && <div role="alert" className="err-banner">{error}</div>}
        {jobs.map((job) => (
          <div className="media-transfer-job" key={job.id}>
            <div className="field-label-row">
              <OperationStatus status={job.status} /><span className="small">#{job.id}</span>
            </div>
            <div className="small mono">{job.path}</div>
            {job.account&&<div className="small muted">{t("transfers.account")}: {job.account}</div>}
            <div className="small muted">{fmtBytes(job.bytes)} · {t("transfers.attempt_count", { count: job.attempts })}</div>
            {job.next_at && job.status === "retry" ? (
              <div className="small">{t("explorer.next_retry")}: {fmtDateTime(job.next_at)}</div>
            ) : null}
            {job.error && <div className="small">{job.error}</div>}
            {canScan && job.can_retry && (
              <button type="button" className="btn btn-xs btn-primary" disabled={busy} onClick={() => void retry(job.id)}>
                <RotateCcw size={12} />{t("explorer.retry")}
              </button>
            )}
          </div>
        ))}
        {itemKey && jobs.length < total && (
          <button type="button" className="btn btn-xs" disabled={busy} onClick={() => void load(page + 1)}>
            {t("transfers.more_files")}
          </button>
        )}
      </InfoPopover>
    </div>
  );
}
