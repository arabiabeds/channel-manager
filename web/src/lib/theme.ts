import { useSyncExternalStore } from "react";

/** Light is "Gündüz", dark is "Gece". With no stored choice the OS preference decides. */
export type Mode = "light" | "dark";

/** Shared with public/theme-init.js, which applies the stored mode before first paint. */
export const MODE_KEY = "channel-manager.mode";

const DARK_QUERY = "(prefers-color-scheme: dark)";
const listeners = new Set<() => void>();

function isMode(value: unknown): value is Mode {
  return value === "light" || value === "dark";
}

// jsdom and very old browsers have no matchMedia.
function darkQuery(): MediaQueryList | null {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia(DARK_QUERY) : null;
}

/** The stored choice, or null when the user has not made one. */
export function storedMode(): Mode | null {
  try {
    const value = window.localStorage.getItem(MODE_KEY);
    return isMode(value) ? value : null;
  } catch {
    return null;
  }
}

/** The mode on screen: the explicit attribute when set, otherwise the OS preference. */
export function currentMode(): Mode {
  const explicit = document.documentElement.dataset.mode;
  if (isMode(explicit)) return explicit;
  return darkQuery()?.matches ? "dark" : "light";
}

/** Applies a stored choice. A fallback for theme-init.js; a no-op when nothing is stored. */
export function initMode(): void {
  const stored = storedMode();
  if (stored) document.documentElement.dataset.mode = stored;
}

/** Sets the mode on <html> and remembers it. */
export function setMode(mode: Mode): void {
  document.documentElement.dataset.mode = mode;
  try {
    window.localStorage.setItem(MODE_KEY, mode);
  } catch {
    // Storage blocked: the choice holds for this page only.
  }
  listeners.forEach((notify) => notify());
}

function subscribe(notify: () => void): () => void {
  listeners.add(notify);
  const query = darkQuery();
  query?.addEventListener?.("change", notify);
  return () => {
    listeners.delete(notify);
    query?.removeEventListener?.("change", notify);
  };
}

/** The mode on screen and its setter; every caller re-renders when either the choice or the OS preference changes. */
export function useMode(): { mode: Mode; setMode: (mode: Mode) => void } {
  const mode = useSyncExternalStore(subscribe, currentMode, () => "light" as Mode);
  return { mode, setMode };
}
