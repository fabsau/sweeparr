import { ModalShell } from "../components/Modals";
import React, { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { startRegistration } from "@simplewebauthn/browser";
import { QRCodeSVG } from "qrcode.react";
import { Link2, Pencil, ShieldAlert, Trash2 } from "lucide-react";
import { api } from "../api";
import { useLocaleFormat } from "../utils/format";
import { stripControlChars } from "../utils/sanitize";
import { InfoPopover } from "../components/Controls";
import { useSecurityVerification } from "../components/SecurityVerification";
import type { AuthenticationPolicy, PasskeyRecord, User, UserMFARecord } from "../types";

export function AccountView({
  user,
  oidcEnabled = false,
  authenticationPolicy,
  demoMode = false,
  onDirtyChange,
  onUserRefresh,
  toast,
}: {
  user: User;
  oidcEnabled?: boolean;
  authenticationPolicy?: AuthenticationPolicy;
  demoMode?: boolean;
  onDirtyChange?: (dirty: boolean) => void;
  onUserRefresh: () => Promise<void>;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtDate, fmtNum } = useLocaleFormat();
  const hasPassword = Boolean(user.has_password);
  const passwordsAllowed = authenticationPolicy?.password_login_enabled !== false;
  const { verify, dialog: verificationDialog } = useSecurityVerification(user);
  const [passwordOpen, setPasswordOpen] = useState(false);
  const [newPw, setNewPw] = useState("");
  const [repeatPw, setRepeatPw] = useState("");
  const [passwordBusy, setPasswordBusy] = useState(false);
  const [passwordError, setPasswordError] = useState("");

  const [mfaKeys, setMfaKeys] = useState<UserMFARecord[]>([]);
  const [mfaSetup, setMfaSetup] = useState<{ secret: string; otpauth_url: string } | null>(null);
  const [mfaName, setMfaName] = useState("Authenticator");
  const [mfaCode, setMfaCode] = useState("");

  const [passkeys, setPasskeys] = useState<PasskeyRecord[]>([]);
  const [pkLabel, setPkLabel] = useState("My Passkey");

  const [renameTarget, setRenameTarget] = useState<{ kind: "mfa" | "passkey"; id: string; value: string } | null>(null);
  const [confirmAction, setConfirmAction] = useState<{
    open: boolean;
    title: string;
    message: string;
    onConfirm: () => Promise<void>;
  } | null>(null);
  const [confirmBusy, setConfirmBusy] = useState(false);

  const lastPasskeyRequired = passkeys.length <= 1 && !user.can_remove_last_passkey;
  const lastMfaRequired = mfaKeys.length <= 1 && !user.can_remove_last_totp;

  async function load() {
    const [m, p] = await Promise.all([
      api<{ mfa_keys: UserMFARecord[] }>("/api/auth/mfa"),
      api<{ passkeys: PasskeyRecord[] }>("/api/auth/passkeys"),
    ]);
    setMfaKeys(m.mfa_keys || []);
    setPasskeys(p.passkeys || []);
  }

  useEffect(() => {
    void load().catch((error: Error) => { if (!demoMode) toast(error.message, "error"); });
  }, [user.id]);

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    if (params.get("security_verified") === "1") {
      toast(t("auth.identity_verified"), "success");
      window.history.replaceState({}, "", window.location.pathname);
    } else if (params.get("oidc_linked") === "1") {
      toast(t("account.oidc_linked_ok"));
      void onUserRefresh();
      window.history.replaceState({}, "", window.location.pathname);
    } else if (params.get("oidc_error")) {
      toast(params.get("oidc_error") || "OIDC link failed");
      window.history.replaceState({}, "", window.location.pathname);
    }
  }, []);

  useEffect(() => {
    onDirtyChange?.(Boolean(newPw || repeatPw || renameTarget || mfaSetup));
    return () => onDirtyChange?.(false);
  }, [newPw, repeatPw, renameTarget, mfaSetup, onDirtyChange]);

  async function handlePasswordChange(event: React.FormEvent) {
    event.preventDefault();
    if (newPw !== repeatPw) { setPasswordError(t("auth.pw_mismatch")); return; }
    setPasswordBusy(true); setPasswordError("");
    try {
      if (!await verify()) return;
      await api("/api/auth/password", "POST", { new_password: newPw });
      setNewPw(""); setRepeatPw(""); setPasswordOpen(false);
      toast(t("security.password_saved"), "success");
      await onUserRefresh();
    } catch (error) { setPasswordError((error as Error).message); }
    finally { setPasswordBusy(false); }
  }

  async function saveRename() {
    if (!renameTarget) return;
    if (renameTarget.kind === "mfa") {
      await api(`/api/auth/mfa/${renameTarget.id}`, "PATCH", { name: renameTarget.value });
    } else {
      await api(`/api/auth/passkeys/${renameTarget.id}`, "PATCH", { label: renameTarget.value });
    }
    setRenameTarget(null);
    toast("Renamed");
    await load();
  }

  const mfaRequiredMissing = Boolean(user.require_mfa) && mfaKeys.length === 0;
  const passkeyRequiredMissing = Boolean(user.require_passkey) && passkeys.length === 0;

  return (
    <div className="page-view unified-page">
      {(mfaRequiredMissing || passkeyRequiredMissing) && (
        <div
          className="card"
          role="alert"
          style={{
            borderColor: "var(--accent)",
            background: "rgba(245, 166, 35, 0.08)",
            display: "flex",
            alignItems: "center",
            gap: 10,
            padding: "12px 16px",
          }}
        >
          <ShieldAlert size={18} aria-hidden="true" />
          <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
            <strong className="small">{t("account.policy_notice_title")}</strong>
            <span className="small muted">
              {mfaRequiredMissing && passkeyRequiredMissing
                ? t("account.policy_require_both")
                : mfaRequiredMissing
                  ? t("account.policy_require_mfa")
                  : t("account.policy_require_passkey")}
            </span>
          </div>
        </div>
      )}

      <div className="card form-section">
        <h3>{t("account.identity")}</h3>
        <dl className="account-identity">
          <div><dt>{t("auth.username")}</dt><dd>{user.username}</dd></div>
          <div><dt>{t("account.email")}</dt><dd>{user.email || t("account.email_unset")}</dd></div>
          {user.display_name && <div><dt>{t("auth.display_name")}</dt><dd>{user.display_name}</dd></div>}
        </dl>
        <p className="small muted">{t("account.email_help")}</p>
      </div>
      <div className="card form-section">
        <div className="section-head-row">
          <h3>{t("auth.password")}</h3>
          <button type="button" className="btn btn-sm" disabled={!passwordsAllowed || demoMode}
            onClick={() => { setPasswordError(""); setPasswordOpen(true); }}>
            {hasPassword ? t("account.change_password") : t("account.set_password")}
          </button>
        </div>
        <p className="small muted">{!passwordsAllowed ? t("account.password_global_disabled") : hasPassword ? t("account.password_available") : t("account.password_unset")}</p>
        <p className="small muted">{t("account.global_policy_help")}</p>
      </div>
      {passwordOpen && <ModalShell open locked={passwordBusy} ariaLabel={hasPassword ? t("account.change_password") : t("account.set_password")}
        onClose={() => { setPasswordOpen(false); setNewPw(""); setRepeatPw(""); }}>
        <form className="form-section" onSubmit={handlePasswordChange}>
          {passwordError && <p className="err-banner" role="alert">{passwordError}</p>}
          <input className="sr-only" name="username" autoComplete="username" value={user.username} readOnly tabIndex={-1} aria-hidden="true" />
          <label className="field"><span>{t("security.new_pw")}</span><input type="password" autoComplete="new-password" name="new_password"
            value={newPw} onChange={(e) => setNewPw(e.target.value)} minLength={10} maxLength={72} required autoFocus /></label>
          <label className="field"><span>{t("auth.confirm_pw")}</span><input type="password" autoComplete="new-password" name="confirm_password"
            value={repeatPw} onChange={(e) => setRepeatPw(e.target.value)} minLength={10} maxLength={72} required /></label>
          <span className="small muted">{t("auth.password_hint", {min: fmtNum(10)})}</span>
          <div className="modal-actions"><button type="submit" className="btn btn-primary" disabled={passwordBusy}>{t("security.update_pw")}</button></div>
        </form>
      </ModalShell>}

      {/* Multi-MFA */}
      <div className="card form-section">
        <div className="section-head-row">
          <div className="field-label-row">
            <h3>{t("security.mfa_heading")}</h3>
            <InfoPopover title={t("security.mfa_heading")} text={t("account.mfa.tip")} />
          </div>
          {user.require_mfa && <span className="badge st-running">{t("access.mfa_enforced")}</span>}
        </div>

        {mfaKeys.map((m) => (
          <div key={m.id} className="priority-row">
            <div>
              {renameTarget?.kind === "mfa" && renameTarget.id === m.id ? (
                <div className="action-group">
                  <input
                    maxLength={64}
                    value={renameTarget.value}
                    onChange={(e) => setRenameTarget({ ...renameTarget, value: stripControlChars(e.target.value, 64) })}
                  />
                  <button type="button" className="btn btn-xs btn-primary" onClick={() => void saveRename()}>
                    {t("settings.save")}
                  </button>
                  <button type="button" className="btn btn-xs btn-ghost" onClick={() => setRenameTarget(null)}>
                    {t("modal.cancel")}
                  </button>
                </div>
              ) : (
                <>
                  <strong>{m.name}</strong>{" "}
                  <span className="small muted">{t("security.added_date", { date: fmtDate(m.created_at) })}</span>
                </>
              )}
            </div>
            <div className="action-group">
              <button
                type="button"
                className="btn btn-xs btn-ghost"
                aria-label="Rename"
                onClick={() => setRenameTarget({ kind: "mfa", id: m.id, value: m.name })}
              >
                <Pencil size={12} aria-hidden="true" />
              </button>
              <button
                type="button"
                className="btn btn-xs btn-danger"
                aria-label="Delete"
                disabled={demoMode || lastMfaRequired}
                title={lastMfaRequired ? t("security.last_mfa_help") : undefined}
                onClick={() => {
                  setConfirmAction({
                    open: true,
                    title: t("confirm.delete_mfa_title"),
                    message: t("confirm.delete_mfa_msg", { name: m.name }),
                    onConfirm: async () => {
                      if (!await verify()) return;
                      await api(`/api/auth/mfa/${m.id}`, "DELETE", {});
                      toast("Authenticator removed");
                      await load();
                      await onUserRefresh();
                    },
                  });
                }}
              >
                <Trash2 size={12} aria-hidden="true" />
              </button>
              {lastMfaRequired && <InfoPopover text={t("security.last_mfa_help")} />}
            </div>
          </div>
        ))}
        {!mfaSetup && (
          <div className="action-group" style={{ marginTop: mfaKeys.length > 0 ? 4 : 0 }}>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={demoMode}
              onClick={async () => {
                try {
                  if (!await verify()) return;
                  const r = await api<{ secret: string; otpauth_url: string }>("/api/auth/mfa/enroll", "POST");
                  setMfaSetup(r);
                } catch (error) { toast((error as Error).message, "error"); }
              }}
            >
              {t("security.mfa_setup_btn")}
            </button>
          </div>
        )}
        {mfaSetup && (
          <div style={{ display: "flex", flexWrap: "wrap", gap: 16, alignItems: "center", marginTop: 8 }}>
            <div style={{ background: "#fff", padding: 10, borderRadius: 8 }}>
              <QRCodeSVG value={mfaSetup.otpauth_url} size={140} />
            </div>
            <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              <div className="small muted">
                {t("security.mfa_secret")} <code className="mono">{mfaSetup.secret}</code>
              </div>
              <input
                maxLength={64}
                aria-label={t("security.mfa_name_placeholder")}
                placeholder={t("security.mfa_name_placeholder")}
                value={mfaName}
                onChange={(e) => setMfaName(stripControlChars(e.target.value, 64))}
              />
              <div className="action-group">
                <input
                  name="one-time-code" autoComplete="one-time-code" inputMode="numeric"
                  aria-label={t("security.mfa_enter_code")}
                  placeholder={t("security.mfa_enter_code")}
                  value={mfaCode}
                  onChange={(e) => setMfaCode(e.target.value)}
                  maxLength={6}
                />
                <button
                  type="button"
                  className="btn btn-primary btn-sm"
                  onClick={async () => {
                    try {
                      await api("/api/auth/mfa/confirm", "POST", { name: mfaName, code: mfaCode });
                      setMfaSetup(null);
                      setMfaCode("");
                      toast("Authenticator added");
                      await load();
                      await onUserRefresh();
                    } catch (err) {
                      toast((err as Error).message);
                    }
                  }}
                >
                  {t("security.mfa_confirm_btn")}
                </button>
                <button type="button" className="btn btn-ghost btn-sm" onClick={() => setMfaSetup(null)}>
                  {t("modal.cancel")}
                </button>
              </div>
            </div>
          </div>
        )}
      </div>

      {/* Passkeys */}
      <div className="card form-section">
        <div className="section-head-row">
          <div className="field-label-row">
            <h3>{t("security.passkeys_heading")}</h3>
            <InfoPopover title={t("security.passkeys_heading")} text={t("account.passkeys.tip")} />
          </div>
          {user.require_passkey && <span className="badge st-running">{t("access.passkey_enforced")}</span>}
        </div>
        <div className="action-group">
          <input
            aria-label={t("security.passkey_placeholder")}
            placeholder={t("security.passkey_placeholder")}
            value={pkLabel}
            maxLength={64}
            onChange={(e) => setPkLabel(stripControlChars(e.target.value,64))}
          />
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={demoMode || !window.isSecureContext || !window.PublicKeyCredential}
            onClick={async () => {
              try {
                if (!await verify()) return;
                const begin = await api<{
                  options: { publicKey: Parameters<typeof startRegistration>[0]["optionsJSON"] };
                  challenge_id: string;
                }>("/api/auth/passkey/register/begin", "POST", { label: pkLabel });
                const att = await startRegistration({ optionsJSON: begin.options.publicKey });
                await api(`/api/auth/passkey/register/finish?challenge_id=${encodeURIComponent(begin.challenge_id)}`, "POST", att);
                toast("Passkey registered");
                await load();
                await onUserRefresh();
              } catch (err) {
                toast((err as Error).message);
              }
            }}
          >
            {t("security.passkey_register")}
          </button>
        </div>
        {passkeys.map((p) => (
          <div key={p.id} className="priority-row">
            <div>
              {renameTarget?.kind === "passkey" && renameTarget.id === p.id ? (
                <div className="action-group">
                  <input
                    maxLength={64}
                    value={renameTarget.value}
                    onChange={(e) => setRenameTarget({ ...renameTarget, value: stripControlChars(e.target.value, 64) })}
                  />
                  <button type="button" className="btn btn-xs btn-primary" onClick={() => void saveRename()}>
                    {t("settings.save")}
                  </button>
                  <button type="button" className="btn btn-xs btn-ghost" onClick={() => setRenameTarget(null)}>
                    {t("modal.cancel")}
                  </button>
                </div>
              ) : (
                <>
                  <strong>{p.label}</strong>{" "}
                  <span className="small muted">{t("security.added_date", { date: fmtDate(p.created_at) })}</span>
                </>
              )}
            </div>
            <div className="action-group">
              <button
                type="button"
                className="btn btn-xs btn-ghost"
                aria-label="Rename"
                onClick={() => setRenameTarget({ kind: "passkey", id: p.id, value: p.label })}
              >
                <Pencil size={12} aria-hidden="true" />
              </button>
              <button
                type="button"
                className="btn btn-xs btn-danger"
                aria-label="Delete"
                disabled={demoMode || lastPasskeyRequired}
                title={lastPasskeyRequired ? t("security.last_passkey_help") : undefined}
                onClick={() => {
                  setConfirmAction({
                    open: true,
                    title: t("confirm.delete_passkey_title"),
                    message: t("confirm.delete_passkey_msg", { name: p.label }),
                    onConfirm: async () => {
                      if (!await verify()) return;
                      await api(`/api/auth/passkeys/${p.id}`, "DELETE", {});
                      toast("Passkey removed");
                      await load();
                      await onUserRefresh();
                    },
                  });
                }}
              >
                <Trash2 size={12} aria-hidden="true" />
              </button>
              {lastPasskeyRequired && <InfoPopover text={t("security.last_passkey_help")} />}
            </div>
          </div>
        ))}
      </div>

      {/* OIDC / SSO Association */}
      {(oidcEnabled || user.oidc_linked) && (
        <div className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("account.oidc_heading")}</h3>
              <InfoPopover title={t("account.oidc_heading")} text={t("account.oidc.tip")} />
            </div>
            {user.oidc_linked ? (
              <span className="badge st-complete">{t("account.oidc_linked")}</span>
            ) : (
              <button type="button" className="btn btn-sm btn-primary" disabled={demoMode} onClick={async () => { if (await verify()) window.location.assign("/api/auth/oidc/link"); }}>
                <Link2 size={13} aria-hidden="true" />
                <span>{t("account.oidc_link_btn")}</span>
              </button>
            )}
          </div>
          <p className="small muted" style={{ margin: 0 }}>
            {user.oidc_linked ? t("account.oidc_linked_desc") : t("account.oidc_unlinked_desc")}
          </p>
        </div>
      )}

      {verificationDialog}
      {/* Confirmation Modal */}
      {confirmAction?.open && (
        <ModalShell open ariaLabel={confirmAction.title} onClose={() => setConfirmAction(null)} locked={confirmBusy}>
            <p className="small muted" style={{ margin: 0 }}>
              {confirmAction.message}
            </p>
            <div className="action-group" style={{ justifyContent: "flex-end" }}>
              <button type="button" className="btn btn-sm btn-ghost" onClick={() => setConfirmAction(null)}>
                {t("modal.cancel")}
              </button>
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={confirmBusy}
                onClick={async () => {
                  setConfirmBusy(true);
                  try {
                    await confirmAction.onConfirm();
                    setConfirmAction(null);
                  } catch (err) {
                    toast((err as Error).message);
                  } finally {
                    setConfirmBusy(false);
                  }
                }}
              >
                {t("confirm.confirm_btn")}
              </button>
            </div>
        </ModalShell>
      )}
    </div>
  );
}
