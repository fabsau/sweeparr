import { CheckCircle2, CloudDownload, HelpCircle, TriangleAlert, XCircle } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useLocaleFormat } from "../utils/format";
import { InfoPopover } from "./Controls";

export interface ArrScoreInfo {
  instance_name: string;
  instance_kind: string;
  has_file: boolean;
  in_queue?: boolean;
  monitored?: boolean;
  released?: boolean;
  quality_profile?: string;
  quality_name?: string;
  upgrade_allowed?: boolean;
  custom_format_score: number;
  cutoff_format_score: number;
  score_cutoff_met?: boolean;
  quality_cutoff_met?: boolean;
  cutoff_met: boolean;
  custom_formats?: string[];
  last_searched_at?: number;
}

export function ArrAvailabilityBadge({
  hasFile,
  inQueue,
  monitored,
  released,
  linked = true,
}: {
  hasFile: boolean;
  inQueue?: boolean;
  monitored?: boolean;
  released?: boolean;
  linked?: boolean;
}) {
  const { t } = useTranslation();
  return (
    <div className="operation-status-detail">
      {inQueue ? (
        <span className="badge st-active">
          <CloudDownload size={12} aria-hidden="true" />
          {t("arr.status.downloading")}
        </span>
      ) : hasFile ? (
        <span className="badge st-complete">
          <CheckCircle2 size={12} aria-hidden="true" />
          {t("arr.status.present")}
        </span>
      ) : (
        <span className="badge st-exhausted">
          <XCircle size={12} aria-hidden="true" />
          {t("arr.status.missing")}
        </span>
      )}
      {linked && monitored === false && (
        <span className="badge st-skipped">{t("arr.status.unmonitored")}</span>
      )}
      {linked && released === false && !hasFile && (
        <span className="badge st-pending">{t("arr.status.unreleased")}</span>
      )}
    </div>
  );
}

export function ArrScoreBadge({ info }: { info?: ArrScoreInfo | null }) {
  const { t } = useTranslation();
  const { fmtNum, fmtDateTime } = useLocaleFormat();
  if (!info) {
    return (
      <span className="small muted" title={t("arr.score.unlinked")}>
        —
      </span>
    );
  }
  const hasCutoff = info.cutoff_format_score !== 0 || info.upgrade_allowed;
  const rows = [
    { label: t("arr.col.instance"), value: `${info.instance_name} (${info.instance_kind})` },
    ...(info.quality_profile ? [{ label: t("arr.score.profile"), value: info.quality_profile }] : []),
    ...(info.quality_name ? [{ label: t("arr.score.quality"), value: info.quality_name }] : []),
    {
      label: t("arr.score.cf_score"),
      value: `${fmtNum(info.custom_format_score)} / ${fmtNum(info.cutoff_format_score)}`,
    },
    {
      label: t("arr.score.cutoff_status"),
      value: !info.has_file
        ? t("arr.status.missing")
        : info.cutoff_met
          ? t("arr.cutoff.met")
          : t("arr.cutoff.unmet"),
    },
    ...(info.custom_formats && info.custom_formats.length > 0
      ? [{ label: t("arr.score.formats"), value: info.custom_formats.join(", ") }]
      : []),
    ...(info.last_searched_at && info.last_searched_at > 0
      ? [{ label: t("arr.col.last_searched"), value: fmtDateTime(info.last_searched_at) }]
      : []),
  ];

  if (!info.has_file) {
    return (
      <div className="operation-status-detail">
        <span className="small muted tabular-nums">
          — / {fmtNum(info.cutoff_format_score)}
        </span>
        <InfoPopover title={t("arr.score.details_title")} rows={rows} />
      </div>
    );
  }

  return (
    <div className="operation-status-detail">
      {hasCutoff ? (
        <span className={`badge ${info.cutoff_met ? "st-complete" : "st-paused"}`}>
          {info.cutoff_met ? (
            <CheckCircle2 size={12} aria-hidden="true" />
          ) : (
            <TriangleAlert size={12} aria-hidden="true" />
          )}
          {info.cutoff_met ? t("arr.cutoff.met") : t("arr.cutoff.unmet")}
        </span>
      ) : (
        <span className="badge st-pending">
          <HelpCircle size={12} aria-hidden="true" />
          {t("arr.cutoff.none")}
        </span>
      )}
      <span className="small tabular-nums">
        {fmtNum(info.custom_format_score)} / {fmtNum(info.cutoff_format_score)}
      </span>
      <InfoPopover title={t("arr.score.details_title")} rows={rows} />
    </div>
  );
}
