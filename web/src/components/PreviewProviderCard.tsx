import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { useStableList } from "../utils/listKeys";
import { PlugZap, Plus, Save, Trash2 } from "lucide-react";
import { serverApi } from "../api";
import { Checkbox, InfoPopover } from "./Controls";
import type { LibrarySummary, PathMapping, PreviewProviderConfig } from "../types";

const MPG_CAPABILITIES = ["previews", "intro", "credits", "loudness"] as const;

function defaultConfig(): PreviewProviderConfig {
  return {
    provider: "plex",
    url: "",
    token: "",
    has_token: false,
    ssl_verify: true,
    server_id: "",
    media_root: "",
    capabilities: ["previews"],
    path_mappings: [],
    excluded_libraries: [],
  };
}

export function PreviewProviderCard({
  serverId,
  libraries,
  isAdmin,
  demo,
  verify,
  toast,
}: {
  serverId: string;
  libraries: LibrarySummary[];
  isAdmin: boolean;
  demo: boolean;
  verify: () => Promise<boolean>;
  toast: (msg: string, tone?: "success" | "error" | "info") => void;
}) {
  const { t } = useTranslation();
  const [saved, setSaved] = useState<PreviewProviderConfig>(defaultConfig);
  const [draft, setDraft] = useState<PreviewProviderConfig>(defaultConfig);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [error, setError] = useState("");
  const [testResult, setTestResult] = useState<{ ok: boolean; msg: string } | null>(null);
  const [supportedCaps, setSupportedCaps] = useState<string[] | null>(null);
  const stableMappings = useStableList(draft.path_mappings);

  useEffect(() => {
    if (!isAdmin || !serverId) return;
    let active = true;
    setTestResult(null);
    setSupportedCaps(null);
    setError("");
    void serverApi<{ settings: PreviewProviderConfig }>(serverId, "/preview-provider")
      .then((res) => {
        if (!active) return;
        const cfg = {
          ...defaultConfig(),
          ...res.settings,
          token: "",
          capabilities: res.settings.capabilities?.length ? res.settings.capabilities : ["previews"],
          path_mappings: res.settings.path_mappings || [],
          excluded_libraries: res.settings.excluded_libraries || [],
        };
        setSaved(structuredClone(cfg));
        setDraft(structuredClone(cfg));
      })
      .catch((err: Error) => {
        if (active) setError(err.message);
      });
    return () => {
      active = false;
    };
  }, [isAdmin, serverId]);

  if (!isAdmin) return null;

  const dirty = JSON.stringify(draft) !== JSON.stringify(saved);
  const isMPG = draft.provider === "mpg";

  const updateMapping = (idx: number, patch: Partial<PathMapping>) => {
    setDraft((prev) => ({
      ...prev,
      path_mappings: prev.path_mappings.map((m, i) => (i === idx ? { ...m, ...patch } : m)),
    }));
  };

  const toggleCapability = (cap: string) => {
    setDraft((prev) => {
      const current = prev.capabilities || ["previews"];
      const has = current.includes(cap);
      const next = has ? current.filter((c) => c !== cap) : [...current, cap];
      return { ...prev, capabilities: next.length ? next : ["previews"] };
    });
  };

  const toggleExcluded = (lib: string) => {
    setDraft((prev) => {
      const has = prev.excluded_libraries.includes(lib);
      return {
        ...prev,
        excluded_libraries: has ? prev.excluded_libraries.filter((l) => l !== lib) : [...prev.excluded_libraries, lib],
      };
    });
  };

  async function runTest() {
    setTesting(true);
    setTestResult(null);
    setSupportedCaps(null);
    setError("");
    try {
      const res = await serverApi<{
        ok: boolean;
        error?: string;
        servers?: { id: string; name: string; supported_capabilities?: string[] }[];
      }>(serverId, "/preview-provider/test", "POST", draft);
      const matched = res.servers?.find((s) => s.id === draft.server_id);
      if (matched?.supported_capabilities) {
        setSupportedCaps(matched.supported_capabilities);
      }
      if (!res.ok) {
        setTestResult({ ok: false, msg: res.error || t("preview_provider.test_failed") });
      } else {
        setTestResult({ ok: true, msg: t("preview_provider.test_ok") });
      }
    } catch (err) {
      setTestResult({ ok: false, msg: (err as Error).message });
    } finally {
      setTesting(false);
    }
  }

  async function save() {
    if (!(await verify())) return;
    setSaving(true);
    setError("");
    try {
      const res = await serverApi<{ settings: PreviewProviderConfig }>(serverId, "/preview-provider", "PUT", draft);
      const next = {
        ...defaultConfig(),
        ...res.settings,
        token: "",
        capabilities: res.settings.capabilities?.length ? res.settings.capabilities : ["previews"],
        path_mappings: res.settings.path_mappings || [],
        excluded_libraries: res.settings.excluded_libraries || [],
      };
      setSaved(structuredClone(next));
      setDraft(structuredClone(next));
      toast(t("preview_provider.saved"), "success");
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="card form-section" aria-label={t("preview_provider.title")}>
      <div className="section-head-row">
        <div className="field-label-row">
          <h3>{t("preview_provider.title")}</h3>
          <InfoPopover title={t("preview_provider.title")} text={t("preview_provider.tip")} />
        </div>
      </div>

      {demo && <p className="small muted">{t("preview_provider.demo_notice")}</p>}
      {error && (
        <div className="small" style={{ color: "var(--danger)" }}>
          {error}
        </div>
      )}

      <label className="field">
        <span>{t("preview_provider.provider_label")}</span>
        <select
          value={draft.provider}
          disabled={saving}
          onChange={(e) => {
            setTestResult(null);
            setDraft((prev) => ({ ...prev, provider: e.target.value }));
          }}
        >
          <option value="plex">{t("preview_provider.plex_default")}</option>
          <option value="mpg">{t("preview_provider.mpg")}</option>
        </select>
      </label>

      {isMPG && (
        <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
          <label className="field">
            <span>{t("preview_provider.url")}</span>
            <input
              type="url"
              placeholder="http://media-preview-generator:8080"
              value={draft.url}
              disabled={saving}
              onChange={(e) => setDraft((prev) => ({ ...prev, url: e.target.value }))}
            />
          </label>
          <label className="field">
            <span>{t("preview_provider.token")}</span>
            <input
              type="password"
              autoComplete="off"
              placeholder={
                draft.has_token ? t("preview_provider.token_saved") : t("preview_provider.token_placeholder")
              }
              value={draft.token || ""}
              disabled={saving}
              onChange={(e) => setDraft((prev) => ({ ...prev, token: e.target.value }))}
            />
          </label>
          <Checkbox
            checked={draft.ssl_verify}
            disabled={saving}
            label={t("preview_provider.ssl_verify")}
            onChange={(checked) => setDraft((prev) => ({ ...prev, ssl_verify: checked }))}
          />
          <label className="field">
            <span>{t("preview_provider.server_id")}</span>
            <input
              placeholder="flix"
              value={draft.server_id}
              disabled={saving}
              onChange={(e) => setDraft((prev) => ({ ...prev, server_id: e.target.value }))}
            />
          </label>
          <label className="field">
            <span>{t("preview_provider.media_root")}</span>
            <input
              placeholder="/media"
              value={draft.media_root}
              disabled={saving}
              onChange={(e) => setDraft((prev) => ({ ...prev, media_root: e.target.value }))}
            />
          </label>

          <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            <div className="field-label-row">
              <span className="small">{t("preview_provider.capabilities")}</span>
              <InfoPopover title={t("preview_provider.capabilities")} text={t("preview_provider.capabilities_tip")} />
            </div>
            <div className="action-group" style={{ gap: 12, flexWrap: "wrap" }}>
              {MPG_CAPABILITIES.map((cap) => {
                const unsupported = supportedCaps !== null && !supportedCaps.includes(cap);
                return (
                  <Checkbox
                    key={cap}
                    checked={(draft.capabilities || ["previews"]).includes(cap)}
                    disabled={saving || (unsupported && !(draft.capabilities || ["previews"]).includes(cap))}
                    label={t(`cap.${cap}`)}
                    onChange={() => toggleCapability(cap)}
                  />
                );
              })}
            </div>
          </div>

          <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            <div className="section-head-row">
              <span className="small">{t("preview_provider.path_mappings")}</span>
              <button
                type="button"
                className="btn btn-xs"
                disabled={saving}
                onClick={() =>
                  setDraft((prev) => ({
                    ...prev,
                    path_mappings: [...prev.path_mappings, { remote: "", local: "" }],
                  }))
                }
              >
                <Plus size={12} aria-hidden="true" />
                <span>{t("preview_provider.add_mapping")}</span>
              </button>
            </div>
            {stableMappings.map(({ item: m, index: idx, key }) => (
              <div key={key} className="action-group" style={{ gap: 8, flexWrap: "nowrap" }}>
                <input
                  style={{ flex: 1 }}
                  placeholder={t("settings.local_path_placeholder")}
                  value={m.remote}
                  disabled={saving}
                  onChange={(e) => updateMapping(idx, { remote: e.target.value })}
                />
                <span className="muted">→</span>
                <input
                  style={{ flex: 1 }}
                  placeholder={t("preview_provider.mpg_path_placeholder")}
                  value={m.local}
                  disabled={saving}
                  onChange={(e) => updateMapping(idx, { local: e.target.value })}
                />
                <button
                  type="button"
                  className="btn btn-xs btn-danger"
                  disabled={saving}
                  aria-label={t("queue.remove")}
                  onClick={() =>
                    setDraft((prev) => ({
                      ...prev,
                      path_mappings: prev.path_mappings.filter((_, i) => i !== idx),
                    }))
                  }
                >
                  <Trash2 size={12} aria-hidden="true" />
                </button>
              </div>
            ))}
          </div>

          {libraries.length > 0 && (
            <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
              <span className="small">{t("preview_provider.excluded_libraries")}</span>
              <div className="action-group" style={{ gap: 12, flexWrap: "wrap" }}>
                {libraries.map((lib) => (
                  <Checkbox
                    key={lib.title}
                    checked={draft.excluded_libraries.includes(lib.title)}
                    disabled={saving}
                    label={lib.title}
                    onChange={() => toggleExcluded(lib.title)}
                  />
                ))}
              </div>
            </div>
          )}

          {testResult && (
            <div className="small">
              <span className={`badge ${testResult.ok ? "st-complete" : "st-exhausted"}`}>{testResult.msg}</span>
            </div>
          )}
        </div>
      )}

      <div className="modal-actions">
        {isMPG && (
          <button
            type="button"
            className="btn btn-sm"
            disabled={testing || saving || demo}
            onClick={() => void runTest()}
          >
            <PlugZap size={14} aria-hidden="true" />
            <span>{t("settings.test_conn")}</span>
          </button>
        )}
        <button type="button" className="btn btn-primary" disabled={saving || !dirty} onClick={() => void save()}>
          <Save size={14} aria-hidden="true" />
          <span>{t("preview_provider.save")}</span>
        </button>
      </div>
    </section>
  );
}
