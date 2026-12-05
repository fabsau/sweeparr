import { usePopupExit } from "../utils/popupExit";
import {
  useEffect,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Download,
  GripVertical,
  ListFilter,
  RotateCcw,
  SlidersHorizontal,
} from "lucide-react";
import { useTranslation } from "react-i18next";
import { Checkbox, MultiSelectFilter, SelectMenu } from "./Controls";

export function ResetTableButton({
  active,
  onReset,
}: {
  active: boolean;
  onReset: () => void;
}) {
  const { t } = useTranslation();
  return (
    <button
      type="button"
      className={`btn btn-sm ${active ? "btn-primary" : "btn-ghost"}`}
      aria-label={t("explorer.reset_filters")}
      title={t("explorer.reset_filters")}
      disabled={!active}
      onClick={onReset}
    >
      <RotateCcw size={13} aria-hidden="true" />
      <span className="table-reset-label">{t("explorer.reset_filters")}</span>
    </button>
  );
}

type TimeRange = { value: string; onChange: (value: string) => void };

function TimeRangeFilter({
  value,
  onChange,
  label,
}: TimeRange & { label: string }) {
  const { t } = useTranslation();
  return (
    <MultiSelectFilter
      compact
      single
      align="right"
      label={label}
      options={["1h", "24h", "7d", "30d"].map((range) => ({
        value: range,
        label: t(`filter.time_${range}`),
      }))}
      selected={value ? [value] : []}
      onChange={(next) => onChange(next[0] || "")}
    />
  );
}

export function TableTools({
  layout,
  reset,
  exportURL,
}: {
  layout: TableLayout;
  reset: { active: boolean; onReset: () => void };
  exportURL?: (format: "csv" | "json") => string;
}) {
  return (
    <div className="action-group table-tools">
      <ResetTableButton {...reset} />
      <TableColumnMenu key={layout.key} layout={layout} />
      {exportURL &&
        (["csv", "json"] as const).map((format) => (
          <a
            key={format}
            className="btn btn-sm btn-ghost"
            href={exportURL(format)}
          >
            <Download size={13} aria-hidden="true" />
            {format.toUpperCase()}
          </a>
        ))}
    </div>
  );
}

export interface TableFilter {
  options: { value: string; label: string }[];
  selected: string[];
  onChange: (selected: string[]) => void;
  single?: boolean;
}

export interface TableColumn {
  id: string;
  label: string;
  width: number;
  sort?: { asc: string; desc: string; first?: "asc" | "desc" };
  filter?: TableFilter;
  time?: TimeRange;
  textFilter?: { value: string; onChange: (value: string) => void };
  header?: ReactNode;
  mobile?: boolean;
  tablet?: boolean;
  hidden?: boolean;
}

export const sortBy = (field: string, first: "asc" | "desc" = "asc") => ({
  asc: `${field}_asc`,
  desc: `${field}_desc`,
  first,
});

export function moveEntry<T>(entries: readonly T[], from: T, to: T): T[] {
  const next = [...entries];
  const start = next.indexOf(from);
  const end = next.indexOf(to);
  if (start >= 0 && end >= 0 && start !== end)
    next.splice(end, 0, next.splice(start, 1)[0]);
  return next;
}

type TextField = "title" | "subtitle" | "actor" | "message" | "path";

export function useTableText(onChange?: () => void) {
  const { t } = useTranslation();
  const [values, setValues] = useState<Partial<Record<TextField, string>>>({});
  return {
    values,
    active: Object.values(values).some(Boolean),
    clear: () => setValues({}),
    filter: (field: TextField) => ({
      value: values[field] ?? "",
      onChange: (value: string) => {
        setValues((prev) => ({ ...prev, [field]: value }));
        onChange?.();
      },
    }),
    params: (exclude: TextField[] = []) =>
      Object.fromEntries(
        Object.entries(values)
          .filter(
            ([field, value]) => value && !exclude.includes(field as TextField),
          )
          .map(([field, value]) => [
            `column_${field}`,
            field === "actor" &&
            value.toLocaleLowerCase() ===
              t("queue.source_system").toLocaleLowerCase()
              ? "system"
              : value,
          ]),
      ),
  };
}

export function useMediaMatch(query: string) {
  const [matches, setMatches] = useState(
    () => window.matchMedia?.(query).matches ?? false,
  );
  useEffect(() => {
    const media = window.matchMedia?.(query);
    if (!media) return;
    const update = () => setMatches(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, [query]);
  return matches;
}

export function useTableLayout(key: string, columns: readonly TableColumn[]) {
  const mobile = useMediaMatch("(max-width: 640px)");
  const tablet = useMediaMatch("(max-width: 1050px)");
  const canDrag = useMediaMatch("(min-width: 1051px) and (pointer: fine)");
  const [prefs, setPrefs] = useState<{ order?: string[]; shown?: string[] }>(
    () => {
      try {
        const value = JSON.parse(
          localStorage.getItem(`sweeparr.columns.${key}`) || "{}",
        );
        const ids = (v: unknown) =>
          Array.isArray(v)
            ? v.filter((x): x is string => typeof x === "string")
            : undefined;
        return { order: ids(value?.order), shown: ids(value?.shown) };
      } catch {
        return {};
      }
    },
  );
  const available = columns.map((col) => col.id);
  const order = [...new Set([...(prefs.order ?? []), ...available])].filter(
    (id) => available.includes(id),
  );
  const byID = new Map(columns.map((col) => [col.id, col]));
  const ordered = order.map((id) => byID.get(id)!);
  const defaults = ordered
    .filter(
      (col) =>
        !col.hidden &&
        (!tablet || col.tablet || col.mobile) &&
        (!mobile || col.mobile),
    )
    .map((col) => col.id);
  const shown = prefs.shown ?? (defaults.length ? defaults : order);
  const visible = ordered.filter((col) => shown.includes(col.id));
  if (!visible.length && ordered.length) visible.push(ordered[0]);

  function save(next: typeof prefs) {
    setPrefs(next);
    try {
      localStorage.setItem(`sweeparr.columns.${key}`, JSON.stringify(next));
    } catch {
      /* Storage is optional. */
    }
  }

  return {
    key,
    ordered,
    visible,
    canDrag,
    toggle: (id: string, show: boolean) => {
      const active = visible.map((col) => col.id);
      if (!show && active.length === 1) return;
      save({
        ...prefs,
        shown: show ? [...active, id] : active.filter((x) => x !== id),
      });
    },
    move: (from: string, to: string) =>
      save({ ...prefs, order: moveEntry(order, from, to) }),
    reset: () => save({}),
    cells: (cells: Record<string, ReactNode>) =>
      visible.map(({ id }) => cells[id]),
  };
}

type TableLayout = ReturnType<typeof useTableLayout>;

export function TableColumnMenu({ layout }: { layout: TableLayout }) {
  const { t } = useTranslation();
  const [style, setStyle] = useState<CSSProperties | null>(null);
  const panel = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const id = `${layout.key}-columns`;
  usePopupExit(Boolean(style),panel);
  useEffect(() => {
    if (!style) return;
    panel.current
      ?.querySelector<HTMLElement>("input:not([disabled])")
      ?.focus({ preventScroll: true });
    function dismiss(event: PointerEvent) {
      const target = event.target as Node;
      if (!button.current?.contains(target) && !panel.current?.contains(target))
        setStyle(null);
    }
    function onKey(event: KeyboardEvent) {
      if (event.key === "Escape") {
        setStyle(null);
        button.current?.focus({ preventScroll: true });
      }
    }
    const onResize = () => setStyle(null);
    document.addEventListener("pointerdown", dismiss);
    window.addEventListener("keydown", onKey);
    window.addEventListener("resize", onResize);
    return () => {
      document.removeEventListener("pointerdown", dismiss);
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", onResize);
    };
  }, [style]);
  return (
    <div className="table-columns-wrap">
      <button
        type="button"
        className="btn btn-sm btn-ghost"
        aria-label={t("table.columns")}
        title={t("table.columns")}
        ref={button}
        aria-controls={style ? id : undefined}
        aria-expanded={Boolean(style)}
        onClick={(event) => {
          if (style) {
            setStyle(null);
            return;
          }
          const rect = event.currentTarget.getBoundingClientRect();
          const width = Math.min(290, window.innerWidth - 24);
          const left = Math.max(
            12,
            Math.min(rect.right - width, window.innerWidth - width - 12),
          );
          const below = window.innerHeight - rect.bottom - 16;
          const up = below < 280 && rect.top > below;
          setStyle({
            position: "fixed",
            width,
            left,
            maxHeight: Math.min(480, up ? rect.top - 16 : below),
            ...(up
              ? { top: "auto", bottom: window.innerHeight - rect.top + 6 }
              : { top: rect.bottom + 6 }),
          });
        }}
      >
        <SlidersHorizontal size={13} aria-hidden="true" />
        <span>{t("table.columns")}</span>
      </button>
      {style &&
        createPortal(
          <div
            ref={panel}
            className="dropdown-menu table-columns-menu"
            id={id}
            role="group"
            style={style}
            aria-label={t("table.columns")}
          >
            <div className="dropdown-title">{t("table.columns_hint")}</div>
            <div className="table-column-list">
              {layout.ordered.map(({ id, label }, i) => {
                const checked = layout.visible.some((col) => col.id === id);
                return (
                  <div className="table-column-option" key={id}>
                    <Checkbox
                      label={label}
                      checked={checked}
                      disabled={checked && layout.visible.length === 1}
                      onChange={(v) => layout.toggle(id, v)}
                    />
                    <div className="table-column-move">
                      <button
                        type="button"
                        aria-label={t("table.column_up", { column: label })}
                        disabled={i === 0}
                        onClick={() =>
                          layout.move(id, layout.ordered[i - 1].id)
                        }
                      >
                        <ArrowUp size={14} aria-hidden="true" />
                      </button>
                      <button
                        type="button"
                        aria-label={t("table.column_down", { column: label })}
                        disabled={i === layout.ordered.length - 1}
                        onClick={() =>
                          layout.move(id, layout.ordered[i + 1].id)
                        }
                      >
                        <ArrowDown size={14} aria-hidden="true" />
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
            <button
              type="button"
              className="dropdown-item"
              onClick={layout.reset}
            >
              {t("table.columns_reset")}
            </button>
          </div>,
          document.body,
        )}
    </div>
  );
}

function ColumnTextFilter({
  label,
  value,
  onChange,
}: {
  label: string;
  value: string;
  onChange: (value: string) => void;
}) {
  const { t } = useTranslation();
  const anchor = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLFormElement>(null);
  const [draft, setDraft] = useState(value);
  const [style, setStyle] = useState<CSSProperties | null>(null);
  usePopupExit(Boolean(style),panel);
  const close = () => {
    setStyle(null);
    anchor.current?.focus();
  };
  useEffect(() => {
    if (!style) return;
    panel.current?.querySelector("input")?.focus();
    function onClick(event: PointerEvent) {
      const target = event.target as Node;
      if (!panel.current?.contains(target) && !anchor.current?.contains(target))
        setStyle(null);
    }
    function onKey(event: KeyboardEvent) {
      if (event.key === "Escape") close();
    }
    const onResize = () => setStyle(null);
    document.addEventListener("pointerdown", onClick);
    window.addEventListener("keydown", onKey);
    window.addEventListener("resize", onResize);
    return () => {
      document.removeEventListener("pointerdown", onClick);
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", onResize);
    };
  }, [style]);
  const placeholder = t("table.contains");
  return (
    <>
      <button
        ref={anchor}
        type="button"
        className={`multiselect-btn multiselect-btn-compact ${value ? "has-selection" : ""}`}
        aria-expanded={style !== null}
        aria-label={label}
        title={label}
        onClick={(event) => {
          if (style) {
            close();
            return;
          }
          const rect = event.currentTarget.getBoundingClientRect();
          const width = Math.min(256, window.innerWidth - 24);
          const left = Math.max(
            12,
            Math.min(rect.right - width, window.innerWidth - width - 12),
          );
          const up = window.innerHeight - rect.bottom < 150 && rect.top > 150;
          setDraft(value);
          setStyle({
            position: "fixed",
            left,
            width,
            right: "auto",
            ...(up
              ? { top: "auto", bottom: window.innerHeight - rect.top + 6 }
              : { top: rect.bottom + 6 }),
          });
        }}
      >
        <ListFilter size={13} aria-hidden="true" />
      </button>
      {style &&
        createPortal(
          <form
            ref={panel}
            className="dropdown-menu table-text-filter"
            style={style}
            aria-label={label}
            onSubmit={(event) => {
              event.preventDefault();
              onChange(draft.trim());
              close();
            }}
          >
            <label className="field">
              <span className="small">{label}</span>
              <input
                maxLength={128}
                type="search"
                value={draft}
                placeholder={placeholder}
                onChange={(event) => setDraft(event.target.value)}
              />
            </label>
            <div className="action-group">
              <button type="submit" className="btn btn-sm btn-primary">
                {t("table.apply")}
              </button>
              <button
                type="button"
                className="btn btn-sm btn-ghost"
                onClick={() => {
                  onChange("");
                  close();
                }}
              >
                {t("filter.clear")}
              </button>
            </div>
          </form>,
          document.body,
        )}
    </>
  );
}

export function DataTableHead({
  layout,
  sort,
  onSort,
  defaultSort,
}: {
  layout: TableLayout;
  sort: string;
  onSort: (sort: string) => void;
  defaultSort: string;
}) {
  const { t } = useTranslation();
  const [drag, setDrag] = useState<string | null>(null);
  const [over, setOver] = useState<string | null>(null);
  const narrow = useMediaMatch("(max-width: 640px)");
  const from = layout.visible.findIndex((col) => col.id === drag);
  function resetDrag() {
    setDrag(null);
    setOver(null);
  }

  return (
    <>
      <colgroup>
        {layout.visible.map((col) => (
          <col
            key={col.id}
            style={{
              width: `${narrow ? (col.header ? 40 : Math.max(Math.min(col.width, col.id === "title" ? 148 : 120), col.label.length * 6 + (col.filter || col.time || col.textFilter ? 48 : 24))) : col.header ? col.width : Math.max(col.width, col.label.length * 7 + (col.filter || col.time || col.textFilter ? 92 : 56))}px`,
            }}
          />
        ))}
      </colgroup>
      <thead>
        <tr>
          {layout.visible.map((col, i) => {
            const ascending = Boolean(col.sort && sort === col.sort.asc);
            const descending = Boolean(col.sort && sort === col.sort.desc);
            const Arrow = ascending
              ? ArrowUp
              : descending
                ? ArrowDown
                : ArrowUpDown;
            const drop =
              over === col.id && from !== -1 && from !== i
                ? from < i
                  ? "drop-after"
                  : "drop-before"
                : "";
            return (
              <th
                key={col.id}
                scope="col"
                data-column={col.id}
                className={`${drop} ${drag === col.id ? "dragging" : ""}`}
                aria-sort={
                  ascending
                    ? "ascending"
                    : descending
                      ? "descending"
                      : undefined
                }
                onDragOver={
                  layout.canDrag
                    ? (e) => {
                        if (!drag) return;
                        e.preventDefault();
                        e.dataTransfer.dropEffect = "move";
                        setOver(col.id);
                      }
                    : undefined
                }
                onDrop={
                  layout.canDrag
                    ? (e) => {
                        if (!drag) return;
                        e.preventDefault();
                        layout.move(drag, col.id);
                        resetDrag();
                      }
                    : undefined
                }
              >
                <div className="data-table-heading">
                  {layout.canDrag && (
                    <span
                      className="table-drag-handle"
                      title={t("table.drag_column", { column: col.label })}
                      draggable
                      onDragStart={(e) => {
                        e.dataTransfer.setData("text/plain", col.id);
                        e.dataTransfer.effectAllowed = "move";
                        setDrag(col.id);
                      }}
                      onDragEnd={resetDrag}
                    >
                      <GripVertical
                        size={13}
                        className="muted"
                        aria-hidden="true"
                      />
                    </span>
                  )}
                  {col.header ??
                    (col.sort ? (
                      <button
                        type="button"
                        className={`th-sort-btn ${ascending || descending ? "active" : ""}`}
                        onClick={() => {
                          if (!col.sort) return;
                          const first =
                            col.sort.first === "desc"
                              ? col.sort.desc
                              : col.sort.asc;
                          const second =
                            col.sort.first === "desc"
                              ? col.sort.asc
                              : col.sort.desc;
                          onSort(
                            sort === first
                              ? second
                              : sort === second && defaultSort !== second
                                ? defaultSort
                                : first,
                          );
                        }}
                      >
                        <span>{col.label}</span>
                        <Arrow
                          size={12}
                          className="col-sort-icon"
                          aria-hidden="true"
                        />
                      </button>
                    ) : (
                      <span>{col.label}</span>
                    ))}
                  {col.time && (
                    <TimeRangeFilter
                      {...col.time}
                      label={t("table.filter", { column: col.label })}
                    />
                  )}
                  {col.textFilter && (
                    <ColumnTextFilter
                      label={t("table.filter", { column: col.label })}
                      {...col.textFilter}
                    />
                  )}
                  {col.filter && (
                    <MultiSelectFilter
                      compact
                      align="right"
                      label={t("table.filter", { column: col.label })}
                      {...col.filter}
                    />
                  )}
                </div>
              </th>
            );
          })}
        </tr>
      </thead>
    </>
  );
}
