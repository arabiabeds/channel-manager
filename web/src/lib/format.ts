// Display helpers. API times are RFC3339; the interface shows them in the browser's time zone,
// the exact value in the title attribute, and how long ago (or how soon) next to it.

import { localeOf } from "./i18n";

const pad = (n: number) => String(n).padStart(2, "0");

export function formatTime(iso: string | null | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

const STEPS: [Intl.RelativeTimeFormatUnit, number][] = [["day", 86400], ["hour", 3600], ["minute", 60], ["second", 1]];

/** "5 minutes ago", "in 2 hours", "now" in the current language. */
export function formatRelative(iso: string | null | undefined, now = Date.now()): string {
  if (!iso) return "";
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return "";
  const diff = Math.round((t - now) / 1000);
  const rtf = new Intl.RelativeTimeFormat(localeOf(), { numeric: "auto" });
  if (Math.abs(diff) < 45) return rtf.format(0, "second");
  for (const [unit, size] of STEPS) {
    if (Math.abs(diff) >= size) return rtf.format(Math.trunc(diff / size), unit);
  }
  return rtf.format(0, "second");
}

export function formatCount(n: number | null | undefined): string {
  if (n === null || n === undefined) return "";
  return new Intl.NumberFormat(localeOf()).format(n);
}

export function formatBytes(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MiB`;
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${n} B`;
}

/** A night (YYYY-MM-DD) as "Fri 19 Dec 2026" in the current language. */
export function formatNight(night: string): string {
  if (!night) return "";
  const d = new Date(`${night}T00:00:00`);
  if (Number.isNaN(d.getTime())) return night;
  return d.toLocaleDateString(localeOf(), { weekday: "short", day: "numeric", month: "short", year: "numeric" });
}

/** Local calendar date as YYYY-MM-DD. */
export function isoDate(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export function addDays(night: string, days: number): string {
  const d = new Date(`${night}T00:00:00`);
  d.setDate(d.getDate() + days);
  return isoDate(d);
}

/** JSON text indented for reading; anything that is not JSON is returned as is. */
export function prettyJson(text: string): { text: string; json: boolean } {
  try {
    return { text: JSON.stringify(JSON.parse(text), null, 2), json: true };
  } catch {
    return { text, json: false };
  }
}
