import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api } from "../api/api";
import type { Overview } from "../api/types";
import { IncidentTable } from "../components/IncidentTable";
import { EmptyState, ErrorState } from "../components/states";
import { Button, PageHeader, Panel, Time } from "../components/ui";
import { formatCount, formatRelative, formatTime } from "../lib/format";
import { useT } from "../lib/i18n";

const REFRESH_MS = 15_000;

/** One figure linking to the list behind it. Zero is quiet; above zero it takes its state colour. */
function Reading({ label, value, text, tone, to, help }: {
  label: string; value?: number; text?: string; tone?: "bad" | "warn"; to: string; help?: string;
}) {
  const hot = (value ?? 0) > 0 && tone;
  const color = hot ? (tone === "bad" ? "text-bad" : "text-warn") : value === 0 ? "text-muted" : "text-ink";
  return (
    <li className="stats__cell">
      <Link to={to} className={`stat stat--lead ${hot && tone === "bad" ? "stat--bad" : ""}`} title={help}>
        <span className="stat__label">{label}</span>
        <span className={`stat__value reading ${color} ${text !== undefined ? "stat__value--text" : ""}`}>{text ?? formatCount(value)}</span>
      </Link>
    </li>
  );
}

function Readings({ o }: { o: Overview }) {
  const t = useT();
  return (
    <div className="readings">
      <div className="readings__groups">
        <section aria-labelledby="r-act">
          <h2 id="r-act" className="stats__title">{t("overview.needsAction")}</h2>
          <div className="stats__box">
            <ul className="stats__list">
              <Reading label={t("overview.blocked")} value={o.reservations_blocked} tone="bad" to="/reservations?state=blocked" help={t("overview.blockedHelp")} />
              <Reading label={t("overview.highIncidents")} value={o.incidents_open_high} tone="bad" to="/incidents?priority=high" />
              <Reading label={t("overview.openIncidents")} value={o.incidents_open} tone="warn" to="/incidents" />
              <Reading label={t("overview.waiting")} value={o.reservations_waiting} tone="warn" to="/reservations?state=waiting" help={t("overview.waitingHelp")} />
              <Reading label={t("overview.stopSalePending")} value={o.stop_sale_pending} tone="warn" to="/stop-sale" help={t("overview.stopSaleHelp")} />
            </ul>
          </div>
        </section>
        <section aria-labelledby="r-flow">
          <h2 id="r-flow" className="stats__title">{t("overview.flow")}</h2>
          <div className="stats__box">
            <ul className="stats__list stats__list--4">
              <Reading label={t("overview.hotelsOn")} text={`${formatCount(o.hotels_enabled)} / ${formatCount(o.hotels_total)}`} to="/hotels" />
              <Reading label={t("overview.eventsPending")} value={o.events_pending} tone="warn" to="/events?applied=no" help={t("overview.eventsHelp")} />
              <Reading label={t("overview.bookingFeed")} text={o.cursor_fetched_at ? formatRelative(o.cursor_fetched_at) : t("overview.feedNever")}
                to="/reservations" help={o.cursor_fetched_at ? `${formatTime(o.cursor_fetched_at)} · ${o.cursor_booking_code}` : undefined} />
              <Reading label={t("overview.oldestWaiting")} text={o.oldest_waiting_at ? formatRelative(o.oldest_waiting_at) : "-"}
                to="/reservations?state=waiting" help={o.oldest_waiting_at ? formatTime(o.oldest_waiting_at) : undefined} />
            </ul>
          </div>
        </section>
      </div>
    </div>
  );
}

export function OverviewPage() {
  const t = useT();
  const q = useQuery({ queryKey: ["overview"], queryFn: api.overview, refetchInterval: REFRESH_MS });
  const o = q.data;

  return (
    <>
      <PageHeader
        title={t("nav.overview")}
        description={t.rich("overview.description", {
          refresh: q.dataUpdatedAt ? <Time iso={new Date(q.dataUpdatedAt).toISOString()} /> : "-",
        })}
        actions={<Button size="sm" loading={q.isFetching && !q.isLoading} onClick={() => void q.refetch()}>{t("common.refresh")}</Button>}
      />
      {q.isError && !o ? (
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      ) : !o ? (
        <div className="skel h-40 w-full" aria-hidden="true" />
      ) : (
        <div className="grid gap-6">
          <Readings o={o} />

          {(!o.stop_sale_writes || !o.hub_events) && (
            <section className="note note--warn note--block" aria-labelledby="switches-h">
              <h2 id="switches-h">{t("overview.switchesTitle")}</h2>
              <ul className="mt-2 grid gap-1">
                {!o.stop_sale_writes && <li>{t("overview.stopSaleOff")}</li>}
                {!o.hub_events && <li>{t("overview.hubOff")}</li>}
              </ul>
            </section>
          )}

          <Panel title={t("overview.highTitle")} bodyClass=""
            actions={<Link className="link" to="/incidents">{t("overview.allIncidents")}</Link>}>
            <IncidentTable items={o.high_incidents}
              empty={<EmptyState title={t("overview.noHigh")}>{t("overview.noHighText")}</EmptyState>} />
          </Panel>
        </div>
      )}
    </>
  );
}
