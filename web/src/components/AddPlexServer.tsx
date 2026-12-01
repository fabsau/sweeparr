import { useState } from "react";
import { Plus } from "lucide-react";
import { useTranslation } from "react-i18next";
import { api } from "../api";
import type { ServerSummary } from "../types";
import { InfoPopover } from "./Controls";
import { ModalShell } from "./Modals";

export function AddPlexServer({ enabled, demo = false, onAdded }: {
  enabled: boolean;
  demo?: boolean;
  onAdded: (id: string) => Promise<void>;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [url, setURL] = useState("");
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  function close() {
    if (busy) return;
    setOpen(false);
    setToken("");
    setError("");
  }

  return <>
    <div className="field-label-row">
      <button type="button" className="btn btn-sm btn-primary" disabled={!enabled} onClick={() => setOpen(true)}>
        <Plus size={14} aria-hidden="true" /> {t("settings.plex_add")}
      </button>
      {!enabled && <InfoPopover text={t(demo ? "settings.plex_add_demo" : "settings.plex_add_disabled")} />}
    </div>
    <ModalShell open={open} ariaLabel={t("settings.plex_add")} onClose={close} locked={busy}>
      <form className="account-signin-policy" onSubmit={async (event) => {
        event.preventDefault();
        if (busy) return;
        setBusy(true);
        setError("");
        try {
          const result = await api<{ server: ServerSummary }>("/api/servers", "POST", {
            name: name.trim(), kind: "plex", url: url.trim(), token: token.trim(), ssl_verify: true,
          });
          setOpen(false);
          setToken("");
          setName("");
          setURL("");
          await onAdded(result.server.id);
        } catch (failure) {
          if (failure instanceof Error) setError(failure.message);
        } finally {
          setBusy(false);
        }
      }}>
        <label className="field">
          <span>{t("settings.plex_name")}</span>
          <input required value={name} onChange={(event) => setName(event.target.value)} maxLength={128} />
        </label>
        <label className="field">
          <span>{t("settings.plex_url")}</span>
          <input required type="url" placeholder="https://plex.example.com:32400" value={url}
            onChange={(event) => setURL(event.target.value)} maxLength={2048} />
        </label>
        <label className="field">
          <span>{t("settings.plex_token")}</span>
          <input required type="password" autoComplete="off" value={token}
            onChange={(event) => setToken(event.target.value)} maxLength={512} />
        </label>
        {error && <div className="err-banner" role="alert">{error}</div>}
        <div className="modal-actions">
          <button type="button" className="btn btn-ghost" onClick={close} disabled={busy}>{t("modal.cancel")}</button>
          <button type="submit" className="btn btn-primary" disabled={busy}>{t("settings.plex_add")}</button>
        </div>
      </form>
    </ModalShell>
  </>;
}
