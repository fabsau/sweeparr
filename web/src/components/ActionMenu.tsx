import { useId, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { ChevronDown, SlidersHorizontal } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useClickOutside } from "./Controls";

export function ActionMenu({ label, children }: { label?: string; children: (close: () => void) => ReactNode }) {
  const { t } = useTranslation();
  const id = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  const popup = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState<CSSProperties | null>(null);
  function close() {
    setPosition(null);
  }
  useClickOutside(popup, Boolean(position), close, trigger);
  useLayoutEffect(() => {
    if (position)
      popup.current?.querySelector<HTMLElement>("[role=menuitem]:not(:disabled)")?.focus({ preventScroll: true });
  }, [position]);
  return (
    <>
      <button
        ref={trigger}
        type="button"
        className="btn btn-sm btn-primary action-menu-trigger"
        aria-expanded={Boolean(position)}
        aria-haspopup="menu"
        aria-controls={position ? id : undefined}
        aria-label={label}
        onClick={(event) => {
          if (position) {
            close();
            return;
          }
          const rect = event.currentTarget.getBoundingClientRect();
          const width = Math.min(290, window.innerWidth - 24);
          const below = window.innerHeight - rect.bottom;
          const up = below < 300 && rect.top > below;
          setPosition({
            width,
            left: Math.max(12, Math.min(rect.right - width, window.innerWidth - width - 12)),
            top: up ? "auto" : rect.bottom + 6,
            bottom: up ? window.innerHeight - rect.top + 6 : "auto",
            maxHeight: Math.min(420, (up ? rect.top : below) - 16),
            right: "auto",
          });
        }}
      >
        <SlidersHorizontal size={13} aria-hidden="true" />
        {t("overview.actions_btn")}
        <ChevronDown size={13} aria-hidden="true" />
      </button>
      {position &&
        createPortal(
          <div
            ref={popup}
            id={id}
            role="menu"
            aria-label={label ?? t("overview.actions_btn")}
            className="dropdown-menu shared-action-menu"
            style={position}
            onKeyDown={(event) => {
              if (event.key === "Escape") trigger.current?.focus();
              if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
              const items = [...event.currentTarget.querySelectorAll<HTMLElement>("[role=menuitem]:not(:disabled)")];
              const index = items.indexOf(document.activeElement as HTMLElement);
              const next =
                event.key === "Home"
                  ? 0
                  : event.key === "End"
                    ? items.length - 1
                    : (index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length;
              event.preventDefault();
              items[next]?.focus();
            }}
          >
            {children(close)}
          </div>,
          document.body,
        )}
    </>
  );
}
