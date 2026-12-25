import type { ArrItem } from "../../types";

export type ArrTab = "missing" | "upgrades" | "cleaner" | "history";

export function formatArrTitle(it: ArrItem): string {
  if (it.kind === "episode" && it.grandparent_title) {
    const s = String(it.parent_index).padStart(2, "0");
    const e = String(it.item_index).padStart(2, "0");
    return `${it.grandparent_title} — S${s}E${e} · ${it.title}`;
  }
  return it.year ? `${it.title} (${it.year})` : it.title;
}

export function itemKeyOf(it: { instance_name: string; kind: string; external_id: number }): string {
  return `${it.instance_name}\x00${it.kind}\x00${it.external_id}`;
}

export function parseItemKey(key: string): { instance_name: string; kind: string; external_id: number } {
  const [instance_name, kind, ext] = key.split("\x00");
  return { instance_name, kind, external_id: Number(ext) };
}

export function formatDurationShort(sec: number): string {
  if (!sec || sec <= 0) return "—";
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  return `${Math.max(1, m)}m`;
}
