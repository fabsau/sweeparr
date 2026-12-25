import { usePopupExit } from "../utils/popupExit";
import { useEffect, useRef, useState } from "react";
import { AlertCircle, CheckCircle2, Info, X } from "lucide-react";
import { useTranslation } from "react-i18next";

export type ToastTone = "info" | "success" | "error";
const duration = 5500;

export function Toast({
  id,
  message,
  tone,
  dismiss,
}: {
  id: number;
  message: string;
  tone: ToastTone;
  dismiss: (id: number) => void;
}) {
  const { t } = useTranslation();
  const element = useRef<HTMLDivElement>(null);
  usePopupExit(true, element);
  const remaining = useRef(duration);
  const [hovering, setHovering] = useState(false);
  const [focused, setFocused] = useState(false);
  const paused = hovering || focused;
  const Icon = tone === "error" ? AlertCircle : tone === "success" ? CheckCircle2 : Info;

  useEffect(() => {
    if (paused) return;
    const start = performance.now();
    const timeout = window.setTimeout(() => dismiss(id), Math.max(0, remaining.current));
    return () => {
      window.clearTimeout(timeout);
      remaining.current -= performance.now() - start;
    };
  }, [paused, dismiss, id]);

  return (
    <div
      ref={element}
      className={`toast-item toast-${tone}`}
      role={tone === "error" ? "alert" : "status"}
      onMouseEnter={() => setHovering(true)}
      onMouseLeave={() => setHovering(false)}
      onFocus={() => setFocused(true)}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setFocused(false);
      }}
    >
      <span className="toast-icon" aria-hidden="true">
        <Icon size={17} strokeWidth={1.75} />
      </span>
      <span className="toast-msg">{message}</span>
      <button type="button" className="toast-close" aria-label={t("modal.close")} onClick={() => dismiss(id)}>
        <X size={14} aria-hidden="true" />
      </button>
      <span
        className="toast-progress"
        aria-hidden="true"
        style={{
          animationDuration: `${duration}ms`,
          animationPlayState: paused ? "paused" : "running",
        }}
      />
    </div>
  );
}
