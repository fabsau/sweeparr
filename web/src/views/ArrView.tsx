import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { serverApi } from "../api";
import { ArrCatalogTable } from "../components/arr/ArrCatalogTable";
import { ArrCleanerTable } from "../components/arr/ArrCleanerTable";
import { ArrHistoryTable } from "../components/arr/ArrHistoryTable";
import type { ArrTab } from "../components/arr/arrHelpers";
import type { ArrCounts, ArrStateSummary, LibrarySummary } from "../types";
import { useLocaleFormat } from "../utils/format";

export type { ArrTab };

export function ArrView({
  serverId,
  libraries = [],
  arrState,
  version = 0,
  canScan,
  activeTab,
  onTabChange,
  onOpenSettings,
  onRefreshStatus,
  toast,
}: {
  serverId: string;
  libraries?: LibrarySummary[];
  arrState?: ArrStateSummary;
  version?: number;
  canScan: boolean;
  activeTab: ArrTab;
  onTabChange: (tab: ArrTab) => void;
  onOpenSettings?: () => void;
  onRefreshStatus: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  const [counts, setCounts] = useState<ArrCounts | null>(arrState?.counts || null);
  const [rev, setRev] = useState(0);

  useEffect(() => {
    let live = true;
    void serverApi<ArrCounts>(serverId, "/arr/counts")
      .then((res) => {
        if (live) setCounts(res);
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [serverId]);

  const instances = (arrState?.instances || []).map((i) => i.name);

  const badgeCount = (tab: ArrTab) => {
    if (!counts) return "—";
    switch (tab) {
      case "missing":
        return fmtNum(counts.missing);
      case "upgrades":
        return fmtNum(counts.cutoff_unmet);
      case "cleaner":
        return fmtNum(counts.queue_total);
      case "history":
        return fmtNum(counts.actions);
    }
  };

  return (
    <div className="page-view unified-page">
      {!arrState?.enabled && !arrState?.demo && (
        <div
          className="card"
          style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}
        >
          <span className="small muted">{t("arr.configure_prompt")}</span>
          {onOpenSettings && (
            <button type="button" className="btn btn-sm btn-primary" onClick={onOpenSettings}>
              {t("arr.open_settings")}
            </button>
          )}
        </div>
      )}
      <div className="tab-bar" role="tablist" aria-label={t("nav.arr")}>
        {(["missing", "upgrades", "cleaner", "history"] as const).map((tab) => (
          <button
            type="button"
            role="tab"
            key={tab}
            aria-selected={activeTab === tab}
            className={`tab-btn ${activeTab === tab ? "active" : ""}`}
            onClick={() => onTabChange(tab)}
          >
            <span>{t(`arr.tab.${tab}`)}</span>
            <span className={`badge ${tab === "cleaner" && (counts?.strikes || 0) > 0 ? "st-paused" : "st-pending"}`}>
              {badgeCount(tab)}
            </span>
          </button>
        ))}
      </div>

      {activeTab === "missing" && (
        <ArrCatalogTable
          key="missing"
          serverId={serverId}
          mode="missing"
          libraries={libraries}
          instances={instances}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
      {activeTab === "upgrades" && (
        <ArrCatalogTable
          key="cutoff"
          serverId={serverId}
          mode="cutoff"
          libraries={libraries}
          instances={instances}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
      {activeTab === "cleaner" && (
        <ArrCleanerTable
          serverId={serverId}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
      {activeTab === "history" && (
        <ArrHistoryTable
          serverId={serverId}
          instances={instances}
          version={version + rev}
          canScan={canScan}
          onChanged={() => {
            setRev((v) => v + 1);
            onRefreshStatus();
          }}
          toast={toast}
        />
      )}
    </div>
  );
}
