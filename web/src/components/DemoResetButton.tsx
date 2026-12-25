import { ConfirmModal } from "./Controls";
import { useState } from "react";
import { RotateCcw } from "lucide-react";
import { useTranslation } from "react-i18next";
import { api } from "../api";
import type { AuthStatus } from "../types";

export async function resetDemo() {
  const previous = await api<{ reset_at: number }>("/api/demo/reset", "POST", {});
  // The demo restarts its server and database together. Wait through that
  // restart so reloading cannot leave the browser on a connection error page.
  for (let attempt = 0; attempt < 20; attempt++) {
    await new Promise((resolve) => setTimeout(resolve, 500));
    try {
      const current = await api<AuthStatus>("/api/auth/status");
      if (current.demo_credentials?.reset_at !== previous.reset_at && current.demo_credentials?.accounts.length) return;
    } catch {
      // The listener is briefly unavailable while the isolated state is seeded.
    }
  }
  throw new Error("Demo reset timed out");
}

export function DemoResetButton({ login = false }: { login?: boolean }) {
  const { t } = useTranslation();
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  return (
    <>
      <span className="demo-reset-action">
        <button type="button" className="btn btn-xs btn-primary" disabled={busy} onClick={() => setConfirm(true)}>
          <RotateCcw size={12} />
          {t(login ? "auth.demo_reset_login" : "auth.demo_reset_now")}
        </button>
        {error && (
          <span className="small" role="alert">
            {error}
          </span>
        )}
      </span>
      <ConfirmModal
        open={confirm}
        title={t("auth.demo_reset_login")}
        message={t("auth.demo_reset_confirm")}
        confirmLabel={t("auth.demo_reset_login")}
        busy={busy}
        onCancel={() => setConfirm(false)}
        onConfirm={async () => {
          setBusy(true);
          setError("");
          try {
            await resetDemo();
            window.location.reload();
          } catch {
            setConfirm(false);
            setError(t("auth.demo_reset_failed"));
            setBusy(false);
          }
        }}
      />
    </>
  );
}
