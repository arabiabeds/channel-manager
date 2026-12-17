import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api } from "../api/api";
import type { StopSaleDay } from "../api/types";
import { HotelSelect } from "../components/HotelSelect";
import { EmptyState, ErrorState, Loading, SkeletonRows } from "../components/states";
import { Button, Facts, Mono, PageHeader, Panel, Time, When } from "../components/ui";
import { addDays, formatCount, formatNight, isoDate } from "../lib/format";
import { useT, type Key, type Translator } from "../lib/i18n";
import { HotelChip, SaleClosedChip } from "../lib/status";
import { useUrlFilters } from "../lib/url";

const DAYS = 28;

type CellKind = "none" | "closed" | "closing" | "opening" | "reopened";

function cellKind(d: StopSaleDay | undefined): CellKind {
  if (!d) return "none";
  if (d.closed) return d.applied_closed === true ? "closed" : "closing";
  return d.applied_closed === false ? "reopened" : "opening";
}

const CELL_CLASS: Record<CellKind, string> = {
  none: "", closed: "ss-cell--closed", closing: "ss-cell--closing", opening: "ss-cell--opening", reopened: "ss-cell--reopened",
};
const CELL_KEY: Record<CellKind, Key> = {
  none: "ss.none", closed: "ss.closed", closing: "ss.closing", opening: "ss.opening", reopened: "ss.reopened",
};

const RELAY_OFF = "relay off";
const REFUSED_PREFIX = "source refused ";

/** A closure's reason in words; a code this screen does not know is shown raw. */
function reasonLabel(t: Translator, reason: string): string {
  if (reason.startsWith(REFUSED_PREFIX)) return t("ss.reasonRefused", { ref: reason.slice(REFUSED_PREFIX.length) });
  switch (reason) {
    case "relay off": return t("ss.reasonRelayOff");
    case "relay on": return t("ss.reasonRelayOn");
    case "availability 0": return t("ss.reasonAvailability0");
    case "availability": return t("ss.reasonAvailability");
    case "manual": return t("ss.reasonManual");
    default: return reason;
  }
}

function ReasonFact({ reason }: { reason: string }) {
  const t = useT();
  const label = reasonLabel(t, reason);
  return <span>{label}{label !== reason && <> <Mono title={reason} className="text-xs text-muted">{reason}</Mono></>}</span>;
}

const isRelayOff = (d: StopSaleDay | undefined) => d?.closed === true && d.reason === RELAY_OFF;

function WritesOffNote() {
  const t = useT();
  return <p className="note note--warn mb-4">{t("overview.stopSaleOff")}</p>;
}

export function StopSalePage() {
  const t = useT();
  const q = useQuery({ queryKey: ["stop-sale"], queryFn: api.stopSaleHotels, refetchInterval: 30_000 });
  const items = q.data?.items ?? [];
  return (
    <>
      <PageHeader title={t("nav.stopSale")} description={t("ss.description")} />
      {q.data && !q.data.stop_sale_writes && <WritesOffNote />}
      <section className="panel">
        {q.isError ? <div className="panel-inset pt-4"><ErrorState error={q.error} onRetry={() => void q.refetch()} /></div> : (
          <div className="tbl-wrap">
            <table className="tbl">
              <thead>
                <tr>
                  <th>{t("common.hotel")}</th><th>{t("hotel.relay")}</th><th className="num">{t("ss.closedAhead")}</th>
                  <th className="num">{t("ss.pending")}</th><th className="num">{t("ss.failing")}</th><th>{t("ss.lastChange")}</th>
                </tr>
              </thead>
              {q.isLoading ? <SkeletonRows cols={6} rows={3} /> : (
                <tbody>
                  {items.length === 0 ? (
                    <tr><td colSpan={6} className="blank"><EmptyState title={t("hotels.none")}>{t("hotels.noneText")}</EmptyState></td></tr>
                  ) : items.map((h) => (
                    <tr key={h.hotel_id}>
                      <td><Link className="link font-medium" to={`/stop-sale/${h.hotel_id}`}>{h.hotel_name}</Link></td>
                      <td><span className="inline-flex flex-wrap items-center gap-2"><HotelChip enabled={h.enabled} />{h.sale_closed && <SaleClosedChip />}</span></td>
                      <td className={`num ${h.closed_ahead > 0 ? "" : "text-muted"}`}>{formatCount(h.closed_ahead)}</td>
                      <td className={`num ${h.pending > 0 ? "text-warn" : "text-muted"}`}>{formatCount(h.pending)}</td>
                      <td className={`num ${h.failing > 0 ? "text-bad" : "text-muted"}`}>{formatCount(h.failing)}</td>
                      <td>{h.last_change ? <When iso={h.last_change} /> : <span className="text-muted">{t("ss.neverTouched")}</span>}</td>
                    </tr>
                  ))}
                </tbody>
              )}
            </table>
          </div>
        )}
      </section>
      <p className="mt-4 text-ink-2">{t("ss.readOnly")}</p>
    </>
  );
}

export function StopSaleGridPage() {
  const { hotel = "" } = useParams();
  const t = useT();
  const navigate = useNavigate();
  const f = useUrlFilters(["from"] as const);
  const today = isoDate(new Date());
  const from = /^\d{4}-\d{2}-\d{2}$/.test(f.values.from) ? f.values.from : today;
  const [selected, setSelected] = useState<{ room: string; night: string } | null>(null);
  const q = useQuery({
    queryKey: ["stop-sale", hotel, from], queryFn: () => api.stopSaleGrid(hotel, from, DAYS),
    placeholderData: keepPreviousData, refetchInterval: 30_000,
  });
  const g = q.data;
  const nights = Array.from({ length: DAYS }, (_, i) => addDays(from, i));
  const byKey = new Map((g?.days ?? []).map((d) => [`${d.room_code}|${d.night}`, d]));
  const sel = selected ? byKey.get(`${selected.room}|${selected.night}`) : undefined;
  const go = (next: string) => { setSelected(null); f.set("from", next === today ? "" : next); };

  return (
    <>
      <p className="mb-2"><Link className="link" to="/stop-sale">{t("ss.back")}</Link></p>
      <PageHeader title={g ? t("ss.gridTitle", { name: g.hotel_name }) : t("nav.stopSale")} description={t("ss.gridDescription")}
        actions={g ? <Link className="link" to={`/hotels/${g.hotel_id}`}>{t("ss.hotelLink")}</Link> : undefined} />
      {g && !g.stop_sale_writes && <WritesOffNote />}
      {g?.sale_closed && <p className="note note--bad mb-4">{t("ss.saleClosedNote")}</p>}
      <section className="panel">
        <div className="filters">
          <div className="filters__row filters__row--bare grid grid-cols-6 gap-x-4">
            <HotelSelect className="col-span-6 md:col-span-2" value={hotel} onChange={(v) => { setSelected(null); navigate(v ? `/stop-sale/${v}${f.values.from ? `?from=${f.values.from}` : ""}` : "/stop-sale"); }} />
            <div className="filters__actions filters__actions--inline col-span-6 md:col-span-4">
              <Button onClick={() => go(addDays(from, -DAYS))}>{t("ss.prev")}</Button>
              <Button onClick={() => go(today)} disabled={from === today}>{t("ss.today")}</Button>
              <Button onClick={() => go(addDays(from, DAYS))}>{t("ss.next")}</Button>
              <span className="self-center text-ink-2">{formatNight(from)} – {formatNight(addDays(from, DAYS - 1))}</span>
            </div>
          </div>
        </div>
        {q.isError ? <div className="panel-inset"><ErrorState error={q.error} onRetry={() => void q.refetch()} /></div>
          : !g ? <Loading />
            : g.rooms.length === 0 ? (
              <div className="border-t border-rule-2"><EmptyState title={t("ss.noRooms")}>{t("ss.noRoomsText")}</EmptyState></div>
            ) : (
              <>
                <div className="ss-wrap border-t border-rule-2 py-3">
                  <table className="ss">
                    <caption className="visually-hidden">{t("ss.caption", { name: g.hotel_name })}</caption>
                    <thead>
                      <tr>
                        <th scope="col" className="ss__room">{t("ss.room")}</th>
                        {nights.map((n, i) => {
                          const d = new Date(`${n}T00:00:00`);
                          const wd = d.getDay();
                          return (
                            <th key={n} scope="col" className="ss__night" data-weekend={wd === 5 || wd === 6 || undefined} data-today={n === today || undefined} title={formatNight(n)}>
                              <span className="ss__month">{i === 0 || d.getDate() === 1 ? d.toLocaleDateString(t.locale, { month: "short" }) : " "}</span>
                              {d.getDate()}
                              <span className="ss__month">{d.toLocaleDateString(t.locale, { weekday: "short" })}</span>
                            </th>
                          );
                        })}
                      </tr>
                    </thead>
                    <tbody>
                      {g.rooms.map((r) => (
                        <tr key={r.target_code}>
                          <th scope="row" className="ss__room">
                            <Mono>{r.target_code}</Mono>
                            <span className="block text-xs text-muted">{r.source_ref ? t("ss.sourceRoom", { ref: r.source_ref }) : t("ss.unmapped")}</span>
                          </th>
                          {nights.map((n) => {
                            const day = byKey.get(`${r.target_code}|${n}`);
                            const kind = cellKind(day);
                            const relayOff = isRelayOff(day);
                            const state = relayOff && day ? `${t(CELL_KEY[kind])} (${reasonLabel(t, day.reason)})` : t(CELL_KEY[kind]);
                            const isSel = selected?.room === r.target_code && selected.night === n;
                            return (
                              <td key={n}>
                                <button type="button" className={`ss-cell ${CELL_CLASS[kind]}${relayOff ? " ss-cell--relay-off" : ""}`} aria-pressed={isSel}
                                  aria-label={`${r.target_code}, ${formatNight(n)}: ${state}`} title={`${formatNight(n)}: ${state}`}
                                  onClick={() => setSelected(isSel ? null : { room: r.target_code, night: n })} />
                              </td>
                            );
                          })}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                <div className="ss-legend" aria-label={t("ss.legend")}>
                  {(["closed", "closing", "opening", "reopened", "none"] as CellKind[]).map((k) => (
                    <span key={k}><span className={`ss-cell ${CELL_CLASS[k]}`} aria-hidden="true" />{t(CELL_KEY[k])}</span>
                  ))}
                  <span><span className="ss-cell ss-cell--closed ss-cell--relay-off" aria-hidden="true" />{t("ss.relayOff")}</span>
                </div>
              </>
            )}
      </section>
      {selected && (
        <Panel className="mt-6" title={`${selected.room} · ${formatNight(selected.night)}`}>
          {sel ? (
            <Facts items={[
              [t("ss.state"), t(CELL_KEY[cellKind(sel)])],
              [t("ss.wanted"), t(sel.closed ? "ss.wantClosed" : "ss.wantOpen")],
              [t("ss.inJuniper"), t(sel.applied_closed === null ? "ss.juniperNothing" : sel.applied_closed ? "ss.juniperClosed" : "ss.juniperOpen")],
              [t("ss.reason"), <ReasonFact key="r" reason={sel.reason} />],
              [t("ss.changed"), <Time key="c" iso={sel.changed_at} />],
              [t("ss.attempts"), <Mono key="a">{sel.attempts}</Mono>],
              ...(sel.closed !== sel.applied_closed ? [[t("ss.nextAttempt"), <Time key="n" iso={sel.next_attempt_at} />] as [string, ReactNode]] : []),
            ]} />
          ) : <p className="text-ink-2">{t("ss.untouchedText")}</p>}
        </Panel>
      )}
    </>
  );
}
