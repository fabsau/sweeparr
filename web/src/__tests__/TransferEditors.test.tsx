import { useState } from "react";
import { describe, it, expect, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { MappingEditor, TaskEditor } from "../components/TransferEditors";
import type { components } from "../generated/openapi";
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { resolvedLanguage: "en" } }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
type Mapping = components["schemas"]["TransferMapping"];
const initial: Mapping = {
  analysis_mode: "required",
  source: "/media",
  remote: "archive",
  destination: "Movies",
  verified_remote_mount: "",
  exclude: [],
  service_accounts: [],
  start_size_gib: 0,
  check_interval_minutes: 1,
  remove_empty_dir_depth: 0,
  unthrottled: false,
  rclone_options: {},
  error_rules: [],
  after_upload_task: "",
};
function MappingEditorHarness() {
  const [mappings, setMappings] = useState([initial]);
  return (
    <>
      <MappingEditor mappings={mappings} tasks={[]} disabled={false} onChange={setMappings} />
      <output>{JSON.stringify(mappings[0].service_accounts)}</output>
    </>
  );
}

describe("structured transfer editing", () => {
  it("preserves newlines during entry and stores all account names", () => {
    render(<MappingEditorHarness />);
    const accounts = screen.getByRole("textbox", { name: "transfers.accounts" });
    fireEvent.focus(accounts);
    fireEvent.change(accounts, { target: { value: "account-a\n" } });
    expect(accounts).toHaveValue("account-a\n");
    fireEvent.change(accounts, { target: { value: "account-a\naccount-b\n" } });
    fireEvent.blur(accounts);
    expect(screen.getByText('["account-a","account-b"]')).toBeInTheDocument();
  });
  it("starts new destructive sync tasks in dry-run mode with a deletion cap", () => {
    const onChange = vi.fn();
    render(<TaskEditor tasks={[]} disabled={false} onChange={onChange} />);
    fireEvent.click(screen.getByRole("button", { name: "transfers.add_task" }));
    expect(onChange.mock.calls[0][0][0]).toMatchObject({ dry_run: true, max_deletes: 100, every_minutes: 0 });
  });
});
