import { expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { SettingsView } from "../views/SettingsView";
import type { DisplayPreferences, ServerStatus, User } from "../types";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: { column?: string }) => (values?.column ? `${key} ${values.column}` : key),
    i18n: { resolvedLanguage: "en" },
  }),
  initReactI18next: { type: "3rdParty", init: () => {} },
}));
vi.mock("../api", async (original) => ({
  ...(await original<typeof import("../api")>()),
  api: vi.fn().mockResolvedValue({}),
}));
vi.mock("../components/SecurityVerification", () => ({
  useSecurityVerification: () => ({ verify: vi.fn().mockResolvedValue(true), dialog: null }),
}));

const defaultPrefs: DisplayPreferences = {
  number_locale: "en-US",
  datetime_locale: "de-DE",
  time_format: "24h",
  default_page_size: 50,
};

function renderSettings() {
  const status = {
    config: {
      library_priority: [],
      enabled_libraries: ["Movies", "Series"],
      library_capabilities: {},
      path_mappings: [],
    },
    libraries: [],
    available_libraries: [
      { title: "Movies", kind: "movie", total: 1 },
      { title: "Series", kind: "episode", total: 2 },
    ],
  } as unknown as ServerStatus;
  const view = (snapshot: ServerStatus) => (
    <SettingsView
      serverId="demo"
      category="scanner"
      status={snapshot}
      displayPrefs={defaultPrefs}
      isAdmin={false}
      canScan
      user={{ role: "operator" } as User}
      themeMode="dark"
      accentColor="amber"
      onThemeModeChange={vi.fn()}
      onAccentColorChange={vi.fn()}
      onDisplayPrefsSaved={vi.fn()}
      onDirtyChange={vi.fn()}
      onServersChanged={vi.fn()}
      toast={vi.fn()}
    />
  );
  const { rerender } = render(view(status));
  return () => rerender(view(structuredClone(status)));
}

it("preserves unsaved library changes across scanner status events", () => {
  const receiveStatus = renderSettings();
  const movies = screen.getByRole("checkbox", { name: "Movies" });
  fireEvent.click(movies);
  expect(movies).not.toBeChecked();
  receiveStatus();
  expect(screen.getByRole("checkbox", { name: "Movies" })).not.toBeChecked();
  expect(screen.getByRole("button", { name: "settings.save" })).toBeEnabled();
});

it("disables Save after a library order round trip from an implicit default order", () => {
  renderSettings();
  const save = screen.getByRole("button", { name: "settings.save" });
  expect(save).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "table.column_down Movies" }));
  expect(save).toBeEnabled();
  fireEvent.click(screen.getByRole("button", { name: "table.column_up Movies" }));
  expect(save).toBeDisabled();
});
