import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { X } from "lucide-react";
import { serverApi } from "../api";
import { useLocaleFormat } from "../utils/format";
import { Checkbox } from "./Controls";
import type { TableColumn } from "./DataTable";

function applyTableSelection<T extends { id: string }>(
  selected: ReadonlyMap<string, T>,
  rows: readonly T[],
  start: number,
  end: number,
  checked: boolean,
) {
  const next = new Map(selected);
  for (const row of rows.slice(Math.min(start, end), Math.max(start, end) + 1)) {
    if (checked) next.set(row.id, row);
    else next.delete(row.id);
  }
  return next;
}

export function useTableSelection<T extends { id: string }>({
  rows,
  total,
  scope,
  enabled,
  loadMatching,
  notify,
}: {
  rows: readonly T[];
  total: number;
  scope: string;
  enabled: boolean;
  loadMatching: () => Promise<T[]>;
  notify: (message: string) => void;
}) {
  const { t } = useTranslation();
  const [selected, setSelected] = useState(new Map<string, T>());
  const [matchingLoaded, setMatchingLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const anchor = useRef<string | null>(null);
  const revision = useRef(0);

  const clear = useCallback(() => {
    revision.current++;
    anchor.current = null;
    setSelected(new Map());
    setMatchingLoaded(false);
    setLoading(false);
  }, []);

  useEffect(() => {
    void scope;
    void enabled;
    clear();
    return () => {
      revision.current++;
    };
  }, [scope, enabled, clear]);

  function change(row: T, checked: boolean, range: boolean) {
    if (!enabled) return;
    revision.current++;
    setMatchingLoaded(false);
    setLoading(false);
    const end = rows.findIndex(({ id }) => id === row.id);
    if (end < 0) return;
    const start = range ? rows.findIndex(({ id }) => id === anchor.current) : -1;
    anchor.current = row.id;
    setSelected((previous) => applyTableSelection(previous, rows, start < 0 ? end : start, end, checked));
  }

  const allMatching = matchingLoaded && selected.size >= total;
  const allVisible = rows.length > 0 && rows.every(({ id }) => selected.has(id));

  async function cycle() {
    if (!enabled || loading || rows.length === 0) return;
    anchor.current = null;
    if (selected.size === 0 || (!allVisible && total <= rows.length)) {
      setSelected((previous) => applyTableSelection(previous, rows, 0, rows.length - 1, true));
    } else if (!matchingLoaded && total > rows.length) {
      const current = ++revision.current;
      setLoading(true);
      try {
        const matching = await loadMatching();
        if (revision.current !== current) return;
        setSelected(new Map(matching.map((row) => [row.id, row])));
        setMatchingLoaded(true);
        notify(t("explorer.selected_count", { count: matching.length }));
      } catch (error) {
        if (revision.current === current && error instanceof Error) notify(error.message);
      } finally {
        if (revision.current === current) setLoading(false);
      }
    } else {
      clear();
    }
  }

  const headerLabel = t("explorer.select_cycle_tip");
  const column: TableColumn = {
    id: "select",
    label: t("explorer.selection"),
    width: 48,
    mobile: true,
    header: (
      <Checkbox
        checked={allVisible || allMatching}
        indeterminate={selected.size > 0 && (!allVisible || (!matchingLoaded && total > rows.length))}
        disabled={loading || rows.length === 0}
        onChange={() => void cycle()}
        ariaLabel={headerLabel}
      />
    ),
  };

  function rowProps(row: T) {
    if (!enabled) return {};
    const checked = selected.has(row.id);
    return {
      className: `selectable-row ${checked ? "row-selected" : ""}`,
      "aria-selected": checked,
      tabIndex: 0,
      onClick: (event: React.MouseEvent<HTMLTableRowElement>) => {
        if (
          event.target instanceof Element &&
          event.target.closest(
            "button,a,input,label,select,textarea,[role=button],.table-select-cell,.table-action-cell",
          )
        )
          return;
        if (event.shiftKey) window.getSelection()?.removeAllRanges();
        change(row, !checked, event.shiftKey);
      },
      onKeyDown: (event: React.KeyboardEvent<HTMLTableRowElement>) => {
        if (event.currentTarget !== event.target || (event.key !== " " && event.key !== "Enter")) return;
        event.preventDefault();
        change(row, !checked, event.shiftKey);
      },
    };
  }

  function cell(row: T, label: string) {
    return (
      enabled && (
        <td key="select" className="table-select-cell">
          <Checkbox
            checked={selected.has(row.id)}
            ariaLabel={label}
            onChange={(checked) => change(row, checked, false)}
            onShiftChange={(checked, shift) => change(row, checked, shift)}
          />
        </td>
      )
    );
  }

  return { selected, allMatching, loading, clear, column, rowProps, cell };
}

export function TableSelectionBar({
  count,
  allMatching,
  clear,
  children,
}: {
  count: number;
  allMatching: boolean;
  clear: () => void;
  children: ReactNode;
}) {
  const { t } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  if (!count) return null;
  const label = t("explorer.selected_count", { count: fmtNum(count) });
  return (
    <section className="priority-row table-selection-bar" aria-label={label}>
      <span className="mono small">
        {label}
        {allMatching ? ` (${t("filter.all")})` : ""}
      </span>
      <div className="action-group">
        {children}
        <button type="button" className="btn btn-xs" onClick={clear}>
          <X size={12} aria-hidden="true" />
          <span>{t("explorer.clear_selection")}</span>
        </button>
      </div>
    </section>
  );
}

export async function runItemSelectionAction(
  serverId: string,
  keys: string[],
  action: "scan" | "retry" | "skip" | "unskip",
) {
  // Bound each request below the endpoint and SQLite parameter limits.
  for (let offset = 0; offset < keys.length; offset += 500) {
    const batch = keys.slice(offset, offset + 500);
    if (action === "retry") {
      await serverApi(serverId, "/control/reset-retries", "POST", { keys: batch });
    }
    if (action === "scan" || action === "retry") {
      await serverApi(serverId, "/items/enqueue", "POST", { keys: batch, front: true });
    } else {
      await serverApi(serverId, "/items/bulk-skip", "POST", { keys: batch, skip: action === "skip" });
    }
  }
}
