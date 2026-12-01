import { AlertTriangle, CheckCircle2, RotateCcw } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useLocaleFormat } from "../utils/format";

export interface ScanSummary {
  completed: number;
  retries: number;
  failed: number;
}

export function ScanStats({ summary, onSelect }: {
  summary: ScanSummary;
  onSelect: (status: "complete" | "retry" | "exhausted") => void;
}) {
  const { t } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  const entries = [
    { status: "complete" as const, count: summary.completed, tone: "stat-ok", label: "overview.stat_completed", icon: CheckCircle2 },
    { status: "retry" as const, count: summary.retries, tone: "stat-warn", label: "overview.stat_retries", icon: RotateCcw },
    { status: "exhausted" as const, count: summary.failed, tone: "stat-fail", label: "overview.stat_failed", icon: AlertTriangle },
  ];
  return <div className="engine-stat-pills" aria-label={t("overview.scan_stats")}>
    {entries.map(({ status, count, tone, label, icon: Icon }) => (
      <button key={status} type="button" className={`engine-stat-pill ${count > 0 ? tone : ""}`} onClick={() => onSelect(status)}>
        <Icon size={12} aria-hidden="true" />
        <span>{fmtNum(count)} {t(label)}</span>
      </button>
    ))}
  </div>;
}
