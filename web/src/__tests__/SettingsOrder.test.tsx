import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { SettingsView } from "../views/SettingsView";
import type { ServerStatus, User } from "../types";

vi.mock("react-i18next", () => ({useTranslation: () => ({t: (key: string, values?: {column?: string}) => values?.column ? `${key} ${values.column}` : key, i18n: {resolvedLanguage:"en"}}), initReactI18next:{type:"3rdParty",init:()=>{}}}));
vi.mock("../api", async (original) => ({...await original<typeof import("../api")>(), api: vi.fn().mockResolvedValue({})}));
it("disables Save after a library order round trip from an implicit default order", () => {
 const status = {config:{library_priority:[],enabled_libraries:["Movies","Series"],library_capabilities:{},path_mappings:[],arr_path_mappings:[]},libraries:[{title:"Movies",kind:"movie",total:1},{title:"Series",kind:"episode",total:2}]} as unknown as ServerStatus;
 render(<SettingsView serverId="demo" category="servers" servers={[]} status={status} isAdmin={false} canScan user={{role:"operator"} as User} themeMode="dark" accentColor="amber" onThemeModeChange={vi.fn()} onAccentColorChange={vi.fn()} onDirtyChange={vi.fn()} onSelectServer={vi.fn()} onServersChanged={vi.fn()} onOpenSync={vi.fn()} toast={vi.fn()} />);
 const save = screen.getByRole("button",{name:"settings.save"});
 expect(save).toBeDisabled();
 fireEvent.click(screen.getByRole("button",{name:"table.column_down Movies"}));
 expect(save).toBeEnabled();
 fireEvent.click(screen.getByRole("button",{name:"table.column_up Movies"}));
 expect(save).toBeDisabled();
});
