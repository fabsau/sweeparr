import { Download, Smartphone } from "lucide-react";
import { useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";
import { getPWAState, promptInstallation, subscribePWA } from "../pwa";
import { ModalShell } from "./Modals";
import { InfoPopover } from "./Controls";

export function InstallApp({ showText = true }: { showText?: boolean }) {
  const { t } = useTranslation();
  const state = useSyncExternalStore(subscribePWA, getPWAState);
  const [open, setOpen] = useState(false);
  if (state.standalone) return null;
  return (
    <>
      <button
        type="button"
        className="nav-item"
        aria-label={t("pwa.title")}
        title={showText ? undefined : t("pwa.title")}
        onClick={() => setOpen(true)}
      >
        <Smartphone size={17} strokeWidth={1.5} aria-hidden="true" />
        {showText && <span>{t("pwa.title")}</span>}
      </button>
      <ModalShell open={open} ariaLabel={t("pwa.title")} onClose={() => setOpen(false)}>
        <p className="muted small">{t(state.installed ? "pwa.installed" : "pwa.intro")}</p>
        {!window.isSecureContext && (
          <p className="notice notice-warn" role="status">
            {t("pwa.secure")}
          </p>
        )}
        {state.failed && (
          <p className="notice notice-warn" role="status">
            {t("pwa.failed")}
          </p>
        )}
        {state.canInstall && (
          <button
            type="button"
            className="btn btn-primary"
            disabled={state.busy}
            onClick={() => void promptInstallation()}
          >
            <Download size={16} aria-hidden="true" />
            {t("pwa.install")}
          </button>
        )}
        <dl className="pwa-instructions">
          <dt>Android</dt>
          <dd>{t("pwa.android")}</dd>
          <dt>iPhone / iPad</dt>
          <dd>{t("pwa.ios")}</dd>
          <dt>{t("pwa.desktop")}</dt>
          <dd>{t("pwa.computer")}</dd>
        </dl>
        <div className="field-label-row small muted">
          <span>{t("pwa.launch")}</span>
          <InfoPopover title={t("pwa.title")} text={t("pwa.help")} />
        </div>
      </ModalShell>
    </>
  );
}
