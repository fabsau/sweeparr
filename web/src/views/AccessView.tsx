import { LoadingState } from "../components/LoadingState";
import { AuthenticationPolicyPanel } from "../components/AuthenticationPolicyPanel";
import { useSecurityVerification } from "../components/SecurityVerification";
import { ModalShell } from "../components/Modals";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  CheckCircle2,
  Monitor,
  Server,
  Shield,
  LockKeyhole,
  LogOut,
  Link,
  Copy,
  KeyRound,
  Pencil,
  Save,
  ShieldCheck,
  Trash2,
  UserPlus,
} from "lucide-react";
import { api } from "../api";
import { useLocaleFormat } from "../utils/format";
import { stripControlChars } from "../utils/sanitize";
import { ActionMenu } from "../components/ActionMenu";
import {
  Checkbox,
  ConfirmModal,
  InfoPopover,
  MultiSelectFilter,
  NumberStepper,
  SelectMenu,
} from "../components/Controls";
import type { APIKeyRecord, LibrarySummary, OIDCSettings, SecuritySettings, ServerSummary, User } from "../types";

interface UserDraft {
  role: "admin" | "operator" | "viewer";
  allowed_servers: string[];
  can_create_api_keys: boolean;
  require_mfa: boolean;
  require_passkey: boolean;
}

function userToDraft(u: User): UserDraft {
  return {
    role: u.role,
    allowed_servers: [...(u.allowed_servers || [])].filter((x) => x !== "*").sort(),
    can_create_api_keys: Boolean(u.can_create_api_keys),
    require_mfa: Boolean(u.require_mfa),
    require_passkey: Boolean(u.require_passkey),
  };
}

function draftsEqual(a: UserDraft, b: UserDraft): boolean {
  return (
    a.role === b.role &&
    a.can_create_api_keys === b.can_create_api_keys &&
    a.require_mfa === b.require_mfa &&
    a.require_passkey === b.require_passkey &&
    JSON.stringify([...a.allowed_servers].sort()) === JSON.stringify([...b.allowed_servers].sort())
  );
}

const EMPTY_OIDC: OIDCSettings = {
  enabled: false,
  issuer: "",
  client_id: "",
  has_client_secret: false,
  redirect_url: "",
  auto_create: false,
  email_matching: false,
  groups_claim: "groups",
  admin_groups: "",
  operator_groups: "",
  viewer_groups: "",
};

export function AccessView({
  user,
  demoMode,
  servers,
  onDirtyChange,
  toast,
}: {
  user: User;
  demoMode: boolean;
  servers: ServerSummary[];
  onDirtyChange?: (dirty: boolean) => void;
  toast: (msg: string) => void;
}) {
  const { t } = useTranslation();
  const { fmtNum, fmtDate, fmtDateTime } = useLocaleFormat();

  // API Keys state — least privilege: no scopes pre-checked
  const [apiKeys, setApiKeys] = useState<APIKeyRecord[]>([]);
  const [akName, setAkName] = useState("");
  const [akScopes, setAkScopes] = useState<string[]>([]);
  const [akExpiry, setAkExpiry] = useState("0");
  const [akServers, setAkServers] = useState<string[]>([]);
  const [akLibraryEdited, setAkLibraryEdited] = useState(false);
  const [akLibraries, setAkLibraries] = useState<{ server_id: string; library: string }[]>([]);
  const [librariesByServer, setLibrariesByServer] = useState<Record<string, LibrarySummary[]>>({});
  const activeGrants = akLibraries.filter((grant) => akServers.length === 0 || akServers.includes(grant.server_id));
  const [newRawKey, setNewRawKey] = useState("");
  const [renameKey, setRenameKey] = useState<{ id: string; value: string } | null>(null);

  // Users state + per-user drafts
  const [sessions, setSessions] = useState<{
    userId: string;
    username: string;
    entries: {
      id: string;
      ip_address: string;
      user_agent: string;
      created_at: number;
      expires_at: number;
      mfa_pending: boolean;
    }[];
  } | null>(null);

  const [users, setUsers] = useState<User[]>([]);
  const [userDrafts, setUserDrafts] = useState<Record<string, UserDraft>>({});
  const [savingUserId, setSavingUserId] = useState<string | null>(null);
  const [newUser, setNewUser] = useState<{
    username: string;
    password: string;
    display_name: string;
    email: string;
    role: string;
    allowed_servers: string[];
    can_create_api_keys: boolean;
    require_mfa: boolean;
    require_passkey: boolean;
  }>({
    username: "",
    password: "",
    display_name: "",
    email: "",
    role: "viewer",
    allowed_servers: [],
    can_create_api_keys: false,
    require_mfa: false,
    require_passkey: false,
  });

  // OIDC config state (admin)
  const [oidcSaved, setOidcSaved] = useState<OIDCSettings>(EMPTY_OIDC);
  const [oidcDraft, setOidcDraft] = useState<OIDCSettings>(EMPTY_OIDC);
  const [oidcSecret, setOidcSecret] = useState("");
  const [oidcTesting, setOidcTesting] = useState(false);
  const [oidcSaving, setOidcSaving] = useState(false);

  // Admin Session & External Proxy Auth Origins state
  const [secSaved, setSecSaved] = useState<SecuritySettings>({
    session_ip_binding: true,
    session_ttl_hours: 168,
    update_check_enabled: false,
    debug_logging: false,
    external_proxy_auth_origins: [],
  });
  const [secDraft, setSecDraft] = useState<SecuritySettings>(secSaved);
  const [proxyOriginsText, setProxyOriginsText] = useState("");
  const [secSaving, setSecSaving] = useState(false);

  const [confirmAction, setConfirmAction] = useState<{
    open: boolean;
    title: string;
    message: string;
    confirmLabel: string;
    onConfirm: () => Promise<void>;
  } | null>(null);
  const [confirmBusy, setConfirmBusy] = useState(false);
  const [sessionBusy, setSessionBusy] = useState(false);

  const [pwModal, setPwModal] = useState<{
    user: User;
    password: string;
    mustChange: boolean;
  } | null>(null);

  const [policyDirty, setPolicyDirty] = useState(false);
  const [ssoPolicyDirty, setSSOPolicyDirty] = useState(false);
  const { verify, dialog: verificationDialog } = useSecurityVerification(user);
  async function secureApi<T>(path: string, method: string, body?: unknown): Promise<T> {
    if (!(await verify())) throw new Error(t("auth.verification_cancelled"));
    return api<T>(path, method, body);
  }

  const canCreateKeys = user.role === "admin" || Boolean(user.can_create_api_keys);

  const availableServerIds = servers.map((server) => server.id).join(",");
  useEffect(() => {
    let current = true;
    const ids = availableServerIds.split(",").filter(Boolean);
    void Promise.all(
      ids.map(async (id) => {
        try {
          const response = await api<{ libraries: LibrarySummary[] }>(
            `/api/v1/servers/${encodeURIComponent(id)}/libraries`,
          );
          return [id, response.libraries || []] as const;
        } catch {
          return [id, [] as LibrarySummary[]] as const;
        }
      }),
    ).then((rows) => {
      if (current) setLibrariesByServer(Object.fromEntries(rows));
    });
    return () => {
      current = false;
    };
  }, [availableServerIds]);

  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState("");
  async function load() {
    const k = await api<{ api_keys: APIKeyRecord[] }>("/api/api-keys");
    setApiKeys(k.api_keys || []);
    if (user.role === "admin") {
      const [u, o, s] = await Promise.all([
        api<{ users: User[] }>("/api/users"),
        api<
          Omit<OIDCSettings, "admin_groups" | "operator_groups" | "viewer_groups"> & {
            admin_groups: string[] | null;
            operator_groups: string[] | null;
            viewer_groups: string[] | null;
          }
        >("/api/admin/oidc")
          .then(
            (value): OIDCSettings => ({
              ...value,
              admin_groups: value.admin_groups?.join(", ") || "",
              operator_groups: value.operator_groups?.join(", ") || "",
              viewer_groups: value.viewer_groups?.join(", ") || "",
            }),
          )
          .catch(() => EMPTY_OIDC),
        api<SecuritySettings>("/api/admin/security-settings").catch(() => secSaved),
      ]);
      const list = u.users || [];
      setUsers(list);
      const nextDrafts: Record<string, UserDraft> = {};
      for (const usr of list) {
        nextDrafts[usr.id] = userToDraft(usr);
      }
      setUserDrafts(nextDrafts);
      setOidcSaved(o);
      setOidcDraft(o);
      setOidcSecret("");
      setSecSaved(s);
      setSecDraft(s);
      setProxyOriginsText((s.external_proxy_auth_origins || []).join("\n"));
    }
    setLoaded(true);
    setLoadError("");
  }

  const loadRef = useRef(load);
  loadRef.current = load;

  useEffect(() => {
    void user.id;
    void loadRef.current().catch((reason: Error) => setLoadError(reason.message));
  }, [user.id]);

  const parsedProxyOrigins = proxyOriginsText
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  const secDirty =
    user.role === "admin" &&
    (secDraft.session_ip_binding !== secSaved.session_ip_binding ||
      secDraft.session_ttl_hours !== secSaved.session_ttl_hours ||
      JSON.stringify(parsedProxyOrigins) !== JSON.stringify(secSaved.external_proxy_auth_origins || []));

  const anyUserDirty = users.some((u) => {
    const d = userDrafts[u.id];
    return d ? !draftsEqual(d, userToDraft(u)) : false;
  });
  const oidcDirty =
    user.role === "admin" && (JSON.stringify(oidcDraft) !== JSON.stringify(oidcSaved) || oidcSecret.trim() !== "");

  useEffect(() => {
    onDirtyChange?.(anyUserDirty || oidcDirty || secDirty || policyDirty || ssoPolicyDirty || Boolean(renameKey));
    return () => onDirtyChange?.(false);
  }, [anyUserDirty, oidcDirty, secDirty, policyDirty, ssoPolicyDirty, renameKey, onDirtyChange]);

  const roleOptions = [
    { value: "viewer", label: t("security.role_viewer") },
    { value: "operator", label: t("security.role_operator") },
    { value: "admin", label: t("security.role_admin") },
  ];

  const expiryOptions = [
    { value: "0", label: t("access.expiry_never") },
    { value: "30", label: t("access.expiry_days", { count: fmtNum(30) as unknown as number }) },
    { value: "90", label: t("access.expiry_days", { count: fmtNum(90) as unknown as number }) },
    { value: "365", label: t("access.expiry_year") },
  ];

  function patchDraft(userId: string, patch: Partial<UserDraft>) {
    setUserDrafts((prev) => {
      const cur = prev[userId];
      if (!cur) return prev;
      return { ...prev, [userId]: { ...cur, ...patch } };
    });
  }

  async function saveUser(u: User) {
    const d = userDrafts[u.id];
    if (!d) return;
    setSavingUserId(u.id);
    try {
      await secureApi(`/api/users/${u.id}`, "PATCH", {
        role: d.role,
        allowed_servers: d.role === "admin" ? [] : d.allowed_servers,
        can_create_api_keys: d.role === "admin" ? true : d.can_create_api_keys,
        require_mfa: d.require_mfa,
        require_passkey: d.require_passkey,
      });
      toast(t("access.user_saved", { username: u.username }));
      await load();
    } catch (err) {
      toast((err as Error).message);
    } finally {
      setSavingUserId(null);
    }
  }

  async function revokeSession(id?: string) {
    if (!sessions || sessionBusy) return;
    setSessionBusy(true);
    try {
      await secureApi(
        `/api/users/${sessions.userId}/${id ? `sessions/${id}` : "kill-sessions"}`,
        id ? "DELETE" : "POST",
      );
      setSessions({ ...sessions, entries: id ? sessions.entries.filter((entry) => entry.id !== id) : [] });
      toast(t("access.sessions_killed"));
      await load();
    } catch (reason) {
      toast((reason as Error).message);
    } finally {
      setSessionBusy(false);
    }
  }

  if (!loaded)
    return loadError ? (
      <div className="err-banner" role="alert">
        {loadError}
      </div>
    ) : (
      <LoadingState />
    );

  return (
    <div className="page-view unified-page">
      {verificationDialog}
      {/* Existing Users (Admin only) */}
      {user.role === "admin" && (
        <div className="card form-section">
          <div className="field-label-row">
            <h3>{t("access.user_management")}</h3>
            <InfoPopover title={t("access.user_management")} text={t("access.users.tip")} />
          </div>

          <h4>
            {t("access.active_users")} ({fmtNum(users.length)})
          </h4>
          {users.map((u) => {
            const draft = userDrafts[u.id] || userToDraft(u);
            const isDirty = !draftsEqual(draft, userToDraft(u));
            const allowed = draft.allowed_servers;
            const isAll = draft.role === "admin" || allowed.length === 0;
            const mfaCount = u.mfa_count ?? (u.totp_enabled ? 1 : 0);
            const pkCount = u.passkey_count ?? 0;
            const sessCount = u.session_count ?? 0;
            const userKeyCount = apiKeys.filter((k) => k.user_id === u.id || k.username === u.username).length;
            return (
              <div
                key={u.id}
                className="priority-row"
                style={{ flexDirection: "column", alignItems: "stretch", gap: 10 }}
              >
                <div className="section-head-row" style={{ flexWrap: "wrap", gap: 8 }}>
                  <div className="action-group" style={{ gap: 8, flexWrap: "wrap" }}>
                    <strong>{u.username}</strong>
                    <SelectMenu
                      compact
                      className="inline-select"
                      ariaLabel={`${t("access.role_label")} · ${u.username}`}
                      icon={<Shield size={12} aria-hidden="true" />}
                      disabled={u.id === user.id}
                      value={draft.role}
                      options={roleOptions}
                      onChange={(role) => patchDraft(u.id, { role: role as UserDraft["role"] })}
                    />
                    {u.must_change_password && (
                      <span className="badge st-retry">
                        <LockKeyhole size={11} aria-hidden="true" />
                        {t("access.pw_change_pending")}
                      </span>
                    )}
                    {u.oidc_linked && (
                      <span className="badge st-active">
                        <Link size={11} aria-hidden="true" />
                        OIDC
                      </span>
                    )}
                    {isAll && draft.role === "admin" ? (
                      <span className="badge st-complete">
                        <Server size={11} aria-hidden="true" />
                        {t("security.all_servers")}
                      </span>
                    ) : (
                      <MultiSelectFilter
                        label={t(allowed.length ? "security.server_access" : "security.all_servers")}
                        icon={<Server size={12} aria-hidden="true" />}
                        options={servers.map((server) => ({
                          value: server.id,
                          label: server.server_name || server.name,
                        }))}
                        selected={allowed}
                        onChange={(allowed_servers) => patchDraft(u.id, { allowed_servers })}
                      />
                    )}
                    <span className={`badge ${mfaCount > 0 ? "st-complete" : "st-pending"}`}>
                      <ShieldCheck size={11} style={{ marginRight: 3, verticalAlign: "-1px" }} aria-hidden="true" />
                      {mfaCount > 0
                        ? t("access.mfa_active", { count: fmtNum(mfaCount) as unknown as number })
                        : t("access.mfa_inactive")}
                    </span>
                    <span className={`badge ${pkCount > 0 ? "st-complete" : "st-pending"}`}>
                      <KeyRound size={11} style={{ marginRight: 3, verticalAlign: "-1px" }} aria-hidden="true" />
                      {pkCount > 0
                        ? t(pkCount === 1 ? "access.passkey_active" : "access.passkeys_active", {
                            count: fmtNum(pkCount) as unknown as number,
                          })
                        : t("access.passkey_inactive")}
                    </span>
                    <button
                      type="button"
                      className="btn btn-xs session-button"
                      aria-haspopup="dialog"
                      disabled={sessCount === 0}
                      onClick={async () => {
                        try {
                          const result = await api<{ sessions: NonNullable<typeof sessions>["entries"] }>(
                            `/api/users/${u.id}/sessions`,
                          );
                          setSessions({ userId: u.id, username: u.username, entries: result.sessions });
                        } catch (error) {
                          if (error instanceof Error) toast(error.message);
                        }
                      }}
                    >
                      <Monitor size={12} aria-hidden="true" />
                      {t(sessCount === 1 ? "access.sessions_one" : "access.sessions_many", {
                        count: fmtNum(sessCount),
                      })}
                    </button>
                  </div>
                  <div className="action-group">
                    <ActionMenu label={`${t("overview.actions_btn")} · ${u.username}`}>
                      {(close) =>
                        [
                          { value: "password", label: t("access.set_password") },
                          { value: "mfa", label: t("access.reset_mfa"), disabled: mfaCount === 0 },
                          {
                            value: "passkeys",
                            label: t("access.reset_passkey"),
                            disabled: pkCount === 0 || (!u.password_signin_allowed && !u.oidc_signin_available),
                          },
                          {
                            value: "oidc",
                            label: t("access.revoke_oidc"),
                            disabled: !u.oidc_linked || (!u.password_signin_allowed && !u.passkey_signin_allowed),
                          },
                          { value: "keys", label: t("access.revoke_user_keys"), disabled: userKeyCount === 0 },
                          { value: "sessions", label: t("access.kill_sessions"), disabled: sessCount === 0 },
                          ...(u.id !== user.id ? [{ value: "delete", label: t("queue.remove") }] : []),
                        ].map((option) => (
                          <button
                            key={option.value}
                            type="button"
                            role="menuitem"
                            className="dropdown-item menu-icon-item"
                            disabled={"disabled" in option && option.disabled}
                            onClick={() => {
                              close();
                              const command = option.value;
                              if (command === "password") {
                                setPwModal({ user: u, password: "", mustChange: true });
                                return;
                              }
                              const endpoint = `/api/users/${u.id}`;
                              const actions = {
                                mfa: {
                                  label: "access.reset_mfa",
                                  title: "access.reset_mfa_title",
                                  text: "access.reset_mfa_msg",
                                  run: () =>
                                    secureApi(`${endpoint}/reset-auth`, "POST", { mfa: true, passkeys: false }),
                                  done: "access.mfa_reset_done",
                                },
                                passkeys: {
                                  label: "access.reset_passkey",
                                  title: "access.reset_passkey_title",
                                  text: "access.reset_passkey_msg",
                                  run: () =>
                                    secureApi(`${endpoint}/reset-auth`, "POST", { mfa: false, passkeys: true }),
                                  done: "access.passkey_reset_done",
                                },
                                oidc: {
                                  label: "access.revoke_oidc",
                                  title: "access.revoke_oidc_title",
                                  text: "access.revoke_oidc_msg",
                                  run: () => secureApi(`${endpoint}/revoke-oidc`, "POST"),
                                  done: "access.oidc_revoked",
                                },
                                keys: {
                                  label: "access.revoke_user_keys",
                                  title: "access.revoke_user_keys_title",
                                  text: "access.revoke_user_keys_msg",
                                  run: () => secureApi(`${endpoint}/api-keys`, "DELETE"),
                                  done: "access.user_keys_revoked",
                                },
                                sessions: {
                                  label: "access.kill_sessions",
                                  title: "access.kill_sessions_title",
                                  text: "access.kill_sessions_msg",
                                  run: () => secureApi(`${endpoint}/kill-sessions`, "POST"),
                                  done: "access.sessions_killed",
                                },
                                delete: {
                                  label: "queue.remove",
                                  title: "confirm.delete_user_title",
                                  text: "confirm.delete_user_msg",
                                  run: () => secureApi(endpoint, "DELETE"),
                                  done: "access.user_deleted",
                                },
                              };
                              const action = actions[command as keyof typeof actions];
                              if (!action) return;
                              setConfirmAction({
                                open: true,
                                title: t(action.title),
                                message: t(action.text, { username: u.username }),
                                confirmLabel: t(action.label),
                                onConfirm: async () => {
                                  await action.run();
                                  toast(t(action.done));
                                  await load();
                                },
                              });
                            }}
                          >
                            {option.value === "password" ? (
                              <LockKeyhole size={14} />
                            ) : option.value === "mfa" ? (
                              <ShieldCheck size={14} />
                            ) : option.value === "passkeys" ? (
                              <KeyRound size={14} />
                            ) : option.value === "oidc" ? (
                              <Link size={14} />
                            ) : option.value === "sessions" ? (
                              <LogOut size={14} />
                            ) : (
                              <Trash2 size={14} />
                            )}
                            {option.label}
                          </button>
                        ))
                      }
                    </ActionMenu>
                  </div>
                </div>

                {/* Per-User RBAC & Security Policy Controls */}
                <div className="action-group" style={{ gap: 14, flexWrap: "wrap", paddingLeft: 4 }}>
                  <Checkbox
                    checked={draft.role === "admin" || draft.can_create_api_keys}
                    disabled={draft.role === "admin"}
                    onChange={(checked) => patchDraft(u.id, { can_create_api_keys: checked })}
                    label={t("access.can_create_keys")}
                  />
                  <span className="field-label-row">
                    <Checkbox
                      checked={draft.require_mfa}
                      onChange={(checked) => patchDraft(u.id, { require_mfa: checked })}
                      label={t("access.require_mfa")}
                    />
                    <InfoPopover title={t("access.require_mfa")} text={t("access.require_mfa.tip")} />
                  </span>
                  <span className="field-label-row">
                    <Checkbox
                      checked={draft.require_passkey}
                      onChange={(checked) => patchDraft(u.id, { require_passkey: checked })}
                      label={t("access.require_passkey")}
                    />
                    <InfoPopover title={t("access.require_passkey")} text={t("access.require_passkey.tip")} />
                  </span>
                </div>

                <div className="action-group" style={{ justifyContent: "flex-end" }}>
                  <button
                    type="button"
                    className="btn btn-xs btn-primary"
                    disabled={!isDirty || savingUserId === u.id}
                    onClick={() => void saveUser(u)}
                  >
                    <Save size={12} aria-hidden="true" />
                    {t("settings.save")}
                  </button>
                </div>
              </div>
            );
          })}
          <div className="field-label-row">
            <h4>{t("security.create_user")}</h4>
            <InfoPopover title={t("security.create_user")} text={t("access.create_user.tip")} />
          </div>
          <div className="field-grid">
            <div className="field">
              <label className="small muted" htmlFor="new-user-name">
                {t("auth.username")}
              </label>
              <input
                id="new-user-name"
                aria-label={t("auth.username")}
                placeholder={t("auth.username")}
                maxLength={64}
                value={newUser.username}
                onChange={(e) => setNewUser({ ...newUser, username: stripControlChars(e.target.value, 64) })}
              />
            </div>
            <div className="field">
              <label className="small muted" htmlFor="new-user-email">
                {t("account.email")}
              </label>
              <input
                id="new-user-email"
                type="email"
                autoComplete="email"
                placeholder={t("account.email")}
                maxLength={254}
                value={newUser.email}
                onChange={(event) => setNewUser({ ...newUser, email: event.target.value })}
              />
            </div>
            <div className="field">
              <label className="small muted" htmlFor="new-user-pw">
                {t("auth.password")}
              </label>
              <input
                id="new-user-pw"
                type="password"
                aria-label={t("auth.password")}
                placeholder={t("auth.password")}
                maxLength={256}
                value={newUser.password}
                onChange={(e) => setNewUser({ ...newUser, password: e.target.value.slice(0, 256) })}
              />
            </div>
            <div className="field">
              <span className="small muted">{t("access.role_label")}</span>
              <SelectMenu
                ariaLabel={t("access.role_label")}
                value={newUser.role}
                options={roleOptions}
                onChange={(role) =>
                  setNewUser({
                    ...newUser,
                    role,
                    can_create_api_keys: role !== "viewer",
                  })
                }
              />
            </div>
          </div>

          <div className="ro-info-card" style={{ gap: 10 }}>
            <div className="action-group" style={{ gap: 16, flexWrap: "wrap" }}>
              <span className="small muted strong">{t("access.permissions_label")}:</span>
              <Checkbox
                checked={newUser.role === "admin" || newUser.can_create_api_keys}
                disabled={newUser.role === "admin"}
                onChange={(checked) => setNewUser({ ...newUser, can_create_api_keys: checked })}
                label={t("access.can_create_keys")}
              />
              <span className="field-label-row">
                <Checkbox
                  checked={newUser.require_mfa}
                  onChange={(checked) => setNewUser({ ...newUser, require_mfa: checked })}
                  label={t("access.require_mfa")}
                />
                <InfoPopover title={t("access.require_mfa")} text={t("access.require_mfa.tip")} />
              </span>
              <span className="field-label-row">
                <Checkbox
                  checked={newUser.require_passkey}
                  onChange={(checked) => setNewUser({ ...newUser, require_passkey: checked })}
                  label={t("access.require_passkey")}
                />
                <InfoPopover title={t("access.require_passkey")} text={t("access.require_passkey.tip")} />
              </span>
            </div>
            {servers.length > 0 && (
              <div
                className="action-group"
                style={{ gap: 10, flexWrap: "wrap", paddingTop: 4, borderTop: "1px solid var(--border)" }}
              >
                <span className="small muted strong field-label-row">
                  {t("security.server_access")}
                  <InfoPopover title={t("security.server_access")} text={t("access.user_server_scope.tip")} />
                </span>
                <Checkbox
                  checked={newUser.role === "admin" || newUser.allowed_servers.length === 0}
                  disabled={newUser.role === "admin"}
                  onChange={(checked) => {
                    if (checked) setNewUser({ ...newUser, allowed_servers: [] });
                  }}
                  label={t("security.all_servers")}
                />
                {newUser.role !== "admin" &&
                  servers.map((s) => {
                    const checked = newUser.allowed_servers.includes(s.id);
                    return (
                      <Checkbox
                        key={s.id}
                        checked={checked}
                        onChange={(next) => {
                          const list = next
                            ? [...newUser.allowed_servers, s.id]
                            : newUser.allowed_servers.filter((id) => id !== s.id);
                          setNewUser({ ...newUser, allowed_servers: list });
                        }}
                        label={s.server_name || s.name || s.id}
                      />
                    );
                  })}
              </div>
            )}
          </div>

          <div style={{ display: "flex", justifyContent: "flex-end" }}>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              onClick={async () => {
                try {
                  await secureApi("/api/users", "POST", newUser);
                  setNewUser({
                    username: "",
                    password: "",
                    display_name: "",
                    email: "",
                    role: "viewer",
                    allowed_servers: [],
                    can_create_api_keys: false,
                    require_mfa: false,
                    require_passkey: false,
                  });
                  toast("User created");
                  await load();
                } catch (err) {
                  toast((err as Error).message);
                }
              }}
            >
              <UserPlus size={13} aria-hidden="true" />
              <span>{t("security.create_user")}</span>
            </button>
          </div>
        </div>
      )}

      {user.role === "admin" && (
        <section className="card form-section" aria-label={t("access.session_security_heading")}>
          <div className="field-label-row">
            <h3>{t("access.session_security_heading")}</h3>
            <InfoPopover title={t("access.session_security_heading")} text={t("access.session_security.tip")} />
          </div>
          <div className="field-grid">
            <div className="field">
              <div className="field-label-row">
                <span className="small muted">{t("settings.session_duration")}</span>
                <InfoPopover title={t("settings.session_duration")} text={t("settings.session_duration.tip")} />
              </div>
              <NumberStepper
                ariaLabel={t("settings.session_duration")}
                min={1}
                max={8760}
                disabled={secSaving}
                value={secDraft.session_ttl_hours}
                onChange={(session_ttl_hours) => setSecDraft((prev) => ({ ...prev, session_ttl_hours }))}
              />
            </div>
          </div>
          <div className="switch-row">
            <Checkbox
              checked={secDraft.session_ip_binding}
              disabled={secSaving}
              onChange={(checked) => setSecDraft((prev) => ({ ...prev, session_ip_binding: checked }))}
              label={t("settings.session_ip_binding")}
            />
            <InfoPopover title={t("settings.session_ip_binding")} text={t("settings.session_ip_binding.tip")} />
          </div>
          <label className="field">
            <span className="field-label-row">
              {t("access.external_proxy_auth_origins")}
              <InfoPopover
                title={t("access.external_proxy_auth_origins")}
                text={t("access.external_proxy_auth_origins.tip")}
              />
            </span>
            <textarea
              rows={3}
              className="mono"
              disabled={secSaving}
              placeholder="https://auth.example.com"
              value={proxyOriginsText}
              onChange={(e) => setProxyOriginsText(e.target.value)}
            />
          </label>
          <div className="modal-actions">
            <button
              type="button"
              className="btn btn-primary"
              disabled={secSaving || !secDirty}
              onClick={async () => {
                setSecSaving(true);
                try {
                  const saved = await secureApi<SecuritySettings>("/api/admin/security-settings", "PUT", {
                    external_proxy_auth_origins: parsedProxyOrigins,
                    session_ip_binding: secDraft.session_ip_binding,
                    session_ttl_hours: secDraft.session_ttl_hours,
                    update_check_enabled: secSaved.update_check_enabled,
                    debug_logging: secSaved.debug_logging,
                  });
                  setSecSaved(saved);
                  setSecDraft(saved);
                  setProxyOriginsText((saved.external_proxy_auth_origins || []).join("\n"));
                  toast(t("settings.saved"));
                } catch (err) {
                  toast((err as Error).message);
                } finally {
                  setSecSaving(false);
                }
              }}
            >
              <Save size={13} aria-hidden="true" />
              <span>{t("settings.save")}</span>
            </button>
          </div>
        </section>
      )}

      {user.role === "admin" && (
        <AuthenticationPolicyPanel user={user} demoMode={demoMode} onDirtyChange={setPolicyDirty} toast={toast} />
      )}

      {/* API Keys */}
      <div className="card form-section">
        <div className="field-label-row">
          <h3>{t("access.key_management")}</h3>
          <InfoPopover title={t("access.key_management")} text={t("access.apikeys.tip")} />
        </div>
        <div className="section-head-row" style={{ marginTop: 4 }}>
          <h4>
            {t("access.active_api_keys")} ({fmtNum(apiKeys.length)})
          </h4>
        </div>

        {apiKeys.length === 0 ? (
          <div className="small muted">{t("access.no_api_keys")}</div>
        ) : (
          apiKeys.map((k) => {
            const keySrvs = k.allowed_servers || [];
            const isAllSrvs = keySrvs.length === 0 || keySrvs.includes("*");
            const keyLibs = k.allowed_libraries || [];
            const isAllLibs = keyLibs.length === 0 || keyLibs.includes("*");
            const isExpired = Boolean(k.expires_at && k.expires_at > 0 && k.expires_at < Math.floor(Date.now() / 1000));
            return (
              <div key={k.id} className="priority-row">
                <div className="action-group" style={{ gap: 8, flexWrap: "wrap" }}>
                  {renameKey?.id === k.id ? (
                    <div className="action-group" style={{ gap: 6 }}>
                      <input
                        maxLength={64}
                        value={renameKey.value}
                        onChange={(e) => setRenameKey({ ...renameKey, value: stripControlChars(e.target.value, 64) })}
                      />
                      <button
                        type="button"
                        className="btn btn-xs btn-primary"
                        disabled={!renameKey.value.trim()}
                        onClick={async () => {
                          try {
                            await api(`/api/api-keys/${k.id}`, "PATCH", { name: renameKey.value.trim() });
                            setRenameKey(null);
                            toast(t("access.apikey_renamed"));
                            await load();
                          } catch (err) {
                            toast((err as Error).message);
                          }
                        }}
                      >
                        {t("settings.save")}
                      </button>
                      <button type="button" className="btn btn-xs btn-ghost" onClick={() => setRenameKey(null)}>
                        {t("modal.cancel")}
                      </button>
                    </div>
                  ) : (
                    <strong>{k.name}</strong>
                  )}
                  <span className="mono small muted">{k.prefix}…</span>
                  <span className="small muted">
                    {t("access.key_created")} · {fmtDateTime(k.created_at)}
                  </span>
                  <span className="small muted">
                    {t("access.key_last_used")} ·{" "}
                    {k.last_used_at ? fmtDateTime(k.last_used_at) : t("access.key_never_used")}
                  </span>
                  {k.username && <span className="badge st-pending">{k.username}</span>}
                  <span className="small muted">
                    ({t("security.scopes")} {k.scopes.join(", ")})
                  </span>
                  <span className="badge st-complete">
                    {isAllSrvs
                      ? t("security.all_servers")
                      : keySrvs.map((id) => servers.find((s) => s.id === id)?.name || id).join(", ")}
                  </span>
                  <span className="badge st-queued">
                    {isAllLibs
                      ? t("access.all_libraries")
                      : keyLibs
                          .map((entry) => {
                            if (!entry.startsWith("\x1f")) return entry;
                            const [, id, title] = entry.split("\x1f");
                            const server = servers.find((item) => item.id === id);
                            return `${server?.server_name || server?.name || id} · ${title === "*" ? t("access.all_libraries") : title}`;
                          })
                          .join(", ")}
                  </span>
                  {k.expires_at && k.expires_at > 0 ? (
                    <span className={`badge ${isExpired ? "st-exhausted" : "st-paused"}`}>
                      {isExpired ? t("access.expired") : t("access.expires_on", { date: fmtDate(k.expires_at) })}
                    </span>
                  ) : null}
                </div>
                <div className="action-group" style={{ gap: 6 }}>
                  <button
                    type="button"
                    className="btn btn-xs btn-ghost"
                    aria-label={t("access.rename")}
                    title={t("access.rename")}
                    onClick={() => setRenameKey({ id: k.id, value: k.name })}
                  >
                    <Pencil size={12} aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    className="btn btn-xs btn-danger"
                    aria-label={t("access.revoke")}
                    title={t("access.revoke")}
                    onClick={() => {
                      setConfirmAction({
                        open: true,
                        title: t("confirm.revoke_key_title"),
                        message: t("confirm.revoke_key_msg", { name: k.name }),
                        confirmLabel: t("access.revoke"),
                        onConfirm: async () => {
                          await api(`/api/api-keys/${k.id}`, "DELETE");
                          toast(t("access.apikey_revoked"));
                          await load();
                        },
                      });
                    }}
                  >
                    <Trash2 size={12} aria-hidden="true" />
                  </button>
                </div>
              </div>
            );
          })
        )}
        {canCreateKeys ? (
          <div className="ro-info-card" style={{ gap: 12 }}>
            <h4>{t("access.create_key")}</h4>
            <div className="action-group" style={{ flexWrap: "wrap", gap: 10 }}>
              <input
                aria-label={t("security.apikey_placeholder")}
                placeholder={t("security.apikey_placeholder")}
                maxLength={64}
                value={akName}
                onChange={(e) => setAkName(stripControlChars(e.target.value, 64))}
              />
              <div style={{ width: 150 }}>
                <SelectMenu
                  compact
                  ariaLabel={t("access.expiry_label")}
                  value={akExpiry}
                  options={expiryOptions}
                  onChange={setAkExpiry}
                />
              </div>
            </div>
            <div className="action-group" style={{ flexWrap: "wrap", gap: 12 }}>
              <h4 style={{ margin: 0 }}>{t("access.permissions_label")}</h4>
              {["read", "scan", "webhook", ...(user.role === "admin" ? ["admin"] : [])].map((sc) => (
                <span className="field-label-row" key={sc}>
                  <Checkbox
                    checked={akScopes.includes(sc)}
                    onChange={(checked) => setAkScopes(checked ? [...akScopes, sc] : akScopes.filter((s) => s !== sc))}
                    label={sc}
                  />
                  <InfoPopover title={sc} text={t(`access.scope.${sc}.tip`)} />
                </span>
              ))}
            </div>
            {servers.length > 0 && (
              <div className="action-group" style={{ gap: 10, flexWrap: "wrap" }}>
                <span className="small muted field-label-row">
                  <span>{t("security.server_access")}:</span>
                  <InfoPopover title={t("security.server_access")} text={t("access.server_scope.tip")} />
                </span>
                <Checkbox
                  checked={akServers.length === 0}
                  onChange={(checked) => {
                    if (checked) setAkServers([]);
                  }}
                  label={t("security.all_servers")}
                />
                {servers.map((s) => {
                  const checked = akServers.includes(s.id);
                  return (
                    <Checkbox
                      key={s.id}
                      checked={checked}
                      onChange={(next) => {
                        setAkServers(next ? [...akServers, s.id] : akServers.filter((id) => id !== s.id));
                      }}
                      label={s.server_name || s.name || s.id}
                    />
                  );
                })}
              </div>
            )}
            {servers.length > 0 && (
              <div className="form-section">
                <div className="field-label-row">
                  <h4>{t("access.library_access")}</h4>
                  <InfoPopover title={t("access.library_access")} text={t("access.library_scope.tip")} />
                </div>
                {servers.map((server) => {
                  const allowed = akServers.length === 0 || akServers.includes(server.id);
                  const grants = akLibraries.filter((grant) => grant.server_id === server.id);
                  const all = !akLibraryEdited || grants.some((grant) => grant.library === "*");
                  // Explicit wildcards keep other servers unrestricted when one server is narrowed.
                  const replaceGrants = (libraries: string[]) => {
                    setAkLibraryEdited(true);
                    setAkLibraries([
                      ...(!akLibraryEdited
                        ? servers
                            .filter((entry) => entry.id !== server.id)
                            .map((entry) => ({ server_id: entry.id, library: "*" }))
                        : akLibraries.filter((grant) => grant.server_id !== server.id)),
                      ...libraries.map((library) => ({ server_id: server.id, library })),
                    ]);
                  };
                  return (
                    <div
                      key={server.id}
                      className="ro-info-card"
                      title={allowed ? undefined : t("access.library_server_disabled")}
                    >
                      <div className="section-head-row">
                        <strong>{server.server_name || server.name || server.id}</strong>
                        <Checkbox
                          checked={all}
                          disabled={!allowed}
                          label={t("access.all_libraries")}
                          onChange={(checked) =>
                            replaceGrants(
                              checked ? ["*"] : (librariesByServer[server.id] || []).map((library) => library.title),
                            )
                          }
                        />
                      </div>
                      <div className={`action-group library-grants ${all ? "all-selected" : ""}`}>
                        {(librariesByServer[server.id] || []).map((library) => {
                          const checked = grants.some((grant) => grant.library === library.title);
                          return (
                            <Checkbox
                              key={library.title}
                              checked={all || checked}
                              disabled={!allowed}
                              label={library.title}
                              onChange={(next) =>
                                replaceGrants(
                                  all
                                    ? [library.title]
                                    : next
                                      ? [...grants.map((grant) => grant.library), library.title]
                                      : grants
                                          .filter((grant) => grant.library !== library.title)
                                          .map((grant) => grant.library),
                                )
                              }
                            />
                          );
                        })}
                        {!allowed && <InfoPopover text={t("access.library_server_disabled")} />}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
            <div className="action-group" style={{ justifyContent: "flex-end" }}>
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={!akName.trim() || akScopes.length === 0 || (akLibraryEdited && activeGrants.length === 0)}
                onClick={async () => {
                  try {
                    const r = await api<{ api_key: string }>("/api/api-keys", "POST", {
                      name: akName.trim(),
                      scopes: akScopes,
                      expires_in_days: Number(akExpiry) || 0,
                      allowed_servers: akServers,
                      library_grants: activeGrants,
                    });
                    setNewRawKey(r.api_key);
                    setAkName("");
                    setAkScopes([]);
                    setAkExpiry("0");
                    setAkServers([]);
                    setAkLibraries([]);
                    setAkLibraryEdited(false);
                    toast(t("access.apikey_created"));
                    await load();
                  } catch (err) {
                    toast((err as Error).message);
                  }
                }}
              >
                <KeyRound size={13} aria-hidden="true" />
                <span>{t("security.apikey_generate")}</span>
              </button>
            </div>
          </div>
        ) : (
          <div className="small muted">{t("access.apikey_creation_disabled")}</div>
        )}
        {newRawKey && (
          <div className="ro-info-card">
            {t("security.apikey_copy_once")} <code className="mono">{newRawKey}</code>
          </div>
        )}
      </div>

      {/* OIDC / SSO Configuration (Admin only) */}
      {user.role === "admin" && (
        <div className="card form-section">
          <div className="section-head-row">
            <div className="field-label-row">
              <h3>{t("access.oidc_heading")}</h3>
              {demoMode && <span className="badge st-pending">{t("auth.demo_simulated")}</span>}
              <InfoPopover title={t("access.oidc_heading")} text={t("access.oidc.tip")} />
            </div>
          </div>

          <div className="action-group" style={{ gap: 16, flexWrap: "wrap" }}>
            <span className="field-label-row">
              <Checkbox
                checked={oidcDraft.enabled}
                onChange={(checked) => setOidcDraft({ ...oidcDraft, enabled: checked })}
                label={t("access.oidc_enable")}
              />
              <InfoPopover title={t("access.oidc_enable")} text={t("access.oidc_enable.tip")} />
            </span>
            <span className="field-label-row">
              <Checkbox
                checked={oidcDraft.auto_create}
                onChange={(checked) => setOidcDraft({ ...oidcDraft, auto_create: checked })}
                label={t("access.oidc_auto_create")}
              />
              <InfoPopover title={t("access.oidc_auto_create")} text={t("access.oidc_auto_create.tip")} />
            </span>
            <span className="field-label-row">
              <Checkbox
                checked={oidcDraft.email_matching}
                onChange={(checked) => setOidcDraft({ ...oidcDraft, email_matching: checked })}
                label={t("access.oidc_email_matching")}
              />
              <InfoPopover title={t("access.oidc_email_matching")} text={t("access.oidc_email_matching.tip")} />
            </span>
          </div>

          <div className="field-grid">
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-issuer">
                  {t("access.oidc_issuer")}
                </label>
                <InfoPopover title={t("access.oidc_issuer")} text={t("access.oidc_issuer.tip")} />
              </div>
              <input
                id="oidc-issuer"
                placeholder="https://auth.example.com/application/o/sweeparr/"
                value={oidcDraft.issuer}
                onChange={(e) => setOidcDraft({ ...oidcDraft, issuer: e.target.value })}
              />
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-redirect">
                  {t("access.oidc_redirect")}
                </label>
                <InfoPopover title={t("access.oidc_redirect")} text={t("access.oidc_redirect.tip")} />
              </div>
              <div className="input-with-action">
                <input id="oidc-redirect" className="readonly-field" value={oidcDraft.redirect_url} readOnly />
                <button
                  type="button"
                  className="btn btn-sm"
                  aria-label={t("access.copy_callback")}
                  onClick={() =>
                    void navigator.clipboard
                      .writeText(oidcDraft.redirect_url)
                      .catch((error: Error) => toast(error.message))
                  }
                >
                  <Copy size={14} aria-hidden="true" />
                </button>
              </div>
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-client-id">
                  {t("access.oidc_client_id")}
                </label>
                <InfoPopover title={t("access.oidc_client_id")} text={t("access.oidc_client_id.tip")} />
              </div>
              <input
                id="oidc-client-id"
                value={oidcDraft.client_id}
                onChange={(e) => setOidcDraft({ ...oidcDraft, client_id: e.target.value })}
              />
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-client-secret">
                  {t("access.oidc_client_secret")}
                </label>
                <InfoPopover
                  title={t("access.oidc_client_secret")}
                  text={`${t("access.oidc_client_secret.tip")} ${t("settings.url_change_secret_hint")}`}
                />
              </div>
              <input
                id="oidc-client-secret"
                autoComplete="off"
                type="password"
                placeholder={oidcDraft.has_client_secret ? t("access.oidc_secret_saved") : ""}
                value={oidcSecret}
                onChange={(e) => setOidcSecret(e.target.value)}
              />
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-groups-claim">
                  {t("access.oidc_groups_claim")}
                </label>
                <InfoPopover title={t("access.oidc_groups_claim")} text={t("access.oidc_groups_claim.tip")} />
              </div>
              <input
                id="oidc-groups-claim"
                placeholder="groups"
                value={oidcDraft.groups_claim}
                onChange={(e) => setOidcDraft({ ...oidcDraft, groups_claim: e.target.value })}
              />
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-admin-groups">
                  {t("access.oidc_admin_groups")}
                </label>
                <InfoPopover title={t("access.oidc_admin_groups")} text={t("access.oidc_role_groups.tip")} />
              </div>
              <input
                id="oidc-admin-groups"
                placeholder="sweeparr-admins"
                value={oidcDraft.admin_groups}
                onChange={(e) => setOidcDraft({ ...oidcDraft, admin_groups: e.target.value })}
              />
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-op-groups">
                  {t("access.oidc_operator_groups")}
                </label>
                <InfoPopover title={t("access.oidc_operator_groups")} text={t("access.oidc_role_groups.tip")} />
              </div>
              <input
                id="oidc-op-groups"
                placeholder="sweeparr-operators"
                value={oidcDraft.operator_groups}
                onChange={(e) => setOidcDraft({ ...oidcDraft, operator_groups: e.target.value })}
              />
            </div>
            <div className="field">
              <div className="field-label-row">
                <label className="small muted" htmlFor="oidc-viewer-groups">
                  {t("access.oidc_viewer_groups")}
                </label>
                <InfoPopover title={t("access.oidc_viewer_groups")} text={t("access.oidc_role_groups.tip")} />
              </div>
              <input
                id="oidc-viewer-groups"
                placeholder="sweeparr-viewers"
                value={oidcDraft.viewer_groups}
                onChange={(e) => setOidcDraft({ ...oidcDraft, viewer_groups: e.target.value })}
              />
            </div>
          </div>
          <div className="action-group" style={{ justifyContent: "flex-end" }}>
            <button
              type="button"
              className="btn btn-sm btn-ghost"
              disabled={oidcTesting || !oidcDraft.issuer.trim()}
              onClick={async () => {
                setOidcTesting(true);
                try {
                  await secureApi("/api/admin/oidc/test", "POST", { issuer: oidcDraft.issuer.trim() });
                  toast(t("access.oidc_test_ok"));
                } catch (err) {
                  toast((err as Error).message);
                } finally {
                  setOidcTesting(false);
                }
              }}
            >
              <CheckCircle2 size={13} aria-hidden="true" />
              <span>{t("access.oidc_test")}</span>
            </button>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={oidcSaving || !oidcDirty}
              onClick={async () => {
                setOidcSaving(true);
                try {
                  await secureApi("/api/admin/oidc", "PUT", {
                    ...oidcDraft,
                    client_secret: oidcSecret,
                    admin_groups: oidcDraft.admin_groups
                      .split(",")
                      .map((group) => group.trim())
                      .filter(Boolean),
                    operator_groups: oidcDraft.operator_groups
                      .split(",")
                      .map((group) => group.trim())
                      .filter(Boolean),
                    viewer_groups: oidcDraft.viewer_groups
                      .split(",")
                      .map((group) => group.trim())
                      .filter(Boolean),
                  });
                  toast(t("access.oidc_saved"));
                  await load();
                } catch (err) {
                  toast((err as Error).message);
                } finally {
                  setOidcSaving(false);
                }
              }}
            >
              <Save size={13} aria-hidden="true" />
              <span>{t("settings.save")}</span>
            </button>
          </div>
          <AuthenticationPolicyPanel
            scope="oidc"
            user={user}
            demoMode={demoMode}
            onDirtyChange={setSSOPolicyDirty}
            toast={toast}
          />
        </div>
      )}

      {sessions && (
        <ModalShell
          open
          wide
          ariaLabel={`${t("access.session_details")} · ${sessions.username}`}
          onClose={() => setSessions(null)}
        >
          <div className="section-head-row">
            <span className="small muted field-label-row">
              {t("access.session_details")} · {sessions.username}
              {demoMode && <InfoPopover text={t("access.demo_sessions")} />}
            </span>
            <button
              type="button"
              className="btn btn-sm btn-danger"
              disabled={sessionBusy || sessions.entries.length === 0}
              onClick={() => void revokeSession()}
            >
              <LogOut size={14} aria-hidden="true" />
              {t("access.kill_sessions")}
            </button>
          </div>
          {sessions.entries.length === 0 && <p className="muted">{t("access.sessions_many", { count: 0 })}</p>}
          {sessions.entries.map((entry) => (
            <div key={entry.id} className="ro-info-card">
              <div className="section-head-row">
                <strong className="mono session-address">{entry.ip_address || "—"}</strong>
                <button
                  type="button"
                  className="btn btn-sm btn-danger"
                  disabled={sessionBusy}
                  onClick={() => void revokeSession(entry.id)}
                >
                  <LogOut size={14} aria-hidden="true" />
                  {t("access.revoke_session")}
                </button>
              </div>
              <span className="small" style={{ overflowWrap: "anywhere" }}>
                {entry.user_agent || "—"}
              </span>
              <span className="small">
                {t("access.session_started")} · {fmtDateTime(entry.created_at)}
              </span>
              <span className="small">
                {t("access.session_expires")} · {fmtDateTime(entry.expires_at)}
              </span>
              {entry.mfa_pending && <span className="badge st-pending">{t("auth.mfa_title")}</span>}
            </div>
          ))}
          <div className="modal-actions">
            <button type="button" className="btn btn-ghost" onClick={() => setSessions(null)}>
              {t("modal.cancel")}
            </button>
          </div>
        </ModalShell>
      )}

      {/* Admin Set Password Modal */}
      {pwModal && (
        <ModalShell
          open
          ariaLabel={t("access.set_password_title", { username: pwModal.user.username })}
          onClose={() => setPwModal(null)}
        >
          <p className="small muted" style={{ margin: 0 }}>
            {t("auth.password_hint", { min: fmtNum(10) })}
          </p>
          <input
            type="password"
            name="new_password"
            autoComplete="new-password"
            aria-label={t("security.new_pw")}
            placeholder={t("security.new_pw")}
            maxLength={256}
            value={pwModal.password}
            onChange={(e) => setPwModal({ ...pwModal, password: e.target.value.slice(0, 256) })}
          />
          <Checkbox
            checked={pwModal.mustChange}
            onChange={(checked) => setPwModal({ ...pwModal, mustChange: checked })}
            label={t("access.force_pw_change")}
          />
          <div className="action-group" style={{ justifyContent: "flex-end" }}>
            <button type="button" className="btn btn-sm btn-ghost" onClick={() => setPwModal(null)}>
              {t("modal.cancel")}
            </button>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              onClick={async () => {
                try {
                  await secureApi(`/api/users/${pwModal.user.id}/password`, "POST", {
                    password: pwModal.password,
                    must_change: pwModal.mustChange,
                  });
                  setPwModal(null);
                  toast(t("access.password_updated"));
                  await load();
                } catch (err) {
                  toast((err as Error).message);
                }
              }}
            >
              {t("confirm.confirm_btn")}
            </button>
          </div>
        </ModalShell>
      )}

      <ConfirmModal
        open={Boolean(confirmAction?.open)}
        title={confirmAction?.title || ""}
        message={confirmAction?.message || ""}
        confirmLabel={confirmAction?.confirmLabel || t("confirm.confirm_btn")}
        danger
        busy={confirmBusy}
        onConfirm={async () => {
          if (!confirmAction) return;
          setConfirmBusy(true);
          try {
            await confirmAction.onConfirm();
            setConfirmAction(null);
          } catch (err) {
            toast((err as Error).message);
          } finally {
            setConfirmBusy(false);
          }
        }}
        onCancel={() => setConfirmAction(null)}
      />
    </div>
  );
}
