import { LoadingState } from "./components/LoadingState";
import { DemoResetButton } from "./components/DemoResetButton";
import { InstallApp } from "./components/InstallApp";
import {
  Component,
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";
import {
  Activity,
  Plug,
  ScanLine,
  SlidersHorizontal,
  ArrowRightLeft,
  Shield,
  BookOpen,
  Home,
  Layers,
  LogOut,
  Menu,
  PanelLeftClose,
  PanelLeftOpen,
  Radar,
  Settings,
  User as UserIcon,
  WifiOff,
  X,
} from "lucide-react";
import { api, serverApi, serverPath } from "./api";
import { createLocaleFormatter, LocaleFormatProvider } from "./utils/format";
import {
  applyTheme,
  getStoredAccentColor,
  getStoredThemeMode,
  normalizeAccentColor,
  normalizeThemeMode,
  setStoredAccentColor,
  setStoredThemeMode,
  type AccentColor,
  type ThemeMode,
} from "./utils/theme";
import { Toast, type ToastTone } from "./components/Toast";
import { VersionStatus } from "./components/VersionStatus";
import { AddPlexServer } from "./components/AddPlexServer";
import { AuthGate } from "./components/AuthGate";
import { LanguageMenu, ServerMenu, ThemeMenu } from "./components/Controls";
import { ConfirmModal, StreamsModal, SyncModal } from "./components/Modals";
import type { Lang } from "./i18n";
import type { AuthStatus, DisplayPreferences, ServerStatus, ServerSummary, VersionInfo } from "./types";
const AccessView = lazy(() => import("./views/AccessView").then((module) => ({ default: module.AccessView })));
const AccountView = lazy(() => import("./views/AccountView").then((module) => ({ default: module.AccountView })));
const ApiDocsView = lazy(() => import("./views/ApiDocsView").then((module) => ({ default: module.ApiDocsView })));
const OverviewView = lazy(() => import("./views/OverviewView").then((module) => ({ default: module.OverviewView })));
const QueueView = lazy(() => import("./views/QueueView").then((module) => ({ default: module.QueueView })));
const ArrView = lazy(() => import("./views/ArrView").then((module) => ({ default: module.ArrView })));
const ArrSettingsView = lazy(() =>
  import("./views/ArrSettingsView").then((module) => ({ default: module.ArrSettingsView })),
);
const TransferSettingsView = lazy(() =>
  import("./views/TransferSettingsView").then((module) => ({ default: module.TransferSettingsView })),
);
const ConnectionsSettingsView = lazy(() =>
  import("./views/ConnectionsSettingsView").then((module) => ({ default: module.ConnectionsSettingsView })),
);
const SettingsView = lazy(() => import("./views/SettingsView").then((module) => ({ default: module.SettingsView })));

type View =
  | "overview"
  | "queue"
  | "arr"
  | "settings"
  | "connections-settings"
  | "arr-settings"
  | "transfer-settings"
  | "access"
  | "account"
  | "docs";
type ActivityTab = "queue" | "history" | "blocklist" | "logs";
type ArrTab = "missing" | "upgrades" | "cleaner" | "history";

const VIEW_PATHS: Record<View, string> = {
  overview: "/overview",
  queue: "/activity/queue",
  arr: "/arr/missing",
  settings: "/settings/general",
  "connections-settings": "/settings/connections",
  "arr-settings": "/settings/arr",
  "transfer-settings": "/settings/transfers",
  access: "/settings/access",
  account: "/account",
  docs: "/docs",
};

function viewFromPathname(pathname: string): View {
  const parts = pathname.replace(/^\/+|\/+$/g, "").split("/");
  const seg = parts[0]?.toLowerCase() || "";
  const section = parts[1]?.toLowerCase() || "";
  if (seg === "activity") return "queue";
  if (seg === "arr") return "arr";
  if (seg === "settings") {
    if (section === "connections" || section === "servers") return "connections-settings";
    if (section === "arr") return "arr-settings";
    if (section === "transfers") return "transfer-settings";
    if (section === "access") return "access";
    return "settings";
  }
  if (seg === "queue" || seg === "access" || seg === "account" || seg === "docs" || seg === "overview") {
    return seg;
  }
  return "overview";
}

function arrTabFromPathname(pathname: string): ArrTab {
  const parts = pathname.replace(/^\/+|\/+$/g, "").split("/");
  const sub = (parts[0]?.toLowerCase() === "arr" ? parts[1] : "")?.toLowerCase() || "";
  if (sub === "missing" || sub === "upgrades" || sub === "cleaner" || sub === "history") {
    return sub;
  }
  return "missing";
}

function settingsCategoryFromPathname(pathname: string): "general" | "scanner" {
  const section = (pathname.replace(/^\/+|\/+$/g, "").split("/")[1] || "").toLowerCase();
  if (section === "scanner" || section === "webhooks") return "scanner";
  return "general";
}

function activityTabFromPathname(pathname: string): ActivityTab {
  const parts = pathname.replace(/^\/+|\/+$/g, "").split("/");
  const sub = (parts[0]?.toLowerCase() === "activity" ? parts[1] : "")?.toLowerCase() || "";
  if (sub === "history" || sub === "blocklist" || sub === "logs" || sub === "queue") {
    return sub;
  }
  return "queue";
}

const VIEW_TITLE_KEYS: Record<View, string> = {
  overview: "nav.overview",
  queue: "nav.queue",
  arr: "nav.arr",
  "connections-settings": "settings.category.connections",
  "arr-settings": "arr.settings.heading",
  "transfer-settings": "transfers.heading",
  settings: "nav.settings",
  access: "nav.access",
  account: "nav.account",
  docs: "nav.docs",
};

const DEFAULT_PREFS: DisplayPreferences = {
  number_locale: "en-US",
  datetime_locale: "de-DE",
  time_format: "24h",
  default_page_size: 50,
};

class ErrorBoundary extends Component<{ children: ReactNode }, { err: string }> {
  state = { err: "" };
  static getDerivedStateFromError(error: Error) {
    return { err: error.message || "Unexpected UI error" };
  }
  render() {
    if (this.state.err) {
      return (
        <main className="auth-shell">
          <div className="auth-card" role="alert">
            <h2 style={{ margin: 0 }}>Sweeparr UI Error</h2>
            <div className="err-banner">{this.state.err}</div>
            <button type="button" className="btn btn-primary" onClick={() => window.location.reload()}>
              Reload Page
            </button>
          </div>
        </main>
      );
    }
    return this.props.children;
  }
}

export function App() {
  return (
    <ErrorBoundary>
      <AppInner />
    </ErrorBoundary>
  );
}

function AppInner() {
  const { t, i18n } = useTranslation();
  const lang = ((i18n.resolvedLanguage || i18n.language || "en").slice(0, 2) as Lang) || "en";
  const [authStatus, setAuthStatus] = useState<AuthStatus | null>(null);
  const settingsTabsRef = useRef<HTMLElement | null>(null);
  const [settingsCategory, setSettingsCategory] = useState<"general" | "scanner">(() =>
    settingsCategoryFromPathname(window.location.pathname),
  );
  const [displayPrefs, setDisplayPrefs] = useState<DisplayPreferences>(DEFAULT_PREFS);
  const [loadError, setLoadError] = useState("");
  const [isOnline, setIsOnline] = useState(() => (typeof navigator !== "undefined" ? navigator.onLine : true));
  const [servers, setServers] = useState<ServerSummary[]>([]);
  const [serversLoaded, setServersLoaded] = useState(false);
  const [serverId, setServerId] = useState<string>(() => {
    try {
      return localStorage.getItem("sweeparr_server_id") || "";
    } catch {
      return "";
    }
  });
  const [status, setStatus] = useState<ServerStatus | null>(null);
  const [view, setView] = useState<View>(() =>
    typeof window !== "undefined" ? viewFromPathname(window.location.pathname) : "overview",
  );
  const [activityTab, setActivityTab] = useState<ActivityTab>(() =>
    typeof window !== "undefined" ? activityTabFromPathname(window.location.pathname) : "queue",
  );
  const [arrTab, setArrTab] = useState<ArrTab>(() =>
    typeof window !== "undefined" ? arrTabFromPathname(window.location.pathname) : "missing",
  );
  const [hasUnsavedChanges, setHasUnsavedChanges] = useState(false);
  const [versionInfo, setVersionInfo] = useState<VersionInfo | null>(null);
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem("sweeparr_sidebar_collapsed") === "1";
    } catch {
      return false;
    }
  });
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);
  const [themeMode, setThemeMode] = useState<ThemeMode>(() => getStoredThemeMode());
  const [accentColor, setAccentColor] = useState<AccentColor>(() => getStoredAccentColor());
  const [toasts, setToasts] = useState<{ id: number; message: string; tone: ToastTone }[]>([]);
  const [confirmSignOut, setConfirmSignOut] = useState(false);
  const [demoSeconds, setDemoSeconds] = useState(0);
  const [syncOpen, setSyncOpen] = useState(false);
  const [streamsOpen, setStreamsOpen] = useState(false);
  const [confirmState, setConfirmState] = useState<{
    open: boolean;
    title: string;
    message: string;
    confirmLabel: string;
    onConfirm: () => void;
  }>({ open: false, title: "", message: "", confirmLabel: "Confirm", onConfirm: () => {} });

  function toggleSidebar() {
    setSidebarCollapsed((prev) => {
      const next = !prev;
      try {
        localStorage.setItem("sweeparr_sidebar_collapsed", next ? "1" : "0");
      } catch {
        // ignore storage errors
      }
      return next;
    });
  }

  const dismissToast = useCallback((id: number) => {
    setToasts((cur) => cur.filter((x) => x.id !== id));
  }, []);

  function toast(msg: string, explicitTone?: ToastTone) {
    const id = Date.now() + Math.floor(Math.random() * 10000);
    const low = msg.toLowerCase();
    const inferredTone: ToastTone =
      low.includes("fail") ||
      low.includes("error") ||
      low.includes("denied") ||
      low.includes("invalid") ||
      low.includes("required")
        ? "error"
        : low.includes("saved") ||
            low.includes("created") ||
            low.includes("updated") ||
            low.includes("registered") ||
            low.includes("completed") ||
            low.includes("resumed") ||
            low.includes("removed") ||
            low.includes("cleaned") ||
            low.includes("terminated")
          ? "success"
          : "info";
    setToasts((cur) => [...cur.slice(-3), { id, message: msg, tone: explicitTone || inferredTone }]);
  }

  useEffect(() => {
    void settingsCategory;
    if (!["settings", "connections-settings", "arr-settings", "transfer-settings", "access"].includes(view)) return;
    const nav = settingsTabsRef.current;
    if (!nav || nav.scrollWidth <= nav.clientWidth) return;
    const active = nav.querySelector<HTMLElement>(".tab-btn.active");
    if (!active) return;
    const target = Math.max(
      0,
      Math.min(nav.scrollWidth - nav.clientWidth, active.offsetLeft - (nav.clientWidth - active.offsetWidth) / 2),
    );
    const reduced = typeof window !== "undefined" && window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    nav.scrollTo?.({ left: target, behavior: reduced ? "auto" : "smooth" });
  }, [view, settingsCategory]);

  useEffect(() => {
    const resetAt = authStatus?.demo_credentials?.reset_at;
    if (!resetAt) return;
    let refreshing = false;
    const tick = () => {
      const remaining = Math.max(0, Math.ceil(resetAt - Date.now() / 1000));
      setDemoSeconds(remaining);
      if (remaining === 0 && !refreshing) {
        refreshing = true;
        void appActionsRef.current
          .refreshAuth()
          .catch(() => {})
          .finally(() => {
            refreshing = false;
          });
      }
    };
    tick();
    const interval = window.setInterval(tick, 1000);
    return () => window.clearInterval(interval);
  }, [authStatus?.demo_credentials?.reset_at]);

  useEffect(() => {
    void lang;
    document.title = `${t(VIEW_TITLE_KEYS[view])} — ${t("brand.title")}`;
  }, [view, lang, t]);

  function updateThemeMode(next: ThemeMode) {
    setThemeMode(next);
    setStoredThemeMode(next);
    applyTheme(next, accentColor);
  }
  function updateAccentColor(next: AccentColor) {
    setAccentColor(next);
    setStoredAccentColor(next);
    applyTheme(themeMode, next);
  }
  useEffect(() => {
    applyTheme(themeMode, accentColor);
    if (themeMode !== "system" || typeof window === "undefined" || !window.matchMedia) return;
    const mq = window.matchMedia("(prefers-color-scheme: light)");
    const onChange = () => applyTheme("system", accentColor);
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, [themeMode, accentColor]);

  useEffect(() => {
    if (status?.config?.accent_color) {
      const serverAccent = normalizeAccentColor(status.config.accent_color);
      if (!localStorage.getItem("sweeparr_accent_color")) {
        setAccentColor(serverAccent);
      }
    }
    if (status?.config?.theme && !localStorage.getItem("sweeparr_theme_mode")) {
      setThemeMode(normalizeThemeMode(status.config.theme));
    }
  }, [status?.config?.theme, status?.config?.accent_color]);

  useEffect(() => {
    if (!mobileMenuOpen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setMobileMenuOpen(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [mobileMenuOpen]);

  useEffect(() => {
    const onPop = () => {
      setView(viewFromPathname(window.location.pathname));
      setSettingsCategory(settingsCategoryFromPathname(window.location.pathname));
      setActivityTab(activityTabFromPathname(window.location.pathname));
      setArrTab(arrTabFromPathname(window.location.pathname));
    };
    const onOnline = () => setIsOnline(true);
    const onOffline = () => setIsOnline(false);
    const onUnauthorized = () => {
      setAuthStatus((prev) => ({
        needs_setup: false,
        authenticated: false,
        mfa_pending: false,
        oidc_enabled: prev?.oidc_enabled ?? false,
        authentication_policy: prev?.authentication_policy,
        demo_credentials: prev?.demo_credentials,
        user: null,
      }));
      setVersionInfo(null);
    };
    const onPolicyChange = () => {
      void appActionsRef.current.refreshAuth();
    };
    window.addEventListener("sweeparr:auth-policy-changed", onPolicyChange);
    window.addEventListener("popstate", onPop);
    window.addEventListener("online", onOnline);
    window.addEventListener("offline", onOffline);
    window.addEventListener("sweeparr:unauthorized", onUnauthorized);
    return () => {
      window.removeEventListener("sweeparr:auth-policy-changed", onPolicyChange);
      window.removeEventListener("popstate", onPop);
      window.removeEventListener("online", onOnline);
      window.removeEventListener("offline", onOffline);
      window.removeEventListener("sweeparr:unauthorized", onUnauthorized);
    };
  }, []);

  useEffect(() => {
    void authStatus?.user?.role;
    const loadVersion = () => {
      if (authStatus?.authenticated) {
        void api<VersionInfo>("/api/version")
          .then(setVersionInfo)
          .catch(() => {});
      } else {
        setVersionInfo(null);
      }
    };
    loadVersion();
    window.addEventListener("sweeparr:version-refresh", loadVersion);
    return () => window.removeEventListener("sweeparr:version-refresh", loadVersion);
  }, [authStatus?.authenticated, authStatus?.user?.role]);

  useEffect(() => {
    void [view, arrTab, activityTab, settingsCategory];
    window.scrollTo({ top: 0, left: 0, behavior: "instant" as ScrollBehavior });
    document.documentElement.scrollTop = 0;
    document.body.scrollTop = 0;
    const main = document.getElementById("main-content");
    if (main) main.scrollTop = 0;
  }, [view, arrTab, activityTab, settingsCategory]);

  function handleActivityTabChange(tab: ActivityTab) {
    setActivityTab(tab);
    const targetPath = `/activity/${tab}`;
    if (window.location.pathname !== targetPath) {
      window.history.replaceState({ view: "queue", tab }, "", targetPath);
    }
  }

  function handleArrTabChange(tab: ArrTab) {
    setArrTab(tab);
    const targetPath = `/arr/${tab}`;
    if (window.location.pathname !== targetPath) {
      window.history.replaceState({ view: "arr", tab }, "", targetPath);
    }
  }

  function navigateToArr(tab: ArrTab) {
    setArrTab(tab);
    setHasUnsavedChanges(false);
    setMobileMenuOpen(false);
    setView("arr");
    window.history.pushState({ view: "arr", tab }, "", `/arr/${tab}`);
  }

  function navigateToActivity(tab: "queue" | "history", operation = "", status = "") {
    setActivityTab(tab);
    setHasUnsavedChanges(false);
    setMobileMenuOpen(false);
    setView("queue");
    const query = new URLSearchParams();
    if (operation) query.set("operation", operation);
    if (status) query.set("status", status);
    window.history.pushState({ view: "queue", tab }, "", `/activity/${tab}${query.size ? `?${query}` : ""}`);
  }

  function navigateTo(next: View, e?: MouseEvent, category?: "general" | "scanner") {
    if (e) {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
      e.preventDefault();
    }
    if (next === view) {
      if (next === "settings" && category) {
        setSettingsCategory(category);
        window.history.pushState({ view: next }, "", `/settings/${category}`);
      }
      return;
    }
    const commit = () => {
      setHasUnsavedChanges(false);
      setMobileMenuOpen(false);
      setView(next);
      if (category) setSettingsCategory(category);
      const targetPath =
        next === "queue"
          ? `/activity/${activityTab}`
          : next === "arr"
            ? `/arr/${arrTab}`
            : next === "settings"
              ? `/settings/${category || settingsCategory}`
              : VIEW_PATHS[next];
      if (window.location.pathname !== targetPath) {
        window.history.pushState({ view: next }, "", targetPath);
      }
    };
    if (hasUnsavedChanges) {
      setConfirmState({
        open: true,
        title: t("confirm.unsaved_title"),
        message: t("confirm.unsaved_msg"),
        confirmLabel: t("confirm.unsaved_leave"),
        onConfirm: () => {
          setConfirmState((s) => ({ ...s, open: false }));
          commit();
        },
      });
      return;
    }
    commit();
  }

  async function refreshAuth() {
    const res = await api<AuthStatus>("/api/auth/status");
    setAuthStatus(res);
    return res;
  }

  function selectServer(nextId: string) {
    if (nextId === serverId) return;
    setStatus(null);
    setServerId(nextId);
    try {
      if (nextId) localStorage.setItem("sweeparr_server_id", nextId);
    } catch {
      // ignore storage errors
    }
  }

  async function refreshPreferences() {
    try {
      const res = await api<{ preferences: DisplayPreferences }>("/api/preferences");
      if (res?.preferences) setDisplayPrefs(res.preferences);
    } catch {
      // keep default prefs if unavailable
    }
  }

  async function refreshServers() {
    void refreshPreferences();
    const res = await api<{ servers: ServerSummary[] }>("/api/servers");
    const list = res.servers || [];
    setServers(list);
    setServersLoaded(true);
    if (list.length === 0) {
      setServerId("");
      setStatus(null);
      return;
    }
    if (!serverId || !list.some((s) => s.id === serverId)) {
      const firstId = list[0].id;
      setServerId(firstId);
      try {
        localStorage.setItem("sweeparr_server_id", firstId);
      } catch {
        // ignore storage errors
      }
    }
  }

  async function refreshStatus(sid = serverId) {
    if (!sid) return;
    const st = await serverApi<ServerStatus>(sid, "/status");
    setStatus(st);
  }

  const appActionsRef = useRef({ refreshAuth, refreshServers, refreshStatus });
  appActionsRef.current = { refreshAuth, refreshServers, refreshStatus };
  useEffect(() => {
    void appActionsRef.current
      .refreshAuth()
      .then((st) =>
        st.authenticated && !st.user?.must_change_password && !st.user?.enrollment_required
          ? appActionsRef.current.refreshServers()
          : undefined,
      )
      .catch((err) => setLoadError((err as Error).message || "Failed to connect to Sweeparr"));
  }, []);
  useEffect(() => {
    if (
      !authStatus?.authenticated ||
      authStatus.user?.enrollment_required ||
      authStatus.user?.must_change_password ||
      !serverId
    )
      return;
    const es = new EventSource(serverPath(serverId, "/stream"));
    es.addEventListener("status", (ev) => {
      try {
        setStatus(JSON.parse((ev as MessageEvent).data) as ServerStatus);
      } catch {
        // ignore parse errors
      }
    });
    es.onerror = () => {
      void appActionsRef.current.refreshStatus(serverId).catch(() => {});
    };
    return () => es.close();
  }, [
    authStatus?.authenticated,
    authStatus?.user?.enrollment_required,
    authStatus?.user?.must_change_password,
    serverId,
  ]);

  if (loadError) {
    return (
      <main className="auth-shell">
        <div className="auth-card" role="alert">
          <h2 style={{ margin: 0 }}>{t("error.conn_title")}</h2>
          <div className="err-banner">{loadError}</div>
          <button type="button" className="btn btn-primary" onClick={() => window.location.reload()}>
            {t("error.retry")}
          </button>
        </div>
      </main>
    );
  }

  if (!authStatus) {
    return (
      <main className="auth-shell muted" role="status" aria-live="polite">
        <LoadingState />
      </main>
    );
  }

  if (!authStatus.authenticated || !authStatus.user) {
    return (
      <AuthGate
        status={authStatus}
        onSuccess={async () => {
          const st = await refreshAuth();
          if (st.authenticated && !st.user?.must_change_password && !st.user?.enrollment_required)
            await refreshServers();
        }}
      />
    );
  }

  if (authStatus.user.must_change_password || authStatus.user.enrollment_required) {
    return (
      <main className="auth-shell">
        <div className="security-setup">
          <h1>{t("account.policy_notice_title")}</h1>
          <Suspense fallback={<LoadingState />}>
            <AccountView
              user={authStatus.user}
              authenticationPolicy={authStatus.authentication_policy}
              oidcEnabled={authStatus.oidc_enabled}
              onUserRefresh={async () => {
                const next = await refreshAuth();
                if (next.authenticated && !next.user?.enrollment_required && !next.user?.must_change_password)
                  await refreshServers();
              }}
              toast={toast}
            />
          </Suspense>
          <button
            type="button"
            className="btn btn-ghost"
            onClick={async () => {
              await api("/api/auth/logout", "POST");
              await refreshAuth();
            }}
          >
            {t("sidebar.sign_out")}
          </button>
        </div>
      </main>
    );
  }

  const canScan = authStatus.user.role === "admin" || authStatus.user.role === "operator";
  const isAdmin = authStatus.user.role === "admin";
  const activeServer = servers.find((s) => s.id === serverId) || status?.server;

  function openConfirmIgnoreCurrent() {
    setConfirmState({
      open: true,
      title: t("confirm.ignore_title"),
      message: t("confirm.ignore_msg"),
      confirmLabel: t("overview.ignore_current"),
      onConfirm: () => {
        setConfirmState((s) => ({ ...s, open: false }));
        void serverApi(serverId, "/control/ignore-current", "POST").then(() => {
          toast("Blocklisted current item");
          void refreshStatus();
        });
      },
    });
  }

  function openConfirmSkip() {
    setConfirmState({
      open: true,
      title: t("confirm.skip_title"),
      message: t("confirm.skip_msg"),
      confirmLabel: t("overview.skip_current"),
      onConfirm: () => {
        setConfirmState((s) => ({ ...s, open: false }));
        void serverApi(serverId, "/control/step", "POST").then(() => {
          toast("Triggered next queued item");
          void refreshStatus();
        });
      },
    });
  }

  function openConfirmInterrupt() {
    setConfirmState({
      open: true,
      title: t("confirm.interrupt_title"),
      message: t("confirm.interrupt_msg"),
      confirmLabel: t("confirm.interrupt_btn"),
      onConfirm: () => {
        setConfirmState((s) => ({ ...s, open: false }));
        void serverApi<{ cancelled: number; non_cancellable?: number }>(
          serverId,
          "/plex/activities/cancel-all",
          "POST",
        ).then((r) => {
          const nc = r.non_cancellable || 0;
          if (nc > 0) {
            toast(
              `Paused scanner (${r.cancelled ?? 0} cancelled; ${nc} non-cancellable Plex task(s) finishing in background)`,
            );
          } else {
            toast(`Interrupted ${r.cancelled ?? 0} active task(s) and paused scanner`);
          }
          void refreshStatus();
        });
      },
    });
  }

  function openConfirmScanLib(lib: string) {
    const isAll = !lib;
    setConfirmState({
      open: true,
      title: isAll ? t("confirm.scan_all_title") : t("confirm.scan_lib_title", { library: lib }),
      message: isAll ? t("confirm.scan_all_msg") : t("confirm.scan_lib_msg", { library: lib }),
      confirmLabel: isAll ? t("overview.scan_all_libs") : `${t("explorer.scan")} ${lib}`,
      onConfirm: () => {
        setConfirmState((s) => ({ ...s, open: false }));
        void serverApi<{ queued: number }>(serverId, "/libraries/scan", "POST", { library: lib }).then((r) => {
          toast(isAll ? `Queued ${r.queued} item(s) across all libraries` : `Queued ${r.queued} item(s) in ${lib}`);
          void refreshStatus();
        });
      },
    });
  }

  const localeFmt = createLocaleFormatter(
    displayPrefs.number_locale,
    displayPrefs.datetime_locale,
    displayPrefs.time_format,
  );

  return (
    <LocaleFormatProvider
      numberLocale={displayPrefs.number_locale}
      dateLocale={displayPrefs.datetime_locale}
      timeFormat={displayPrefs.time_format}
    >
      <div className="app-layout">
        <a href="#main-content" className="skip-link">
          {t("a11y.skip_to_main")}
        </a>

        {/* Mobile & Tablet Top Bar */}
        <header className="mobile-topbar">
          <div className="mobile-topbar-left">
            <button
              type="button"
              className="mobile-menu-btn"
              aria-label={t("a11y.open_menu")}
              aria-expanded={mobileMenuOpen}
              onClick={() => setMobileMenuOpen(true)}
            >
              <Menu size={18} strokeWidth={1.5} aria-hidden="true" />
            </button>
            <button type="button" className="sidebar-brand" onClick={() => navigateTo("overview")}>
              <Activity size={20} strokeWidth={1.75} style={{ color: "var(--accent-ink)" }} aria-hidden="true" />
              <span className="brand-title">{t("brand.title")}</span>
            </button>
          </div>
        </header>

        <div
          className={`sidebar-backdrop ${mobileMenuOpen ? "open" : ""}`}
          aria-hidden="true"
          onClick={() => setMobileMenuOpen(false)}
        />

        {/* Collapsible Left Sidebar / Mobile Slide-Over Drawer */}
        <aside
          className={`sidebar ${sidebarCollapsed ? "collapsed" : ""} ${mobileMenuOpen ? "mobile-open" : ""}`}
          aria-label={t("a11y.primary_sidebar")}
        >
          <div className="sidebar-head-row">
            <button
              type="button"
              className="sidebar-brand"
              aria-label={t("nav.overview")}
              onClick={() => navigateTo("overview")}
            >
              <Activity
                size={22}
                strokeWidth={1.75}
                style={{ color: "var(--accent-ink)", flexShrink: 0 }}
                aria-hidden="true"
              />
              {(!sidebarCollapsed || mobileMenuOpen) && <div className="brand-title">{t("brand.title")}</div>}
            </button>
            <button
              type="button"
              className="sidebar-collapse-btn"
              aria-label={sidebarCollapsed ? t("a11y.expand_sidebar") : t("a11y.collapse_sidebar")}
              aria-expanded={!sidebarCollapsed}
              onClick={toggleSidebar}
            >
              {sidebarCollapsed ? (
                <PanelLeftOpen size={16} strokeWidth={1.5} aria-hidden="true" />
              ) : (
                <PanelLeftClose size={16} strokeWidth={1.5} aria-hidden="true" />
              )}
            </button>
            <button
              type="button"
              className="mobile-close-btn"
              aria-label={t("a11y.close_menu")}
              onClick={() => setMobileMenuOpen(false)}
            >
              <X size={16} strokeWidth={1.5} aria-hidden="true" />
            </button>
          </div>

          {authStatus.demo_credentials?.reset_at && (
            <div className="demo-reset-pill demo-reset-controls" title={t("auth.demo_resets")}>
              {!sidebarCollapsed || mobileMenuOpen ? `${t("auth.demo_reset")} · ` : ""}
              <span className="tabular-nums">
                {Math.floor(demoSeconds / 60)}:{String(demoSeconds % 60).padStart(2, "0")}
              </span>
              <DemoResetButton />
            </div>
          )}

          {/* Grouped Workspace Preferences: Theme -> Language -> Account */}
          <div className="sidebar-section-group">
            {(!sidebarCollapsed || mobileMenuOpen) && (
              <div className="sidebar-section-title">{t("sidebar.workspace")}</div>
            )}
            <ThemeMenu
              mode={themeMode}
              collapsed={sidebarCollapsed && !mobileMenuOpen}
              direction="down"
              onChange={updateThemeMode}
            />
            <LanguageMenu collapsed={sidebarCollapsed && !mobileMenuOpen} direction="down" />
          </div>

          {/* Styled Active Server Switcher */}
          {servers.length > 0 && (
            <ServerMenu
              collapsed={sidebarCollapsed && !mobileMenuOpen}
              servers={servers.map((server) => (server.id === status?.server.id ? status.server : server))}
              serverId={serverId}
              onSelect={(id) => {
                selectServer(id);
                setMobileMenuOpen(false);
              }}
            />
          )}

          <nav className="sidebar-nav" aria-label={t("a11y.main_nav")}>
            <a
              href={VIEW_PATHS.overview}
              className={`nav-item ${view === "overview" ? "active" : ""}`}
              aria-label={t("nav.overview")}
              aria-current={view === "overview" ? "page" : undefined}
              onClick={(e) => navigateTo("overview", e)}
            >
              <Home size={17} strokeWidth={1.5} aria-hidden="true" />
              {(!sidebarCollapsed || mobileMenuOpen) && <span>{t("nav.overview")}</span>}
            </a>
            <a
              href={`/activity/${activityTab}`}
              className={`nav-item ${view === "queue" ? "active" : ""}`}
              aria-label={t("nav.queue")}
              aria-current={view === "queue" ? "page" : undefined}
              onClick={(e) => navigateTo("queue", e)}
            >
              <Layers size={17} strokeWidth={1.5} aria-hidden="true" />
              {(!sidebarCollapsed || mobileMenuOpen) && <span>{t("nav.queue")}</span>}
            </a>
            <a
              href={`/arr/${arrTab}`}
              className={`nav-item ${view === "arr" ? "active" : ""}`}
              aria-label={t("nav.arr")}
              aria-current={view === "arr" ? "page" : undefined}
              onClick={(e) => navigateTo("arr", e)}
            >
              <Radar size={17} strokeWidth={1.5} aria-hidden="true" />
              {(!sidebarCollapsed || mobileMenuOpen) && <span>{t("nav.arr")}</span>}
            </a>
            <a
              href={VIEW_PATHS.settings}
              className={`nav-item ${["settings", "connections-settings", "arr-settings", "transfer-settings", "access"].includes(view) ? "active" : ""}`}
              aria-label={t("nav.settings")}
              aria-current={
                ["settings", "connections-settings", "arr-settings", "transfer-settings", "access"].includes(view)
                  ? "page"
                  : undefined
              }
              onClick={(e) => navigateTo("settings", e, "general")}
            >
              <Settings size={17} strokeWidth={1.5} aria-hidden="true" />
              {(!sidebarCollapsed || mobileMenuOpen) && <span>{t("nav.settings")}</span>}
            </a>
          </nav>

          <div className="sidebar-foot">
            <InstallApp showText={!sidebarCollapsed || mobileMenuOpen} />
            <a
              href={VIEW_PATHS.docs}
              className={`nav-item ${view === "docs" ? "active" : ""}`}
              aria-label={t("nav.docs")}
              aria-current={view === "docs" ? "page" : undefined}
              onClick={(e) => navigateTo("docs", e)}
            >
              <BookOpen size={17} strokeWidth={1.5} aria-hidden="true" />
              {(!sidebarCollapsed || mobileMenuOpen) && <span>{t("nav.docs")}</span>}
            </a>
            {versionInfo && (
              <VersionStatus
                info={versionInfo}
                showText={!sidebarCollapsed || mobileMenuOpen}
                canManage={isAdmin}
                demo={Boolean(authStatus.demo_credentials)}
                onUpdate={setVersionInfo}
              />
            )}
            <div className="sidebar-account-row">
              <a
                href={VIEW_PATHS.account}
                className={`nav-item ${view === "account" ? "active" : ""}`}
                aria-label={t("nav.account")}
                aria-current={view === "account" ? "page" : undefined}
                title={
                  sidebarCollapsed && !mobileMenuOpen ? `${t("nav.account")} (${authStatus.user.username})` : undefined
                }
                onClick={(e) => navigateTo("account", e)}
              >
                <UserIcon size={17} strokeWidth={1.6} aria-hidden="true" />
                {(!sidebarCollapsed || mobileMenuOpen) && (
                  <span className="sidebar-item-label">
                    {authStatus.user.username}{" "}
                    <span className="muted small">({t(`role.${authStatus.user.role}`)})</span>
                  </span>
                )}
              </a>
              <button
                type="button"
                className="btn btn-sm btn-signout"
                aria-label={t("sidebar.sign_out")}
                title={t("sidebar.sign_out")}
                onClick={() => setConfirmSignOut(true)}
              >
                <LogOut size={15} aria-hidden="true" />
              </button>
            </div>
          </div>
        </aside>

        <main id="main-content" className="app-main" tabIndex={-1}>
          {!isOnline && (
            <div className="err-banner" role="status" style={{ display: "flex", alignItems: "center", gap: 8 }}>
              <WifiOff size={15} aria-hidden="true" />
              <span>Offline or poor network connection — retrying automatically when connectivity returns…</span>
            </div>
          )}
          {view === "overview" && (
            <header className="topbar">
              <h1 className="topbar-title">{t(VIEW_TITLE_KEYS[view])}</h1>
              <div className="topbar-actions">
                <button
                  type="button"
                  className="pill"
                  aria-label={t("a11y.inspect_streams")}
                  onClick={() => setStreamsOpen(true)}
                >
                  <span
                    className={`dot ${status && !status.plex.connected ? "offline" : (status?.plex.active_streams || 0) > 0 ? "live" : ""}`}
                    aria-hidden="true"
                  />
                  <span className={status && !status.plex.connected ? "offline-text" : undefined}>
                    {status && !status.plex.connected
                      ? t("status.disconnected")
                      : status?.plex.streams_available === false || !status
                        ? t("topbar.streams_unavailable")
                        : status.plex.active_streams === 1
                          ? t("topbar.stream_one", { count: localeFmt.fmtNum(1) as unknown as number })
                          : t("topbar.stream_many", {
                              count: localeFmt.fmtNum(status?.plex.active_streams || 0) as unknown as number,
                            })}
                  </span>
                </button>
              </div>
            </header>
          )}

          {serversLoaded &&
            servers.length === 0 &&
            (view === "overview" ||
              view === "queue" ||
              view === "arr" ||
              view === "arr-settings" ||
              view === "transfer-settings" ||
              (view === "settings" && settingsCategory === "scanner")) && (
              <div className="card" role="status" style={{ padding: 20 }}>
                <h3 style={{ marginTop: 0 }}>{t("error.no_servers")}</h3>
                {isAdmin && (
                  <div className="modal-actions">
                    <AddPlexServer
                      user={authStatus.user}
                      demo={Boolean(authStatus.demo_credentials)}
                      enabled={true}
                      onAdded={async () => {
                        await refreshServers();
                      }}
                    />
                  </div>
                )}
              </div>
            )}
          {["settings", "connections-settings", "arr-settings", "transfer-settings", "access"].includes(view) && (
            <nav ref={settingsTabsRef} className="tab-bar settings-tabs" aria-label={t("nav.settings")}>
              <a
                className={`tab-btn ${view === "settings" && settingsCategory === "general" ? "active" : ""}`}
                href="/settings/general"
                aria-current={view === "settings" && settingsCategory === "general" ? "page" : undefined}
                onClick={(event) => navigateTo("settings", event, "general")}
              >
                <SlidersHorizontal size={15} aria-hidden="true" />
                {t("settings.category.general")}
              </a>
              <a
                className={`tab-btn ${view === "connections-settings" ? "active" : ""}`}
                href={VIEW_PATHS["connections-settings"]}
                aria-current={view === "connections-settings" ? "page" : undefined}
                onClick={(event) => navigateTo("connections-settings", event)}
              >
                <Plug size={15} aria-hidden="true" />
                {t("settings.category.connections")}
              </a>
              <a
                className={`tab-btn ${view === "settings" && settingsCategory === "scanner" ? "active" : ""}`}
                href="/settings/scanner"
                aria-current={view === "settings" && settingsCategory === "scanner" ? "page" : undefined}
                onClick={(event) => navigateTo("settings", event, "scanner")}
              >
                <ScanLine size={15} aria-hidden="true" />
                {t("settings.category.scanner")}
              </a>
              <a
                className={`tab-btn ${view === "arr-settings" ? "active" : ""}`}
                href={VIEW_PATHS["arr-settings"]}
                aria-current={view === "arr-settings" ? "page" : undefined}
                onClick={(event) => navigateTo("arr-settings", event)}
              >
                <Radar size={15} aria-hidden="true" />
                {t("arr.settings.heading")}
              </a>
              <a
                className={`tab-btn ${view === "transfer-settings" ? "active" : ""}`}
                href={VIEW_PATHS["transfer-settings"]}
                aria-current={view === "transfer-settings" ? "page" : undefined}
                onClick={(event) => navigateTo("transfer-settings", event)}
              >
                <ArrowRightLeft size={15} aria-hidden="true" />
                {t("transfers.heading")}
              </a>
              <a
                className={`tab-btn ${view === "access" ? "active" : ""}`}
                href={VIEW_PATHS.access}
                aria-current={view === "access" ? "page" : undefined}
                onClick={(event) => navigateTo("access", event)}
              >
                <Shield size={15} aria-hidden="true" />
                {t("nav.access")}
              </a>
            </nav>
          )}
          {!status &&
            servers.length > 0 &&
            (view === "overview" || (view === "settings" && settingsCategory === "scanner")) && <LoadingState />}
          <Suspense fallback={<LoadingState />}>
            {view === "overview" && status && (
              <OverviewView
                key={serverId}
                serverId={serverId}
                status={status}
                displayPrefs={displayPrefs}
                canScan={canScan}
                onOpenSync={() => setSyncOpen(true)}
                onConfirmSkip={openConfirmSkip}
                onConfirmIgnoreCurrent={openConfirmIgnoreCurrent}
                onConfirmInterrupt={openConfirmInterrupt}
                onConfirmScanLib={openConfirmScanLib}
                onNavigateActivity={navigateToActivity}
                onNavigateArr={navigateToArr}
                canManage={isAdmin}
                onRefreshStatus={() => void refreshStatus()}
                toast={toast}
              />
            )}
            {view === "arr" && serverId && (
              <ArrView
                key={serverId}
                serverId={serverId}
                libraries={status?.libraries || []}
                arrState={status?.arr}
                version={status?.version || 0}
                canScan={canScan}
                activeTab={arrTab}
                onTabChange={handleArrTabChange}
                onOpenSettings={isAdmin ? () => navigateTo("arr-settings") : undefined}
                onRefreshStatus={() => void refreshStatus()}
                toast={toast}
              />
            )}
            {view === "arr-settings" && (
              <ArrSettingsView
                key={serverId}
                serverId={serverId}
                libraries={status?.libraries || []}
                isAdmin={isAdmin}
                user={authStatus.user}
                onDirtyChange={setHasUnsavedChanges}
                onOpenConnections={() => navigateTo("connections-settings")}
                onSaved={() => void refreshStatus()}
                toast={toast}
              />
            )}
            {view === "queue" && serverId && (
              <QueueView
                key={serverId}
                serverId={serverId}
                libraries={status?.libraries || []}
                catalogVersion={status?.catalog_version || 0}
                canScan={canScan}
                activeTab={activityTab}
                onTabChange={handleActivityTabChange}
                canManage={isAdmin}
                version={status?.version || 0}
                uploadState={status?.uploads}
                pendingTriggers={status?.daemon.pending_triggers || []}
                onConfirmSkip={openConfirmSkip}
                toast={toast}
              />
            )}
            {view === "transfer-settings" && (
              <TransferSettingsView
                accountRevision={status?.uploads?.accounts_version ?? 0}
                user={authStatus.user}
                key={serverId}
                serverId={serverId}
                isAdmin={isAdmin}
                onDirtyChange={setHasUnsavedChanges}
                onOpenConnections={() => navigateTo("connections-settings")}
                toast={toast}
              />
            )}
            {view === "connections-settings" && (
              <ConnectionsSettingsView
                key={serverId || "no-server"}
                serverId={serverId}
                servers={servers}
                status={status}
                isAdmin={isAdmin}
                canScan={canScan}
                demo={Boolean(authStatus.demo_credentials)}
                user={authStatus.user}
                onSelectServer={(id) => {
                  selectServer(id);
                  toast("Switched active server");
                }}
                onServersChanged={async () => {
                  await refreshServers();
                  await refreshStatus();
                }}
                onDirtyChange={setHasUnsavedChanges}
                toast={toast}
              />
            )}
            {view === "settings" && (settingsCategory === "general" || status) && (
              <SettingsView
                category={settingsCategory}
                user={authStatus.user}
                key={serverId || "general"}
                serverId={serverId}
                status={status}
                displayPrefs={displayPrefs}
                isAdmin={isAdmin}
                canScan={canScan}
                themeMode={themeMode}
                accentColor={accentColor}
                onThemeModeChange={updateThemeMode}
                onAccentColorChange={updateAccentColor}
                onDisplayPrefsSaved={setDisplayPrefs}
                onDirtyChange={setHasUnsavedChanges}
                onServersChanged={async () => {
                  await refreshServers();
                  await refreshStatus();
                }}
                toast={toast}
              />
            )}
            {view === "access" && (
              <AccessView
                demoMode={Boolean(authStatus.demo_credentials)}
                user={authStatus.user}
                servers={servers}
                onDirtyChange={setHasUnsavedChanges}
                toast={toast}
              />
            )}
            {view === "account" && (
              <AccountView
                user={authStatus.user}
                authenticationPolicy={authStatus.authentication_policy}
                demoMode={Boolean(authStatus.demo_credentials)}
                oidcEnabled={authStatus.oidc_enabled}
                onDirtyChange={setHasUnsavedChanges}
                onUserRefresh={async () => {
                  await refreshAuth();
                  await refreshServers();
                }}
                toast={toast}
              />
            )}
            {view === "docs" && <ApiDocsView serverId={serverId} servers={servers} />}
          </Suspense>
        </main>

        <ConfirmModal
          open={confirmState.open}
          title={confirmState.title}
          message={confirmState.message}
          confirmLabel={confirmState.confirmLabel}
          onConfirm={confirmState.onConfirm}
          onCancel={() => setConfirmState((s) => ({ ...s, open: false }))}
        />

        <SyncModal
          open={syncOpen}
          onCancel={() => setSyncOpen(false)}
          onDelta={() => {
            setSyncOpen(false);
            void serverApi(serverId, "/control/refresh", "POST").then(() => {
              toast("Delta sync queued");
              void refreshStatus();
            });
          }}
          onFull={() => {
            setSyncOpen(false);
            void serverApi(serverId, "/control/refresh?full=true", "POST").then(() => {
              toast("Full re-index queued");
              void refreshStatus();
            });
          }}
        />

        <StreamsModal
          open={streamsOpen}
          serverId={serverId}
          server={activeServer}
          connected={Boolean(status?.plex.connected)}
          sessions={status?.plex.connected ? status.plex.sessions || [] : []}
          transcodes={status?.plex.active_transcodes || 0}
          onClose={() => setStreamsOpen(false)}
        />

        <ConfirmModal
          open={confirmSignOut}
          title={t("sidebar.sign_out")}
          message={t("sidebar.sign_out_confirm")}
          confirmLabel={t("sidebar.sign_out")}
          onCancel={() => setConfirmSignOut(false)}
          onConfirm={async () => {
            try {
              await api("/api/auth/logout", "POST");
              setConfirmSignOut(false);
              setStatus(null);
              await refreshAuth();
            } catch (error) {
              if (error instanceof Error) toast(error.message, "error");
            }
          }}
        />

        {toasts.length > 0 && (
          <section className="toast-stack" aria-label={t("notifications.title")}>
            {toasts.map((item) => (
              <Toast key={item.id} {...item} dismiss={dismissToast} />
            ))}
          </section>
        )}
      </div>
    </LocaleFormatProvider>
  );
}
