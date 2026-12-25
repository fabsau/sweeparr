import { useLayoutEffect, type RefObject } from "react";

// Keep only an inert visual snapshot for the shared exit animation. This also
// covers conditionally mounted dialogs: React can release their state at once.
export function usePopupExit(open: boolean, ref: RefObject<HTMLElement | null>) {
  useLayoutEffect(() => {
    if (!open || !ref.current) return;
    const root = ref.current;
    const selector = ".modal,.modal-backdrop,.info-popover-box,.dropdown-menu,.select-menu,.toast-item";
    const popup = root.matches(selector) ? root : root.querySelector<HTMLElement>(selector);
    if (!popup) return;
    const fixed = getComputedStyle(popup).position === "fixed";
    const placement = popup.getBoundingClientRect();
    return () => {
      if (!popup.animate || window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) return;
      const clone = popup.cloneNode(true) as HTMLElement;
      clone.inert = true;
      clone.setAttribute("aria-hidden", "true");
      clone.removeAttribute("id");
      for (const node of clone.querySelectorAll("[id]")) {
        node.removeAttribute("id");
      }
      clone.style.pointerEvents = "none";
      clone.style.animation = "none";
      // Portals are fixed; non-portal menus retain their viewport placement.
      if (!fixed) {
        const box = popup.isConnected ? popup.getBoundingClientRect() : placement;
        Object.assign(clone.style, {
          position: "fixed",
          left: `${box.left}px`,
          top: `${box.top}px`,
          width: `${box.width}px`,
          height: `${box.height}px`,
          right: "auto",
          bottom: "auto",
          transform: "none",
        });
      }
      if (clone.classList.contains("toast-item")) clone.style.zIndex = "200";
      document.body.append(clone);
      const animation = clone.animate([{ opacity: 1 }, { opacity: 0 }], {
        duration: 140,
        easing: "ease-out",
        fill: "forwards",
      });
      animation.onfinish = () => clone.remove();
      animation.oncancel = () => clone.remove();
    };
  }, [open, ref]);
}
