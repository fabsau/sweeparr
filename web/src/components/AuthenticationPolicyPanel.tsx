import { LoadingState } from "./LoadingState";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { api } from "../api";
import type { AuthenticationPolicy, User } from "../types";
import { Checkbox, InfoPopover } from "./Controls";
import { useSecurityVerification } from "./SecurityVerification";

export function AuthenticationPolicyPanel({
  user,
  demoMode: _demoMode,
  onDirtyChange,
  toast,
  scope = "global",
}: {
  scope?: "global" | "oidc";
  user: User;
  demoMode: boolean;
  onDirtyChange: (dirty: boolean) => void;
  toast: (message: string) => void;
}) {
  const { t } = useTranslation();
  const [saved, setSaved] = useState<AuthenticationPolicy | null>(null);
  const [draft, setDraft] = useState<AuthenticationPolicy | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const { verify, dialog } = useSecurityVerification(user);
  const dirty = JSON.stringify(saved) !== JSON.stringify(draft);
  useEffect(() => {
    let active = true;
    api<AuthenticationPolicy>("/api/admin/authentication-policy")
      .then((value) => {
        if (active) {
          setSaved(value);
          setDraft(value);
        }
      })
      .catch((reason: Error) => {
        if (active) setError(reason.message);
      });
    return () => {
      active = false;
    };
  }, []);
  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);
  const fields: { key: keyof AuthenticationPolicy; label: string; help: string }[] = [
    { key: "password_login_enabled", label: "access.policy_password", help: "access.policy_password_help" },
    { key: "allow_direct_passkey", label: "security.direct_passkey", help: "access.policy_direct_help" },
    { key: "require_mfa", label: "access.policy_totp", help: "access.policy_totp_help" },
    { key: "require_passkey", label: "access.policy_passkey", help: "access.policy_passkey_help" },
    { key: "passkey_require_mfa", label: "security.passkey_require_mfa", help: "access.policy_passkey_totp_help" },
    { key: "oidc_require_mfa", label: "access.policy_oidc_totp", help: "access.policy_oidc_totp_help" },
    { key: "oidc_require_passkey", label: "access.policy_oidc_passkey", help: "access.policy_oidc_passkey_help" },
  ];
  const visibleFields = fields.filter(({ key }) =>
    scope === "oidc" ? key.startsWith("oidc_") : !key.startsWith("oidc_"),
  );
  const heading = scope === "oidc" ? "access.oidc_verification" : "access.authentication_policy";
  if (!draft)
    return error ? (
      <p className="err-banner" role="alert">
        {error}
      </p>
    ) : (
      <LoadingState />
    );
  return (
    <section className={scope === "oidc" ? "form-section" : "card form-section"} aria-label={t(heading)}>
      <div className="field-label-row">
        <h3>{t(heading)}</h3>
        <InfoPopover
          title={t(heading)}
          text={
            scope === "oidc"
              ? `${t("access.policy_oidc_totp_help")} ${t("access.policy_oidc_passkey_help")}`
              : `${t("access.authentication_policy_help")} ${t("access.policy_enrollment_help")}`
          }
        />
      </div>
      {error && (
        <p className="err-banner" role="alert">
          {error}
        </p>
      )}
      {draft && (
        <form
          className="authentication-policy-fields"
          onSubmit={async (event) => {
            event.preventDefault();
            setBusy(true);
            setError("");
            try {
              if (!(await verify())) return;
              const value = await api<AuthenticationPolicy>(
                "/api/admin/authentication-policy",
                "PATCH",
                Object.fromEntries(visibleFields.map(({ key }) => [key, draft[key]])),
              );
              setSaved(value);
              setDraft(value);
              toast(t("access.policy_saved"));
              window.dispatchEvent(new CustomEvent("sweeparr:auth-policy-changed"));
            } catch (reason) {
              setError((reason as Error).message);
            } finally {
              setBusy(false);
            }
          }}
        >
          {visibleFields.map(({ key, label, help }) => (
            <div key={key} className="authentication-policy-option">
              <div className="field-label-row">
                <Checkbox
                  checked={draft[key]}
                  disabled={busy}
                  label={t(label)}
                  onChange={(checked) => setDraft({ ...draft, [key]: checked })}
                />
                <InfoPopover title={t(label)} text={t(help)} />
              </div>
            </div>
          ))}
          <div className="modal-actions">
            <button type="submit" className="btn btn-primary" disabled={busy || !dirty}>
              {t("settings.save")}
            </button>
          </div>
        </form>
      )}
      {dialog}
    </section>
  );
}
