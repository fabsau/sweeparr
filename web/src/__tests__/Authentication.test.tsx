import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { AccountView } from "../views/AccountView";
import { AuthenticationPolicyPanel } from "../components/AuthenticationPolicyPanel";
import { AuthGate } from "../components/AuthGate";
import { LocaleFormatProvider } from "../utils/format";
import { api } from "../api";
import type { AuthenticationPolicy, User } from "../types";

vi.mock("../api", () => ({api: vi.fn()}));
vi.mock("@simplewebauthn/browser", () => ({startAuthentication: vi.fn(), startRegistration: vi.fn()}));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({t: (key: string) => key, i18n: {resolvedLanguage: "en"}}),
  initReactI18next: {type: "3rdParty", init: () => {}},
}));
const user: User = {id:"owner",username:"owner",email:"owner@example.test",display_name:"Owner",role:"admin",totp_enabled:false,has_password:true,passkey_count:0,created_at:0};
const policy: AuthenticationPolicy = {password_login_enabled:true,allow_direct_passkey:true,passkey_require_mfa:false,require_mfa:false,require_passkey:false,oidc_require_mfa:false,oidc_require_passkey:false};
const mockAPI = vi.mocked(api);
function renderAccount() {
 return render(<LocaleFormatProvider><AccountView user={user} authenticationPolicy={policy} onUserRefresh={vi.fn()} toast={vi.fn()} /></LocaleFormatProvider>);
}
beforeEach(() => {
 vi.clearAllMocks();
 window.history.replaceState({},"","/");
 mockAPI.mockImplementation(async (path) => {
  if (path === "/api/auth/mfa") return {mfa_keys: []};
  if (path === "/api/auth/passkeys") return {passkeys: []};
  if (path === "/api/admin/authentication-policy") return policy;
  return {ok: true};
 });
});
describe("Account authentication", () => {
 it("shows identity first and opens password changes explicitly, without account-level sign-in switches", async () => {
  renderAccount();
  expect(screen.getByRole("textbox",{name:"account.email"})).toHaveValue("owner@example.test");
  expect(screen.getByRole("textbox",{name:"auth.username"})).toHaveValue("owner");
  expect(screen.getByRole("textbox",{name:"auth.username"})).toHaveAttribute("readonly");
  expect(screen.queryByText("account.email_help")).not.toBeInTheDocument();
  expect(screen.queryByText("account.global_policy_help")).not.toBeInTheDocument();
  expect(screen.queryByLabelText("security.new_pw")).not.toBeInTheDocument();
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", {name:"account.change_password"}));
  const dialog = screen.getByRole("dialog", {name:"account.change_password"});
  fireEvent.change(within(dialog).getByLabelText("security.new_pw"), {target:{value:"a secure new passphrase"}});
  fireEvent.change(within(dialog).getByLabelText("auth.confirm_pw"), {target:{value:"different"}});
  fireEvent.click(within(dialog).getByRole("button", {name:"security.update_pw"}));
  expect(await screen.findByRole("alert")).toHaveTextContent("auth.pw_mismatch");
  expect(mockAPI).not.toHaveBeenCalledWith("/api/auth/password", expect.anything(), expect.anything());
 });
 it("saves editable profile fields while keeping username fixed", async () => {
  renderAccount();
  fireEvent.change(screen.getByLabelText("auth.display_name"), {target:{value:"Updated Name"}});
  fireEvent.change(screen.getByRole("textbox",{name:"account.email"}), {target:{value:"updated@example.test"}});
  fireEvent.click(screen.getByRole("button", {name:"account.save_profile"}));
  await waitFor(()=>expect(mockAPI).toHaveBeenCalledWith("/api/auth/profile","PATCH",{display_name:"Updated Name",email:"updated@example.test"}));
  expect(screen.getByRole("textbox",{name:"auth.username"})).toHaveValue("owner");
 });
 it("shows account linking and verifies identity before starting the provider flow",async()=>{
  render(<LocaleFormatProvider><AccountView user={user} oidcEnabled authenticationPolicy={policy} onUserRefresh={vi.fn()} toast={vi.fn()} /></LocaleFormatProvider>);
  const link=screen.getByRole("button",{name:"account.oidc_link_btn"});
  expect(link).toBeEnabled();fireEvent.click(link);
  expect(await screen.findByRole("dialog",{name:"auth.verify_identity"})).toBeInTheDocument();
 });
 it("keeps profile guidance in the shared tooltip",async()=>{
  renderAccount();
  expect(screen.queryByText("account.email_help")).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button",{name:"account.email: account.email_help"}));
  expect(await screen.findByText("account.email_help")).toBeInTheDocument();
 });
 it("shows an error when the SSO provider rejects sign-in",async()=>{
  window.history.replaceState({},"","/?auth_error=1");
  render(<AuthGate status={{needs_setup:false,authenticated:false,mfa_pending:false,oidc_enabled:true,user:null,authentication_policy:policy}} onSuccess={vi.fn()} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("auth.sso_failed");
  expect(window.location.search).toBe("");
 });
 it("verifies identity before adding an authenticator", async () => {
  renderAccount();
  fireEvent.click(screen.getByRole("button", {name:"security.mfa_setup_btn"}));
  const verification = await screen.findByRole("dialog", {name:"auth.verify_identity"});
  expect(mockAPI).not.toHaveBeenCalledWith("/api/auth/mfa/enroll", "POST");
  fireEvent.change(within(verification).getByLabelText("security.current_pw"), {target:{value:"old password"}});
  fireEvent.click(within(verification).getByRole("button", {name:"confirm.confirm_btn"}));
  await waitFor(() => expect(mockAPI).toHaveBeenCalledWith("/api/auth/reauth", "POST", expect.objectContaining({password:"old password"})));
  await waitFor(() => expect(mockAPI).toHaveBeenCalledWith("/api/auth/mfa/enroll", "POST"));
 });
 it("allows policy requirements to be configured before enrollment and verifies policy saves", async () => {
  render(<AuthenticationPolicyPanel user={user} demoMode={false} onDirtyChange={vi.fn()} toast={vi.fn()} />);
  const required = await screen.findByRole("checkbox", {name:"access.policy_totp"});
  expect(screen.queryByText("access.policy_enrollment_help")).not.toBeInTheDocument();
  expect(screen.queryByText("access.policy_password_help")).not.toBeInTheDocument();
  expect(required).toBeEnabled();
  expect(screen.getByRole("checkbox", {name:"security.direct_passkey"})).toBeChecked();
  fireEvent.click(required);
  fireEvent.click(screen.getByRole("button", {name:"settings.save"}));
  expect(await screen.findByRole("dialog", {name:"auth.verify_identity"})).toBeInTheDocument();
  expect(mockAPI.mock.calls.some(([,method]) => method === "PUT")).toBe(false);
 });
 it("offers only enabled primary methods on the sign-in screen", () => {
  Object.defineProperty(window,"isSecureContext",{value:true,configurable:true});
  Object.defineProperty(window,"PublicKeyCredential",{value:class {},configurable:true});
  render(<AuthGate status={{needs_setup:false,authenticated:false,mfa_pending:false,oidc_enabled:true,user:null,authentication_policy:{...policy,password_login_enabled:false}}} onSuccess={vi.fn()} />);
  expect(screen.queryByLabelText("auth.password")).not.toBeInTheDocument();
  expect(screen.getByRole("button", {name:"auth.signin_passkey"})).toBeInTheDocument();
  expect(screen.getByRole("link", {name:"auth.signin_oidc"})).toBeInTheDocument();
 });
});
