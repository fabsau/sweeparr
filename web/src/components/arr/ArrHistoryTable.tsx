import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { RefreshCw, Trash2 } from "lucide-react";
import { serverApi, serverPath, useDebouncedValue } from "../../api";
import { ConfirmModal, PaginationBar } from "../Controls";
import { DataTableHead, TableTools, sortBy, useTableLayout, type TableFilter } from "../DataTable";
import { LoadingState } from "../LoadingState";
import { SectionHeader } from "../SectionHeader";
import type { ArrAction } from "../../types";
import { useLocaleFormat } from "../../utils/format";
import { stripControlChars } from "../../utils/sanitize";

export function ArrHistoryTable({
  serverId,
  instances,
  version: _version,
  canScan,
  onChanged,
  toast,
}: {
  serverId: string;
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
  const [typeFilters, setTypeFilters] = useState<string[]>([]);
  const [since, setSince] = useState("");
  const [sort, setSort] = useState("time_desc");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(50);
  const [items, setItems] = useState<ArrAction[]>([]);
  const [total, setTotal] = useState(0);
  const [totalPages, setTotalPages] = useState(1);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirmClear, setConfirmClear] = useState(false);
  const [_rev, setRev] = useState(0);

  const query = new URLSearchParams({
    search: debouncedSearch,
    instance: instFilters.join(","),
    action_type: typeFilters.join(","),
    since,
    sort,
  });

  useEffect(() => {
    let live = true;
    void serverApi<{ items: ArrAction[]; total: number; total_pages: number }>(
      serverId,
      `/arr/actions?${query}&page=${page}&page_size=${pageSize}`,
    )
      .then((res) => {
        if (!live) return;
        setItems(res.items || []);
        setTotal(res.total || 0);
        setTotalPages(res.total_pages || 1);
        setError("");
        setLoaded(true);
      })
      .catch((err: Error) => {
        if (live) setError(err.message);
      });
    return () => {
      live = false;
    };
  }, [serverId, page, pageSize, query]);

  async function clearHistory() {
    setBusy(true);
    try {
      await serverApi(serverId, "/arr/actions/clear", "POST");
      setConfirmClear(false);
      setRev((v) => v + 1);
      onChanged();
      toast(t("operation.updated"), "success");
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

  const layout = useTableLayout("arr-history", [
    {
      id: "time",
      label: t("logs.col_time"),
      width: 165,
      tablet: true,
      sort: sortBy("time", "desc"),
      time: {
        value: since,
        onChange: (v: string) => {
          setSince(v);
          setPage(1);
        },
      },
    },
    {
      id: "type",
      label: t("arr.col.action"),
      width: 140,
      mobile: true,
      sort: sortBy("type"),
      filter: filter(
        [
          "hunt_missing",
          "hunt_cutoff",
          "manual_search",
          "force_import",
          "strike",
          "cleanup_remove",
          "manual_remove",
        ].map((v) => ({ value: v, label: t(`arr.action_type.${v}`) })),
        typeFilters,
        setTypeFilters,
      ),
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
      id: "title",
      label: t("explorer.col.title"),
      width: 220,
      mobile: true,
      sort: sortBy("title"),
    },
    { id: "status", label: t("explorer.col.status"), width: 105, sort: sortBy("status") },
    { id: "detail", label: t("queue.col_info"), width: 280 },
    { id: "actor", label: t("table.actor"), width: 110 },
  ]);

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
        title={t("arr.tab.history")}
        help={t("arr.history.tip")}
        actions={
          <>
            <button type="button" className="btn btn-sm" onClick={() => setRev((v) => v + 1)}>
              <RefreshCw size={13} aria-hidden="true" />
              {t("logs.refresh")}
            </button>
            {canScan && (
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={!total || busy}
                onClick={() => setConfirmClear(true)}
              >
                <Trash2 size={13} aria-hidden="true" />
                {t("arr.history.clear")}
              </button>
            )}
          </>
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
          exportURL={(format) => serverPath(serverId, `/arr/actions/export?${query}&format=${format}`)}
          reset={{
            active: Boolean(search || instFilters.length || typeFilters.length || since || sort !== "time_desc"),
            onReset: () => {
              setSearch("");
              setInstFilters([]);
              setTypeFilters([]);
              setSince("");
              setSort("time_desc");
              setPage(1);
            },
          }}
        />
      </div>

      <div className="table-wrap table-wrap-filters table-wrap-paged">
        <table className="media-table data-table">
          <DataTableHead
            layout={layout}
            sort={sort}
            defaultSort="time_desc"
            onSort={(v) => {
              setSort(v);
              setPage(1);
            }}
          />
          <tbody>
            {!items.length ? (
              <tr>
                <td colSpan={layout.visible.length} className="muted">
                  {t("arr.history.empty")}
                </td>
              </tr>
            ) : (
              items.map((a) => (
                <tr key={a.id}>
                  {layout.cells({
                    time: (
                      <td key="time" className="tabular-nums small">
                        {fmtDateTime(a.created_at)}
                      </td>
                    ),
                    type: (
                      <td key="type">
                        <span className="badge st-pending">
                          {t(`arr.action_type.${a.action_type}`, {
                            defaultValue: a.action_type,
                          })}
                        </span>
                      </td>
                    ),
                    instance: <td key="instance">{a.instance_name}</td>,
                    title: (
                      <td key="title" className="strong cell-ellipsis">
                        {a.title}
                      </td>
                    ),
                    status: (
                      <td key="status">
                        <span
                          className={`badge st-${a.status === "failed" ? "exhausted" : a.status === "warning" || a.status === "dry_run" ? "paused" : "complete"}`}
                        >
                          {a.status}
                        </span>
                      </td>
                    ),
                    detail: (
                      <td key="detail" className="small">
                        {a.detail}
                      </td>
                    ),
                    actor: <td key="actor">{a.actor}</td>,
                  })}
                </tr>
              ))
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

      <ConfirmModal
        open={confirmClear}
        title={t("arr.history.clear_title")}
        message={t("arr.history.clear_msg")}
        confirmLabel={t("arr.history.clear")}
        danger
        busy={busy}
        onConfirm={() => void clearHistory()}
        onCancel={() => setConfirmClear(false)}
      />
    </section>
  );
}
