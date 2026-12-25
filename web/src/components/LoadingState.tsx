import { useTranslation } from "react-i18next";

export function LoadingState({ overlay = false }: { overlay?: boolean }) {
  const { t } = useTranslation();
  return (
    <div className={`page-loading ${overlay ? "page-loading-overlay" : ""}`} role="status" aria-live="polite">
      <span className="loading-content loading-pulse" aria-hidden="true">
        <i />
        <i />
        <i />
      </span>
      <span className="loading-content">{t("loading.app")}</span>
    </div>
  );
}
