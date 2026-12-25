import type { ScannerConfig } from "../types";

export function libraryOrder(priority: string[], names: string[]) {
  return [...names].sort((a, b) => {
    const rank = (name: string) => (priority.includes(name) ? priority.indexOf(name) : priority.length);
    return rank(a) - rank(b);
  });
}

function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (value && typeof value === "object")
    return Object.fromEntries(
      Object.entries(value)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([key, child]) => [key, canonical(child)]),
    );
  return value;
}

export function comparableSettings(config: ScannerConfig, libraries: string[]) {
  const { theme: _theme, accent_color: _accent, ...rest } = config;
  return JSON.stringify(
    canonical({
      ...rest,
      library_priority: libraryOrder(rest.library_priority, libraries),
      enabled_libraries: [...rest.enabled_libraries].sort(),
      best_effort: Object.fromEntries(
        Object.entries(rest.best_effort || {})
          .filter(([, caps]) => caps.length)
          .map(([library, caps]) => [library, [...caps].sort()]),
      ),
      library_capabilities: Object.fromEntries(
        Object.entries(rest.library_capabilities || {}).map(([library, caps]) => [library, [...caps].sort()]),
      ),
      path_mappings: (rest.path_mappings || []).map(({ remote, local }) => ({ remote, local })),
    }),
  );
}
