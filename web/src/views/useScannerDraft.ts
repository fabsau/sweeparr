import { useEffect, useRef, useState } from "react";
import type { ScannerConfig } from "../types";
import { comparableSettings } from "../utils/settings";

export function useScannerDraft(serverId: string, config: ScannerConfig | null, libraries: string[]) {
  const [saved, setSaved] = useState(config);
  const [cfg, setCfg] = useState(config);
  // Status events deserialize a fresh config on every scan. Only reset a draft
  // when the server or its persisted settings actually changed.
  const snapshot = useRef({ serverId, config });
  useEffect(() => {
    const previous = snapshot.current;
    if (previous.serverId === serverId && JSON.stringify(previous.config) === JSON.stringify(config)) return;
    snapshot.current = { serverId, config };
    setSaved(config);
    setCfg(config);
  }, [serverId, config]);

  const cfgDirty = Boolean(cfg && saved && comparableSettings(cfg, libraries) !== comparableSettings(saved, libraries));
  function updateCfg(updater: (prev: ScannerConfig) => ScannerConfig) {
    setCfg((prev) => (prev ? updater(prev) : prev));
  }
  function markSaved(next: ScannerConfig) {
    setSaved(next);
    setCfg(next);
  }
  return { cfg, cfgDirty, updateCfg, markSaved };
}
