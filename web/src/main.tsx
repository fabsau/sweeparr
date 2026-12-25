import { initializePWA } from "./pwa";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./i18n";
import { applyTheme, getStoredAccentColor, getStoredThemeMode } from "./utils/theme";
import { App } from "./App";
import "./styles.css";

initializePWA();

applyTheme(getStoredThemeMode(), getStoredAccentColor());

const root = document.getElementById("root");
if (!root) throw new Error("Missing #root mount element");
createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
