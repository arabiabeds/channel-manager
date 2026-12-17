import { createContext, Fragment, useContext, useEffect, useMemo, useSyncExternalStore, type ReactNode } from "react";
import { en, tr, type Key, type Message } from "./messages";

export type { Key } from "./messages";

/** Turkish is the default; the browser language is never consulted. */
export type Lang = "tr" | "en";

export const LANG_KEY = "channel-manager.lang";
export const LANGS: Lang[] = ["tr", "en"];

const DICTS: Record<Lang, Record<Key, Message>> = { tr, en };
const LOCALES: Record<Lang, string> = { tr: "tr-TR", en: "en-US" };

/** A message that is rendered later, in whatever language is current then (validation errors kept in state). */
export interface Msg { key: Key; vars?: Vars }
export type Vars = Record<string, string | number | Msg>;

export const msg = (key: Key, vars?: Vars): Msg => ({ key, vars });

function isLang(value: unknown): value is Lang {
  return value === "tr" || value === "en";
}

function storedLang(): Lang | null {
  try {
    const value = window.localStorage.getItem(LANG_KEY);
    return isLang(value) ? value : null;
  } catch {
    return null;
  }
}

let current: Lang = storedLang() ?? "tr";
const listeners = new Set<() => void>();

/** The language helpers outside React use (label maps, units, number formatting). */
export function getLang(): Lang {
  return current;
}

export function localeOf(lang: Lang = current): string {
  return LOCALES[lang];
}

function syncDocument(lang: Lang) {
  if (typeof document === "undefined") return;
  document.documentElement.lang = lang;
  document.querySelector('meta[name="description"]')?.setAttribute("content", translate("doc.description", undefined, lang));
}

/** Re-reads the stored choice (main.tsx calls it once; tests call it after stubbing storage). */
export function initLang(): void {
  current = storedLang() ?? "tr";
  syncDocument(current);
  listeners.forEach((notify) => notify());
}

/** Sets the language, remembers it, and re-renders every screen through the provider. */
export function setLang(lang: Lang): void {
  current = lang;
  try {
    window.localStorage.setItem(LANG_KEY, lang);
  } catch {
    // Storage blocked: the choice holds for this page only.
  }
  syncDocument(lang);
  listeners.forEach((notify) => notify());
}

function subscribe(notify: () => void): () => void {
  listeners.add(notify);
  return () => { listeners.delete(notify); };
}

function pick(message: Message, vars?: Record<string, unknown>): string {
  if (typeof message === "string") return message;
  // count may arrive already formatted ("1", "1.234"); only exactly one takes the singular.
  return vars?.count === 1 || vars?.count === "1" ? message.one : message.other;
}

function resolve(value: unknown, lang: Lang): string {
  if (value !== null && typeof value === "object" && "key" in value) {
    const m = value as Msg;
    return translate(m.key, m.vars, lang);
  }
  return String(value);
}

/** Plain-text lookup with `{name}` interpolation. Falls back to Turkish, then to the key. */
export function translate(key: Key, vars?: Vars, lang: Lang = current): string {
  const message = DICTS[lang][key] ?? tr[key] ?? key;
  const text = pick(message, vars);
  if (!vars) return text;
  return text.replace(/\{(\w+)\}/g, (all, name: string) => (name in vars ? resolve(vars[name], lang) : all));
}

/** Like translate, but a value may be an element (a <Mono>, a <Time>, a <strong>). */
function translateRich(key: Key, vars: Record<string, ReactNode>, lang: Lang): ReactNode {
  const text = pick(DICTS[lang][key] ?? tr[key] ?? key, vars);
  const parts = text.split(/\{(\w+)\}/g);
  return parts.map((part, i) => (i % 2 === 1
    ? <Fragment key={i}>{part in vars ? vars[part] : `{${part}}`}</Fragment>
    : part));
}

export interface Translator {
  (key: Key, vars?: Vars): string;
  /** Interpolates elements; returns nodes, not a string. */
  rich(key: Key, vars: Record<string, ReactNode>): ReactNode;
  /** Renders a stored message (or passes a server string through). */
  m(value: string | Msg | null | undefined): string | undefined;
  lang: Lang;
  locale: string;
}

function makeTranslator(lang: Lang): Translator {
  const t = ((key: Key, vars?: Vars) => translate(key, vars, lang)) as Translator;
  t.rich = (key, vars) => translateRich(key, vars, lang);
  t.m = (value) => (value === null || value === undefined ? undefined : typeof value === "string" ? value : translate(value.key, value.vars, lang));
  t.lang = lang;
  t.locale = LOCALES[lang];
  return t;
}

const TRANSLATORS: Record<Lang, Translator> = { tr: makeTranslator("tr"), en: makeTranslator("en") };

const LangContext = createContext<Lang | null>(null);

/** Holds the chosen language for the tree; switching re-renders every consumer of useT() at once. */
export function I18nProvider({ children }: { children: ReactNode }) {
  const lang = useSyncExternalStore(subscribe, getLang, () => "tr" as Lang);
  useEffect(() => { syncDocument(lang); }, [lang]);
  return <LangContext.Provider value={lang}>{children}</LangContext.Provider>;
}

/** The translator for the current language. Without a provider it is Turkish. */
export function useT(): Translator {
  const lang = useContext(LangContext) ?? "tr";
  return TRANSLATORS[lang];
}

/** The language on screen and its setter. */
export function useLang(): { lang: Lang; setLang: (lang: Lang) => void } {
  const lang = useContext(LangContext) ?? "tr";
  return useMemo(() => ({ lang, setLang }), [lang]);
}
