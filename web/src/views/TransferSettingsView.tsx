import { TransferAccounts } from "../components/TransferAccounts";
import { LoadingState } from "../components/LoadingState";
import { useSecurityVerification } from "../components/SecurityVerification";
import type { User } from "../types";
import { MappingEditor, TaskEditor } from "../components/TransferEditors";
import { useEffect, useState } from "react";
import { ArrowUpRight, CheckCircle2, PlugZap, Plus, Save, Trash2 } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useStableList } from "../utils/listKeys";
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
];

function tuning(settings: NonNullable<Result["settings"]>): Policy {
  return {
    enabled: settings.enabled,
    rclone_url: settings.rclone_url,
    rclone_user: settings.rclone_user,
    staging_dir: settings.staging_dir,
    ignore_local_streams: settings.ignore_local_streams,
    stall_timeout_seconds: settings.stall_timeout_seconds,
    quota_cooldown_minutes: settings.quota_cooldown_minutes,
    account_error_cooldown_minutes: settings.account_error_cooldown_minutes,
    request_cooldown_seconds: settings.request_cooldown_seconds,
    mappings: (settings.mappings || []).map((mapping) => ({
      ...mapping,
      service_accounts: mapping.service_accounts || [],
      exclude: mapping.exclude || [],
      error_rules: mapping.error_rules || [],
      rclone_options: mapping.rclone_options || {},
    })),
    maintenance: (settings.maintenance || []).map((task) => ({
      ...task,
      source: { ...task.source, service_accounts: task.source.service_accounts || [] },
      targets: (task.targets || []).map((target) => ({ ...target, service_accounts: target.service_accounts || [] })),
      exclude: task.exclude || [],
      rclone_options: task.rclone_options || {},
    })),
    stability_seconds: settings.stability_seconds || 30,
    webhook_only: settings.webhook_only,
    minimum_age_seconds: settings.minimum_age_seconds,
    max_attempts: settings.max_attempts,
    active_hours: settings.active_hours,
    stream_limits: settings.stream_limits ?? [],
  };
}

export function TransferSettingsView({
  serverId,
  isAdmin,
  user,
  onDirtyChange,
  onOpenConnections,
  toast,
  accountRevision = 0,
}: {
  accountRevision?: number;
  serverId: string;
  isAdmin: boolean;
  user: User;
  onDirtyChange: (dirty: boolean) => void;
  onOpenConnections?: () => void;
  toast: (message: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { verify, dialog } = useSecurityVerification(user);
  const [result, setResult] = useState<Result>();
  const [draft, setDraft] = useState<Policy>();
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<{ ok: boolean; msg: string } | null>(null);
  const stableRates = useStableList(draft?.stream_limits ?? []);
  const settings = result?.settings;
  const dirty = Boolean(settings && draft && JSON.stringify(tuning(settings)) !== JSON.stringify(draft));
  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);

  useEffect(() => {
    if (!isAdmin || !serverId) return;
    let active = true;
    setTestResult(null);
    void serverApi<Result>(serverId, "/uploads/settings")
      .then((next) => {
        if (!active) return;
        setResult(next);
        setDraft(next.settings ? tuning(next.settings) : undefined);
      })
      .catch((failure: Error) => {
        if (active) setError(failure.message);
      });
    return () => {
      active = false;
    };
  }, [isAdmin, serverId]);

  if (!isAdmin || !serverId) return <div className="card">{t("transfers.admin_only")}</div>;
  if (error && !settings)
    return (
      <p className="err-banner" role="alert">
        {error}
      </p>
    );
  if (!settings || !draft) return <LoadingState />;
  const rates = draft.stream_limits ?? [];
  const editable = !saving;
  const update = (patch: Partial<Policy>) => {
    setError("");
    setDraft((value) => value && { ...value, ...patch });
  };

  async function testRclone() {
    if (!draft) return;
    setTesting(true);
    setTestResult(null);
    try {
      const res = await serverApi<{ ok: boolean; version: string }>(serverId, "/uploads/test", "POST", {
        rclone_url: draft.rclone_url,
        rclone_user: draft.rclone_user,
        rclone_password: draft.rclone_password || "",
      });
      const msg = `${t("settings.connection_test_ok")} (rclone ${res.version})`;
      setTestResult({ ok: true, msg });
      toast(msg, "success");
    } catch (failure) {
      const msg = (failure as Error).message;
      setTestResult({ ok: false, msg });
      toast(msg, "error");
    } finally {
      setTesting(false);
    }
  }

  async function save() {
    if (!(await verify())) return;
    setSaving(true);
    setError("");
    try {
      const next = await serverApi<Result>(serverId, "/uploads/settings", "PUT", draft);
      setResult(next);
      setDraft(next.settings ? tuning(next.settings) : undefined);
      toast(t("transfers.saved"), "success");
    } catch (failure) {
      if (failure instanceof Error) setError(failure.message);
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="page-view unified-page">
      {dialog}
      <section className="card form-section">
        <div className="field-label-row">
          <h3>{t("transfers.uploader")}</h3>
          <InfoPopover text={t("transfers.gui_help")} />
        </div>
        <Checkbox
          checked={draft.enabled}
          disabled={!editable}
          label={t("transfers.enabled")}
          onChange={(enabled) => update({ enabled })}
        />
        <div className="field-grid">
          <label className="field">
            <span>{t("transfers.rclone_url")}</span>
            <input
              type="url"
              value={draft.rclone_url}
              disabled={!editable}
              maxLength={2048}
              onChange={(event) => update({ rclone_url: event.target.value })}
            />
          </label>
          <label className="field">
            <span>{t("transfers.rclone_user")}</span>
            <input
              value={draft.rclone_user}
              disabled={!editable}
              maxLength={128}
              autoComplete="off"
              onChange={(event) => update({ rclone_user: event.target.value })}
            />
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("transfers.rclone_password")}
              {settings.has_rclone_password && (
                <span className="badge st-complete">
                  <CheckCircle2 size={10} aria-hidden="true" />
                  {t("arr.settings.key_saved")}
                </span>
              )}
              <InfoPopover text={`${t("transfers.password_help")} ${t("settings.url_change_secret_hint")}`} />
            </span>
            <input
              aria-label={t("transfers.rclone_password")}
              type="password"
              value={draft.rclone_password || ""}
              disabled={!editable}
              maxLength={512}
              autoComplete="new-password"
              placeholder={settings.has_rclone_password ? t("settings.plex_keep_token") : ""}
              onChange={(event) => update({ rclone_password: event.target.value })}
            />
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("transfers.staging")}
              <InfoPopover text={t("transfers.staging_help")} />
            </span>
            <input
              aria-label={t("transfers.staging")}
              value={draft.staging_dir}
              disabled={!editable}
              maxLength={4096}
              onChange={(event) => update({ staging_dir: event.target.value })}
            />
          </label>
        </div>
        <div className="action-group" style={{ justifyContent: "space-between", alignItems: "center" }}>
          <div>
            {testResult && (
              <span className={testResult.ok ? "small muted" : "err-banner"} role={testResult.ok ? "status" : "alert"}>
                {testResult.msg}
              </span>
            )}
          </div>
          <button
            type="button"
            className="btn btn-sm"
            disabled={testing || !draft.rclone_url.trim()}
            onClick={() => void testRclone()}
          >
            <PlugZap size={13} aria-hidden="true" />
            <span>{t("settings.test_conn")}</span>
          </button>
        </div>
        <MappingEditor
          tasks={draft.maintenance || []}
          mappings={draft.mappings || []}
          disabled={!editable}
          onChange={(mappings) => update({ mappings })}
        />
        <div className="field-grid">
          <div className="field">
            <span>{t("transfers.stability")}</span>
            <NumberStepper
              value={draft.stability_seconds || 30}
              min={5}
              max={3600}
              step={5}
              ariaLabel={t("transfers.stability")}
              disabled={!editable}
              onChange={(stability_seconds) => update({ stability_seconds })}
            />
          </div>
          <div className="field">
            <span>{t("transfers.minimum_age")}</span>
            <NumberStepper
              value={draft.minimum_age_seconds}
              ariaLabel={t("transfers.minimum_age")}
              min={0}
              max={86400}
              step={15}
              disabled={!editable}
              onChange={(minimum_age_seconds) => update({ minimum_age_seconds })}
            />
          </div>
          <div className="field">
            <span>{t("settings.max_attempts")}</span>
            <NumberStepper
              value={draft.max_attempts}
              ariaLabel={t("settings.max_attempts")}
              min={1}
              max={20}
              disabled={!editable}
              onChange={(max_attempts) => update({ max_attempts })}
            />
          </div>
        </div>
        <div className="field-grid">
          {(
            [
              ["stall_timeout_seconds", 86400],
              ["quota_cooldown_minutes", 43200],
              ["account_error_cooldown_minutes", 43200],
              ["request_cooldown_seconds", 3600],
            ] as const
          ).map(([field, max]) => (
            <div className="field" key={field}>
              <span className="field-label-row">
                {t(`transfers.${field}`)}
                <InfoPopover text={t(`transfers.${field}_help`)} />
              </span>
              <NumberStepper
                value={draft[field]}
                min={field === "stall_timeout_seconds" ? 0 : 1}
                max={max}
                disabled={!editable}
                ariaLabel={t(`transfers.${field}`)}
                onChange={(value) => update({ [field]: value })}
              />
            </div>
          ))}
        </div>
        <Checkbox
          checked={!draft.webhook_only}
          disabled={!editable}
          label={t("transfers.reconcile")}
          onChange={(enabled) => update({ webhook_only: !enabled })}
        />
        <Checkbox
          checked={draft.ignore_local_streams}
          disabled={!editable}
          label={t("transfers.ignore_local_streams")}
          onChange={(ignore_local_streams) => update({ ignore_local_streams })}
        />
        <Checkbox
          checked={draft.active_hours != null}
          disabled={!editable}
          label={t("transfers.active_hours")}
          onChange={(checked) => update({ active_hours: checked ? { from_hour: 1, until_hour: 6 } : null })}
        />
        <div className="field-grid">
          {(["from_hour", "until_hour"] as const).map((field) => (
            <div key={field} className="field">
              <span>{t(`transfers.${field}`)}</span>
              <NumberStepper
                value={draft.active_hours?.[field] ?? 0}
                ariaLabel={t(`transfers.${field}`)}
                min={0}
                max={23}
                disabled={!editable || !draft.active_hours}
                onChange={(value) => {
                  if (draft.active_hours) update({ active_hours: { ...draft.active_hours, [field]: value } });
                }}
              />
            </div>
          ))}
        </div>
      </section>
      <TransferAccounts serverId={serverId} revision={accountRevision} />
      <section className="card form-section">
        <div className="section-head-row">
          <div className="field-label-row">
            <h3>{t("transfers.bandwidth")}</h3>
            <InfoPopover text={t("transfers.bandwidth_help")} />
          </div>
          {onOpenConnections && (
            <button type="button" className="btn btn-xs" onClick={onOpenConnections}>
              <span>{t("settings.manage_in_connections")}</span>
              <ArrowUpRight size={12} aria-hidden="true" />
            </button>
          )}
        </div>
        {(settings.download_clients ?? []).map((client) => (
          <div className="priority-row" key={client.name}>
            <strong>{client.name}</strong>
            <span className="small muted">
              {client.kind} · {client.url}
            </span>
          </div>
        ))}
        {stableRates.map(({ item: rate, index, key }) => (
          <div key={key} className="ro-info-card">
            <div className="field-grid">
              {rateFields.map(({ key, label, max }) => (
                <div className="field" key={key}>
                  <span>{t(label)}</span>
                  <NumberStepper
                    value={rate[key]}
                    ariaLabel={t(label)}
                    min={0}
                    max={max}
                    disabled={!editable}
                    onChange={(value) =>
                      update({
                        stream_limits: rates.map((entry, pos) => (pos === index ? { ...entry, [key]: value } : entry)),
                      })
                    }
                  />
                </div>
              ))}
            </div>
            <div className="modal-actions">
              <button
                type="button"
                className="btn btn-ghost btn-sm"
                disabled={!editable}
                onClick={() => update({ stream_limits: rates.filter((_, pos) => pos !== index) })}
              >
                <Trash2 size={14} aria-hidden="true" />
                {t("queue.remove")}
              </button>
            </div>
          </div>
        ))}
        <div className="modal-actions">
          <button
            type="button"
            className="btn btn-sm"
            disabled={!editable || rates.length >= 20}
            onClick={() =>
              update({
                stream_limits: [
                  ...rates,
                  {
                    streams: (rates.at(-1)?.streams ?? -1) + 1,
                    upload_kibps: 0,
                    download_kibps: 0,
                    torrent_upload_kibps: 0,
                  },
                ],
              })
            }
          >
            <Plus size={14} aria-hidden="true" />
            {t("transfers.add_tier")}
          </button>
        </div>
      </section>
      <section className="card form-section">
        <div className="field-label-row">
          <h3>{t("transfers.syncer")}</h3>
          <InfoPopover text={t("transfers.gui_help")} />
        </div>
        <TaskEditor
          tasks={draft.maintenance || []}
          disabled={!editable}
          onChange={(maintenance) => update({ maintenance })}
        />
        {error && (
          <p className="err-banner" role="alert">
            {error}
          </p>
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-primary" disabled={!editable || !dirty} onClick={() => void save()}>
            <Save size={14} aria-hidden="true" />
            {t("settings.save")}
          </button>
        </div>
      </section>
    </div>
  );
}
