import { useState } from "react";
import { useTranslation } from "react-i18next";
import { QRCodeSVG } from "qrcode.react";
import { api } from "../api";
import { sanitizeDigits } from "../utils/sanitize";

export function TOTPEnrollment({ onEnrolled }: { onEnrolled: () => Promise<void> }) {
  const { t } = useTranslation();
  const [setup, setSetup] = useState<{ secret: string; otpauth_url: string }>();
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [error, setError] = useState("");
  async function run(confirm: boolean) {
    setBusy(true);
    setError("");
    try {
      if (confirm) {
        await api("/api/auth/mfa/confirm", "POST", { name: t("security.mfa_heading"), code });
        setSetup(undefined);
        setCode("");
        setDone(true);
        await onEnrolled();
      } else setSetup(await api("/api/auth/mfa/enroll", "POST"));
    } catch (reason) {
      setError((reason as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="form-section">
      {error && (
        <div className="err-banner" role="alert">
          {error}
        </div>
      )}
      {!setup && (
        <button type="button" className="btn" disabled={busy || done} onClick={() => void run(false)}>
          {t(done ? "security.mfa_enabled" : "security.mfa_setup_btn")}
        </button>
      )}
      {setup && (
        <>
          <div className="totp-qr">
            <QRCodeSVG value={setup.otpauth_url} size={140} />
          </div>
          <span className="small muted">
            {t("security.mfa_secret")} <code>{setup.secret}</code>
          </span>
          <label className="field">
            <span>{t("auth.mfa_code")}</span>
            <input
              value={code}
              onChange={(event) => setCode(sanitizeDigits(event.target.value, 6))}
              inputMode="numeric"
              autoComplete="one-time-code"
              maxLength={6}
            />
          </label>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || code.length !== 6}
            onClick={() => void run(true)}
          >
            {t("auth.verify_code")}
          </button>
        </>
      )}
    </div>
  );
}
