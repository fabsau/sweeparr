import { GitHubIcon } from "./GitHubIcon";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { RefreshCw } from "lucide-react";
import { api } from "../api";
import type { VersionInfo } from "../types";
import { useLocaleFormat } from "../utils/format";
import { safeExternalURL } from "../utils/sanitize";
import { Checkbox, InfoPopover, SelectMenu } from "./Controls";
import { ModalShell } from "./Modals";

type ReleaseNotesEntry = {
  version: string;
  published_at?: string;
  changelog?: string;
  release_url?: string;
};

function inlineNotes(text: string): ReactNode[] {
  let offset = 0;
  return text.split(/(\[[^\]\n]+\]\([^)\n]+\)|\*\*[^*]+\*\*|`[^`]+`|https:\/\/[^\s)]+)/g).map((part) => {
    const key = `${offset}:${part}`;
    offset += part.length;
    const link = /^\[([^\]]+)\]\(([^)]+)\)$/.exec(part);
    if (link) {
      const url = safeExternalURL(link[2]);
      return url ? (
        <a key={key} href={url} target="_blank" rel="noopener noreferrer">
          {link[1]}
        </a>
      ) : (
        link[1]
      );
    }
    if (part.startsWith("https://")) {
      const url = safeExternalURL(part);
      const pull = /^https:\/\/github\.com\/[^/]+\/[^/]+\/pull\/(\d+)$/.exec(part);
      if (url)
        return (
          <a key={key} href={url} target="_blank" rel="noopener noreferrer">
            {pull ? `#${pull[1]}` : part}
          </a>
        );
    }
    if (part.startsWith("**") && part.endsWith("**")) return <strong key={key}>{part.slice(2, -2)}</strong>;
    if (part.startsWith("`") && part.endsWith("`")) return <code key={key}>{part.slice(1, -1)}</code>;
    return part;
  });
}

function ReleaseNotes({ text }: { text: string }) {
  const blocks: ReactNode[] = [];
  let list: ReactNode[] = [];
  function flush() {
    if (list.length) blocks.push(<ul key={blocks.length}>{list}</ul>);
    list = [];
  }
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (/^[-*+]\s/.test(line)) {
      list.push(<li key={list.length}>{inlineNotes(line.slice(2))}</li>);
      continue;
    }
    flush();
    if (line.startsWith("#")) {
      blocks.push(<h4 key={blocks.length}>{inlineNotes(line.replace(/^#+\s*/, ""))}</h4>);
    } else if (line) {
      blocks.push(<p key={blocks.length}>{inlineNotes(line)}</p>);
    }
  }
  flush();
  return <div className="release-notes">{blocks}</div>;
}

export function VersionStatus({
  info,
  showText,
  canManage,
  demo,
  onUpdate,
}: {
  info: VersionInfo;
  showText: boolean;
  canManage: boolean;
  demo: boolean;
  onUpdate: (info: VersionInfo) => void;
}) {
  const { t } = useTranslation();
  const { fmtDateTime } = useLocaleFormat();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [history, setHistory] = useState<ReleaseNotesEntry[]>([]);
  const historyCache = useRef(new Map<string, ReleaseNotesEntry[]>());
  const [historyBusy, setHistoryBusy] = useState(false);
  const [historyError, setHistoryError] = useState(false);
  const [selectedVersion, setSelectedVersion] = useState("");
  const [channels, setChannels] = useState<string[]>(() => {
    try {
      const stored: unknown = JSON.parse(localStorage.getItem("sweeparr.release-note-channels") || "null");
      if (Array.isArray(stored)) return ["stable", "nightly", "dev"].filter((channel) => stored.includes(channel));
    } catch {
      /* Storage is optional. */
    }
    return ["stable"];
  });
  const channelKey = channels.join(",");
  useEffect(() => {
    try {
      localStorage.setItem("sweeparr.release-note-channels", JSON.stringify(channels));
    } catch {
      /* Storage is optional. */
    }
  }, [channels]);
  const [historyRevision, refreshHistory] = useState(0);
  const close = useCallback(() => setOpen(false), []);
  const enabled = Boolean(info.update_check_enabled);
  const verified = enabled && info.update_check_verified;
  const isNightly = info.current_version.includes("-nightly");
  const isDev = info.current_version.includes("-dev");
  const shortVersion = info.current_version.split("-")[0];
  const summary = demo
    ? t("updates.demo")
    : !canManage
      ? t("updates.admin_only")
      : !enabled
        ? t("updates.offline_help")
        : !verified
          ? t("sidebar.update_check_unavailable")
          : info.update_available
            ? t("sidebar.update_available", { version: info.latest_version })
            : isNightly
              ? t("updates.nightly")
              : t("sidebar.version_current", { version: info.current_version });
  useEffect(() => {
    void historyRevision;
    if (!open || !verified || !canManage) return;
    let active = true;
    setHistoryError(false);
    const activeChannels = channelKey ? channelKey.split(",") : [];
    const missing = activeChannels.filter((channel) => !historyCache.current.has(channel));
    const collect = () =>
      [
        ...new Map(
          activeChannels
            .flatMap((channel) => historyCache.current.get(channel) || [])
            .map((entry) => [entry.version, entry]),
        ).values(),
      ].sort(
        (a, b) =>
          (Date.parse(b.published_at || "") || 0) - (Date.parse(a.published_at || "") || 0) ||
          b.version.localeCompare(a.version, undefined, { numeric: true }),
      );
    const apply = () => {
      const entries = collect();
      setHistory(entries);
      setSelectedVersion((previous) =>
        entries.some((entry) => entry.version === previous) ? previous : entries[0]?.version || "",
      );
    };
    apply();
    setHistoryBusy(missing.length > 0);
    void Promise.allSettled(
      missing.map(async (channel) => {
        const entries = await api<ReleaseNotesEntry[]>(`/api/admin/update-check/history?channel=${channel}`);
        return { channel, entries };
      }),
    ).then((results) => {
      if (!active) return;
      for (const result of results)
        if (result.status === "fulfilled") historyCache.current.set(result.value.channel, result.value.entries);
      apply();
      setHistoryError(results.some((result) => result.status === "rejected"));
      setHistoryBusy(false);
    });
    return () => {
      active = false;
    };
  }, [open, verified, canManage, historyRevision, channelKey]);
  const entry = history.find((release) => release.version === selectedVersion) ?? history[0] ?? { version: "" };
  const published =
    entry.published_at && !entry.published_at.startsWith("0001")
      ? fmtDateTime(Date.parse(entry.published_at) / 1000)
      : "";
  const checked = info.checked_at ? fmtDateTime(Date.parse(info.checked_at) / 1000) : "";
  const repoURL =
    safeExternalURL(info.release_url)?.replace(/\/releases(?:\/tag\/[^/]+)?$/, "") ??
    "https://github.com/fabsau/sweeparr";
  const releaseLink = (version: string) => `${repoURL}/releases/tag/${encodeURIComponent(version)}`;
  const link = safeExternalURL(entry.release_url) ?? releaseLink(entry.version);

  async function change(enabledNext?: boolean) {
    setBusy(true);
    setError("");
    try {
      const next =
        enabledNext === undefined
          ? await api<VersionInfo>("/api/admin/update-check/refresh", "POST")
          : await api<VersionInfo>("/api/admin/update-check", "PUT", { enabled: enabledNext });
      onUpdate(next);
      setSelectedVersion("");
      if (!next.update_check_enabled) setHistory([]);
      historyCache.current.clear();
      refreshHistory((revision) => revision + 1);
      window.dispatchEvent(new CustomEvent("sweeparr:update-preference", { detail: next.update_check_enabled }));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <button
        type="button"
        className="version-pill"
        aria-haspopup="dialog"
        aria-label={t("updates.title")}
        title={`v${info.current_version} · ${summary}`}
        onClick={() => {
          setOpen(true);
          setError("");
        }}
      >
        <span className={`dot ${!verified ? "" : info.update_available ? "warn" : "live"}`} aria-hidden="true" />
        {showText && (
          <span className="tabular-nums">
            v{shortVersion}
            {isNightly ? ` · ${t("updates.nightly_badge")}` : isDev ? ` · ${t("updates.dev_badge")}` : ""}
          </span>
        )}
      </button>
      <ModalShell open={open} wide ariaLabel={t("updates.title")} onClose={close}>
        <div className="updates-summary">
          <div>
            <span className="small muted">{t("updates.installed")}</span>
            <a
              href={releaseLink(info.current_version)}
              title={t("updates.open_installed")}
              target="_blank"
              rel="noopener noreferrer"
            >
              {info.current_version} ↗
            </a>
          </div>
          {verified && (
            <div>
              <span className="small muted">{t("updates.latest")}</span>
              <a
                href={releaseLink(info.latest_version)}
                title={t("updates.open_latest")}
                target="_blank"
                rel="noopener noreferrer"
              >
                {info.latest_version} ↗
              </a>
            </div>
          )}
        </div>
        <p className="muted small updates-note" role="status">
          {summary}
        </p>
        {checked && enabled && <div className="small muted">{t("updates.checked", { time: checked })}</div>}
        {error && (
          <div className="err-banner" role="alert">
            {error}
          </div>
        )}
        {canManage && (
          <div className="updates-actions">
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={busy}
              onClick={() => void change(!enabled)}
            >
              {t(enabled ? "updates.disable" : "updates.enable")}
            </button>
            <button
              type="button"
              className="btn btn-sm btn-ghost"
              disabled={busy || !enabled}
              onClick={() => void change()}
            >
              <RefreshCw size={14} className={busy ? "spin" : ""} aria-hidden="true" /> {t("updates.refresh")}
            </button>
          </div>
        )}
        {verified && (
          <section className="updates-changelog" aria-label={t("updates.changelog")}>
            <div className="section-head-row">
              <h4>{t("updates.changelog")}</h4>
              {published && <span className="small muted">{published}</span>}
            </div>
            <fieldset className="release-channel-options">
              <legend className="field-label-row">
                {t("updates.channels")}
                <InfoPopover text={t("updates.channels_help")} />
              </legend>
              <div className="release-channel-choices">
                {["stable", "nightly", "dev"].map((channel) => (
                  <Checkbox
                    key={channel}
                    tone="neutral"
                    checked={channels.includes(channel)}
                    label={t(`updates.${channel}_badge`)}
                    onChange={(checked) =>
                      setChannels((previous) =>
                        ["stable", "nightly", "dev"].filter((value) =>
                          value === channel ? checked : previous.includes(value),
                        ),
                      )
                    }
                  />
                ))}
              </div>
            </fieldset>
            {historyBusy && (
              <span className="small muted" role="status">
                {t("loading.app")}
              </span>
            )}
            {channels.length === 0 && (
              <p className="small muted" role="status">
                {t("updates.no_channels")}
              </p>
            )}
            {history.length > 0 && (
              <SelectMenu
                ariaLabel={t("updates.history")}
                value={entry.version}
                onChange={setSelectedVersion}
                options={history.map((release) => ({ value: release.version, label: release.version }))}
              />
            )}
            {historyError && (
              <p className="muted small" role="status">
                {t("updates.history_unavailable")}
              </p>
            )}
            {entry.changelog ? (
              <ReleaseNotes text={entry.changelog} />
            ) : (
              !historyBusy && channels.length > 0 && <p className="muted small">{t("updates.no_notes")}</p>
            )}
            {entry.version && link && (
              <a className="btn btn-sm btn-ghost" href={link} target="_blank" rel="noopener noreferrer">
                <GitHubIcon /> {t("updates.github")}
              </a>
            )}
          </section>
        )}
      </ModalShell>
    </>
  );
}
