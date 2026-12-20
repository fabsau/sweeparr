import { useEffect, useState } from "react";

type Preference<T> = T extends string
  ? string
  : T extends number
    ? number
    : string[];

// Session-local filters survive navigation without becoming deployment settings.
export function useTablePreference<T extends string | number | string[]>(
  key: string,
  initial: T,
  override = false,
) {
  const storageKey = `sweeparr.table.${key}`;
  const [value, setValue] = useState<Preference<T>>(() => {
    if (override) return initial as unknown as Preference<T>;
    try {
      const saved: unknown = JSON.parse(
        sessionStorage.getItem(storageKey) || "null",
      );
      if (Array.isArray(initial))
        return Array.isArray(saved) &&
          saved.every((item) => typeof item === "string")
          ? (saved as Preference<T>)
          : (initial as unknown as Preference<T>);
      if (
        typeof saved === typeof initial &&
        (typeof saved !== "number" || (Number.isFinite(saved) && saved > 0))
      )
        return saved as Preference<T>;
    } catch {
      /* Storage is optional. */
    }
    return initial as unknown as Preference<T>;
  });
  useEffect(() => {
    try {
      sessionStorage.setItem(storageKey, JSON.stringify(value));
    } catch {
      /* Storage is optional. */
    }
  }, [storageKey, value]);
  return [value, setValue] as const;
}
