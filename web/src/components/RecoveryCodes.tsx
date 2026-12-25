import { useEffect, useRef, useState } from "react";
import { Download, KeyRound } from "lucide-react";
import { useTranslation } from "react-i18next";
import { api } from "../api";
import { Checkbox, InfoPopover } from "./Controls";
import { ModalShell } from "./Modals";

// Enrollment and account management use the same one-time display and acknowledgement.
export function useRecoveryCodes() {
  const { t } = useTranslation();
  const [remaining, setRemaining] = useState<number>();
  const [codes, setCodes] = useState<string[]>([]);
  const [saved, setSaved] = useState(false);
  const pending = useRef<(() => void) | null>(null);
  useEffect(
    () => () => {
      pending.current?.();
    },
    [],
  );
  async function status() {
    const result = await api<{ remaining: number }>("/api/auth/recovery-codes");
    setRemaining(result.remaining);
    return result.remaining;
  }
  async function generate() {
    const result = await api<{ codes: string[] }>("/api/auth/recovery-codes", "POST");
    setCodes(result.codes);
    setSaved(false);
    setRemaining(result.codes.length);
    await new Promise<void>((resolve) => {
      pending.current = resolve;
    });
  }
  async function ensure() {
    if ((await status()) === 0) await generate();
  }
  function finish() {
    if (!saved) return;
    setCodes([]);
    pending.current?.();
    pending.current = null;
  }
  const dialog = (
    <ModalShell open={codes.length > 0} locked={!saved} ariaLabel={t("recovery.title")} onClose={finish}>
      <p className="small muted">{t("recovery.store_help")}</p>
      <div className="recovery-codes">
        {codes.map((code) => (
          <code key={code}>{code}</code>
        ))}
      </div>
      <div className="modal-actions">
        <button
          type="button"
          className="btn btn-sm"
          onClick={() => {
            const blob = new Blob([`Sweeparr — ${t("recovery.title")}\n\n${codes.join("\n")}\n`], {
              type: "text/plain;charset=utf-8",
            });
            const url = URL.createObjectURL(blob);
            const link = document.createElement("a");
            link.href = url;
            link.download = "sweeparr-recovery-codes.txt";
            link.click();
            window.setTimeout(() => URL.revokeObjectURL(url), 1000);
          }}
        >
          <Download size={14} />
          {t("recovery.download")}
        </button>
      </div>
      <Checkbox checked={saved} onChange={setSaved} label={t("recovery.saved")} />
      <div className="modal-actions">
        <button type="button" className="btn btn-primary" disabled={!saved} onClick={finish}>
          {t("confirm.confirm_btn")}
        </button>
      </div>
    </ModalShell>
  );
  return { remaining, status, generate, ensure, dialog };
}

export function RecoveryCodesCard({
  enabled,
  remaining,
  busy,
  onGenerate,
}: {
  enabled: boolean;
  remaining?: number;
  busy: boolean;
  onGenerate: () => void;
}) {
  const { t } = useTranslation();
  return (
    <section className="card form-section">
      <div className="field-label-row">
        <h3>
          <KeyRound size={16} aria-hidden="true" /> {t("recovery.title")}
        </h3>
        <InfoPopover text={t("recovery.help")} />
      </div>
      {remaining !== undefined && <span className="small muted">{t("recovery.remaining", { count: remaining })}</span>}
      <div className="field-label-row">
        <button type="button" className="btn btn-sm" disabled={!enabled || busy} onClick={onGenerate}>
          {t(remaining ? "recovery.replace" : "recovery.generate")}
        </button>
        <InfoPopover text={t(enabled ? "recovery.replace_help" : "recovery.primary_help")} />
      </div>
    </section>
  );
}
