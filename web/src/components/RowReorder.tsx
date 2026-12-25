import { useState } from "react";
import { ArrowDown, ArrowUp } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useMediaMatch } from "./DataTable";

export function useRowReorder(ids: string[], enabled: boolean, move: (from: string, to: string) => void) {
  const desktop = useMediaMatch("(min-width: 1051px) and (pointer: fine)");
  const [drag, setDrag] = useState<string | null>(null);
  const [over, setOver] = useState<string | null>(null);
  const canDrag = enabled && desktop;
  const reset = () => {
    setDrag(null);
    setOver(null);
  };
  return {
    canDrag,
    rowProps: (id: string) => {
      const draggable = canDrag && ids.includes(id);
      const origin = drag ? ids.indexOf(drag) : -1;
      const target = ids.indexOf(id);
      return {
        draggable,
        className: `${draggable ? "row-draggable" : ""} ${drag === id ? "dragging" : ""} ${origin >= 0 && origin !== target && over === id ? (origin < target ? "drop-after" : "drop-before") : ""}`,
        onDragStart: (event: React.DragEvent) => {
          if (!draggable) {
            event.preventDefault();
            return;
          }
          setDrag(id);
          event.dataTransfer.effectAllowed = "move";
          event.dataTransfer.setData("text/plain", id);
        },
        onDragOver: (event: React.DragEvent) => {
          if (!draggable || !drag) return;
          event.preventDefault();
          event.dataTransfer.dropEffect = "move";
          setOver(id);
        },
        onDragLeave: (event: React.DragEvent) => {
          if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setOver(null);
        },
        onDrop: (event: React.DragEvent) => {
          event.preventDefault();
          if (draggable && drag && drag !== id) move(drag, id);
          reset();
        },
        onDragEnd: reset,
      };
    },
  };
}

export function RowOrderControls({
  title,
  index,
  count,
  disabled,
  onMove,
}: {
  title: string;
  index: number;
  count: number;
  disabled?: boolean;
  onMove: (direction: -1 | 1) => void;
}) {
  const { t } = useTranslation();
  return (
    <span className="row-order-buttons">
      <button
        type="button"
        className="btn btn-ghost btn-xs"
        aria-label={t("table.column_up", { column: title })}
        disabled={disabled || index <= 0}
        onClick={() => onMove(-1)}
      >
        <ArrowUp size={14} aria-hidden="true" />
      </button>
      <button
        type="button"
        className="btn btn-ghost btn-xs"
        aria-label={t("table.column_down", { column: title })}
        disabled={disabled || index >= count - 1}
        onClick={() => onMove(1)}
      >
        <ArrowDown size={14} aria-hidden="true" />
      </button>
    </span>
  );
}
