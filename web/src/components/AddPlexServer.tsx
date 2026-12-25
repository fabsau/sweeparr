import { useState } from "react";
import { Pencil, Plus, Save, Wifi } from "lucide-react";
import { useTranslation } from "react-i18next";
import { api } from "../api";
import type { ServerSummary, User } from "../types";
import { Checkbox, InfoPopover } from "./Controls";
import { ModalShell } from "./Modals";
import { useSecurityVerification } from "./SecurityVerification";

// Creation and editing share fields, validation, TLS policy and verification.
export function AddPlexServer({
  enabled,
  demo = false,
  server,
  user,
  onAdded,
}: {
  enabled: boolean;
  demo?: boolean;
  server?: ServerSummary;
  user: User;
  onAdded: (id: string) => Promise<void>;
}) {
  const { t } = useTranslation();
  const { verify, dialog } = useSecurityVerification(user);
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [url, setURL] = useState("");
  const [token, setToken] = useState("");
  const [tls, setTLS] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [tested, setTested] = useState(false);
  const title = t(server ? "settings.plex_edit" : "settings.plex_add");
  function close() {
    if (!busy) {
      setOpen(false);
      setToken("");
      setError("");
    }
  }
  function show() {
    setName(server?.name || "");
    setURL(server?.url || "");
    setTLS(server?.ssl_verify !== false);
    setToken("");
    setError("");
    setTested(false);
    setOpen(true);
  }
  async function submit(test: boolean) {
    if (busy) return;
    if (!(await verify())) return;
    setBusy(true);
    setError("");
    setTested(false);
    try {
      const body = {
        id: server?.id,
        name: name.trim(),
        kind: "plex",
        url: url.trim(),
        token: token.trim(),
        ssl_verify: tls,
      };
      if (test) {
        await api("/api/servers/connection/test", "POST", body);
        setTested(true);
      } else {
        const result = await api<{ server: ServerSummary }>(
          server ? `/api/servers/${server.id}/connection` : "/api/servers",
          server ? "PUT" : "POST",
          body,
        );
        setToken("");
        setOpen(false);
        await onAdded(result.server.id);
      }
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {dialog}
      <div className="field-label-row">
        <button
          type="button"
          className={`btn ${server ? "btn-xs" : "btn-sm btn-primary"}`}
          disabled={!enabled}
          onClick={show}
        >
          {server ? <Pencil size={14} aria-hidden="true" /> : <Plus size={14} aria-hidden="true" />}
          {title}
        </button>
        {!enabled && <InfoPopover text={t(demo ? "settings.plex_add_demo" : "settings.plex_add_disabled")} />}
      </div>
      <ModalShell open={open} ariaLabel={title} onClose={close} locked={busy}>
        {demo && <span className="badge st-pending">{t("auth.demo_simulated")}</span>}
        <form
          className="form-section"
          onSubmit={(event) => {
            event.preventDefault();
            void submit(false);
          }}
          onChange={() => setTested(false)}
        >
          <label className="field">
            <span>{t("settings.plex_name")}</span>
            <input required value={name} onChange={(event) => setName(event.target.value)} maxLength={128} />
          </label>
          <div className="field-label-row small muted">
            <code>
              /api/servers/
              {server?.id ||
                name
                  .toLowerCase()
                  .replace(/[^a-z0-9]+/g, "-")
                  .replace(/^-|-$/g, "") ||
                "…"}
            </code>
            <InfoPopover text={t("settings.server_api_name_help")} />
          </div>
          <label className="field">
            <span>{t("settings.plex_url")}</span>
            <input
              required
              type="url"
              placeholder="https://plex.example.com:32400"
              value={url}
              onChange={(event) => setURL(event.target.value)}
              maxLength={2048}
            />
          </label>
          <div className="field">
            <div className="field-label-row">
              <label htmlFor={`plex-token-${server?.id || "new"}`}>{t("settings.plex_token")}</label>
              {server && <InfoPopover text={t("settings.url_change_secret_hint")} />}
            </div>
            <input
              id={`plex-token-${server?.id || "new"}`}
              required={!server}
              type="password"
              autoComplete="new-password"
              placeholder={server ? t("settings.plex_keep_token") : ""}
              value={token}
              onChange={(event) => setToken(event.target.value)}
              maxLength={512}
            />
          </div>
          <div className="field-label-row">
            <Checkbox checked={tls} onChange={setTLS} label={t("settings.plex_verify_tls")} />
            <InfoPopover text={t("settings.plex_verify_tls.tip")} />
          </div>
          {tested && (
            <p className="badge st-complete" role="status">
              {t("settings.connection_test_ok")}
            </p>
          )}
          {error && (
            <div className="err-banner" role="alert">
              {error}
            </div>
          )}
          <div className="modal-actions">
            <button type="button" className="btn btn-ghost" disabled={busy} onClick={close}>
              {t("modal.cancel")}
            </button>
            <button
              type="button"
              className="btn"
              disabled={busy || !name.trim() || !url.trim() || (!server && !token.trim())}
              onClick={() => void submit(true)}
            >
              <Wifi size={14} />
              {t("settings.test_conn")}
            </button>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              <Save size={14} />
              {t(server ? "settings.save" : "settings.plex_add")}
            </button>
          </div>
        </form>
      </ModalShell>
    </>
  );
}
