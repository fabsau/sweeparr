import {
  CheckCircle2,
  CircleDashed,
  Clock3,
  Loader2,
  RotateCcw,
  ShieldBan,
  TriangleAlert,
} from "lucide-react";
import { useTranslation } from "react-i18next";

const states = {
  queued: { tone: "queued", icon: Clock3 },
  waiting: { tone: "pending", icon: Clock3 },
  active: { tone: "active", icon: Loader2 },
  no_transfer: { tone: "pending", icon: CircleDashed },
  complete: { tone: "complete", icon: CheckCircle2 },
  retry: { tone: "retry", icon: RotateCcw },
  failed: { tone: "exhausted", icon: TriangleAlert },
  skipped: { tone: "skipped", icon: ShieldBan },
  blocked: { tone: "blocked", icon: ShieldBan },
  idle: { tone: "pending", icon: CircleDashed },
  paused: { tone: "paused", icon: Clock3 },
  disconnected: { tone: "disconnected", icon: TriangleAlert },
};

export function OperationStatus({ status }: { status: string }) {
  const { t } = useTranslation();
  const normalized =
    (
      {
        pending: "queued",
        scanning: "active",
        uploading: "active",
        uploaded: "complete",
        waiting_scan: "waiting",
        exhausted: "failed",
        incomplete: "retry",
      } as Record<string, string>
    )[status] || status;
  const { tone, icon: Icon } =
    states[normalized as keyof typeof states] || states.paused;
  return (
    <span className={`badge operation-status st-${tone}`}>
      <Icon size={12} aria-hidden="true" />
      {t(`operation.status.${normalized}`)}
    </span>
  );
}
