import { useEffect, useState } from "react";
import { Play } from "lucide-react";
import { useTranslation } from "react-i18next";
import { serverApi } from "../api";
import type { PendingArrTrigger } from "../types";
import { useLocaleFormat } from "../utils/format";
import { InfoPopover } from "./Controls";

export function IncomingOperations({
  triggers,
  serverId,
  canScan,
  onChanged,
  toast,
}: {
  triggers: PendingArrTrigger[];
  serverId: string;
  canScan: boolean;
  onChanged: () => void;
  toast: (message: string) => void;
}) {
  const { t } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  const [now, setNow] = useState(() => Date.now() / 1000);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!triggers.length) return;
    const timer = window.setInterval(() => setNow(Date.now() / 1000), 1000);
    return () => window.clearInterval(timer);
  }, [triggers.length]);
  if (!triggers.length) return null;
  async function flush() {
    setBusy(true);
    try {
      await serverApi(serverId, "/arr-triggers/flush", "POST");
      toast(t("arr.flushed_toast"));
      onChanged();
    } catch (reason) {
      toast((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="incoming-operations"
      aria-label={t("arr.pending_heading")}
    >
      <header className="section-head-row">
        <span className="field-label-row small muted">
          {t("arr.pending_heading")}
          <InfoPopover text={t("arr.pending.tip")} />
        </span>
        {canScan && (
          <button
            type="button"
            className="btn btn-xs"
            disabled={busy}
            onClick={() => void flush()}
          >
            <Play size={12} />
            {t("arr.flush_now")}
          </button>
        )}
      </header>
      {triggers.map((trigger) => {
        const seconds = Math.max(0, Math.ceil(trigger.fires_at - now));
        return (
          <div className="incoming-operation" key={trigger.id}>
            <span className="badge st-queued">{trigger.source}</span>
            <strong title={trigger.dir}>{trigger.library}</strong>
            <span className="small muted">
              {fmtNum(trigger.file_count)}{" "}
              {t(trigger.file_count === 1 ? "arr.file_one" : "arr.file_many")}
            </span>
            <span className="small muted tabular-nums">
              {trigger.state === "debouncing"
                ? `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`
                : t(
                    trigger.state === "refreshing_plex"
                      ? "arr.state_refreshing"
                      : "arr.state_syncing",
                  )}
            </span>
          </div>
        );
      })}
    </section>
  );
}
