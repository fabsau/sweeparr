import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { InstallApp } from "../components/InstallApp";
import { getPWAState, promptInstallation } from "../pwa";
vi.mock("../pwa", () => ({ getPWAState: vi.fn(), subscribePWA: () => () => {}, promptInstallation: vi.fn() }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(getPWAState).mockReturnValue({
    standalone: false,
    canInstall: false,
    installed: false,
    failed: false,
    busy: false,
  });
});
describe("installation guidance", () => {
  it("offers manual platform guidance without automatically prompting", () => {
    render(<InstallApp />);
    fireEvent.click(screen.getByRole("button", { name: "pwa.title" }));
    const dialog = screen.getByRole("dialog", { name: "pwa.title" });
    expect(within(dialog).getByText("pwa.android")).toBeInTheDocument();
    expect(within(dialog).getByText("pwa.ios")).toBeInTheDocument();
    expect(within(dialog).getByText("pwa.computer")).toBeInTheDocument();
    expect(promptInstallation).not.toHaveBeenCalled();
  });
  it("uses the native prompt only after pressing its install action", () => {
    vi.mocked(getPWAState).mockReturnValue({
      standalone: false,
      canInstall: true,
      installed: false,
      failed: false,
      busy: false,
    });
    render(<InstallApp />);
    fireEvent.click(screen.getByRole("button", { name: "pwa.title" }));
    fireEvent.click(screen.getByRole("button", { name: "pwa.install" }));
    expect(promptInstallation).toHaveBeenCalledTimes(1);
  });
  it("does not offer installation inside a standalone app window", () => {
    vi.mocked(getPWAState).mockReturnValue({
      standalone: true,
      canInstall: false,
      installed: false,
      failed: false,
      busy: false,
    });
    render(<InstallApp />);
    expect(screen.queryByRole("button", { name: "pwa.title" })).not.toBeInTheDocument();
  });
});
