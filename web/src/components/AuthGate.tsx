import { TOTPEnrollment } from "./TOTPEnrollment";
import { useRecoveryCodes } from "./RecoveryCodes";
import { DemoResetButton } from "./DemoResetButton";
import type React from "react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { startAuthentication, startRegistration } from "@simplewebauthn/browser";
import { KeyRound, ShieldCheck, Fingerprint, Activity } from "lucide-react";
import { api } from "../api";
import { sanitizeDigits, stripControlChars } from "../utils/sanitize";
import { Checkbox } from "./Controls";
import type { AuthStatus } from "../types";

interface Props {
  status: AuthStatus;
  onSuccess: () => Promise<void>;
}

export function AuthGate({ status, onSuccess }: Props) {
  const { t } = useTranslation();
  const recovery = useRecoveryCodes();
  const [recovering, setRecovering] = useState(false);
  const [recoveryPassword, setRecoveryPassword] = useState("");
  const [recoveryCode, setRecoveryCode] = useState("");
  const [setupTOTPAdded, setSetupTOTPAdded] = useState(false);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [rememberMe, setRememberMe] = useState(false);
  const canUsePasskeys = window.isSecureContext && Boolean(window.PublicKeyCredential);
  const [displayName, setDisplayName] = useState("");
  const [mfaCode, setMfaCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [setupStep, setSetupStep] = useState<1 | 2>(1);
  const [setupPasskeyAdded, setSetupPasskeyAdded] = useState(false);

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    if (params.has("oidc_account_match")) {
      setError(t("auth.oidc_account_match"));
      params.delete("oidc_account_match");
      window.history.replaceState({}, "", window.location.pathname);
    }
    if (params.has("auth_error")) {
      setError(t("auth.sso_failed"));
      params.delete("auth_error");
      const query = params.toString();
      window.history.replaceState({}, "", window.location.pathname + (query ? `?${query}` : "") + window.location.hash);
    }
  }, [t]);

  async function handleSetup(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    try {
      const navLang = (typeof navigator !== "undefined" && navigator.language) || "de-DE";
      const resolved = Intl.DateTimeFormat(navLang, {
        hour: "numeric",
      }).resolvedOptions();
      const timeFmt = resolved.hour12 ? "12h" : "24h";
      await api("/api/auth/setup", "POST", {
        username,
        password,
        display_name: displayName,
        number_locale: navLang,
        datetime_locale: navLang,
        time_format: timeFmt,
      });
      setSetupStep(2);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function handleSetupPasskey() {
    setError("");
    setBusy(true);
    try {
      const begin = await api<{
        options: {
          publicKey: Parameters<typeof startRegistration>[0]["optionsJSON"];
        };
        challenge_id: string;
      }>("/api/auth/passkey/register/begin", "POST", {
        label: "Primary Passkey",
      });
      const att = await startRegistration({
        optionsJSON: begin.options.publicKey,
      });
      await api(
        `/api/auth/passkey/register/finish?challenge_id=${encodeURIComponent(begin.challenge_id)}`,
        "POST",
        att,
      );
      setSetupPasskeyAdded(true);
      await recovery.ensure();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function finishSetupStep2() {
    setError("");
    setBusy(true);
    try {
      await onSuccess();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function handleLogin(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    try {
      await api("/api/auth/login", "POST", {
        username,
        password,
        remember_me: rememberMe,
      });
      await onSuccess();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function handleMFA(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    try {
      await api("/api/auth/mfa/verify", "POST", { code: mfaCode });
      await onSuccess();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function handlePasskey() {
    setError("");
    setBusy(true);
    try {
      const asSecondFactor = status.mfa_pending;
      const begin = await api<{
        options: {
          publicKey: Parameters<typeof startAuthentication>[0]["optionsJSON"];
        };
        challenge_id: string;
      }>(asSecondFactor ? "/api/auth/passkey/mfa/begin" : "/api/auth/passkey/login/begin", "POST", {
        username: username.trim(),
      });
      const assertion = await startAuthentication({
        optionsJSON: begin.options.publicKey,
      });
      if (asSecondFactor) {
        await api("/api/auth/passkey/mfa/finish", "POST", {
          challenge_id: begin.challenge_id,
          assertion,
        });
      } else {
        await api(
          `/api/auth/passkey/login/finish?challenge_id=${encodeURIComponent(begin.challenge_id)}&remember_me=${rememberMe}`,
          "POST",
          assertion,
        );
      }
      await onSuccess();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  if (recovering)
    return (
      <main className="auth-shell">
        <form
          className="auth-card"
          onSubmit={async (event) => {
            event.preventDefault();
            setBusy(true);
            setError("");
            try {
              await api("/api/auth/recover", "POST", { username, password: recoveryPassword, code: recoveryCode });
              setRecoveryCode("");
              setRecoveryPassword("");
              await onSuccess();
            } catch (reason) {
              setError((reason as Error).message);
            } finally {
              setBusy(false);
            }
          }}
        >
          <h1>{t("recovery.sign_in")}</h1>
          <p className="small muted">{t("recovery.reset_help")}</p>
          {error && (
            <div className="err-banner" role="alert">
              {error}
            </div>
          )}
          <label className="field">
            <span>{t("auth.username")}</span>
            <input
              required
              autoComplete="username"
              value={username}
              maxLength={64}
              onChange={(event) => setUsername(event.target.value)}
            />
          </label>
          {!status.mfa_pending && status.authentication_policy?.password_login_enabled !== false && (
            <label className="field">
              <span>{t("auth.password")}</span>
              <input
                type="password"
                autoComplete="current-password"
                value={recoveryPassword}
                maxLength={256}
                onChange={(event) => setRecoveryPassword(event.target.value)}
                required
              />
            </label>
          )}
          <p className="small muted">{t("recovery.primary_help")}</p>
          <label className="field">
            <span>{t("recovery.code")}</span>
            <input
              required
              type="password"
              autoComplete="off"
              value={recoveryCode}
              maxLength={40}
              onChange={(event) => setRecoveryCode(event.target.value)}
            />
          </label>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {t("recovery.sign_in")}
          </button>
          <button
            type="button"
            className="btn btn-ghost"
            disabled={busy}
            onClick={() => {
              setRecovering(false);
              setRecoveryCode("");
              setRecoveryPassword("");
              setError("");
            }}
          >
            {t("modal.cancel")}
          </button>
        </form>
      </main>
    );

  if (status.needs_setup || setupStep === 2) {
    if (setupStep === 2) {
      return (
        <main className="auth-shell">
          <div className="auth-card" aria-label={t("auth.setup_security_title")}>
            <div className="auth-head">
              <Fingerprint size={28} color="#e5a00d" aria-hidden="true" />
              <div>
                <h1>{t("auth.setup_security_title")}</h1>
                <div className="small muted">{t("auth.setup_security_desc")}</div>
              </div>
            </div>
            {error && (
              <div className="err-banner" role="alert">
                {error}
              </div>
            )}
            <button
              type="button"
              className="btn"
              disabled={busy || setupPasskeyAdded || !canUsePasskeys}
              onClick={() => void handleSetupPasskey()}
            >
              <Fingerprint size={16} aria-hidden="true" />{" "}
              {setupPasskeyAdded ? t("auth.passkey_registered") : t("security.passkey_register")}
            </button>
            <TOTPEnrollment
              onEnrolled={async () => {
                setSetupTOTPAdded(true);
                await recovery.ensure();
              }}
            />
            {recovery.dialog}
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void finishSetupStep2()}>
              {setupPasskeyAdded || setupTOTPAdded ? t("confirm.confirm_btn") : t("auth.setup_skip_btn")}
            </button>
          </div>
        </main>
      );
    }
    return (
      <main className="auth-shell">
        <form className="auth-card" onSubmit={handleSetup} aria-label={t("auth.setup_title")}>
          <div className="auth-head">
            <ShieldCheck size={28} color="#e5a00d" aria-hidden="true" />
            <div>
              <h1>{t("auth.setup_title")}</h1>
              <div className="small muted">{t("auth.setup_subtitle")}</div>
            </div>
          </div>
          {error && (
            <div className="err-banner" role="alert">
              {error}
            </div>
          )}
          <label className="field">
            <span>{t("auth.admin_username")}</span>
            <input
              name="username"
              autoComplete="username"
              value={username}
              onChange={(e) => setUsername(stripControlChars(e.target.value, 64))}
              required
              minLength={2}
              maxLength={64}
              autoFocus
            />
          </label>
          <label className="field">
            <span>{t("auth.display_name")}</span>
            <input
              value={displayName}
              onChange={(e) => setDisplayName(stripControlChars(e.target.value, 128))}
              maxLength={128}
              placeholder={t("auth.optional")}
            />
          </label>
          <label className="field">
            <span>{t("auth.password_min8")}</span>
            <input
              name="password"
              autoComplete="new-password"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value.slice(0, 256))}
              required
              minLength={10}
              maxLength={256}
            />
            <span className="small muted">{t("auth.password_hint", { min: 10 })}</span>
          </label>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {t("auth.create_admin")}
          </button>
        </form>
      </main>
    );
  }

  if (status.mfa_pending) {
    return (
      <main className="auth-shell">
        <form className="auth-card" onSubmit={handleMFA} aria-label={t("auth.mfa_title")}>
          <div className="auth-head">
            <KeyRound size={28} color="#e5a00d" aria-hidden="true" />
            <div>
              <h1>{t("auth.mfa_title")}</h1>
              <div className="small muted">{t("auth.mfa_subtitle")}</div>
            </div>
          </div>
          {error && (
            <div className="err-banner" role="alert">
              {error}
            </div>
          )}
          {status.mfa_totp !== false && (
            <>
              <label className="field">
                <span>{t("auth.mfa_code")}</span>
                <input
                  name="one-time-code"
                  autoComplete="one-time-code"
                  value={mfaCode}
                  onChange={(e) => setMfaCode(sanitizeDigits(e.target.value, 6))}
                  placeholder="123456"
                  inputMode="numeric"
                  maxLength={6}
                  required
                  autoFocus
                />
              </label>
              <button type="submit" className="btn btn-primary" disabled={busy}>
                {t("auth.verify_code")}
              </button>
            </>
          )}
          <button
            type="button"
            className="btn btn-ghost"
            disabled={busy}
            onClick={() => {
              setError("");
              setUsername(status.user?.username || username);
              setRecovering(true);
            }}
          >
            {t("recovery.use_code")}
          </button>
          {status.mfa_passkey && (
            <button
              type="button"
              className="btn"
              disabled={busy || !canUsePasskeys}
              onClick={() => void handlePasskey()}
            >
              <Fingerprint size={16} aria-hidden="true" /> {t("auth.verify_passkey")}
            </button>
          )}
          <button
            type="button"
            className="btn btn-ghost"
            onClick={async () => {
              await api("/api/auth/logout", "POST");
              await onSuccess();
            }}
          >
            {t("modal.cancel")}
          </button>
        </form>
      </main>
    );
  }

  return (
    <main className="auth-shell">
      <form className="auth-card" onSubmit={handleLogin} aria-label={t("auth.signin_title")}>
        <div className="auth-head">
          <Activity size={28} strokeWidth={1.75} color="var(--accent-ink)" aria-hidden="true" />
          <div>
            <h1>Sweeparr</h1>
          </div>
        </div>
        {error && (
          <div className="err-banner" role="alert">
            {error}
          </div>
        )}
        {status.demo_credentials && (
          <div className="ro-info-card auth-demo-card">
            <strong>{t("auth.demo")}</strong>
            <span className="small">{t("auth.demo_resets")}</span>
            {status.demo_credentials.accounts.map((account) => (
              <section className="demo-login-account" aria-label={t(`role.${account.role}`)} key={account.username}>
                <h3>{t(`role.${account.role}`)}</h3>
                <div className="demo-login-credentials">
                  <div>
                    {t("auth.username")}: <code>{account.username}</code>
                  </div>
                  <div>
                    {t("auth.password")}: <code>{account.password || t("auth.demo_changed")}</code>
                  </div>
                </div>
                <button
                  type="button"
                  className="btn btn-xs btn-primary"
                  disabled={!account.password}
                  onClick={() => {
                    setUsername(account.username);
                    setPassword(account.password);
                  }}
                >
                  <KeyRound size={14} aria-hidden="true" />
                  {t("auth.demo_use_role", { role: t(`role.${account.role}`) })}
                </button>
              </section>
            ))}
            <DemoResetButton login />
          </div>
        )}
        {(status.authentication_policy?.password_login_enabled !== false ||
          status.authentication_policy?.allow_direct_passkey !== false) && (
          <label className="field">
            <span>{t("auth.username")}</span>
            <input
              name="username"
              autoComplete="username"
              value={username}
              onChange={(e) => setUsername(stripControlChars(e.target.value, 64))}
              maxLength={64}
              required={status.authentication_policy?.password_login_enabled !== false}
              autoFocus
              placeholder={
                status.authentication_policy?.password_login_enabled === false ? t("auth.optional") : undefined
              }
            />
          </label>
        )}
        {status.authentication_policy?.password_login_enabled !== false && (
          <label className="field">
            <span>{t("auth.password")}</span>
            <input
              name="password"
              autoComplete="current-password"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value.slice(0, 256))}
              maxLength={256}
              required
            />
          </label>
        )}
        <Checkbox checked={rememberMe} onChange={setRememberMe} label={t("auth.remember_me")} />
        {status.authentication_policy?.password_login_enabled !== false && (
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {t("auth.signin")}
          </button>
        )}

        {(canUsePasskeys || status.oidc_enabled) && <div className="auth-divider">{t("auth.or")}</div>}
        {canUsePasskeys && status.authentication_policy?.allow_direct_passkey !== false && (
          <button type="button" className="btn" onClick={handlePasskey} disabled={busy}>
            <Fingerprint size={16} aria-hidden="true" /> {t("auth.signin_passkey")}
          </button>
        )}
        {status.oidc_enabled && (
          <a
            className="btn btn-blue"
            href={`/api/auth/oidc/login?remember_me=${rememberMe}`}
            style={{ textDecoration: "none" }}
          >
            {t("auth.signin_oidc")}
          </a>
        )}
        <button
          type="button"
          className="btn btn-ghost"
          disabled={busy}
          onClick={() => {
            setError("");
            setUsername(status.user?.username || username);
            setRecovering(true);
          }}
        >
          {t("recovery.use_code")}
        </button>
      </form>
    </main>
  );
}
