import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { VersionStatus } from "../components/VersionStatus";
import { api } from "../api";
import type { VersionInfo } from "../types";

vi.mock("../api", () => ({ api: vi.fn() }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { resolvedLanguage: "en" } }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
const info = {
  current_version: "0.9.4-dev.1",
  latest_version: "0.9.3",
  update_check_enabled: true,
  update_check_verified: true,
} as VersionInfo;
beforeEach(() => {
  localStorage.clear();
  vi.clearAllMocks();
  vi.mocked(api).mockImplementation(async (path) => [
    {
      version: path.includes("nightly") ? "0.9.4-nightly.1" : path.includes("dev") ? "0.9.4-dev.1" : "0.9.3",
      changelog: "Sample notes",
    },
  ]);
});

describe("release-note channels", () => {
  it("defaults to Stable and saves independently selected preview channels", async () => {
    const view = render(<VersionStatus info={info} showText canManage demo={false} onUpdate={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "updates.title" }));
    await waitFor(() => expect(api).toHaveBeenCalledWith("/api/admin/update-check/history?channel=stable"));
    const menu = screen.getByRole("group", { name: /updates.channels/ });
    expect(within(menu).getByRole("checkbox", { name: "updates.stable_badge" })).toBeChecked();
    expect(within(menu).getByRole("checkbox", { name: "updates.nightly_badge" })).not.toBeChecked();
    expect(within(menu).getByRole("checkbox", { name: "updates.dev_badge" })).not.toBeChecked();
    fireEvent.click(within(menu).getByRole("checkbox", { name: "updates.nightly_badge" }));
    await waitFor(() => expect(api).toHaveBeenCalledWith("/api/admin/update-check/history?channel=nightly"));
    expect(localStorage.getItem("sweeparr.release-note-channels")).toBe('["stable","nightly"]');
    expect(api).not.toHaveBeenCalledWith(expect.anything(), "PUT", expect.anything());
    fireEvent.click(within(menu).getByRole("checkbox", { name: "updates.nightly_badge" }));
    fireEvent.click(within(menu).getByRole("checkbox", { name: "updates.nightly_badge" }));
    await waitFor(() =>
      expect(vi.mocked(api).mock.calls.filter(([path]) => path.includes("channel=nightly"))).toHaveLength(1),
    );
    view.unmount();
    render(<VersionStatus info={info} showText canManage demo={false} onUpdate={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "updates.title" }));
    expect(screen.getByRole("checkbox", { name: "updates.stable_badge" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "updates.nightly_badge" })).toBeChecked();
    expect(await screen.findByText("Sample notes")).toBeInTheDocument();
  });
  it("shows no unselected release when every channel is cleared", async () => {
    localStorage.setItem("sweeparr.release-note-channels", "[]");
    render(<VersionStatus info={info} showText canManage demo={false} onUpdate={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "updates.title" }));
    expect(await screen.findByText("updates.no_channels")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "updates.github" })).not.toBeInTheDocument();
    expect(api).not.toHaveBeenCalled();
  });
});
