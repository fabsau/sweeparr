import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { startAuthentication } from "@simplewebauthn/browser";
import { AccessView } from "../views/AccessView";
import { AccountView } from "../views/AccountView";
import { AuthenticationPolicyPanel } from "../components/AuthenticationPolicyPanel";
import { AuthGate } from "../components/AuthGate";
import { LocaleFormatProvider } from "../utils/format";
import { api } from "../api";
import type { AuthenticationPolicy, User } from "../types";

vi.mock("../api", () => ({ api: vi.fn() }));
vi.mock("@simplewebauthn/browser", () => ({ startAuthentication: vi.fn(), startRegistration: vi.fn() }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { resolvedLanguage: "en" } }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
const user: User = {
  id: "owner",
  username: "owner",
  email: "owner@example.test",
  display_name: "Owner",
  role: "admin",
  totp_enabled: false,
  has_password: true,
  passkey_count: 0,
  created_at: 0,
};
const policy: AuthenticationPolicy = {
  password_login_enabled: true,
  allow_direct_passkey: true,
  passkey_require_mfa: false,
  require_mfa: false,
  require_passkey: false,
  oidc_require_mfa: false,
  oidc_require_passkey: false,
};
const mockAPI = vi.mocked(api);
function renderAccount() {
  return render(
    <LocaleFormatProvider>
      <AccountView user={user} authenticationPolicy={policy} onUserRefresh={vi.fn()} toast={vi.fn()} />
    </LocaleFormatProvider>,
  );
}
beforeEach(() => {
  vi.clearAllMocks();
  window.history.replaceState({}, "", "/");
  mockAPI.mockImplementation(async (path) => {
    if (path === "/api/auth/mfa") return { mfa_keys: [] };
    if (path === "/api/auth/passkeys") return { passkeys: [] };
    if (path === "/api/admin/authentication-policy") return policy;
    return { ok: true };
  });
});
describe("Account authentication", () => {
  it("shows identity first and opens password changes explicitly, without account-level sign-in switches", async () => {
    renderAccount();
    await screen.findByRole("textbox", { name: "auth.username" });
    expect(screen.getByRole("textbox", { name: "account.email" })).toHaveValue("owner@example.test");
    expect(screen.getByRole("textbox", { name: "auth.username" })).toHaveValue("owner");
    expect(screen.getByRole("textbox", { name: "auth.username" })).not.toHaveAttribute("readonly");
    expect(screen.queryByText("account.email_help")).not.toBeInTheDocument();
    expect(screen.queryByText("account.global_policy_help")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("security.new_pw")).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "account.change_password" }));
    const dialog = screen.getByRole("dialog", { name: "account.change_password" });
    fireEvent.change(within(dialog).getByLabelText("security.new_pw"), {
      target: { value: "a secure new passphrase" },
    });
    fireEvent.change(within(dialog).getByLabelText("auth.confirm_pw"), { target: { value: "different" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "security.update_pw" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("auth.pw_mismatch");
    expect(mockAPI).not.toHaveBeenCalledWith("/api/auth/password", expect.anything(), expect.anything());
  });
  it("requires password and all enrolled factor types before saving username or email", async () => {
    const secured = { ...user, totp_enabled: true, passkey_count: 1 };
    vi.mocked(startAuthentication).mockResolvedValue({ id: "credential" } as Awaited<
      ReturnType<typeof startAuthentication>
    >);
    mockAPI.mockImplementation(async (path) => {
      if (path === "/api/auth/mfa") return { mfa_keys: [] };
      if (path === "/api/auth/passkeys") return { passkeys: [] };
      if (path === "/api/auth/passkey/stepup/begin")
        return { options: { publicKey: { challenge: "challenge" } }, challenge_id: "proof" };
      return { ok: true };
    });
    render(
      <LocaleFormatProvider>
        <AccountView user={secured} authenticationPolicy={policy} onUserRefresh={vi.fn()} toast={vi.fn()} />
      </LocaleFormatProvider>,
    );
    await screen.findByRole("textbox", { name: "auth.username" });
    fireEvent.change(screen.getByRole("textbox", { name: "auth.username" }), { target: { value: "renamed" } });
    fireEvent.change(screen.getByRole("textbox", { name: "account.email" }), {
      target: { value: "updated@example.test" },
    });
    fireEvent.click(screen.getByRole("button", { name: "account.save_profile" }));
    const verification = await screen.findByRole("dialog", { name: "auth.verify_identity" });
    expect(mockAPI).not.toHaveBeenCalledWith("/api/auth/profile", expect.anything(), expect.anything());
    fireEvent.change(within(verification).getByLabelText("security.current_pw"), { target: { value: "password" } });
    fireEvent.change(within(verification).getByLabelText("auth.mfa_code"), { target: { value: "123456" } });
    fireEvent.click(within(verification).getByRole("button", { name: "confirm.confirm_btn" }));
    await waitFor(() =>
      expect(mockAPI).toHaveBeenCalledWith("/api/auth/reauth", "POST", {
        password: "password",
        mfa_code: "123456",
        passkey_challenge_id: "proof",
        passkey_assertion: { id: "credential" },
      }),
    );
    expect(startAuthentication).toHaveBeenCalled();
    await waitFor(() =>
      expect(mockAPI).toHaveBeenCalledWith("/api/auth/profile", "PATCH", {
        username: "renamed",
        email: "updated@example.test",
      }),
    );
  });
  it("saves display name without a security prompt and keeps Save changes on the right", async () => {
    renderAccount();
    await screen.findByRole("textbox", { name: "auth.username" });
    fireEvent.change(screen.getByLabelText("auth.display_name"), { target: { value: "Updated Name" } });
    fireEvent.click(screen.getByRole("button", { name: "account.save_profile" }));
    await waitFor(() =>
      expect(mockAPI).toHaveBeenCalledWith("/api/auth/profile", "PATCH", { display_name: "Updated Name" }),
    );
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    const save = screen.getByRole("button", { name: "account.save_profile" });
    const change = screen.getByRole("button", { name: "account.change_password" });
    expect(change.compareDocumentPosition(save) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
  it("verifies identity before changing the password", async () => {
    renderAccount();
    await screen.findByRole("textbox", { name: "auth.username" });
    fireEvent.click(screen.getByRole("button", { name: "account.change_password" }));
    const form = screen.getByRole("dialog", { name: "account.change_password" });
    for (const name of ["security.new_pw", "auth.confirm_pw"])
      fireEvent.change(within(form).getByLabelText(name), { target: { value: "a secure new passphrase" } });
    fireEvent.click(within(form).getByRole("button", { name: "security.update_pw" }));
    expect(await screen.findByRole("dialog", { name: "auth.verify_identity" })).toBeInTheDocument();
    expect(mockAPI).not.toHaveBeenCalledWith("/api/auth/password", expect.anything(), expect.anything());
  });
  it("shows account linking and verifies identity before starting the provider flow", async () => {
    render(
      <LocaleFormatProvider>
        <AccountView user={user} oidcEnabled authenticationPolicy={policy} onUserRefresh={vi.fn()} toast={vi.fn()} />
      </LocaleFormatProvider>,
    );
    const link = await screen.findByRole("button", { name: "account.oidc_link_btn" });
    expect(link).toBeEnabled();
    fireEvent.click(link);
    expect(await screen.findByRole("dialog", { name: "auth.verify_identity" })).toBeInTheDocument();
  });
  it("keeps profile guidance in the shared tooltip", async () => {
    renderAccount();
    await screen.findByRole("textbox", { name: "auth.username" });
    expect(screen.queryByText("account.email_help")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "account.email: account.email_help" }));
    expect(await screen.findByText("account.email_help")).toBeInTheDocument();
  });
  it("shows an error when the SSO provider rejects sign-in", async () => {
    window.history.replaceState({}, "", "/?auth_error=1");
    render(
      <AuthGate
        status={{
          needs_setup: false,
          authenticated: false,
          mfa_pending: false,
          oidc_enabled: true,
          user: null,
          authentication_policy: policy,
        }}
        onSuccess={vi.fn()}
      />,
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("auth.sso_failed");
    expect(window.location.search).toBe("");
  });
  it("verifies identity before adding an authenticator", async () => {
    renderAccount();
    await screen.findByRole("textbox", { name: "auth.username" });
    fireEvent.click(screen.getByRole("button", { name: "security.mfa_setup_btn" }));
    const verification = await screen.findByRole("dialog", { name: "auth.verify_identity" });
    expect(mockAPI).not.toHaveBeenCalledWith("/api/auth/mfa/enroll", "POST");
    fireEvent.change(within(verification).getByLabelText("security.current_pw"), { target: { value: "old password" } });
    fireEvent.click(within(verification).getByRole("button", { name: "confirm.confirm_btn" }));
    await waitFor(() =>
      expect(mockAPI).toHaveBeenCalledWith(
        "/api/auth/reauth",
        "POST",
        expect.objectContaining({ password: "old password" }),
      ),
    );
    await waitFor(() => expect(mockAPI).toHaveBeenCalledWith("/api/auth/mfa/enroll", "POST"));
  });
  it("allows policy requirements to be configured before enrollment and verifies policy saves", async () => {
    render(<AuthenticationPolicyPanel user={user} demoMode={false} onDirtyChange={vi.fn()} toast={vi.fn()} />);
    const required = await screen.findByRole("checkbox", { name: "access.policy_totp" });
    expect(screen.queryByText("access.policy_enrollment_help")).not.toBeInTheDocument();
    expect(screen.queryByText("access.policy_password_help")).not.toBeInTheDocument();
    expect(required).toBeEnabled();
    expect(screen.getByRole("checkbox", { name: "security.direct_passkey" })).toBeChecked();
    fireEvent.click(required);
    fireEvent.click(screen.getByRole("button", { name: "settings.save" }));
    expect(await screen.findByRole("dialog", { name: "auth.verify_identity" })).toBeInTheDocument();
    expect(mockAPI.mock.calls.some(([, method]) => method === "PATCH")).toBe(false);
    expect(screen.queryByRole("checkbox", { name: "access.policy_oidc_totp" })).not.toBeInTheDocument();
    expect(screen.getAllByRole("checkbox").at(-1)).toHaveAccessibleName("security.passkey_require_mfa");
  });
  it("places global policy below User Management and SSO requirements under OIDC", async () => {
    mockAPI.mockImplementation(async (path) => {
      if (path === "/api/users") return { users: [] };
      if (path === "/api/api-keys") return { api_keys: [] };
      if (path === "/api/admin/authentication-policy") return policy;
      if (path === "/api/admin/oidc")
        return {
          enabled: false,
          email_matching: false,
          auto_create: false,
          has_client_secret: false,
          issuer: "",
          client_id: "",
          redirect_url: "",
          groups_claim: "groups",
          admin_groups: [],
          operator_groups: [],
          viewer_groups: [],
        };
      return {};
    });
    render(
      <LocaleFormatProvider>
        <AccessView user={user} demoMode={false} servers={[]} toast={vi.fn()} />
      </LocaleFormatProvider>,
    );
    const global = await screen.findByRole("region", { name: "access.authentication_policy" });
    const sso = await screen.findByRole("region", { name: "access.oidc_verification" });
    await within(sso).findByRole("checkbox", { name: "access.policy_oidc_totp" });
    expect(within(global).queryByRole("checkbox", { name: "access.policy_oidc_totp" })).not.toBeInTheDocument();
    expect(within(sso).queryByRole("checkbox", { name: "access.policy_totp" })).not.toBeInTheDocument();
    const users = screen.getByRole("heading", { name: "access.user_management" });
    expect(users.compareDocumentPosition(global) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const oidc = screen.getByRole("heading", { name: "access.oidc_heading" });
    expect(oidc.compareDocumentPosition(sso) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "access.oidc_email_matching" })).not.toBeChecked();
  });
  it("explains verified-email matching without authenticating or auto-linking", async () => {
    window.history.replaceState({}, "", "/account?oidc_account_match=1");
    render(
      <AuthGate
        status={{
          needs_setup: false,
          authenticated: false,
          mfa_pending: false,
          oidc_enabled: true,
          user: null,
          authentication_policy: policy,
        }}
        onSuccess={vi.fn()}
      />,
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("auth.oidc_account_match");
    expect(window.location.pathname).toBe("/account");
  });
  it("offers only enabled primary methods on the sign-in screen", () => {
    Object.defineProperty(window, "isSecureContext", { value: true, configurable: true });
    Object.defineProperty(window, "PublicKeyCredential", { value: class {}, configurable: true });
    render(
      <AuthGate
        status={{
          needs_setup: false,
          authenticated: false,
          mfa_pending: false,
          oidc_enabled: true,
          user: null,
          authentication_policy: { ...policy, password_login_enabled: false },
        }}
        onSuccess={vi.fn()}
      />,
    );
    expect(screen.queryByLabelText("auth.password")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "auth.signin_passkey" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "auth.signin_oidc" })).toBeInTheDocument();
  });
});

describe("demo role credentials", () => {
  it("fills the matching role account and keeps password changes private", () => {
    const accounts = [
      { role: "admin" as const, username: "demo-admin", password: "Generated-Admin!123456789" },
      { role: "operator" as const, username: "demo-operator", password: "Generated-Operator!987654321" },
      { role: "viewer" as const, username: "demo-viewer", password: "" },
    ];
    render(
      <AuthGate
        status={{
          needs_setup: false,
          authenticated: false,
          mfa_pending: false,
          oidc_enabled: false,
          user: null,
          authentication_policy: policy,
          demo_credentials: { accounts },
        }}
        onSuccess={vi.fn()}
      />,
    );
    for (const account of accounts.slice(0, 2)) {
      const card = screen.getByRole("region", { name: `role.${account.role}` });
      const button = within(card).getByRole("button");
      expect(button).toHaveClass("btn-xs", "btn-primary");
      fireEvent.click(button);
      expect(screen.getByLabelText("auth.username")).toHaveValue(account.username);
      expect(screen.getByLabelText("auth.password")).toHaveValue(account.password);
    }
    const changed = screen.getByRole("region", { name: "role.viewer" });
    expect(within(changed).getByRole("button")).toBeDisabled();
    expect(within(changed).getByText("auth.demo_changed")).toBeInTheDocument();
  });
});

it("uses a recent verified session across security actions without another dialog", async () => {
  mockAPI.mockImplementation(async (path) => {
    if (path === "/api/auth/mfa") return { mfa_keys: [] };
    if (path === "/api/auth/passkeys") return { passkeys: [] };
    if (path === "/api/auth/verification") return { verified: true };
    return { ok: true };
  });
  renderAccount();
  const username = await screen.findByRole("textbox", { name: "auth.username" });
  fireEvent.change(username, { target: { value: "renamed" } });
  fireEvent.click(screen.getByRole("button", { name: "account.save_profile" }));
  await waitFor(() => expect(mockAPI).toHaveBeenCalledWith("/api/auth/profile", "PATCH", { username: "renamed" }));
  expect(screen.queryByRole("dialog", { name: "auth.verify_identity" })).not.toBeInTheDocument();
  expect(mockAPI.mock.calls.some(([path]) => path === "/api/auth/reauth")).toBe(false);
});

it("shows loading until account data arrives without rendering empty factor lists", async () => {
  let resolveFactors!: (value: unknown) => void;
  mockAPI.mockImplementation((path) =>
    path === "/api/auth/mfa"
      ? new Promise((resolve) => {
          resolveFactors = resolve;
        })
      : Promise.resolve({ passkeys: [] }),
  );
  renderAccount();
  expect(screen.queryByRole("textbox", { name: "auth.username" })).not.toBeInTheDocument();
  expect(screen.getByRole("status")).toHaveTextContent("loading.app");
  resolveFactors({ mfa_keys: [] });
  expect(await screen.findByRole("textbox", { name: "auth.username" })).toBeInTheDocument();
});

it("offers TOTP during setup and requires saving first-enrollment recovery codes", async () => {
  const codes = Array.from({ length: 10 }, (_, i) => `01234567-89abcdef-01234567-89abcde${i}`);
  mockAPI.mockImplementation(async (path) => {
    if (path === "/api/auth/mfa/enroll")
      return {
        secret: "JBSWY3DPEHPK3PXP",
        otpauth_url: "otpauth://totp/Sweeparr:owner?secret=JBSWY3DPEHPK3PXP&issuer=Sweeparr",
      };
    if (path === "/api/auth/recovery-codes") return { remaining: 0, codes };
    return { ok: true };
  });
  const success = vi.fn();
  render(
    <AuthGate
      status={{ needs_setup: true, authenticated: false, mfa_pending: false, oidc_enabled: false, user: null }}
      onSuccess={success}
    />,
  );
  fireEvent.change(screen.getByLabelText("auth.admin_username"), { target: { value: "owner" } });
  fireEvent.change(screen.getByLabelText(/auth.password_min8/), { target: { value: "correct horse battery staple" } });
  fireEvent.click(screen.getByRole("button", { name: "auth.create_admin" }));
  expect(await screen.findByRole("heading", { name: "auth.setup_security_title" })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "security.passkey_register" })).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "security.mfa_setup_btn" }));
  fireEvent.change(await screen.findByLabelText("auth.mfa_code"), { target: { value: "123456" } });
  fireEvent.click(screen.getByRole("button", { name: "auth.verify_code" }));
  const dialog = await screen.findByRole("dialog", { name: "recovery.title" });
  expect(within(dialog).getByText(codes[0])).toBeInTheDocument();
  const finish = within(dialog).getByRole("button", { name: "confirm.confirm_btn" });
  expect(finish).toBeDisabled();
  expect(success).not.toHaveBeenCalled();
  fireEvent.click(within(dialog).getByRole("checkbox", { name: "recovery.saved" }));
  fireEvent.click(finish);
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "recovery.title" })).not.toBeInTheDocument());
});
