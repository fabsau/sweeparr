import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { startAuthentication } from "@simplewebauthn/browser";
import { api } from "../api";
import type { User } from "../types";
import { ModalShell } from "./Modals";
import { sanitizeDigits } from "../utils/sanitize";

// One verification flow for enrollment, password changes and administrator actions.
export function useSecurityVerification(user: User) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const pending = useRef<((ok: boolean) => void) | null>(null);
  useEffect(
    () => () => {
      pending.current?.(false);
    },
    [],
  );
  const needsSSO = !user.has_password && !user.passkey_count;
  const hasLocal = Boolean(user.has_password || user.totp_enabled || user.passkey_count);
  function finish(ok: boolean) {
    pending.current?.(ok);
    pending.current = null;
    setOpen(false);
    setPassword("");
    setCode("");
    setError("");
  }
  async function verify(): Promise<boolean> {
    let verificationError = "";
    try {
      const state = await api<{ verified: boolean }>("/api/auth/verification");
      if (state.verified) return true;
    } catch (reason) {
      verificationError = (reason as Error).message;
    }
    if (pending.current) return Promise.resolve(false);
    setPassword("");
    setCode("");
    setError(verificationError);
    setOpen(true);
    return new Promise((resolve) => {
      pending.current = resolve;
    });
  }
  const dialog = (
    <ModalShell open={open} locked={busy} ariaLabel={t("auth.verify_identity")} onClose={() => finish(false)}>
      <form
        className="form-section"
        onSubmit={async (event) => {
          event.preventDefault();
          setBusy(true);
          setError("");
          try {
            let proof = {};
            if ((user.passkey_count || 0) > 0) {
              const begin = await api<{
                options: { publicKey: Parameters<typeof startAuthentication>[0]["optionsJSON"] };
                challenge_id: string;
              }>("/api/auth/passkey/stepup/begin", "POST");
              const assertion = await startAuthentication({ optionsJSON: begin.options.publicKey });
              proof = { passkey_challenge_id: begin.challenge_id, passkey_assertion: assertion };
            }
            await api("/api/auth/reauth", "POST", { password, mfa_code: code, ...proof });
            finish(true);
          } catch (reason) {
            setError((reason as Error).message);
          } finally {
            setBusy(false);
          }
        }}
      >
        <p className="small muted">{t("auth.verify_identity_help")}</p>
        {error && (
          <div role="alert" className="err-banner">
            {error}
          </div>
        )}
        {user.has_password && (
          <label className="field">
            <span>{t("security.current_pw")}</span>
            <input
              type="password"
              name="password"
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              maxLength={256}
              required
              autoFocus
            />
          </label>
        )}
        {user.totp_enabled && (
          <label className="field">
            <span>{t("auth.mfa_code")}</span>
            <input
              name="one-time-code"
              autoComplete="one-time-code"
              inputMode="numeric"
              value={code}
              onChange={(e) => setCode(sanitizeDigits(e.target.value, 6))}
              maxLength={6}
              required
            />
          </label>
        )}
        {Boolean(user.passkey_count) && <p className="small muted">{t("auth.verify_passkey")}</p>}
        {needsSSO && user.oidc_linked && (
          <a className="btn btn-primary" href="/api/auth/oidc/reauth">
            {t("auth.verify_sso")}
          </a>
        )}
        {needsSSO && user.oidc_linked && <p className="small muted">{t("auth.verify_sso_help")}</p>}
        <div className="modal-actions">
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => finish(false)}>
            {t("modal.cancel")}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy || (!hasLocal && !user.oidc_linked)}>
            {t("confirm.confirm_btn")}
          </button>
        </div>
      </form>
    </ModalShell>
  );
  return { verify, dialog };
}
