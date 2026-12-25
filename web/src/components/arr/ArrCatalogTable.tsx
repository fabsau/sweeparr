import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { RefreshCw, Search, Sparkles } from "lucide-react";
import { serverApi, serverPath, useDebouncedValue } from "../../api";
import { ArrAvailabilityBadge, ArrScoreBadge } from "../ArrScoreBadge";
import { PaginationBar } from "../Controls";
import { DataTableHead, TableTools, sortBy, useTableLayout, useTableText, type TableFilter } from "../DataTable";
import { LoadingState } from "../LoadingState";
import { SectionHeader } from "../SectionHeader";
import { TableSelectionBar, useTableSelection } from "../TableSelection";
import type { ArrItem, LibrarySummary } from "../../types";
import { useLocaleFormat } from "../../utils/format";
import { stripControlChars } from "../../utils/sanitize";
import { formatArrTitle, itemKeyOf, parseItemKey } from "./arrHelpers";

export function ArrCatalogTable({
  serverId,
  mode,
  libraries,
  instances,
  version: _version,
  canScan,
  onChanged,
  toast,
}: {
  serverId: string;
  mode: "missing" | "cutoff";
  libraries: LibrarySummary[];
  instances: string[];
  version: number;
  canScan: boolean;
  onChanged: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtDateTime } = useLocaleFormat();
  const [search, setSearch] = useState("");
  const debouncedSearch = useDebouncedValue(search, 200);
  const [instFilters, setInstFilters] = useState<string[]>([]);
  const [libFilters, setLibFilters] = useState<string[]>([]);
  const [kindFilters, setKindFilters] = useState<string[]>([]);
  const [monitoredFilter, setMonitoredFilter] = useState<string[]>([]);
  const [sort, setSort] = useState("default");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(50);
  const [items, setItems] = useState<ArrItem[]>([]);
  const [total, setTotal] = useState(0);
  const [totalPages, setTotalPages] = useState(1);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [_rev, setRev] = useState(0);
  const reqRef = useRef(0);
  const text = useTableText(() => setPage(1));

  const queryParams = new URLSearchParams({
    mode,
    search: debouncedSearch,
    instance: instFilters.join(","),
    library: libFilters.join(","),
    kind: kindFilters.join(","),
    monitored: monitoredFilter.length === 1 ? monitoredFilter[0] : "",
    sort: sort === "default" ? "" : sort,
    ...text.params(),
  });

  useEffect(() => {
    const req = ++reqRef.current;
    void serverApi<{ items: ArrItem[]; total: number; total_pages: number }>(
      serverId,
      `/arr/items?${queryParams}&page=${page}&page_size=${pageSize}`,
    )
      .then((res) => {
        if (req !== reqRef.current) return;
        setItems(res.items || []);
        setTotal(res.total || 0);
        setTotalPages(res.total_pages || 1);
        setError("");
        setLoaded(true);
      })
      .catch((err: Error) => {
        if (req === reqRef.current) setError(err.message);
      });
  }, [serverId, page, pageSize, queryParams]);

  const selection = useTableSelection({
    rows: items.map((it) => ({ id: itemKeyOf(it) })),
    total,
    scope: `${serverId}:${mode}:${String(queryParams)}`,
    enabled: canScan,
    notify: toast,
    loadMatching: async () => {
      const res = await serverApi<{
        items: { instance_name: string; kind: string; external_id: number }[];
      }>(serverId, `/arr/items?${queryParams}&selection=true`);
      return (res.items || []).map((id) => ({ id: itemKeyOf(id) }));
    },
  });

  async function searchSelected(keys: string[]) {
    if (busy || !keys.length) return;
    setBusy(true);
    try {
      const res = await serverApi<{ searched: number }>(serverId, "/arr/items/search", "POST", {
        items: keys.map(parseItemKey),
      });
      selection.clear();
      toast(t("arr.toast.searched", { count: res.searched }), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  async function runBurst() {
    if (busy) return;
    setBusy(true);
    try {
      const res = await serverApi<{ searched: number }>(serverId, "/arr/hunt", "POST", { mode });
      toast(t("arr.toast.burst_done", { count: res.searched }), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  async function syncNow() {
    if (busy) return;
    setBusy(true);
    try {
      const res = await serverApi<{ synced: number }>(serverId, "/arr/sync", "POST");
      toast(t("arr.toast.synced", { count: res.synced }), "success");
      setRev((v) => v + 1);
      onChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setBusy(false);
    }
  }

  const filter = (options: TableFilter["options"], selected: string[], set: (v: string[]) => void): TableFilter => ({
    options,
    selected,
    onChange: (next) => {
      set(next);
      setPage(1);
    },
  });

  const layout = useTableLayout(`arr-${mode}`, [
    ...(canScan ? [selection.column] : []),
    {
      id: "title",
      label: t("explorer.col.title"),
      width: 240,
      mobile: true,
      sort: sortBy("title"),
      textFilter: text.filter("title"),
    },
    {
      id: "instance",
      label: t("arr.col.instance"),
      width: 110,
      tablet: true,
      sort: sortBy("instance"),
      filter: filter(
        instances.map((n) => ({ value: n, label: n })),
        instFilters,
        setInstFilters,
      ),
    },
    {
      id: "library",
      label: t("explorer.col.library"),
      width: 110,
      sort: sortBy("library"),
      filter: filter(
        libraries.map((l) => ({ value: l.title, label: l.title })),
        libFilters,
        setLibFilters,
      ),
    },
    {
      id: "availability",
      label: t("arr.col.availability"),
      width: 150,
      mobile: true,
      filter: filter(
        [
          { value: "true", label: t("arr.status.monitored") },
          { value: "false", label: t("arr.status.unmonitored") },
        ],
        monitoredFilter,
        setMonitoredFilter,
      ),
    },
    {
      id: "score",
      label: t("arr.col.score_cutoff"),
      width: 165,
      tablet: true,
      sort: sortBy("score", "desc"),
    },
    {
      id: "searched",
      label: t("arr.col.last_searched"),
      width: 145,
      sort: sortBy("searched", "desc"),
    },
    ...(canScan
      ? [
          {
            id: "actions",
            label: t("explorer.col.actions"),
            width: 120,
            tablet: true,
          },
        ]
      : []),
  ]);

  const filtered = Boolean(
    search ||
      instFilters.length ||
      libFilters.length ||
      kindFilters.length ||
      monitoredFilter.length ||
      text.active ||
      sort !== "default",
  );

  if (!loaded) {
    return error ? (
      <p className="err-banner" role="alert">
        {error}
      </p>
    ) : (
      <LoadingState />
    );
  }

  return (
    <section className="card form-section">
      <SectionHeader
        title={t(mode === "missing" ? "arr.tab.missing" : "arr.tab.upgrades")}
        help={t(mode === "missing" ? "arr.missing.tip" : "arr.upgrades.tip")}
        actions={
          canScan && (
            <>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void syncNow()}>
                <RefreshCw size={13} aria-hidden="true" />
                {t("arr.action.sync_now")}
              </button>
              <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={() => void runBurst()}>
                {mode === "missing" ? (
                  <Search size={13} aria-hidden="true" />
                ) : (
                  <Sparkles size={13} aria-hidden="true" />
                )}
                {t(mode === "missing" ? "arr.action.hunt_missing" : "arr.action.hunt_cutoff")}
              </button>
            </>
          )
        }
      />

      <div className="explorer-toolbar">
        <input
          type="search"
          aria-label={t("explorer.search_placeholder")}
          placeholder={t("explorer.search_placeholder")}
          maxLength={256}
          value={search}
          onChange={(e) => {
            setSearch(stripControlChars(e.target.value, 256));
            setPage(1);
          }}
        />
        <TableTools
          layout={layout}
          exportURL={(format) => serverPath(serverId, `/arr/items/export?${queryParams}&format=${format}`)}
          reset={{
            active: filtered,
            onReset: () => {
              setSearch("");
              setInstFilters([]);
              setLibFilters([]);
              setKindFilters([]);
              setMonitoredFilter([]);
              text.clear();
              setSort("default");
              setPage(1);
            },
          }}
        />
      </div>

      {error && (
        <div role="alert" className="err-banner">
          {error}
        </div>
      )}

      {canScan && (
        <TableSelectionBar count={selection.selected.size} allMatching={selection.allMatching} clear={selection.clear}>
          <button
            type="button"
            className="btn btn-xs btn-primary"
            disabled={busy}
            onClick={() => void searchSelected([...selection.selected.keys()])}
          >
            <Search size={12} aria-hidden="true" />
            {t("arr.action.search_selected")}
          </button>
        </TableSelectionBar>
      )}

      <div className="table-wrap table-wrap-filters table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={layout}
            sort={sort}
            defaultSort="default"
            onSort={(next) => {
              setSort(next);
              setPage(1);
            }}
          />
          <tbody>
            {!items.length ? (
              <tr>
                <td colSpan={layout.visible.length} className="muted">
                  {t(mode === "missing" ? "arr.missing.empty" : "arr.upgrades.empty")}
                </td>
              </tr>
            ) : (
              items.map((it) => {
                const key = itemKeyOf(it);
                const row = { id: key };
                const title = formatArrTitle(it);
                const actionBtn = (
                  <button
                    type="button"
                    className="btn btn-xs btn-primary"
                    disabled={busy || it.in_queue}
                    onClick={() => void searchSelected([key])}
                  >
                    <Search size={12} aria-hidden="true" />
                    {t("arr.action.search_now")}
                  </button>
                );
                return (
                  <tr key={key} {...selection.rowProps(row)}>
                    {layout.cells({
                      select: selection.cell(row, title),
                      title: (
                        <td key="title" className="row-title-cell cell-ellipsis">
                          <div className="strong cell-ellipsis" title={title}>
                            {title}
                          </div>
                          {canScan && !layout.visible.some((c) => c.id === "actions") && (
                            <div className="activity-inline-actions">{actionBtn}</div>
                          )}
                        </td>
                      ),
                      instance: (
                        <td key="instance">
                          <span className="badge st-pending">{it.instance_name}</span>
                        </td>
                      ),
                      library: <td key="library">{it.library || "—"}</td>,
                      availability: (
                        <td key="availability">
                          <ArrAvailabilityBadge
                            hasFile={it.has_file}
                            inQueue={it.in_queue}
                            monitored={it.monitored}
                            released={it.released}
                          />
                        </td>
                      ),
                      score: (
                        <td key="score">
                          <ArrScoreBadge info={it} />
                        </td>
                      ),
                      searched: (
                        <td key="searched" className="tabular-nums small">
                          {it.last_searched_at > 0
                            ? `${fmtDateTime(it.last_searched_at)} (${fmtNum(it.search_count)}×)`
                            : t("arr.never_searched")}
                        </td>
                      ),
                      actions: (
                        <td key="actions" className="table-action-cell" onClick={(e) => e.stopPropagation()}>
                          {actionBtn}
                        </td>
                      ),
                    })}
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>

      <PaginationBar
        page={page}
        total={total}
        pageSize={pageSize}
        totalPages={totalPages}
        unitLabel={t("pagination.items", { count: total })}
        fmtNum={fmtNum}
        onPageChange={setPage}
        onPageSizeChange={(size) => {
          setPageSize(size);
          setPage(1);
        }}
      />
    </section>
  );
}
