import { LoadingState } from "./LoadingState";
import { useCallback, useEffect, useRef, useState } from "react";
import { RefreshCw, RotateCcw } from "lucide-react";
import { useTranslation } from "react-i18next";
import { serverApi } from "../api";
import type { components } from "../generated/openapi";
import { useLocaleFormat } from "../utils/format";
import { InfoPopover, SelectMenu } from "./Controls";

type Pools = components["schemas"]["TransferAccountPools"];

export function TransferAccounts({ serverId, revision }: { serverId: string; revision: number }) {
  const { t } = useTranslation();
  const { fmtDateTime } = useLocaleFormat();
  const [result, setResult] = useState<Pools>();
  const [selected, setSelected] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const requestId = useRef(0);
  const load = useCallback(async () => {
    const id = ++requestId.current;
    try {
      const next = await serverApi<Pools>(serverId, "/uploads/accounts");
      if (id === requestId.current) {
        setResult(next);
        setError("");
      }
    } catch (reason) {
      if (id === requestId.current) setError((reason as Error).message);
    }
  }, [serverId]);
  useEffect(() => {
    void revision;
    void load();
  }, [load, revision]);
  const pool = result?.pools?.find((entry) => entry.id === selected) || result?.pools?.[0];
  async function reset(remote: string) {
    if (!pool) return;
    setBusy(true);
    try {
      await serverApi(serverId, "/uploads/accounts/reset", "POST", { pool: pool.id, remote });
      await load();
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }
  if (!result)
    return error ? (
      <p className="err-banner" role="alert">
        {error}
      </p>
    ) : (
      <LoadingState />
    );
  return (
    <section className="card form-section">
      <div className="section-head-row">
        <div className="field-label-row">
          <h3>{t("transfers.account_rotation")}</h3>
          <InfoPopover text={t("transfers.account_rotation_help")} />
        </div>
        <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void load()}>
          <RefreshCw size={14} />
          {t("logs.refresh")}
        </button>
      </div>
      {error && (
        <div className="err-banner" role="alert">
          {error}
        </div>
      )}
      {pool && (
        <>
          <div className="field">
            <span>{t("transfers.account_pool")}</span>
            <SelectMenu
              ariaLabel={t("transfers.account_pool")}
              value={pool.id}
              options={(result?.pools || []).map((entry) => ({ value: entry.id, label: entry.label }))}
              onChange={setSelected}
            />
          </div>
          <dl className="transfer-grid">
            <div>
              <dt>{t("transfers.selected_account")}</dt>
              <dd>{pool.active || "—"}</dd>
            </div>
          </dl>
          {pool.blocked_until > Date.now() / 1000 && (
            <div className="priority-row account-status-row">
              <div className="account-status-detail">
                <div className="field-label-row">
                  <span className="badge st-retry">{t(`transfers.account_reason.${pool.reason}`)}</span>
                  <InfoPopover text={t("transfers.account_retry_help")} />
                </div>
                <span className="small muted">
                  {t("explorer.next_retry")}: {fmtDateTime(pool.blocked_until)}
                </span>
              </div>
              <button type="button" className="btn btn-xs btn-primary" disabled={busy} onClick={() => void reset("")}>
                <RotateCcw size={12} />
                {t("transfers.reset_cooldown")}
              </button>
            </div>
          )}
          <section className="account-status-list" aria-label={t("transfers.accounts")}>
            {(pool.accounts || []).map((account) => {
              const blocked = account.blocked_until > Date.now() / 1000;
              return (
                <div className="priority-row account-status-row" key={account.remote}>
                  <div className="account-status-detail">
                    <div className="field-label-row">
                      <strong>{account.remote}</strong>
                      <span className={`badge ${blocked ? "st-retry" : "st-complete"}`}>
                        {t(blocked ? "transfers.account_blocked" : "transfers.account_available")}
                      </span>
                    </div>
                    {blocked && (
                      <>
                        <span className="small muted">{t(`transfers.account_reason.${account.reason}`)}</span>
                        <span className="small">
                          {t("explorer.next_retry")}: {fmtDateTime(account.blocked_until)}
                        </span>
                      </>
                    )}
                  </div>
                  {blocked && (
                    <button
                      type="button"
                      className="btn btn-xs btn-primary"
                      disabled={busy}
                      aria-label={`${t("transfers.reset_cooldown")} · ${account.remote}`}
                      onClick={() => void reset(account.remote)}
                    >
                      <RotateCcw size={12} />
                      {t("transfers.reset_cooldown")}
                    </button>
                  )}
                </div>
              );
            })}
          </section>
        </>
      )}
    </section>
  );
}
