// Channel Manager's own frame: a lagoon top bar (mark, name, mode, language, sign out, then the six destinations
// as tabs) over a full-width page. Push Hub is the indigo left rail; this layout is deliberately not that.
import { useEffect, useState, type ReactNode } from "react";
import { NavLink, useLocation } from "react-router-dom";
import { useAuth, useInfo } from "../auth/AuthContext";
import { useT, type Key, type Translator } from "../lib/i18n";
import { useDocumentTitle } from "../lib/title";
import { LangToggle } from "./LangToggle";
import { Mark } from "./Mark";
import { ModeToggle } from "./ModeToggle";
import { Button } from "./ui";

interface NavItem { to: string; label: Key; end?: boolean }

const GROUPS: { id: string; label: Key; items: NavItem[] }[] = [
  {
    id: "nav-watch", label: "nav.groupWatch", items: [
      { to: "/", label: "nav.overview", end: true },
      { to: "/reservations", label: "nav.reservations" },
      { to: "/incidents", label: "nav.incidents" },
    ],
  },
  {
    id: "nav-hotels", label: "nav.groupHotels", items: [
      { to: "/hotels", label: "nav.hotels" },
      { to: "/stop-sale", label: "nav.stopSale" },
      { to: "/events", label: "nav.events" },
    ],
  },
];

const SECTIONS: Record<string, Key> = {
  "": "nav.overview",
  reservations: "nav.reservations",
  incidents: "nav.incidents",
  hotels: "nav.hotels",
  "stop-sale": "nav.stopSale",
  events: "nav.events",
};

/** The screen's name for the tab title, from the path: the section, then the record a detail screen shows. */
function screenTitle(pathname: string, t: Translator): string[] {
  const [section = "", ...rest] = pathname.replace(/^\/+|\/+$/g, "").split("/");
  const key = SECTIONS[section];
  if (!key || (section === "" && rest.length > 0)) return [t("app.notFound")];
  if (rest.length === 0) return [t(key)];
  let parts: string[];
  try { parts = rest.map(decodeURIComponent); } catch { parts = rest; }
  // An event is named by its source and the first characters of its hash.
  const record = section === "events" ? `${parts[0]} ${(parts[1] ?? "").slice(0, 10)}` : parts.join("/");
  return [t(key), record];
}

export function Shell({ children }: { children: ReactNode }) {
  const info = useInfo();
  const { logout } = useAuth();
  const [menuOpen, setMenuOpen] = useState(false);
  const location = useLocation();
  const t = useT();
  useEffect(() => { setMenuOpen(false); }, [location.pathname]);
  useDocumentTitle(screenTitle(location.pathname, t));

  return (
    <div className="shell">
      <a href="#main" className="btn btn--sm skip">{t("shell.skip")}</a>
      <header className="bar">
        <div className="bar__inner">
          <div className="bar__top">
            <NavLink to="/" className="bar__brand" aria-label={t("shell.brand")}>
              <Mark size={30} />
              <span className="bar__name">Channel Manager</span>
            </NavLink>
            <button type="button" className="btn btn--sm bar__menu" aria-expanded={menuOpen} aria-controls="bar-tools"
              onClick={() => setMenuOpen((v) => !v)}>
              {t("shell.menu")}
            </button>
            <div id="bar-tools" className={`bar__tools ${menuOpen ? "bar__tools--open" : ""}`}>
              <ModeToggle />
              <LangToggle />
              {info.version && <p className="bar__meta">{t("shell.version")} <span className="measured">{info.version}</span></p>}
              <Button size="sm" onClick={() => void logout()}>{t("shell.logout")}</Button>
            </div>
          </div>
          <nav className="bar__nav" aria-label={t("nav.main")}>
            {GROUPS.map((g) => (
              <div key={g.id} className="bar__group">
                <p id={g.id} className="visually-hidden">{t(g.label)}</p>
                <ul className="bar__list" aria-labelledby={g.id}>
                  {g.items.map((n) => (
                    <li key={n.to}>
                      <NavLink to={n.to} end={n.end} className="bar-link">{t(n.label)}</NavLink>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </nav>
        </div>
      </header>
      <main id="main" className="shell__main">
        <div className="shell__inner">{children}</div>
      </main>
    </div>
  );
}
