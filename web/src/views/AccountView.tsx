import { RecoveryCodesCard, useRecoveryCodes } from "../components/RecoveryCodes";
import { LoadingState } from "../components/LoadingState";
import { ModalShell } from "../components/Modals";
import type React from "react";
import { useEffect, useRef, useState } from "react";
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
  const recovery = useRecoveryCodes();
  const [recoveryBusy, setRecoveryBusy] = useState(false);
  const hasPassword = Boolean(user.has_password);
  const passwordsAllowed = authenticationPolicy?.password_login_enabled !== false;
  const { verify, dialog: verificationDialog } = useSecurityVerification(user);
  const [username, setUsername] = useState(user.username);
  const [displayName, setDisplayName] = useState(user.display_name || "");
  const [email, setEmail] = useState(user.email || "");
  const [profileBusy, setProfileBusy] = useState(false);
  const [profileError, setProfileError] = useState("");
  const profileDirty =
    username !== user.username || displayName !== (user.display_name || "") || email !== (user.email || "");
  useEffect(() => {
    void user.id;
    setUsername(user.username);
    setDisplayName(user.display_name || "");
    setEmail(user.email || "");
  }, [user.id, user.username, user.display_name, user.email]);
  async function saveProfile(event: React.FormEvent) {
    event.preventDefault();
    setProfileBusy(true);
    setProfileError("");
    try {
      const changes: { username?: string; display_name?: string; email?: string } = {};
      if (username !== user.username) changes.username = username;
      if (displayName !== (user.display_name || "")) changes.display_name = displayName;
      if (email !== (user.email || "")) changes.email = email;
      if ((changes.username !== undefined || changes.email !== undefined) && !(await verify())) return;
      await api("/api/auth/profile", "PATCH", changes);
      await onUserRefresh();
      toast(t("account.profile_saved"), "success");
    } catch (reason) {
      setProfileError((reason as Error).message);
    } finally {
      setProfileBusy(false);
    }
  }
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

  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState("");
  async function load() {
    const [m, p] = await Promise.all([
      api<{ mfa_keys: UserMFARecord[] }>("/api/auth/mfa"),
      api<{ passkeys: PasskeyRecord[] }>("/api/auth/passkeys"),
    ]);
    setMfaKeys(m.mfa_keys || []);
    setPasskeys(p.passkeys || []);
    setLoaded(true);
    setLoadError("");
  }

  const accountRefs = useRef({ load, recoveryStatus: recovery.status, toast, t, onUserRefresh });
  accountRefs.current = { load, recoveryStatus: recovery.status, toast, t, onUserRefresh };
  useEffect(() => {
    void user.id;
    void accountRefs.current.recoveryStatus().catch(() => undefined);
    void accountRefs.current.load().catch((error: Error) => setLoadError(error.message));
  }, [user.id]);

  useEffect(() => {
    const { toast: showToast, t: translate, onUserRefresh: refreshUser } = accountRefs.current;
    const params = new URLSearchParams(window.location.search);
    if (params.get("oidc_account_match") === "1") {
      showToast(translate("auth.oidc_account_match"), "info");
      window.history.replaceState({}, "", window.location.pathname);
    } else if (params.get("security_verified") === "1") {
      showToast(translate("auth.identity_verified"), "success");
      window.history.replaceState({}, "", window.location.pathname);
    } else if (params.get("oidc_linked") === "1") {
      showToast(translate("account.oidc_linked_ok"));
      void refreshUser();
      window.history.replaceState({}, "", window.location.pathname);
    } else if (params.get("oidc_error")) {
      showToast(params.get("oidc_error") || "OIDC link failed");
      window.history.replaceState({}, "", window.location.pathname);
    }
  }, []);

  useEffect(() => {
    onDirtyChange?.(Boolean(profileDirty || newPw || repeatPw || renameTarget || mfaSetup));
    return () => onDirtyChange?.(false);
  }, [profileDirty, newPw, repeatPw, renameTarget, mfaSetup, onDirtyChange]);

  async function handlePasswordChange(event: React.FormEvent) {
    event.preventDefault();
    if (newPw !== repeatPw) {
      setPasswordError(t("auth.pw_mismatch"));
      return;
    }
    setPasswordBusy(true);
    setPasswordError("");
    try {
      if (!(await verify())) return;
      await api("/api/auth/password", "POST", { new_password: newPw });
      setNewPw("");
      setRepeatPw("");
      setPasswordOpen(false);
      toast(t("security.password_saved"), "success");
      await onUserRefresh();
    } catch (error) {
      setPasswordError((error as Error).message);
    } finally {
      setPasswordBusy(false);
    }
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

  if (!loaded)
    return loadError ? (
      <div className="err-banner" role="alert">
        {loadError}
      </div>
    ) : (
      <LoadingState />
    );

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

      <section className="card form-section" aria-label={t("account.identity")}>
        <h3>{t("account.identity")}</h3>
        {profileError && (
          <p className="err-banner" role="alert">
            {profileError}
          </p>
        )}
        <form className="account-profile-form" onSubmit={saveProfile}>
          <div className="field">
            <div className="field-label-row">
              <label htmlFor="account-username">{t("auth.username")}</label>
              <InfoPopover title={t("auth.username")} text={t("account.identity_change_help")} />
            </div>
            <input
              id="account-username"
              name="username"
              autoComplete="username"
              maxLength={64}
              required
              disabled={false}
              value={username}
              onChange={(event) => setUsername(stripControlChars(event.target.value, 64))}
            />
          </div>
          <label className="field" htmlFor="account-display-name">
            <span>{t("auth.display_name")}</span>
            <input
              id="account-display-name"
              name="display_name"
              autoComplete="nickname"
              maxLength={128}
              value={displayName}
              onChange={(event) => setDisplayName(stripControlChars(event.target.value, 128))}
            />
          </label>
          <div className="field account-profile-email">
            <div className="field-label-row">
              <label htmlFor="account-email">{t("account.email")}</label>
              <InfoPopover title={t("account.email")} text={t("account.email_help")} />
            </div>
            <input
              id="account-email"
              type="email"
              name="email"
              autoComplete="email"
              disabled={false}
              maxLength={254}
              value={email}
              onChange={(event) => setEmail(event.target.value)}
            />
          </div>
          <div className="account-profile-actions">
            <span className="field-label-row">
              <button
                type="button"
                className="btn btn-sm"
                disabled={!passwordsAllowed}
                onClick={() => {
                  setPasswordError("");
                  setPasswordOpen(true);
                }}
              >
                {hasPassword ? t("account.change_password") : t("account.set_password")}
              </button>
              <InfoPopover
                title={t("auth.password")}
                text={`${!passwordsAllowed ? t("account.password_global_disabled") : hasPassword ? t("account.password_available") : t("account.password_unset")} ${t("account.global_policy_help")}`}
              />
            </span>
            <button type="submit" className="btn btn-sm btn-primary" disabled={profileBusy || !profileDirty}>
              {t("account.save_profile")}
            </button>
          </div>
        </form>
      </section>
      {passwordOpen && (
        <ModalShell
          open
          locked={passwordBusy}
          ariaLabel={hasPassword ? t("account.change_password") : t("account.set_password")}
          onClose={() => {
            setPasswordOpen(false);
            setNewPw("");
            setRepeatPw("");
          }}
        >
          <form className="form-section" onSubmit={handlePasswordChange}>
            {passwordError && (
              <p className="err-banner" role="alert">
                {passwordError}
              </p>
            )}
            <input
              className="sr-only"
              name="username"
              autoComplete="username"
              value={user.username}
              readOnly
              tabIndex={-1}
              aria-hidden="true"
            />
            <label className="field">
              <span>{t("security.new_pw")}</span>
              <input
                type="password"
                autoComplete="new-password"
                name="new_password"
                value={newPw}
                onChange={(e) => setNewPw(e.target.value)}
                minLength={10}
                maxLength={72}
                required
              />
            </label>
            <label className="field">
              <span>{t("auth.confirm_pw")}</span>
              <input
                type="password"
                autoComplete="new-password"
                name="confirm_password"
                value={repeatPw}
                onChange={(e) => setRepeatPw(e.target.value)}
                minLength={10}
                maxLength={72}
                required
              />
            </label>
            <span className="small muted">{t("auth.password_hint", { min: fmtNum(10) })}</span>
            <div className="modal-actions">
              <button type="submit" className="btn btn-primary" disabled={passwordBusy}>
                {t("security.update_pw")}
              </button>
            </div>
          </form>
        </ModalShell>
      )}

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
                disabled={lastMfaRequired}
                title={lastMfaRequired ? t("security.last_mfa_help") : undefined}
                onClick={() => {
                  setConfirmAction({
                    open: true,
                    title: t("confirm.delete_mfa_title"),
                    message: t("confirm.delete_mfa_msg", { name: m.name }),
                    onConfirm: async () => {
                      if (!(await verify())) return;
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
              disabled={false}
              onClick={async () => {
                try {
                  if (!(await verify())) return;
                  const r = await api<{ secret: string; otpauth_url: string }>("/api/auth/mfa/enroll", "POST");
                  setMfaSetup(r);
                } catch (error) {
                  toast((error as Error).message, "error");
                }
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
                  name="one-time-code"
                  autoComplete="one-time-code"
                  inputMode="numeric"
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
                      if (user.has_password || user.oidc_signin_available) await recovery.ensure();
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
            onChange={(e) => setPkLabel(stripControlChars(e.target.value, 64))}
          />
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={!window.isSecureContext || !window.PublicKeyCredential}
            onClick={async () => {
              try {
                if (!(await verify())) return;
                const begin = await api<{
                  options: { publicKey: Parameters<typeof startRegistration>[0]["optionsJSON"] };
                  challenge_id: string;
                }>("/api/auth/passkey/register/begin", "POST", { label: pkLabel });
                const att = await startRegistration({ optionsJSON: begin.options.publicKey });
                await api(
                  `/api/auth/passkey/register/finish?challenge_id=${encodeURIComponent(begin.challenge_id)}`,
                  "POST",
                  att,
                );
                toast("Passkey registered");
                if (user.has_password || user.oidc_signin_available) await recovery.ensure();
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
                disabled={lastPasskeyRequired}
                title={lastPasskeyRequired ? t("security.last_passkey_help") : undefined}
                onClick={() => {
                  setConfirmAction({
                    open: true,
                    title: t("confirm.delete_passkey_title"),
                    message: t("confirm.delete_passkey_msg", { name: p.label }),
                    onConfirm: async () => {
                      if (!(await verify())) return;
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
      <section className="card form-section" aria-label={t("account.oidc_heading")}>
        <div className="section-head-row">
          <div className="field-label-row">
            <h3>{t("account.oidc_heading")}</h3>
            <InfoPopover title={t("account.oidc_heading")} text={t("account.oidc.tip")} />
          </div>
          <span className={`badge ${user.oidc_linked ? "st-complete" : "st-pending"}`}>
            {t(user.oidc_linked ? "account.oidc_linked" : "account.oidc_not_linked")}
          </span>
        </div>
        <div className="action-group">
          {user.oidc_linked ? (
            <span className="field-label-row">
              <button
                type="button"
                className="btn btn-sm"
                disabled={!user.password_signin_allowed && !user.passkey_signin_allowed}
                onClick={() =>
                  setConfirmAction({
                    open: true,
                    title: t("account.oidc_unlink"),
                    message: t("account.oidc_unlink_confirm"),
                    onConfirm: async () => {
                      if (!(await verify())) return;
                      await api("/api/auth/oidc/link", "DELETE");
                      await onUserRefresh();
                    },
                  })
                }
              >
                {t("account.oidc_unlink")}
              </button>
              {!user.password_signin_allowed && !user.passkey_signin_allowed && (
                <InfoPopover text={t("account.oidc_unlink_blocked")} />
              )}
            </span>
          ) : (
            <span className="field-label-row">
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={demoMode || !oidcEnabled}
                onClick={async () => {
                  if (await verify()) window.location.assign("/api/auth/oidc/link");
                }}
              >
                <Link2 size={13} aria-hidden="true" />
                {t("account.oidc_link_btn")}
              </button>
              {!oidcEnabled && <InfoPopover text={t("account.oidc_unavailable")} />}
            </span>
          )}
        </div>
      </section>

      <RecoveryCodesCard
        enabled={Boolean(
          (user.totp_enabled || user.passkey_count) && (user.has_password || user.oidc_signin_available),
        )}
        remaining={recovery.remaining}
        busy={recoveryBusy}
        onGenerate={() =>
          void (async () => {
            setRecoveryBusy(true);
            try {
              if (await verify()) await recovery.generate();
            } catch (reason) {
              toast((reason as Error).message, "error");
            } finally {
              setRecoveryBusy(false);
            }
          })()
        }
      />
      {recovery.dialog}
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
