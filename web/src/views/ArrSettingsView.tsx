import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { ArrowUpRight, Plus, Save, Trash2 } from "lucide-react";
import { serverApi } from "../api";
import { Checkbox, InfoPopover, NumberStepper } from "../components/Controls";
import { LoadingState } from "../components/LoadingState";
import { useSecurityVerification } from "../components/SecurityVerification";
import type {
  ArrConfig,
  LibrarySummary,
  User,
} from "../types";

interface SettingsResponse {
  settings: ArrConfig;
}

function normalizeArrSettings(raw: ArrConfig): ArrConfig {
  const cfg = structuredClone(raw);
  cfg.instances = (cfg.instances || []).map((inst) => ({
    ...inst,
    path_mappings: inst.path_mappings || [],
  }));
  cfg.cleaner.ignore_patterns = (cfg.cleaner.ignore_patterns || [])
    .map((s) => s.trim())
    .filter(Boolean);
  return cfg;
}

export function ArrSettingsView({
  serverId,
  isAdmin,
  user,
  onDirtyChange,
  onOpenConnections,
  onSaved,
  toast,
}: {
  serverId: string;
  libraries?: LibrarySummary[];
  isAdmin: boolean;
  user: User;
  onDirtyChange: (dirty: boolean) => void;
  onOpenConnections?: () => void;
  onSaved?: () => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { verify, dialog } = useSecurityVerification(user);
  const [result, setResult] = useState<SettingsResponse>();
  const [draft, setDraft] = useState<ArrConfig>();
  const [ignoreText, setIgnoreText] = useState("");
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!isAdmin || !serverId) return;
    let active = true;
    void serverApi<SettingsResponse>(serverId, "/arr/settings")
      .then((res) => {
        if (!active) return;
        const clean = normalizeArrSettings(res.settings);
        setResult({ ...res, settings: clean });
        setDraft(structuredClone(clean));
        setIgnoreText(clean.cleaner.ignore_patterns.join("\n"));
        setError("");
      })
      .catch((err: Error) => {
        if (active) setError(err.message);
      });
    return () => {
      active = false;
    };
  }, [isAdmin, serverId]);

  const normalizedDraft = draft
    ? normalizeArrSettings({
        ...draft,
        cleaner: {
          ...draft.cleaner,
          ignore_patterns: ignoreText.split(/\r?\n/),
        },
      })
    : undefined;

  const dirty = Boolean(
    result?.settings &&
      normalizedDraft &&
      JSON.stringify(result.settings) !== JSON.stringify(normalizedDraft),
  );

  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);

  if (!isAdmin || !serverId) {
    return <div className="card">{t("transfers.admin_only")}</div>;
  }
  if (error && !draft) {
    return (
      <p className="err-banner" role="alert">
        {error}
      </p>
    );
  }
  if (!result || !draft || !normalizedDraft) return <LoadingState />;

  const editable = !saving;

  const update = (patch: Partial<ArrConfig>) => {
    setError("");
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev));
  };
  const updateHunter = (patch: Partial<ArrConfig["hunter"]>) => {
    setError("");
    setDraft((prev) =>
      prev ? { ...prev, hunter: { ...prev.hunter, ...patch } } : prev,
    );
  };
  const updateCleaner = (patch: Partial<ArrConfig["cleaner"]>) => {
    setError("");
    setDraft((prev) =>
      prev ? { ...prev, cleaner: { ...prev.cleaner, ...patch } } : prev,
    );
  };

  async function save() {
    if (!(await verify())) return;
    setSaving(true);
    setError("");
    try {
      const next = await serverApi<SettingsResponse>(
        serverId,
        "/arr/settings",
        "PUT",
        normalizedDraft,
      );
      const clean = normalizeArrSettings(next.settings);
      setResult({ ...next, settings: clean });
      setDraft(structuredClone(clean));
      setIgnoreText(clean.cleaner.ignore_patterns.join("\n"));
      toast(t("arr.settings.saved"), "success");
      onSaved?.();
    } catch (err) {
      if (err instanceof Error) setError(err.message);
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="page-view unified-page">
      {dialog}

      {/* Section 1: Arr Automation Overview & Connected Instances */}
      <section className="card form-section">
        <div className="section-head-row">
          <div className="field-label-row">
            <h3>{t("arr.settings.automation_title")}</h3>
            <InfoPopover text={t("arr.settings.instances_help")} />
          </div>
          {onOpenConnections && (
            <button type="button" className="btn btn-xs" onClick={onOpenConnections}>
              <span>{t("settings.manage_in_connections")}</span>
              <ArrowUpRight size={12} aria-hidden="true" />
            </button>
          )}
        </div>

        <div className="field-grid">
          <Checkbox
            checked={draft.enabled}
            disabled={!editable}
            label={t("arr.settings.enabled")}
            onChange={(enabled) => update({ enabled })}
          />
          <label className="field">
            <span className="field-label-row">
              {t("arr.settings.sync_interval")}
              <InfoPopover text={t("arr.settings.sync_interval_help")} />
            </span>
            <NumberStepper
              value={draft.sync_interval_minutes}
              ariaLabel={t("arr.settings.sync_interval")}
              min={1}
              max={1440}
              step={5}
              disabled={!editable}
              onChange={(sync_interval_minutes) =>
                update({ sync_interval_minutes })
              }
            />
          </label>
        </div>

        <div className="action-group" style={{ flexWrap: "wrap", gap: 8 }}>
          {draft.instances.length === 0 ? (
            <span className="small muted">{t("connections.no_arr_instances")}</span>
          ) : (
            draft.instances.map((inst) => (
              <span key={inst.name} className={`badge ${inst.enabled ? "st-complete" : "st-paused"}`}>
                {inst.name} ({inst.kind}){inst.library ? ` · ${inst.library}` : ""}
              </span>
            ))
          )}
        </div>
      </section>

      {/* Section 2: Smart Search Bursts */}
      <section className="card form-section">
        <div className="field-label-row">
          <h3>{t("arr.hunter.title")}</h3>
          <InfoPopover text={t("arr.hunter.help")} />
        </div>
        <Checkbox
          checked={draft.hunter.enabled}
          disabled={!editable}
          label={t("arr.hunter.enabled")}
          onChange={(enabled) => updateHunter({ enabled })}
        />

        <div className="field-grid">
          <Checkbox
            checked={draft.hunter.missing_enabled}
            disabled={!editable}
            label={t("arr.hunter.missing_enabled")}
            onChange={(missing_enabled) => updateHunter({ missing_enabled })}
          />
          <label className="field">
            <span>{t("arr.hunter.missing_interval")}</span>
            <NumberStepper
              value={draft.hunter.missing_interval_minutes}
              ariaLabel={t("arr.hunter.missing_interval")}
              min={5}
              max={10080}
              step={5}
              disabled={!editable || !draft.hunter.missing_enabled}
              onChange={(missing_interval_minutes) =>
                updateHunter({ missing_interval_minutes })
              }
            />
          </label>
          <label className="field">
            <span>{t("arr.hunter.missing_burst")}</span>
            <NumberStepper
              value={draft.hunter.missing_burst_count}
              ariaLabel={t("arr.hunter.missing_burst")}
              min={1}
              max={50}
              disabled={!editable || !draft.hunter.missing_enabled}
              onChange={(missing_burst_count) =>
                updateHunter({ missing_burst_count })
              }
            />
          </label>
        </div>

        <div className="field-grid">
          <Checkbox
            checked={draft.hunter.cutoff_enabled}
            disabled={!editable}
            label={t("arr.hunter.cutoff_enabled")}
            onChange={(cutoff_enabled) => updateHunter({ cutoff_enabled })}
          />
          <label className="field">
            <span>{t("arr.hunter.cutoff_interval")}</span>
            <NumberStepper
              value={draft.hunter.cutoff_interval_minutes}
              ariaLabel={t("arr.hunter.cutoff_interval")}
              min={5}
              max={10080}
              step={5}
              disabled={!editable || !draft.hunter.cutoff_enabled}
              onChange={(cutoff_interval_minutes) =>
                updateHunter({ cutoff_interval_minutes })
              }
            />
          </label>
          <label className="field">
            <span>{t("arr.hunter.cutoff_burst")}</span>
            <NumberStepper
              value={draft.hunter.cutoff_burst_count}
              ariaLabel={t("arr.hunter.cutoff_burst")}
              min={1}
              max={50}
              disabled={!editable || !draft.hunter.cutoff_enabled}
              onChange={(cutoff_burst_count) =>
                updateHunter({ cutoff_burst_count })
              }
            />
          </label>
        </div>

        <div className="field-grid">
          <label className="field">
            <span className="field-label-row">
              {t("arr.hunter.cooldown_hours")}
              <InfoPopover text={t("arr.hunter.cooldown_help")} />
            </span>
            <NumberStepper
              value={draft.hunter.cooldown_hours}
              ariaLabel={t("arr.hunter.cooldown_hours")}
              min={1}
              max={720}
              step={6}
              disabled={!editable}
              onChange={(cooldown_hours) => updateHunter({ cooldown_hours })}
            />
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("arr.hunter.recent_grab_window")}
              <InfoPopover text={t("arr.hunter.recent_grab_window_help")} />
            </span>
            <NumberStepper
              value={draft.hunter.recent_grab_window_hours}
              ariaLabel={t("arr.hunter.recent_grab_window")}
              min={0}
              max={168}
              step={6}
              disabled={!editable}
              onChange={(recent_grab_window_hours) =>
                updateHunter({ recent_grab_window_hours })
              }
            />
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("arr.hunter.post_release_grace")}
              <InfoPopover text={t("arr.hunter.post_release_grace_help")} />
            </span>
            <NumberStepper
              value={draft.hunter.post_release_grace_hours}
              ariaLabel={t("arr.hunter.post_release_grace")}
              min={0}
              max={168}
              step={1}
              disabled={!editable || !draft.hunter.skip_unreleased}
              onChange={(post_release_grace_hours) =>
                updateHunter({ post_release_grace_hours })
              }
            />
          </label>
        </div>

        <div className="field-grid">
          <label className="field">
            <span className="field-label-row">
              {t("arr.hunter.sonarr_search_mode")}
              <InfoPopover text={t("arr.hunter.sonarr_search_mode_help")} />
            </span>
            <select
              value={draft.hunter.sonarr_search_mode || "smart"}
              disabled={!editable}
              onChange={(e) =>
                updateHunter({ sonarr_search_mode: e.target.value })
              }
            >
              <option value="smart">{t("arr.hunter.mode_smart")}</option>
              <option value="season">{t("arr.hunter.mode_season")}</option>
              <option value="episode">{t("arr.hunter.mode_episode")}</option>
            </select>
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("arr.hunter.max_queue")}
              <InfoPopover text={t("arr.hunter.max_queue_help")} />
            </span>
            <NumberStepper
              value={draft.hunter.max_queue_items}
              ariaLabel={t("arr.hunter.max_queue")}
              min={0}
              max={5000}
              step={5}
              disabled={!editable}
              onChange={(max_queue_items) => updateHunter({ max_queue_items })}
            />
          </label>
          <label className="field">
            <span>{t("arr.hunter.search_delay")}</span>
            <NumberStepper
              value={draft.hunter.search_delay_seconds}
              ariaLabel={t("arr.hunter.search_delay")}
              min={0}
              max={120}
              disabled={!editable}
              onChange={(search_delay_seconds) =>
                updateHunter({ search_delay_seconds })
              }
            />
          </label>
        </div>

        <div className="field-grid">
          <Checkbox
            checked={draft.hunter.monitored_only}
            disabled={!editable}
            label={t("arr.hunter.monitored_only")}
            onChange={(monitored_only) => updateHunter({ monitored_only })}
          />
          <Checkbox
            checked={draft.hunter.skip_unreleased}
            disabled={!editable}
            label={t("arr.hunter.skip_unreleased")}
            onChange={(skip_unreleased) => updateHunter({ skip_unreleased })}
          />
          <Checkbox
            checked={draft.hunter.respect_quiet_hours}
            disabled={!editable}
            label={t("arr.hunter.respect_quiet_hours")}
            onChange={(respect_quiet_hours) =>
              updateHunter({ respect_quiet_hours })
            }
          />
        </div>
      </section>

      {/* Section 3: Automated Queue Cleaner */}
      <section className="card form-section">
        <div className="field-label-row">
          <h3>{t("arr.cleaner.title")}</h3>
          <InfoPopover text={t("arr.cleaner.help")} />
        </div>
        <div className="field-grid">
          <Checkbox
            checked={draft.cleaner.enabled}
            disabled={!editable}
            label={t("arr.cleaner.enabled")}
            onChange={(enabled) => updateCleaner({ enabled })}
          />
          <label className="field">
            <span>{t("arr.cleaner.interval")}</span>
            <NumberStepper
              value={draft.cleaner.interval_minutes}
              ariaLabel={t("arr.cleaner.interval")}
              min={1}
              max={1440}
              disabled={!editable}
              onChange={(interval_minutes) =>
                updateCleaner({ interval_minutes })
              }
            />
          </label>
          <Checkbox
            checked={draft.cleaner.dry_run}
            disabled={!editable}
            label={t("arr.cleaner.dry_run")}
            onChange={(dry_run) => updateCleaner({ dry_run })}
          />
        </div>

        <div className="field-grid">
          <Checkbox
            checked={draft.cleaner.stalled_enabled}
            disabled={!editable}
            label={t("arr.cleaner.stalled_enabled")}
            onChange={(stalled_enabled) => updateCleaner({ stalled_enabled })}
          />
          <label className="field">
            <span>{t("arr.cleaner.stalled_strikes")}</span>
            <NumberStepper
              value={draft.cleaner.stalled_max_strikes}
              ariaLabel={t("arr.cleaner.stalled_strikes")}
              min={1}
              max={50}
              disabled={!editable || !draft.cleaner.stalled_enabled}
              onChange={(stalled_max_strikes) =>
                updateCleaner({ stalled_max_strikes })
              }
            />
          </label>
        </div>

        <div className="field-grid">
          <Checkbox
            checked={draft.cleaner.slow_enabled}
            disabled={!editable}
            label={t("arr.cleaner.slow_enabled")}
            onChange={(slow_enabled) => updateCleaner({ slow_enabled })}
          />
          <label className="field">
            <span>{t("arr.cleaner.slow_strikes")}</span>
            <NumberStepper
              value={draft.cleaner.slow_max_strikes}
              ariaLabel={t("arr.cleaner.slow_strikes")}
              min={1}
              max={50}
              disabled={!editable || !draft.cleaner.slow_enabled}
              onChange={(slow_max_strikes) =>
                updateCleaner({ slow_max_strikes })
              }
            />
          </label>
          <label className="field">
            <span>{t("arr.cleaner.slow_min_speed")}</span>
            <NumberStepper
              value={draft.cleaner.slow_min_speed_kibps}
              ariaLabel={t("arr.cleaner.slow_min_speed")}
              min={0}
              max={1048576}
              step={50}
              disabled={!editable || !draft.cleaner.slow_enabled}
              onChange={(slow_min_speed_kibps) =>
                updateCleaner({ slow_min_speed_kibps })
              }
            />
          </label>
          <label className="field">
            <span>{t("arr.cleaner.slow_max_eta")}</span>
            <NumberStepper
              value={draft.cleaner.slow_max_eta_minutes}
              ariaLabel={t("arr.cleaner.slow_max_eta")}
              min={0}
              max={43200}
              step={60}
              disabled={!editable || !draft.cleaner.slow_enabled}
              onChange={(slow_max_eta_minutes) =>
                updateCleaner({ slow_max_eta_minutes })
              }
            />
          </label>
        </div>

        <div className="field-grid">
          <Checkbox
            checked={draft.cleaner.import_failed_enabled}
            disabled={!editable}
            label={t("arr.cleaner.import_enabled")}
            onChange={(import_failed_enabled) =>
              updateCleaner({ import_failed_enabled })
            }
          />
          <label className="field">
            <span>{t("arr.cleaner.removal_limit")}</span>
            <NumberStepper value={draft.cleaner.max_removals || 20} ariaLabel={t("arr.cleaner.removal_limit")}
              min={1} max={100} disabled={!editable} onChange={(max_removals) => updateCleaner({ max_removals })} />
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("arr.cleaner.import_strikes")}
              <InfoPopover text={t("arr.cleaner.import_strikes_help")} />
            </span>
            <NumberStepper
              value={draft.cleaner.import_failed_max_strikes}
              ariaLabel={t("arr.cleaner.import_strikes")}
              min={1}
              max={50}
              disabled={!editable || !draft.cleaner.import_failed_enabled}
              onChange={(import_failed_max_strikes) =>
                updateCleaner({ import_failed_max_strikes })
              }
            />
          </label>
          <label className="field">
            <span className="field-label-row">
              {t("arr.cleaner.pattern_mode")}
              <InfoPopover text={t("arr.cleaner.pattern_mode_help")} />
            </span>
            <select
              value={draft.cleaner.import_pattern_mode || "exclude"}
              disabled={!editable}
              onChange={(e) =>
                updateCleaner({ import_pattern_mode: e.target.value })
              }
            >
              <option value="exclude">{t("arr.cleaner.pattern_exclude")}</option>
              <option value="include">{t("arr.cleaner.pattern_include")}</option>
            </select>
          </label>
        </div>

        <label className="field">
          <span className="field-label-row">
            {t("arr.cleaner.ignore_patterns")}
            <InfoPopover text={t("arr.cleaner.ignore_patterns_help")} />
          </span>
          <textarea
            rows={3}
            disabled={!editable}
            placeholder="waiting for unpack&#10;sample"
            value={ignoreText}
            onChange={(e) => {
              setError("");
              setIgnoreText(e.target.value);
            }}
          />
        </label>

        <div className="field-grid">
          <Checkbox
            checked={draft.cleaner.reset_strikes_on_progress}
            disabled={!editable}
            label={t("arr.settings.reset_on_progress")}
            onChange={(reset_strikes_on_progress) =>
              updateCleaner({ reset_strikes_on_progress })
            }
          />
          <Checkbox
            checked={draft.cleaner.auto_force_import}
            disabled={!editable}
            label={t("arr.settings.auto_force_import")}
            onChange={(auto_force_import) =>
              updateCleaner({ auto_force_import })
            }
          />
          <Checkbox
            checked={draft.cleaner.process_no_content_id}
            disabled={!editable}
            label={t("arr.settings.process_no_content_id")}
            onChange={(process_no_content_id) =>
              updateCleaner({ process_no_content_id })
            }
          />
          <Checkbox
            checked={draft.cleaner.remove_from_client}
            disabled={!editable || draft.cleaner.change_category}
            label={t("arr.settings.remove_from_client")}
            onChange={(remove_from_client) =>
              updateCleaner({ remove_from_client })
            }
          />
          <Checkbox
            checked={draft.cleaner.change_category}
            disabled={!editable}
            label={t("arr.settings.change_category")}
            onChange={(change_category) =>
              updateCleaner({
                change_category,
                ...(change_category ? { remove_from_client: false } : {}),
              })
            }
          />
          <Checkbox
            checked={draft.cleaner.blocklist_release}
            disabled={!editable}
            label={t("arr.settings.blocklist_release")}
            onChange={(blocklist_release) =>
              updateCleaner({ blocklist_release })
            }
          />
          <Checkbox
            checked={draft.cleaner.trigger_redownload}
            disabled={!editable}
            label={t("arr.settings.trigger_redownload")}
            onChange={(trigger_redownload) =>
              updateCleaner({ trigger_redownload })
            }
          />
        </div>

        {error && (
          <p className="err-banner" role="alert">
            {error}
          </p>
        )}
        <div className="modal-actions">
          <button
            type="button"
            className="btn btn-primary"
            disabled={!editable || !dirty}
            onClick={() => void save()}
          >
            <Save size={14} aria-hidden="true" />
            {t("settings.save")}
          </button>
        </div>
      </section>
    </div>
  );
}
