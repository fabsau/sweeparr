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

  useEffect(() => {
    const node = element.current;
    if (!node) return;
    const onEnter = () => setHovering(true);
    const onLeave = () => setHovering(false);
    const onFocusIn = () => setFocused(true);
    const onFocusOut = (event: FocusEvent) => {
      if (!node.contains(event.relatedTarget as Node | null)) setFocused(false);
    };
    node.addEventListener("mouseenter", onEnter);
    node.addEventListener("mouseleave", onLeave);
    node.addEventListener("focusin", onFocusIn);
    node.addEventListener("focusout", onFocusOut);
    return () => {
      node.removeEventListener("mouseenter", onEnter);
      node.removeEventListener("mouseleave", onLeave);
      node.removeEventListener("focusin", onFocusIn);
      node.removeEventListener("focusout", onFocusOut);
    };
  }, []);

  return (
    <div ref={element} className={`toast-item toast-${tone}`} role={tone === "error" ? "alert" : "status"}>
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
