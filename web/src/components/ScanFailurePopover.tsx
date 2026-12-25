import { useState } from "react";
import { useTranslation } from "react-i18next";
import { serverApi } from "../api";
import { useLocaleFormat } from "../utils/format";
import { InfoPopover } from "./Controls";

interface ScanFailure {
  detail: string;
  finished_at: number;
}

function scanErrors(detail: string): string[] {
  return [
    ...new Set(
      detail
        .split("|")
        .map((part) => part.trim())
        .filter((part) => part && !/^(?:added:|missing:|removed:|dry-run$)/i.test(part))
        .map((part) => part.replace(/^error:\s*/i, "")),
    ),
  ];
}

export function ScanFailurePopover({
  serverId,
  itemKey,
  error,
  finishedAt,
  nextRetryAt,
}: {
  serverId: string;
  itemKey?: string;
  error?: string;
  finishedAt?: number;
  nextRetryAt?: number;
}) {
  const { t } = useTranslation();
  const { fmtDateTime } = useLocaleFormat();
  const [failures, setFailures] = useState<ScanFailure[]>([]);
  const records = failures.length ? failures : error ? [{ detail: error, finished_at: finishedAt ?? 0 }] : [];
  const rows = records.flatMap((failure) => {
    const message = scanErrors(failure.detail).join("\n");
    if (!message) return [];
    return [
      {
        label: failure.finished_at ? fmtDateTime(failure.finished_at) : t("explorer.reason").replace(/[:：]\s*$/, ""),
        value: message,
      },
    ];
  });
  if (nextRetryAt) {
    rows.push({ label: t("explorer.next_retry").replace(/[:：]\s*$/, ""), value: fmtDateTime(nextRetryAt) });
  }
  return (
    <InfoPopover
      warning
      title={t("queue.info_error")}
      rows={rows}
      onOpen={() => {
        if (!itemKey) return;
        const query = new URLSearchParams({ item_key: itemKey });
        void serverApi<ScanFailure[]>(serverId, `/scan-failures?${query}`)
          .then(setFailures)
          .catch(() => undefined);
      }}
    />
  );
}
