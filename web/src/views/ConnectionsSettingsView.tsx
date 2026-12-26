import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { useNestedStableList, useStableList } from "../utils/listKeys";
import { CheckCircle2, FolderSearch, PlugZap, Plus, Save, Trash2 } from "lucide-react";
import { api, serverApi } from "../api";
import { AddPlexServer } from "../components/AddPlexServer";
import { Checkbox, ConfirmModal, InfoPopover } from "../components/Controls";
import { LoadingState } from "../components/LoadingState";
import { useSecurityVerification } from "../components/SecurityVerification";
import { MediaServersCard } from "../components/ServerSettingsSection";
import { PreviewProviderCard } from "../components/PreviewProviderCard";
import type {
  ArrConfig,
  ArrInstanceConfig,
  DownloadClient,
  LibrarySummary,
  PathCheckResult,
  PathMapping,
  ScannerConfig,
  ServerStatus,
  ServerSummary,
  User,
} from "../types";

function emptyArrInstance(kind: "radarr" | "sonarr", index: number): ArrInstanceConfig {
  return {
    name: kind === "radarr" ? `Radarr${index > 0 ? ` ${index + 1}` : ""}` : `Sonarr${index > 0 ? ` ${index + 1}` : ""}`,
    kind,
    url: kind === "radarr" ? "http://radarr:7878" : "http://sonarr:8989",
    api_key: "",
    has_api_key: false,
    ssl_verify: true,
    enabled: true,
    library: "",
    path_mappings: [],
  };
}

function emptyDownloadClient(index: number): DownloadClient {
  return {
    name: `qbittorrent${index > 0 ? `-${index + 1}` : ""}`,
    kind: "qbittorrent",
    url: "http://qbittorrent:8080",
    username: "",
    password: "",
    has_password: false,
    ssl_verify: true,
  };
}

export function ConnectionsSettingsView({
  serverId,
  servers,
  status,
  isAdmin,
  canScan,
  demo = false,
  user,
  onSelectServer,
  onServersChanged,
  onDirtyChange,
  toast,
}: {
  serverId: string;
  servers: ServerSummary[];
  status: ServerStatus | null;
  isAdmin: boolean;
  canScan: boolean;
  demo?: boolean;
  user: User;
  onSelectServer: (id: string) => void;
  onServersChanged: () => Promise<void>;
  onDirtyChange: (dirty: boolean) => void;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const { verify, dialog } = useSecurityVerification(user);
  const libraries: LibrarySummary[] = status?.libraries || [];

  // Arr Instances state
  const [arrSaved, setArrSaved] = useState<ArrConfig | null>(null);
  const [arrInstances, setArrInstances] = useState<ArrInstanceConfig[]>([]);
  const [arrSaving, setArrSaving] = useState(false);
  const [arrError, setArrError] = useState("");
  const [arrTestingIdx, setArrTestingIdx] = useState<number | null>(null);
  const [arrTestResults, setArrTestResults] = useState<Record<number, { ok: boolean; msg: string }>>({});

  // Download Clients state
  const [dlSaved, setDlSaved] = useState<DownloadClient[]>([]);
  const [dlDraft, setDlDraft] = useState<DownloadClient[]>([]);
  const [dlSaving, setDlSaving] = useState(false);
  const [dlError, setDlError] = useState("");
  const [dlTestingIdx, setDlTestingIdx] = useState<number | null>(null);
  const [dlTestResults, setDlTestResults] = useState<Record<number, { ok: boolean; msg: string }>>({});

  // Plex Local Storage Path Mappings & Access Check state
  const [pathMappings, setPathMappings] = useState<PathMapping[]>(status?.config.path_mappings || []);
  const [savedPathMappings, setSavedPathMappings] = useState<PathMapping[]>(status?.config.path_mappings || []);
  const [pathSaving, setPathSaving] = useState(false);
  const [testPath, setTestPath] = useState("");
  const [pathCheckBusy, setPathCheckBusy] = useState(false);
  const [pathCheckRes, setPathCheckRes] = useState<PathCheckResult | null>(null);

  // Server Delete confirmation modal
  const [deleteTarget, setDeleteTarget] = useState<ServerSummary | null>(null);
  const [deleting, setDeleting] = useState(false);

  const [loadedServer, setLoadedServer] = useState("");
  const stableArrInstances = useStableList(arrInstances);
  const nestedArrMappings = useNestedStableList();
  const stableDlDraft = useStableList(dlDraft);
  const stablePathMappings = useStableList(pathMappings);
  useEffect(() => {
    void serverId;
    setPathMappings(status?.config.path_mappings || []);
    setSavedPathMappings(status?.config.path_mappings || []);
  }, [serverId, status?.config.path_mappings]);

  useEffect(() => {
    if (!isAdmin || !serverId) {
      setArrSaved(null);
      setArrInstances([]);
      setDlSaved([]);
      setDlDraft([]);
      setLoadedServer(serverId);
      return;
    }
    let active = true;
    setLoadedServer("");
    setArrTestResults({});
    setDlTestResults({});
    setPathCheckRes(null);
    void Promise.all([
      serverApi<{ settings: ArrConfig }>(serverId, "/arr/settings"),
      serverApi<{ clients: DownloadClient[] }>(serverId, "/download-clients"),
    ])
      .then(([arrRes, dlRes]) => {
        if (!active) return;
        const cfg = structuredClone(arrRes.settings);
        cfg.instances = (cfg.instances || []).map((inst) => ({
          ...inst,
          path_mappings: inst.path_mappings || [],
        }));
        setArrSaved(cfg);
        setArrInstances(structuredClone(cfg.instances));
        const clients = structuredClone(dlRes.clients || []);
        setDlSaved(clients);
        setDlDraft(structuredClone(clients));
        setArrError("");
        setDlError("");
        setLoadedServer(serverId);
      })
      .catch((err: Error) => {
        if (active) {
          setArrError(err.message);
          setLoadedServer(serverId);
        }
      });
    return () => {
      active = false;
    };
  }, [isAdmin, serverId]);

  const arrDirty = Boolean(arrSaved && JSON.stringify(arrInstances) !== JSON.stringify(arrSaved.instances || []));
  const dlDirty = JSON.stringify(dlDraft) !== JSON.stringify(dlSaved);
  const pathsDirty = JSON.stringify(pathMappings) !== JSON.stringify(savedPathMappings);
  const dirty = arrDirty || dlDirty || pathsDirty;

  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);

  const updateArrInstance = (idx: number, patch: Partial<ArrInstanceConfig>) => {
    setArrError("");
    setArrInstances((prev) => prev.map((inst, i) => (i === idx ? { ...inst, ...patch } : inst)));
  };

  const updateDlClient = (idx: number, patch: Partial<DownloadClient>) => {
    setDlError("");
    setDlDraft((prev) => prev.map((c, i) => (i === idx ? { ...c, ...patch } : c)));
  };

  async function saveArrInstances() {
    if (!arrSaved || !serverId) return;
    if (!(await verify())) return;
    setArrSaving(true);
    setArrError("");
    try {
      const nextCfg: ArrConfig = {
        ...arrSaved,
        instances: arrInstances,
      };
      const res = await serverApi<{ settings: ArrConfig }>(serverId, "/arr/settings", "PUT", nextCfg);
      const saved = structuredClone(res.settings);
      saved.instances = (saved.instances || []).map((inst) => ({
        ...inst,
        path_mappings: inst.path_mappings || [],
      }));
      setArrSaved(saved);
      setArrInstances(structuredClone(saved.instances));
      toast(t("connections.arr_saved"), "success");
      await onServersChanged();
    } catch (err) {
      setArrError((err as Error).message);
    } finally {
      setArrSaving(false);
    }
  }

  async function testArrInstance(idx: number) {
    const inst = arrInstances[idx];
    if (!inst || !serverId) return;
    setArrTestingIdx(idx);
    try {
      const res = await serverApi<{ ok: boolean; app_name: string; version: string }>(
        serverId,
        "/arr/test",
        "POST",
        inst,
      );
      const msg = `${res.app_name} ${res.version}`;
      setArrTestResults((cur) => ({ ...cur, [idx]: { ok: true, msg } }));
      toast(`${inst.name}: ${msg}`, "success");
    } catch (err) {
      const msg = (err as Error).message;
      setArrTestResults((cur) => ({ ...cur, [idx]: { ok: false, msg } }));
      toast(msg, "error");
    } finally {
      setArrTestingIdx(null);
    }
  }

  async function saveDownloadClients() {
    if (!serverId) return;
    if (!(await verify())) return;
    setDlSaving(true);
    setDlError("");
    try {
      const res = await serverApi<{ clients: DownloadClient[] }>(serverId, "/download-clients", "PUT", {
        clients: dlDraft,
      });
      const clean = structuredClone(res.clients || []);
      setDlSaved(clean);
      setDlDraft(structuredClone(clean));
      toast(t("connections.dl_saved"), "success");
      await onServersChanged();
    } catch (err) {
      setDlError((err as Error).message);
    } finally {
      setDlSaving(false);
    }
  }

  async function testDownloadClient(idx: number) {
    const client = dlDraft[idx];
    if (!client || !serverId) return;
    setDlTestingIdx(idx);
    try {
      const res = await serverApi<{ ok: boolean; download_limit_bps: number }>(
        serverId,
        "/download-clients/test",
        "POST",
        client,
      );
      const limitLabel =
        res.download_limit_bps > 0
          ? `${Math.round(res.download_limit_bps / 1024)} KiB/s`
          : t("connections.dl_unlimited");
      const msg = `${t("settings.connection_test_ok")} (${limitLabel})`;
      setDlTestResults((cur) => ({ ...cur, [idx]: { ok: true, msg } }));
      toast(`${client.name}: ${msg}`, "success");
    } catch (err) {
      const msg = (err as Error).message;
      setDlTestResults((cur) => ({ ...cur, [idx]: { ok: false, msg } }));
      toast(msg, "error");
    } finally {
      setDlTestingIdx(null);
    }
  }

  async function savePathMappings() {
    if (!status || !serverId) return;
    setPathSaving(true);
    try {
      const cleanMaps = pathMappings.filter((m) => m.remote.trim() && m.local.trim());
      const payload: ScannerConfig = {
        ...status.config,
        path_mappings: cleanMaps,
      };
      await serverApi(serverId, "/config", "PUT", payload);
      setSavedPathMappings(cleanMaps);
      setPathMappings(cleanMaps);
      toast(t("connections.paths_saved"), "success");
      await onServersChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setPathSaving(false);
    }
  }

  async function runPathCheck() {
    if (!testPath.trim() || !serverId) return;
    setPathCheckBusy(true);
    try {
      const r = await serverApi<PathCheckResult>(serverId, "/maintenance/check-path", "POST", {
        path: testPath.trim(),
        path_mappings: pathMappings,
      });
      setPathCheckRes(r);
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setPathCheckBusy(false);
    }
  }

  async function confirmDeleteServer() {
    if (!deleteTarget) return;
    if (!(await verify())) return;
    setDeleting(true);
    try {
      await api(`/api/servers/${deleteTarget.id}`, "DELETE");
      setDeleteTarget(null);
      toast(t("connections.server_deleted"), "success");
      await onServersChanged();
    } catch (err) {
      toast((err as Error).message, "error");
    } finally {
      setDeleting(false);
    }
  }

  return (
    <div className="page-view unified-page">
      {dialog}

      {/* 1. Plex Media Servers */}
      <MediaServersCard
        serverId={serverId}
        servers={servers}
        canScan={canScan || isAdmin}
        addButton={
          isAdmin ? (
            <AddPlexServer
              user={user}
              demo={demo}
              enabled={true}
              onAdded={async () => {
                await onServersChanged();
              }}
            />
          ) : undefined
        }
        connectionEditor={
          isAdmin
            ? (server) => (
                <AddPlexServer
                  user={user}
                  server={server}
                  demo={demo}
                  enabled={true}
                  onAdded={async () => {
                    await onServersChanged();
                    toast(t("settings.connection_saved"), "success");
                  }}
                />
              )
            : undefined
        }
        deleteButton={
          isAdmin
            ? (server) => (
                <button
                  type="button"
                  className="btn btn-xs btn-danger"
                  aria-label={`${t("queue.remove")} ${server.name}`}
                  onClick={() => setDeleteTarget(server)}
                >
                  <Trash2 size={12} aria-hidden="true" />
                </button>
              )
            : undefined
        }
        onSelectServer={onSelectServer}
        availableLibraries={status?.available_libraries ?? []}
      />

      {serverId && isAdmin && loadedServer !== serverId && <LoadingState />}

      {/* 2. Sonarr & Radarr Instances */}
      {serverId && isAdmin && loadedServer === serverId && (
        <section className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("arr.settings.instances_title")}</h3>
              <InfoPopover text={t("arr.settings.instances_help")} />
            </div>
            <div className="action-group">
              <button
                type="button"
                className="btn btn-xs"
                disabled={arrSaving || arrInstances.length >= 16}
                onClick={() =>
                  setArrInstances((prev) => [
                    ...prev,
                    emptyArrInstance("radarr", prev.filter((i) => i.kind === "radarr").length),
                  ])
                }
              >
                <Plus size={12} aria-hidden="true" />
                {t("arr.settings.add_radarr")}
              </button>
              <button
                type="button"
                className="btn btn-xs"
                disabled={arrSaving || arrInstances.length >= 16}
                onClick={() =>
                  setArrInstances((prev) => [
                    ...prev,
                    emptyArrInstance("sonarr", prev.filter((i) => i.kind === "sonarr").length),
                  ])
                }
              >
                <Plus size={12} aria-hidden="true" />
                {t("arr.settings.add_sonarr")}
              </button>
            </div>
          </div>

          {arrInstances.length === 0 && <p className="muted small">{t("connections.no_arr_instances")}</p>}

          {stableArrInstances.map(({ item: inst, index: idx, key }) => (
            <div key={key} className="ro-info-card form-section">
              <div className="field-grid">
                <label className="field">
                  <span>{t("arr.settings.instance_name")}</span>
                  <input
                    value={inst.name}
                    maxLength={64}
                    disabled={arrSaving}
                    onChange={(e) => updateArrInstance(idx, { name: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span>{t("arr.settings.instance_kind")}</span>
                  <select
                    value={inst.kind}
                    disabled={arrSaving}
                    onChange={(e) => updateArrInstance(idx, { kind: e.target.value as "radarr" | "sonarr" })}
                  >
                    <option value="radarr">Radarr</option>
                    <option value="sonarr">Sonarr</option>
                  </select>
                </label>
                <label className="field">
                  <span>{t("arr.settings.instance_url")}</span>
                  <input
                    type="url"
                    value={inst.url}
                    maxLength={2048}
                    disabled={arrSaving}
                    placeholder={inst.kind === "radarr" ? "http://radarr:7878" : "http://sonarr:8989"}
                    onChange={(e) => updateArrInstance(idx, { url: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span className="field-label-row">
                    {t("arr.settings.api_key")}
                    {inst.has_api_key && (
                      <span className="badge st-complete">
                        <CheckCircle2 size={10} aria-hidden="true" />
                        {t("arr.settings.key_saved")}
                      </span>
                    )}
                    <InfoPopover text={t("settings.url_change_secret_hint")} />
                  </span>
                  <input
                    type="password"
                    autoComplete="new-password"
                    maxLength={512}
                    disabled={arrSaving}
                    placeholder={
                      inst.has_api_key ? t("arr.settings.key_placeholder_keep") : t("arr.settings.key_placeholder")
                    }
                    value={inst.api_key || ""}
                    onChange={(e) => updateArrInstance(idx, { api_key: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span className="field-label-row">
                    {t("arr.settings.library")}
                    <InfoPopover text={t("arr.settings.library_help")} />
                  </span>
                  <select
                    value={inst.library}
                    disabled={arrSaving}
                    onChange={(e) => updateArrInstance(idx, { library: e.target.value })}
                  >
                    <option value="">{t("arr.settings.library_auto")}</option>
                    {libraries.map((lib) => (
                      <option key={lib.title} value={lib.title}>
                        {lib.title}
                      </option>
                    ))}
                  </select>
                </label>
              </div>

              <div className="field-grid">
                <Checkbox
                  checked={inst.enabled}
                  disabled={arrSaving}
                  label={t("arr.enabled")}
                  onChange={(enabled) => updateArrInstance(idx, { enabled })}
                />
                <Checkbox
                  checked={inst.ssl_verify}
                  disabled={arrSaving}
                  label={t("settings.ssl_verify")}
                  onChange={(ssl_verify) => updateArrInstance(idx, { ssl_verify })}
                />
              </div>

              <div>
                <div className="field-label-row" style={{ marginBottom: 6 }}>
                  <span className="small strong">{t("arr.settings.path_mappings")}</span>
                  <InfoPopover text={t("arr.settings.path_mappings_help")} />
                </div>
                {nestedArrMappings(key, inst.path_mappings || []).map(({ item: pm, index: pmIdx, key: pmKey }) => (
                  <div key={pmKey} className="action-group" style={{ gap: 8, marginBottom: 6, flexWrap: "nowrap" }}>
                    <input
                      style={{ flex: 1 }}
                      value={pm.remote}
                      disabled={arrSaving}
                      placeholder={t("settings.arr_path_placeholder")}
                      aria-label={t("arr.settings.arr_path")}
                      onChange={(e) =>
                        updateArrInstance(idx, {
                          path_mappings: inst.path_mappings.map((m, i) =>
                            i === pmIdx ? { ...m, remote: e.target.value } : m,
                          ),
                        })
                      }
                    />
                    <span className="muted">→</span>
                    <input
                      style={{ flex: 1 }}
                      value={pm.local}
                      disabled={arrSaving}
                      placeholder={t("settings.plex_path_placeholder")}
                      aria-label={t("arr.settings.plex_path")}
                      onChange={(e) =>
                        updateArrInstance(idx, {
                          path_mappings: inst.path_mappings.map((m, i) =>
                            i === pmIdx ? { ...m, local: e.target.value } : m,
                          ),
                        })
                      }
                    />
                    <button
                      type="button"
                      className="btn btn-xs btn-danger"
                      disabled={arrSaving}
                      aria-label={t("queue.remove")}
                      onClick={() =>
                        updateArrInstance(idx, {
                          path_mappings: inst.path_mappings.filter((_, i) => i !== pmIdx),
                        })
                      }
                    >
                      <Trash2 size={12} aria-hidden="true" />
                    </button>
                  </div>
                ))}
                <button
                  type="button"
                  className="btn btn-xs"
                  disabled={arrSaving}
                  onClick={() =>
                    updateArrInstance(idx, {
                      path_mappings: [...(inst.path_mappings || []), { remote: "", local: "" }],
                    })
                  }
                >
                  <Plus size={12} aria-hidden="true" />
                  {t("arr.settings.add_mapping")}
                </button>
              </div>

              {arrTestResults[idx] && (
                <p
                  className={arrTestResults[idx].ok ? "small muted" : "err-banner"}
                  role={arrTestResults[idx].ok ? "status" : "alert"}
                >
                  {arrTestResults[idx].msg}
                </p>
              )}

              <div className="modal-actions">
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={arrTestingIdx === idx}
                  onClick={() => void testArrInstance(idx)}
                >
                  <PlugZap size={13} aria-hidden="true" />
                  {t("arr.settings.test_connection")}
                </button>
                <button
                  type="button"
                  className="btn btn-ghost btn-sm"
                  disabled={arrSaving}
                  onClick={() => setArrInstances((prev) => prev.filter((_, i) => i !== idx))}
                >
                  <Trash2 size={13} aria-hidden="true" />
                  {t("queue.remove")}
                </button>
              </div>
            </div>
          ))}

          {arrError && (
            <p className="err-banner" role="alert">
              {arrError}
            </p>
          )}
          <div className="modal-actions">
            <button
              type="button"
              className="btn btn-primary"
              disabled={arrSaving || !arrDirty}
              onClick={() => void saveArrInstances()}
            >
              <Save size={14} aria-hidden="true" />
              {t("connections.save_arr")}
            </button>
          </div>
        </section>
      )}

      {/* 3. Download Clients */}
      {serverId && isAdmin && loadedServer === serverId && (
        <section className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("connections.download_clients")}</h3>
              <InfoPopover text={t("connections.download_clients.tip")} />
            </div>
            <button
              type="button"
              className="btn btn-xs"
              disabled={dlSaving || dlDraft.length >= 16}
              onClick={() => setDlDraft((prev) => [...prev, emptyDownloadClient(prev.length)])}
            >
              <Plus size={12} aria-hidden="true" />
              {t("connections.add_download_client")}
            </button>
          </div>

          {dlDraft.length === 0 && <p className="muted small">{t("connections.no_download_clients")}</p>}

          {stableDlDraft.map(({ item: client, index: idx, key }) => (
            <div key={key} className="ro-info-card form-section">
              <div className="field-grid">
                <label className="field">
                  <span>{t("arr.settings.instance_name")}</span>
                  <input
                    value={client.name}
                    maxLength={64}
                    disabled={dlSaving}
                    onChange={(e) => updateDlClient(idx, { name: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span>{t("connections.client_kind")}</span>
                  <select
                    value={client.kind}
                    disabled={dlSaving}
                    onChange={(e) => updateDlClient(idx, { kind: e.target.value })}
                  >
                    <option value="qbittorrent">qBittorrent</option>
                    <option value="sabnzbd">SABnzbd</option>
                    <option value="transmission">Transmission</option>
                    <option value="deluge">Deluge</option>
                  </select>
                </label>
                <label className="field">
                  <span>{t("arr.settings.instance_url")}</span>
                  <input
                    type="url"
                    value={client.url}
                    maxLength={2048}
                    disabled={dlSaving}
                    placeholder="http://qbittorrent:8080"
                    onChange={(e) => updateDlClient(idx, { url: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span>{t("auth.username")}</span>
                  <input
                    value={client.username}
                    maxLength={128}
                    autoComplete="off"
                    disabled={dlSaving}
                    onChange={(e) => updateDlClient(idx, { username: e.target.value })}
                  />
                </label>
                <label className="field">
                  <span className="field-label-row">
                    {client.kind === "sabnzbd" ? t("arr.settings.api_key") : t("auth.password")}
                    {client.has_password && (
                      <span className="badge st-complete">
                        <CheckCircle2 size={10} aria-hidden="true" />
                        {t("arr.settings.key_saved")}
                      </span>
                    )}
                    <InfoPopover text={t("settings.url_change_secret_hint")} />
                  </span>
                  <input
                    type="password"
                    autoComplete="new-password"
                    maxLength={512}
                    disabled={dlSaving}
                    placeholder={client.has_password ? t("settings.plex_keep_token") : ""}
                    value={client.password || ""}
                    onChange={(e) => updateDlClient(idx, { password: e.target.value })}
                  />
                </label>
              </div>
              <div className="field-grid">
                <Checkbox
                  checked={client.ssl_verify}
                  disabled={dlSaving}
                  label={t("settings.ssl_verify")}
                  onChange={(ssl_verify) => updateDlClient(idx, { ssl_verify })}
                />
              </div>

              {dlTestResults[idx] && (
                <p
                  className={dlTestResults[idx].ok ? "small muted" : "err-banner"}
                  role={dlTestResults[idx].ok ? "status" : "alert"}
                >
                  {dlTestResults[idx].msg}
                </p>
              )}

              <div className="modal-actions">
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={dlTestingIdx === idx}
                  onClick={() => void testDownloadClient(idx)}
                >
                  <PlugZap size={13} aria-hidden="true" />
                  {t("settings.test_conn")}
                </button>
                <button
                  type="button"
                  className="btn btn-ghost btn-sm"
                  disabled={dlSaving}
                  onClick={() => setDlDraft((prev) => prev.filter((_, i) => i !== idx))}
                >
                  <Trash2 size={13} aria-hidden="true" />
                  {t("queue.remove")}
                </button>
              </div>
            </div>
          ))}

          {dlError && (
            <p className="err-banner" role="alert">
              {dlError}
            </p>
          )}
          <div className="modal-actions">
            <button
              type="button"
              className="btn btn-primary"
              disabled={dlSaving || !dlDirty}
              onClick={() => void saveDownloadClients()}
            >
              <Save size={14} aria-hidden="true" />
              {t("connections.save_dl")}
            </button>
          </div>
        </section>
      )}

      {/* 4. Local Storage Path Mappings & File Access Check */}
      {serverId && status && (
        <section className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("settings.path_mappings")}</h3>
              <InfoPopover text={t("settings.path_mappings.tip")} />
            </div>
            {isAdmin && (
              <button
                type="button"
                className="btn btn-xs btn-ghost"
                disabled={pathSaving}
                onClick={() => setPathMappings((prev) => [...prev, { remote: "", local: "" }])}
              >
                <Plus size={12} aria-hidden="true" />
                <span>{t("settings.add_mapping")}</span>
              </button>
            )}
          </div>

          {pathMappings.length === 0 ? (
            <div className="small muted">{t("settings.no_path_mappings")}</div>
          ) : (
            stablePathMappings.map(({ item: m, index: idx, key }) => (
              <div key={key} className="action-group" style={{ gap: 8, flexWrap: "nowrap" }}>
                <input
                  style={{ flex: 1 }}
                  placeholder={t("settings.remote_path_placeholder")}
                  aria-label={t("settings.remote_path_placeholder")}
                  disabled={!isAdmin || pathSaving}
                  value={m.remote}
                  onChange={(e) =>
                    setPathMappings((prev) =>
                      prev.map((entry, i) => (i === idx ? { ...entry, remote: e.target.value } : entry)),
                    )
                  }
                />
                <span className="muted">→</span>
                <input
                  style={{ flex: 1 }}
                  placeholder={t("settings.local_path_placeholder")}
                  aria-label={t("settings.local_path_placeholder")}
                  disabled={!isAdmin || pathSaving}
                  value={m.local}
                  onChange={(e) =>
                    setPathMappings((prev) =>
                      prev.map((entry, i) => (i === idx ? { ...entry, local: e.target.value } : entry)),
                    )
                  }
                />
                {isAdmin && (
                  <button
                    type="button"
                    className="btn btn-xs btn-danger"
                    disabled={pathSaving}
                    aria-label={t("queue.remove")}
                    onClick={() => setPathMappings((prev) => prev.filter((_, i) => i !== idx))}
                  >
                    <Trash2 size={12} aria-hidden="true" />
                  </button>
                )}
              </div>
            ))
          )}

          <div className="action-group" style={{ gap: 8, paddingTop: 8, borderTop: "1px solid var(--border)" }}>
            <input
              style={{ flex: 1 }}
              placeholder={t("settings.check_path_placeholder")}
              aria-label={t("settings.check_path_placeholder")}
              value={testPath}
              onChange={(e) => setTestPath(e.target.value)}
            />
            <button
              type="button"
              className="btn btn-xs btn-primary"
              disabled={pathCheckBusy || !testPath.trim()}
              onClick={() => void runPathCheck()}
            >
              <FolderSearch size={12} aria-hidden="true" />
              <span>{t("settings.check_file_access")}</span>
            </button>
          </div>
          {pathCheckRes && (
            <div className="small" style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
              <span className={`badge ${pathCheckRes.readable ? "st-complete" : "st-exhausted"}`}>
                {pathCheckRes.readable ? t("settings.path_accessible") : t("settings.path_inaccessible")}
              </span>
              <span className="muted">
                {pathCheckRes.local_path} (UID {pathCheckRes.uid} / GID {pathCheckRes.gid})
                {pathCheckRes.error ? ` — ${pathCheckRes.error}` : ""}
              </span>
            </div>
          )}

          {isAdmin && (
            <div className="modal-actions">
              <button
                type="button"
                className="btn btn-primary"
                disabled={pathSaving || !pathsDirty}
                onClick={() => void savePathMappings()}
              >
                <Save size={14} aria-hidden="true" />
                <span>{t("connections.save_paths")}</span>
              </button>
            </div>
          )}
        </section>
      )}

      <PreviewProviderCard
        serverId={serverId}
        libraries={libraries}
        isAdmin={isAdmin}
        demo={demo}
        verify={verify}
        toast={toast}
      />

      <ConfirmModal
        open={Boolean(deleteTarget)}
        title={t("connections.delete_server_title")}
        message={t("connections.delete_server_msg", { name: deleteTarget?.name || "" })}
        confirmLabel={t("queue.remove")}
        danger
        busy={deleting}
        onConfirm={() => void confirmDeleteServer()}
        onCancel={() => setDeleteTarget(null)}
      />
    </div>
  );
}
