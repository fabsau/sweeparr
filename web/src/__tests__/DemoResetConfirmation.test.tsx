import { fireEvent, render, screen, within, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { DemoResetButton } from "../components/DemoResetButton";
import { api } from "../api";
vi.mock("../api", () => ({ api: vi.fn() }));
vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key, i18n: { resolvedLanguage: "en" } }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
describe("demo reset confirmation", () => {
  it.each([false, true])("confirms reset before changing state (login=%s)", async (login) => {
    vi.mocked(api).mockReset().mockRejectedValue(new Error("unavailable"));
    render(<DemoResetButton login={login} />);
    fireEvent.click(screen.getByRole("button", { name: login ? "auth.demo_reset_login" : "auth.demo_reset_now" }));
    const popup = screen.getByRole("alertdialog", { name: "auth.demo_reset_login" });
    expect(api).not.toHaveBeenCalled();
    fireEvent.click(within(popup).getByRole("button", { name: "common.cancel" }));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(api).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: login ? "auth.demo_reset_login" : "auth.demo_reset_now" }));
    fireEvent.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "auth.demo_reset_login" }));
    await waitFor(() => expect(api).toHaveBeenCalledWith("/api/demo/reset", "POST", {}));
    expect(await screen.findByRole("alert")).toHaveTextContent("auth.demo_reset_failed");
  });
});
