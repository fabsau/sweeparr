import { LoadingState } from "../components/LoadingState";
import { useSecurityVerification } from "../components/SecurityVerification";
import { comparableSettings } from "../utils/settings";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Save, Trash2 } from "lucide-react";
import { api, serverApi } from "../api";
import { useLocaleFormat } from "../utils/format";
import { ACCENT_OPTIONS, type AccentColor, type ThemeMode } from "../utils/theme";
import { LANGUAGES, type Lang } from "../i18n";
import { Checkbox, ConfirmModal, InfoPopover, NumberStepper, SelectMenu } from "../components/Controls";
import { LibrariesAndCapsCard } from "../components/ServerSettingsSection";
import type { DisplayPreferences, ScannerConfig, SecuritySettings, ServerStatus, User } from "../types";

export function SettingsView({
  serverId,
  category = "general",
  status,
  displayPrefs,
  isAdmin,
  user,
  canScan,
  themeMode,
  accentColor,
  onThemeModeChange,
  onAccentColorChange,
  onDisplayPrefsSaved,
  onDirtyChange,
  onServersChanged,
  toast,
}: {
  serverId: string;
  category?: "general" | "scanner";
  status: ServerStatus | null;
  displayPrefs: DisplayPreferences;
  isAdmin: boolean;
  user: User;
  canScan: boolean;
  themeMode: ThemeMode;
  accentColor: AccentColor;
  onThemeModeChange: (next: ThemeMode) => void;
  onAccentColorChange: (next: AccentColor) => void;
  onDisplayPrefsSaved: (next: DisplayPreferences) => void;
  onDirtyChange: (dirty: boolean) => void;
  onServersChanged: () => Promise<void>;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t, i18n } = useTranslation();
  const { fmtNum } = useLocaleFormat();
  const { verify, dialog } = useSecurityVerification(user);
  const lang = ((i18n.resolvedLanguage || i18n.language || "en").slice(0, 2) as Lang) || "en";

  // Global Display Preferences state (saved via PUT /api/preferences)
  const [savedPrefs, setSavedPrefs] = useState<DisplayPreferences>(displayPrefs);
  const [prefsDraft, setPrefsDraft] = useState<DisplayPreferences>(displayPrefs);

  // Per-server Scanner Config state (when serverId & status are available)
  const [savedCfg, setSavedCfg] = useState<ScannerConfig | null>(status?.config || null);
  const [cfg, setCfg] = useState<ScannerConfig | null>(status?.config || null);

  // Admin System & Deployment settings (saved via PUT /api/admin/security-settings)
  const [securityLoaded, setSecurityLoaded] = useState(!isAdmin);
  const [securityError, setSecurityError] = useState("");
  const [secSaved, setSecSaved] = useState<SecuritySettings>({
    session_ip_binding: true,
    session_ttl_hours: 168,
    update_check_enabled: false,
    debug_logging: false,
  });
  const [secDraft, setSecDraft] = useState<SecuritySettings>({
    session_ip_binding: true,
    session_ttl_hours: 168,
    update_check_enabled: false,
    debug_logging: false,
  });

  const [saving, setSaving] = useState(false);
  const [cleanupConfirmOpen, setCleanupConfirmOpen] = useState(false);
  const [cleanupBusy, setCleanupBusy] = useState(false);

  useEffect(() => {
    setSavedPrefs(displayPrefs);
    setPrefsDraft(displayPrefs);
  }, [displayPrefs]);

  useEffect(() => {
    setSavedCfg(status?.config || null);
    setCfg(status?.config || null);
  }, [serverId, status?.config]);

  useEffect(() => {
    if (!isAdmin) return;
    void api<SecuritySettings>("/api/admin/security-settings")
      .then((res) => {
        setSecSaved(res);
        setSecDraft(res);
        setSecurityLoaded(true);
      })
      .catch((reason: Error) => setSecurityError(reason.message));
  }, [isAdmin]);

  useEffect(() => {
    const handleUpdate = (event: Event) => {
      const update_check_enabled = (event as CustomEvent<boolean>).detail;
      setSecSaved((prev) => ({ ...prev, update_check_enabled }));
      setSecDraft((prev) => ({ ...prev, update_check_enabled }));
    };
    window.addEventListener("sweeparr:update-preference", handleUpdate);
    return () => window.removeEventListener("sweeparr:update-preference", handleUpdate);
  }, []);

  const libNames = status?.libraries.map((library) => library.title) || [];
  const prefsDirty =
    isAdmin &&
    (prefsDraft.number_locale !== savedPrefs.number_locale ||
      prefsDraft.datetime_locale !== savedPrefs.datetime_locale ||
      prefsDraft.time_format !== savedPrefs.time_format ||
      prefsDraft.default_page_size !== savedPrefs.default_page_size);

  const cfgDirty = Boolean(
    cfg && savedCfg && comparableSettings(cfg, libNames) !== comparableSettings(savedCfg, libNames),
  );

  const secDirty =
    isAdmin &&
    (secDraft.debug_logging !== secSaved.debug_logging ||
      secDraft.update_check_enabled !== secSaved.update_check_enabled);

  const dirty = category === "general" ? prefsDirty || cfgDirty || secDirty : cfgDirty;

  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);

  const updateCfg = (updater: (prev: ScannerConfig) => ScannerConfig) => {
    setCfg((prev) => (prev ? updater(prev) : prev));
  };

  async function save() {
    setSaving(true);
    try {
      if ((prefsDirty || secDirty) && isAdmin) {
        if (!(await verify())) {
          setSaving(false);
          return;
        }
      }
      if (prefsDirty && isAdmin) {
        const res = await api<{ preferences: DisplayPreferences }>("/api/preferences", "PUT", prefsDraft);
        setSavedPrefs(res.preferences);
        setPrefsDraft(res.preferences);
        onDisplayPrefsSaved(res.preferences);
      }
      if (cfgDirty && cfg && serverId) {
        const payload: ScannerConfig = {
          ...cfg,
          path_mappings: (cfg.path_mappings || []).filter((m) => m.remote.trim() && m.local.trim()),
        };
        await serverApi(serverId, "/config", "PUT", payload);
        setSavedCfg(payload);
        setCfg(payload);
      }
      if (secDirty && isAdmin) {
        const saved = await api<SecuritySettings>("/api/admin/security-settings", "PUT", {
          external_proxy_auth_origins: secSaved.external_proxy_auth_origins,
          session_ip_binding: secSaved.session_ip_binding,
          session_ttl_hours: secSaved.session_ttl_hours,
          update_check_enabled: secDraft.update_check_enabled,
          debug_logging: secDraft.debug_logging,
        });
        setSecSaved(saved);
        setSecDraft(saved);
        window.dispatchEvent(new CustomEvent("sweeparr:version-refresh"));
      }
      onDirtyChange(false);
      if (serverId) await onServersChanged();
      toast(t("settings.saved"), "success");
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setSaving(false);
    }
  }

  async function runCleanup() {
    if (!serverId) return;
    setCleanupBusy(true);
    try {
      const r = await serverApi<{ events_deleted: number; history_deleted: number }>(
        serverId,
        "/maintenance/cleanup",
        "POST",
      );
      toast(
        t("settings.cleanup_done", {
          logs: fmtNum(r.events_deleted || 0),
          history: fmtNum(r.history_deleted || 0),
        }),
        "success",
      );
      setCleanupConfirmOpen(false);
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setCleanupBusy(false);
    }
  }

  const formatHourSample = (hour: number) => {
    try {
      const d = new Date(2026, 0, 1, hour, 0, 0);
      return d.toLocaleTimeString(prefsDraft.datetime_locale || "de-DE", {
        hour: "2-digit",
        minute: "2-digit",
        hour12: (prefsDraft.time_format || "24h") === "12h",
      });
    } catch {
      return `${String(hour).padStart(2, "0")}:00`;
    }
  };

  const labelWithTip = (label: string, tip: string) => (
    <span className="field-label-row">
      <span>{label}</span>
      <InfoPopover title={label} text={tip} />
    </span>
  );

  if (category === "general" && !securityLoaded) {
    return securityError ? (
      <p className="err-banner" role="alert">
        {securityError}
      </p>
    ) : (
      <LoadingState />
    );
  }
  if (category === "scanner" && (!status || !cfg)) {
    return <LoadingState />;
  }

  const masterKeyBadgeClass = secSaved.master_key_source === "ephemeral" ? "st-retry" : "st-complete";
  const masterKeyLabel =
    secSaved.master_key_source === "secret_file"
      ? t("general.master_key_file")
      : secSaved.master_key_source === "env"
        ? t("general.master_key_env")
        : t("general.master_key_ephemeral");

  return (
    <div className="page-view unified-page">
      {dialog}

      {category === "general" && (
        <>
          {/* 1. Appearance & Locale */}
          <div className="card form-section">
            <h3>{t("settings.localization_display")}</h3>
            <div className="field-grid">
              <div className="field">
                {labelWithTip(t("sidebar.language"), t("settings.language.tip"))}
                <SelectMenu
                  ariaLabel={t("sidebar.language")}
                  value={lang}
                  options={LANGUAGES.map((l) => ({ value: l.code, label: l.native }))}
                  onChange={(v) => void i18n.changeLanguage(v as Lang)}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.datetime_locale"), t("settings.datetime_locale.tip"))}
                <SelectMenu
                  ariaLabel={t("settings.datetime_locale")}
                  value={prefsDraft.datetime_locale || "de-DE"}
                  disabled={!isAdmin}
                  options={[
                    { value: "sv-SE", label: "YYYY-MM-DD" },
                    { value: "ja-JP", label: "YYYY/MM/DD" },
                    { value: "ko-KR", label: "YYYY. MM. DD." },
                    { value: "de-DE", label: "DD.MM.YYYY" },
                    { value: "en-GB", label: "DD/MM/YYYY" },
                    { value: "nl-NL", label: "DD-MM-YYYY" },
                    { value: "en-US", label: "MM/DD/YYYY" },
                    { value: "ar-SA", label: "٢٠٢٦/١١/٢٥" },
                  ]}
                  onChange={(v) => setPrefsDraft((p) => ({ ...p, datetime_locale: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.time_format"), t("settings.time_format.tip"))}
                <SelectMenu
                  ariaLabel={t("settings.time_format")}
                  value={prefsDraft.time_format || "24h"}
                  disabled={!isAdmin}
                  options={[
                    { value: "24h", label: t("settings.time_24h") },
                    { value: "12h", label: t("settings.time_12h") },
                  ]}
                  onChange={(v) => setPrefsDraft((p) => ({ ...p, time_format: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.number_locale"), t("settings.number_locale.tip"))}
                <SelectMenu
                  ariaLabel={t("settings.number_locale")}
                  value={prefsDraft.number_locale || "en-US"}
                  disabled={!isAdmin}
                  options={[
                    { value: "en-US", label: "1,234.56" },
                    { value: "en-IN", label: "1,23,456.78" },
                    { value: "de-DE", label: "1.234,56" },
                    { value: "fr-FR", label: "1 234,56" },
                    { value: "de-CH", label: "1'234.56" },
                    { value: "ar-EG", label: "١٬٢٣٤٫٥٦" },
                  ]}
                  onChange={(v) => setPrefsDraft((p) => ({ ...p, number_locale: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.theme"), t("settings.theme.tip"))}
                <SelectMenu
                  ariaLabel={t("settings.theme")}
                  value={themeMode}
                  options={[
                    { value: "system", label: t("theme.system") },
                    { value: "light", label: t("theme.light") },
                    { value: "dark", label: t("theme.dark") },
                  ]}
                  onChange={(v) => onThemeModeChange(v as ThemeMode)}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.default_page_size"), t("settings.default_page_size.tip"))}
                <SelectMenu
                  ariaLabel={t("settings.default_page_size")}
                  value={String(prefsDraft.default_page_size || 50)}
                  disabled={!isAdmin}
                  options={[
                    { value: "50", label: t("pagination.rows_count", { count: fmtNum(50) as unknown as number }) },
                    { value: "100", label: t("pagination.rows_count", { count: fmtNum(100) as unknown as number }) },
                    { value: "250", label: t("pagination.rows_count", { count: fmtNum(250) as unknown as number }) },
                  ]}
                  onChange={(v) => setPrefsDraft((p) => ({ ...p, default_page_size: Number(v) }))}
                />
              </div>
            </div>
            <div className="field" style={{ marginTop: 4 }}>
              {labelWithTip(t("settings.accent_color"), t("settings.accent_color.tip"))}
              <div className="accent-swatch-row" role="radiogroup" aria-label={t("settings.accent_color")}>
                {ACCENT_OPTIONS.map((opt) => (
                  <button
                    key={opt.id}
                    type="button"
                    role="radio"
                    aria-checked={accentColor === opt.id}
                    className={`accent-swatch-btn ${accentColor === opt.id ? "active" : ""}`}
                    onClick={() => onAccentColorChange(opt.id)}
                  >
                    <span className="accent-swatch-dot" style={{ backgroundColor: opt.swatch }} aria-hidden="true" />
                    <span>{t(opt.labelKey)}</span>
                  </button>
                ))}
              </div>
            </div>
          </div>

          {/* 2. System & Maintenance */}
          {isAdmin && (
            <div className="card form-section">
              <h3>{t("general.system_heading")}</h3>
              <div className="switch-row">
                <Checkbox
                  checked={secDraft.debug_logging}
                  onChange={(debug_logging) => setSecDraft((prev) => ({ ...prev, debug_logging }))}
                  label={t("settings.debug_logging")}
                />
                <InfoPopover title={t("settings.debug_logging")} text={t("settings.debug_logging.tip")} />
              </div>
              <div className="switch-row">
                <Checkbox
                  checked={secDraft.update_check_enabled}
                  onChange={(checked) => setSecDraft((prev) => ({ ...prev, update_check_enabled: checked }))}
                  label={t("settings.update_check_enabled")}
                />
                {!secDraft.update_check_enabled && (
                  <span className="badge st-complete">{t("settings.update_check_offline_badge")}</span>
                )}
                <InfoPopover
                  title={t("settings.update_check_enabled")}
                  text={
                    secDraft.update_check_enabled
                      ? t("settings.update_check_enabled.tip")
                      : t("settings.update_check_offline.tip")
                  }
                />
              </div>
            </div>
          )}

          {/* 3. Log & History Retention (when a server is selected) */}
          {cfg && serverId && (
            <div className="card form-section">
              <div className="section-head-row">
                <h3>{t("settings.retention_heading")}</h3>
                {canScan && (
                  <button type="button" className="btn btn-xs btn-danger" onClick={() => setCleanupConfirmOpen(true)}>
                    <Trash2 size={12} aria-hidden="true" />
                    <span>{t("settings.cleanup_now")}</span>
                  </button>
                )}
              </div>
              <div className="field-grid">
                <div className="field">
                  {labelWithTip(t("settings.log_retention_days"), t("settings.log_retention_days.tip"))}
                  <NumberStepper
                    ariaLabel={t("settings.log_retention_days")}
                    min={1}
                    max={365}
                    disabled={!canScan}
                    value={cfg.log_retention_days ?? 14}
                    onChange={(v) => updateCfg((p) => ({ ...p, log_retention_days: v }))}
                  />
                </div>
                <div className="field">
                  {labelWithTip(t("settings.history_retention_days"), t("settings.history_retention_days.tip"))}
                  <NumberStepper
                    ariaLabel={t("settings.history_retention_days")}
                    min={1}
                    max={365}
                    disabled={!canScan}
                    value={cfg.history_retention_days ?? 30}
                    onChange={(v) => updateCfg((p) => ({ ...p, history_retention_days: v }))}
                  />
                </div>
                <div className="field">
                  {labelWithTip(t("settings.max_log_rows"), t("settings.max_log_rows.tip"))}
                  <NumberStepper
                    ariaLabel={t("settings.max_log_rows")}
                    min={500}
                    max={100000}
                    step={500}
                    disabled={!canScan}
                    value={cfg.max_log_rows ?? 5000}
                    onChange={(v) => updateCfg((p) => ({ ...p, max_log_rows: v }))}
                  />
                </div>
              </div>
            </div>
          )}

          {/* 4. Deployment & Encryption (Read-only bootstrap diagnostics) */}
          {isAdmin && (
            <section className="card form-section">
              <div className="section-head-row">
                <div className="field-label-row">
                  <h3>{t("general.deployment_heading")}</h3>
                  <InfoPopover text={t("settings.deployment_security.tip")} />
                </div>
                <span className={`badge ${masterKeyBadgeClass}`}>{masterKeyLabel}</span>
              </div>
              {secSaved.master_key_source === "ephemeral" && (
                <div className="err-banner" role="status">
                  {t("general.ephemeral_warning")}
                </div>
              )}
              <div className="field-grid">
                <label className="field">
                  <span>{t("general.data_dir")}</span>
                  <input readOnly className="mono readonly-field" value={secSaved.data_dir || "/data"} />
                </label>
                <label className="field">
                  <span>{t("general.public_url")}</span>
                  <input
                    readOnly
                    className="mono readonly-field"
                    value={secSaved.public_url || t("general.local_default")}
                  />
                </label>
                <label className="field">
                  <span>{t("general.rp_id")}</span>
                  <input readOnly className="mono readonly-field" value={secSaved.rp_id || "localhost"} />
                </label>
                <label className="field">
                  <span>{t("settings.trusted_proxies")}</span>
                  <input readOnly className="mono readonly-field" value={secSaved.trusted_proxies?.join(", ") || "—"} />
                </label>
                <Checkbox
                  checked={Boolean(secSaved.direct_http)}
                  disabled
                  onChange={() => {}}
                  label={t("settings.direct_http")}
                />
              </div>
            </section>
          )}
        </>
      )}

      {category === "scanner" && cfg && status && (
        <>
          {/* 1. Libraries & Capabilities */}
          <LibrariesAndCapsCard cfg={cfg} libraries={status.libraries} canScan={canScan} onChangeCfg={updateCfg} />

          {/* 2. Scan Behavior, Budget & Sync */}
          <div className="card form-section">
            <h3>{t("settings.behavior_debug")}</h3>
            <div className="switch-row">
              <Checkbox
                checked={cfg.dry_run}
                disabled={!canScan}
                onChange={(checked) => updateCfg((p) => ({ ...p, dry_run: checked }))}
                label={t("settings.dry_run")}
              />
              <InfoPopover title={t("settings.dry_run")} text={t("settings.dry_run.tip")} />
            </div>
            <div className="field-grid">
              <div className="field">
                {labelWithTip(t("settings.order_strategy"), t("settings.order_strategy.tip"))}
                <SelectMenu
                  ariaLabel={t("settings.order_strategy")}
                  value={cfg.order_strategy}
                  disabled={!canScan}
                  options={[
                    { value: "season_first", label: t("sort.season_first_rec") },
                    { value: "alphabetical", label: t("sort.alphabetical") },
                    { value: "alphabetical_desc", label: t("sort.alphabetical_desc") },
                    { value: "newest_first", label: t("sort.newest_first") },
                    { value: "oldest_first", label: t("sort.oldest_first") },
                    { value: "smallest_first", label: t("sort.smallest_first") },
                    { value: "largest_first", label: t("sort.largest_first") },
                    { value: "fewest_attempts_first", label: t("sort.fewest_attempts_first") },
                  ]}
                  onChange={(v) => updateCfg((p) => ({ ...p, order_strategy: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.drive_budget_gib"), t("settings.drive_budget_gib.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.drive_budget_gib")}
                  min={1}
                  max={100000}
                  step={5}
                  precision={1}
                  disabled={!canScan}
                  value={cfg.drive_budget_gib}
                  onChange={(drive_budget_gib) => updateCfg((p) => ({ ...p, drive_budget_gib }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.budget_window"), t("settings.budget_window.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.budget_window")}
                  min={1}
                  max={720}
                  step={1}
                  disabled={!canScan}
                  value={cfg.drive_window_hours}
                  onChange={(v) => updateCfg((p) => ({ ...p, drive_window_hours: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.cooldown"), t("settings.cooldown.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.cooldown")}
                  min={0}
                  max={3600}
                  disabled={!canScan}
                  value={cfg.inter_item_delay_seconds}
                  onChange={(v) => updateCfg((p) => ({ ...p, inter_item_delay_seconds: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.max_timeout"), t("settings.max_timeout.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.max_timeout")}
                  min={1}
                  max={360}
                  disabled={!canScan}
                  value={cfg.max_item_scan_minutes}
                  onChange={(v) => updateCfg((p) => ({ ...p, max_item_scan_minutes: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.delta_sync_interval"), t("settings.delta_sync_interval.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.delta_sync_interval")}
                  min={0}
                  max={1440}
                  step={5}
                  disabled={!canScan}
                  value={cfg.catalog_refresh_minutes}
                  onChange={(v) => updateCfg((p) => ({ ...p, catalog_refresh_minutes: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.full_sync_interval"), t("settings.full_sync_interval.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.full_sync_interval")}
                  min={0}
                  max={720}
                  step={1}
                  disabled={!canScan}
                  value={cfg.full_sync_interval_hours ?? 0}
                  onChange={(v) => updateCfg((p) => ({ ...p, full_sync_interval_hours: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.bulk_page_size"), t("settings.bulk_page_size.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.bulk_page_size")}
                  min={50}
                  max={500}
                  step={25}
                  disabled={!canScan}
                  value={cfg.bulk_page_size}
                  onChange={(v) => updateCfg((p) => ({ ...p, bulk_page_size: v }))}
                />
              </div>
            </div>
          </div>

          {/* 3. Playback Protection & Quiet Hours */}
          <div className="card form-section">
            <h3>{t("settings.playback_quiet")}</h3>
            <div className="switch-row">
              <Checkbox
                checked={cfg.pause_on_active_streams}
                disabled={!canScan}
                onChange={(checked) => updateCfg((p) => ({ ...p, pause_on_active_streams: checked }))}
                label={t("settings.pause_streams")}
              />
              <InfoPopover title={t("settings.pause_streams")} text={t("settings.pause_streams.tip")} />
            </div>
            <div className="switch-row">
              <Checkbox
                checked={cfg.pause_on_transcodes_only}
                disabled={!canScan || !cfg.pause_on_active_streams}
                onChange={(checked) => updateCfg((p) => ({ ...p, pause_on_transcodes_only: checked }))}
                label={t("settings.pause_transcodes")}
              />
              <InfoPopover
                title={t("settings.pause_transcodes")}
                text={t(
                  cfg.pause_on_active_streams ? "settings.pause_transcodes.tip" : "settings.playback_controls_disabled",
                )}
              />
            </div>
            <div className="field-grid">
              <div className="field">
                {labelWithTip(
                  t("settings.stream_threshold"),
                  t(
                    cfg.pause_on_active_streams
                      ? "settings.stream_threshold.tip"
                      : "settings.playback_controls_disabled",
                  ),
                )}
                <NumberStepper
                  ariaLabel={t("settings.stream_threshold")}
                  min={1}
                  max={50}
                  disabled={!canScan || !cfg.pause_on_active_streams}
                  value={cfg.max_active_streams}
                  onChange={(v) => updateCfg((p) => ({ ...p, max_active_streams: v }))}
                />
              </div>
            </div>
            <div className="switch-row">
              <Checkbox
                checked={cfg.quiet_hours_enabled}
                disabled={!canScan}
                onChange={(checked) => updateCfg((p) => ({ ...p, quiet_hours_enabled: checked }))}
                label={t("settings.quiet_enable")}
              />
              <InfoPopover title={t("settings.quiet_enable")} text={t("settings.quiet_enable.tip")} />
            </div>
            <div className="field-grid">
              <div className="field">
                {labelWithTip(
                  `${t("settings.quiet_start")} (${formatHourSample(cfg.quiet_hours_start)})`,
                  t(cfg.quiet_hours_enabled ? "settings.quiet_start.tip" : "settings.quiet_controls_disabled"),
                )}
                <NumberStepper
                  ariaLabel={t("settings.quiet_start")}
                  min={0}
                  max={23}
                  disabled={!canScan || !cfg.quiet_hours_enabled}
                  value={cfg.quiet_hours_start}
                  onChange={(v) => updateCfg((p) => ({ ...p, quiet_hours_start: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(
                  `${t("settings.quiet_end")} (${formatHourSample(cfg.quiet_hours_end)})`,
                  t(cfg.quiet_hours_enabled ? "settings.quiet_end.tip" : "settings.quiet_controls_disabled"),
                )}
                <NumberStepper
                  ariaLabel={t("settings.quiet_end")}
                  min={0}
                  max={23}
                  disabled={!canScan || !cfg.quiet_hours_enabled}
                  value={cfg.quiet_hours_end}
                  onChange={(v) => updateCfg((p) => ({ ...p, quiet_hours_end: v }))}
                />
              </div>
            </div>
          </div>

          {/* 4. Webhooks & Retry Policy */}
          <div className="card form-section">
            <h3>{t("settings.webhooks_protection")}</h3>
            <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
              <div className="field-label-row">
                <Checkbox
                  checked={cfg.arr_autoscan_enabled ?? true}
                  disabled={!canScan}
                  onChange={(checked) => updateCfg((p) => ({ ...p, arr_autoscan_enabled: checked }))}
                  label={t("settings.arr_autoscan_enabled")}
                />
                <InfoPopover title={t("settings.arr_autoscan_enabled")} text={t("settings.arr_autoscan_enabled.tip")} />
              </div>
              <div className="field-label-row">
                <Checkbox
                  checked={cfg.webhook_prioritize_top ?? true}
                  disabled={!canScan}
                  onChange={(checked) => updateCfg((p) => ({ ...p, webhook_prioritize_top: checked }))}
                  label={t("settings.webhook_prioritize_top")}
                />
                <InfoPopover
                  title={t("settings.webhook_prioritize_top")}
                  text={t("settings.webhook_prioritize_top.tip")}
                />
              </div>
              <div className="field-label-row">
                <Checkbox
                  checked={cfg.hold_playing_items ?? true}
                  disabled={!canScan}
                  onChange={(checked) => updateCfg((p) => ({ ...p, hold_playing_items: checked }))}
                  label={t("settings.hold_playing_items")}
                />
                <InfoPopover title={t("settings.hold_playing_items")} text={t("settings.hold_playing_items.tip")} />
              </div>
            </div>
            <div className="field-grid" style={{ marginTop: 8 }}>
              <div className="field">
                {labelWithTip(t("settings.webhook_debounce_seconds"), t("settings.webhook_debounce_seconds.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.webhook_debounce_seconds")}
                  min={0}
                  max={600}
                  step={5}
                  disabled={!canScan}
                  value={cfg.webhook_debounce_seconds ?? 30}
                  onChange={(v) => updateCfg((p) => ({ ...p, webhook_debounce_seconds: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.webhook_max_wait_seconds"), t("settings.webhook_max_wait_seconds.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.webhook_max_wait_seconds")}
                  min={10}
                  max={1800}
                  step={15}
                  disabled={!canScan}
                  value={cfg.webhook_max_wait_seconds ?? 180}
                  onChange={(v) => updateCfg((p) => ({ ...p, webhook_max_wait_seconds: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.webhook_pickup_wait_seconds"), t("settings.webhook_pickup_wait_seconds.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.webhook_pickup_wait_seconds")}
                  min={2}
                  max={120}
                  step={5}
                  disabled={!canScan}
                  value={cfg.webhook_pickup_wait_seconds ?? 15}
                  onChange={(v) => updateCfg((p) => ({ ...p, webhook_pickup_wait_seconds: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.webhook_hold_seconds"), t("settings.webhook_hold_seconds.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.webhook_hold_seconds")}
                  min={0}
                  max={3600}
                  step={15}
                  disabled={!canScan}
                  value={cfg.webhook_hold_seconds ?? 60}
                  onChange={(v) => updateCfg((p) => ({ ...p, webhook_hold_seconds: v }))}
                />
              </div>
            </div>
          </div>

          <div className="card form-section">
            <h3>{t("settings.retry_policy")}</h3>
            <div className="field-grid">
              <div className="field">
                {labelWithTip(t("settings.max_attempts"), t("settings.max_attempts.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.max_attempts")}
                  min={1}
                  max={20}
                  disabled={!canScan}
                  value={cfg.max_attempts}
                  onChange={(v) => updateCfg((p) => ({ ...p, max_attempts: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.circuit_breaker"), t("settings.circuit_breaker.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.circuit_breaker")}
                  min={2}
                  max={50}
                  disabled={!canScan}
                  value={cfg.circuit_breaker_threshold}
                  onChange={(v) => updateCfg((p) => ({ ...p, circuit_breaker_threshold: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.retry_initial"), t("settings.retry_initial.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.retry_initial")}
                  min={10}
                  max={86400}
                  step={30}
                  disabled={!canScan}
                  value={cfg.retry_initial_seconds}
                  onChange={(v) => updateCfg((p) => ({ ...p, retry_initial_seconds: v }))}
                />
              </div>
              <div className="field">
                {labelWithTip(t("settings.retry_max"), t("settings.retry_max.tip"))}
                <NumberStepper
                  ariaLabel={t("settings.retry_max")}
                  min={30}
                  max={604800}
                  step={60}
                  disabled={!canScan}
                  value={cfg.retry_max_seconds}
                  onChange={(v) => updateCfg((p) => ({ ...p, retry_max_seconds: v }))}
                />
              </div>
            </div>
          </div>
        </>
      )}

      {(canScan || isAdmin) && (
        <div style={{ display: "flex", justifyContent: "flex-end", gap: 10 }}>
          {dirty && (
            <span className="small" style={{ alignSelf: "center", color: "var(--accent-ink)" }}>
              {t("settings.unsaved_badge")}
            </span>
          )}
          <button
            type="button"
            className={`btn ${dirty ? "btn-primary" : "btn-ghost"}`}
            disabled={!dirty || saving}
            onClick={() => void save()}
          >
            <Save size={14} aria-hidden="true" />
            <span>{t("settings.save")}</span>
          </button>
        </div>
      )}

      <ConfirmModal
        open={cleanupConfirmOpen}
        title={t("confirm.cleanup_title")}
        message={t("confirm.cleanup_msg")}
        confirmLabel={t("settings.cleanup_now")}
        danger
        busy={cleanupBusy}
        onConfirm={() => void runCleanup()}
        onCancel={() => setCleanupConfirmOpen(false)}
      />
    </div>
  );
}
