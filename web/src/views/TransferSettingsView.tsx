import { useEffect, useState } from "react";
import { Plus, Save, Trash2 } from "lucide-react";
import { useTranslation } from "react-i18next";
import { serverApi } from "../api";
import { Checkbox, InfoPopover, NumberStepper } from "../components/Controls";
import type { components } from "../generated/openapi";

type Result = components["schemas"]["TransferSettingsResponse"];
type Policy = components["schemas"]["TransferPolicy"];
type Rate = components["schemas"]["TransferRate"];

const rateFields: { key: keyof Rate; label: string; max: number }[] = [
  { key: "streams", label: "transfers.streams", max: 10000 },
  { key: "upload_kibps", label: "transfers.upload_rate", max: 1048576 },
  { key: "download_kibps", label: "transfers.download_rate", max: 1048576 },
  { key: "torrent_upload_kibps", label: "transfers.torrent_rate", max: 1048576 },
  { key: "rdt_download_mibps", label: "transfers.debrid_rate", max: 1024 },
];

function tuning(settings: NonNullable<Result["settings"]>): Policy {
  return {
    mappings: settings.mappings,
    maintenance: settings.maintenance,
    minimum_age_seconds: settings.minimum_age_seconds,
    max_attempts: settings.max_attempts,
    active_hours: settings.active_hours,
    stream_limits: settings.stream_limits ?? [],
  };
}

export function TransferSettingsView({ serverId, isAdmin, onDirtyChange, toast }: {
  serverId: string;
  isAdmin: boolean;
  onDirtyChange: (dirty: boolean) => void;
  toast: (message: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const [result, setResult] = useState<Result>();
  const [draft, setDraft] = useState<Policy>();
  const [error, setError] = useState("");
  const [advanced, setAdvanced] = useState("");
  const [saving, setSaving] = useState(false);
  const settings = result?.settings;
  const dirty = Boolean(settings && draft && JSON.stringify(tuning(settings)) !== JSON.stringify(draft));
  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);

  useEffect(() => {
    if (!isAdmin || !serverId) return;
    let active = true;
    void serverApi<Result>(serverId, "/uploads/settings").then((next) => {
      if (!active) return;
      setResult(next);
      setDraft(next.settings ? tuning(next.settings) : undefined);
      setAdvanced(JSON.stringify({ mappings: next.settings?.mappings ?? [], maintenance: next.settings?.maintenance ?? [] }, null, 2));
    }).catch((failure: Error) => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [isAdmin, serverId]);

  if (!isAdmin || !serverId) return <div className="card">{t("transfers.admin_only")}</div>;
  if (error && !settings) return <p className="err-banner" role="alert">{error}</p>;
  if (result && !settings) return <div className="card form-section"><h3>{t("transfers.heading")}</h3><p>{t("transfers.configure")}</p></div>;
  if (!settings || !draft) return <div className="card" role="status">{t("transfers.loading")}</div>;
  const rates = draft.stream_limits ?? [];
  const editable = result?.editable && !saving;
  const update = (patch: Partial<Policy>) => setDraft((value) => value && ({ ...value, ...patch }));
  async function save() {
    setSaving(true);
    setError("");
    try {
      const next = await serverApi<Result>(serverId, "/uploads/settings", "PUT", draft);
      setResult(next);
      setDraft(next.settings ? tuning(next.settings) : undefined);
      setAdvanced(JSON.stringify({ mappings: next.settings?.mappings ?? [], maintenance: next.settings?.maintenance ?? [] }, null, 2));
      toast(t("transfers.saved"), "success");
    } catch (failure) {
      if (failure instanceof Error) setError(failure.message);
    } finally {
      setSaving(false);
    }
  }

  return <div className="page-view unified-page">
    <section className="card form-section">
      <div className="field-label-row"><h3>{t("transfers.uploader")}</h3><InfoPopover text={t("transfers.managed")} /></div>
      {!result?.editable && <p className="muted small">{t(settings.enabled ? "upload.demo" : "transfers.configure")}</p>}
      <dl className="transfer-grid">
        <div><dt>rclone</dt><dd>{settings.rclone_url || "—"}</dd></div>
        <div><dt>{t("transfers.staging")}</dt><dd>{settings.staging_dir || "—"}</dd></div>
      </dl>
      {(settings.mappings ?? []).map((mapping) => <div className="ro-info-card" key={mapping.source}>
        <strong>{mapping.source} → {mapping.remote}:{mapping.destination}</strong>
        <span className="small">{t("transfers.accounts")} · {mapping.service_accounts?.join(", ") || "—"}</span>
        <span className="small">{t("transfers.exclusions")} · {mapping.exclude?.join(", ") || "—"}</span>
        <span className="small">{t("transfers.verified_mount")} · {mapping.verified_remote_mount || "—"}</span>
      </div>)}
      <div className="field-grid">
        <label className="field"><span>{t("transfers.minimum_age")}</span><NumberStepper value={draft.minimum_age_seconds}
          ariaLabel={t("transfers.minimum_age")} min={0} max={86400} step={15} disabled={!editable}
          onChange={(minimum_age_seconds) => update({ minimum_age_seconds })} /></label>
        <label className="field"><span>{t("settings.max_attempts")}</span><NumberStepper value={draft.max_attempts}
          ariaLabel={t("settings.max_attempts")} min={1} max={20} disabled={!editable}
          onChange={(max_attempts) => update({ max_attempts })} /></label>
      </div>
      <Checkbox checked={draft.active_hours != null} disabled={!editable} label={t("transfers.active_hours")}
        onChange={(checked) => update({ active_hours: checked ? { from_hour: 1, until_hour: 6 } : null })} />
      <div className="field-grid">
        {(["from_hour", "until_hour"] as const).map((field) => <label key={field} className="field">
          <span>{t(`transfers.${field}`)}</span>
          <NumberStepper value={draft.active_hours?.[field] ?? 0} ariaLabel={t(`transfers.${field}`)} min={0} max={23}
            disabled={!editable || !draft.active_hours} onChange={(value) => {
              if (draft.active_hours) update({ active_hours: { ...draft.active_hours, [field]: value } });
            }} />
        </label>)}
      </div>
    </section>
    <section className="card form-section">
      <div className="field-label-row"><h3>{t("transfers.bandwidth")}</h3><InfoPopover text={t("transfers.bandwidth_help")} /></div>
      {(settings.download_clients ?? []).map((client) => <div className="priority-row" key={client.name}>
        <strong>{client.name}</strong><span className="small muted">{client.kind} · {client.url}</span>
      </div>)}
      {rates.map((rate, index) => <div key={index} className="ro-info-card">
        <div className="field-grid">
          {rateFields.map(({ key, label, max }) => <label className="field" key={key}><span>{t(label)}</span>
            <NumberStepper value={rate[key]} ariaLabel={t(label)} min={0} max={max} disabled={!editable}
              onChange={(value) => update({ stream_limits: rates.map((entry, pos) => pos === index ? { ...entry, [key]: value } : entry) })} />
          </label>)}
        </div>
        <div className="modal-actions"><button type="button" className="btn btn-ghost btn-sm" disabled={!editable}
          onClick={() => update({ stream_limits: rates.filter((_, pos) => pos !== index) })}>
          <Trash2 size={14} aria-hidden="true" />{t("queue.remove")}
        </button></div>
      </div>)}
      <div className="modal-actions"><button type="button" className="btn btn-sm" disabled={!editable || rates.length >= 20}
        onClick={() => update({ stream_limits: [...rates, {streams: (rates.at(-1)?.streams ?? -1) + 1,
          upload_kibps: 0, download_kibps: 0, torrent_upload_kibps: 0, rdt_download_mibps: 0}] })}>
        <Plus size={14} aria-hidden="true" />{t("transfers.add_tier")}
      </button></div>
    </section>
    <section className="card form-section">
      <div className="field-label-row"><h3>{t("transfers.syncer")}</h3><InfoPopover text={t("transfers.managed")} /></div>
      {(settings.maintenance ?? []).map((task) => <div className="ro-info-card" key={task.name}>
        <div className="section-head-row"><strong>{task.name}</strong><span className="badge st-pending">{t(`upload.kind.${task.kind}`)}</span></div>
        <span className="small">{task.kind === "whiteout" ? task.marker_dir : `${task.source.remote}:${task.source.prefix}`}
          {" → "}{task.targets?.map(({ remote, prefix }) => `${remote}:${prefix}`).join(", ")}</span>
        <span className="small">{task.every_minutes > 0 ? t("transfers.interval", { count: task.every_minutes }) : t("transfers.manual")}</span>
        <div className="action-group">
          {task.dry_run && <span className="badge st-pending">{t("settings.dry_run")}</span>}
          {task.mirror && <span className="badge st-retry">{t("transfers.mirror")}</span>}
          {task.allow_tree_deletes && <span className="badge st-retry">{t("transfers.tree_deletes")}</span>}
          {task.max_deletes > 0 && <span className="small">{t("transfers.max_deletes", { count: task.max_deletes })}</span>}
        </div>
      </div>)}
      {(settings.maintenance?.length ?? 0) === 0 && <p className="muted small">{t("transfers.no_sync_tasks")}</p>}
      <details>
        <summary>{t("transfers.advanced")}</summary>
        <p className="small muted">{t("transfers.advanced_help")}</p>
        <label className="field">
          <span>{t("transfers.advanced")}</span>
          <textarea className="mono" rows={18} value={advanced} spellCheck={false} readOnly={!editable}
            onChange={(event) => {
              setAdvanced(event.target.value);
              try {
                const value: unknown = JSON.parse(event.target.value);
                if (!value || typeof value !== "object" || !("mappings" in value) || !("maintenance" in value)
                  || !Array.isArray(value.mappings) || !Array.isArray(value.maintenance)) throw new Error(t("transfers.invalid"));
                update(value as Pick<Policy, "mappings" | "maintenance">);
                setError("");
              } catch { setError(t("transfers.invalid")); }
            }} />
        </label>
      </details>
      {error && <p className="err-banner" role="alert">{error}</p>}
      <div className="modal-actions"><button type="button" className="btn btn-primary" disabled={!editable || !dirty || Boolean(error)} onClick={() => void save()}>
        <Save size={14} aria-hidden="true" />{t("settings.save")}
      </button></div>
    </section>
  </div>;
}
