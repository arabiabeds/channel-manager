import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api } from "../api/api";
import type { InboundEvent } from "../api/types";
import { HotelSelect } from "../components/HotelSelect";
import { EmptyState, ErrorState, Pager, SkeletonRows } from "../components/states";
import { Button, Mono, PageHeader, SelectField, When } from "../components/ui";
import { formatBytes } from "../lib/format";
import { useT } from "../lib/i18n";
import { AppliedChip } from "../lib/status";
import { useInfo } from "../auth/AuthContext";
import { useUrlFilters } from "../lib/url";

export function eventPath(e: InboundEvent): string {
  return `/events/${encodeURIComponent(e.source)}/${e.sha256}`;
}

export function EventHotel({ e }: { e: InboundEvent }) {
  const t = useT();
  if (e.hotel_id) return <Link className="link clip" to={`/hotels/${e.hotel_id}`} title={e.hotel_name}>{e.hotel_name}</Link>;
  return <span className="text-ink-2" title={t("events.unknownHotelHelp")}>{t("events.unknownHotel", { ref: e.source_hotel_ref || "-" })}</span>;
}

export function EventsPage() {
  const t = useT();
  const info = useInfo();
  const f = useUrlFilters(["hotel", "applied", "type"] as const);
  const query = { ...f.values, page: f.page > 1 ? f.page : undefined };
  const list = useQuery({
    queryKey: ["events", query], queryFn: () => api.events(query),
    placeholderData: keepPreviousData, refetchInterval: 15_000,
  });
  const items = list.data?.items ?? [];

  return (
    <>
      <PageHeader title={t("nav.events")} description={t("events.description")} />
      {!info.hub_events && <p className="note note--warn mb-4">{t("overview.hubOff")}</p>}
      <section className="panel">
        <div className="filters" role="search" aria-label={t("events.filters")}>
          <div className="filters__row filters__row--bare grid grid-cols-6 gap-x-4">
            <HotelSelect className="col-span-6 md:col-span-2" value={f.values.hotel} onChange={(v) => f.set("hotel", v)} />
            <SelectField className="col-span-3 md:col-span-1" label={t("events.applied")} name="applied" value={f.values.applied} onChange={(e) => f.set("applied", e.target.value)}>
              <option value="">{t("common.all")}</option>
              <option value="no">{t("event.pending")}</option>
              <option value="yes">{t("event.applied")}</option>
            </SelectField>
            <SelectField className="col-span-3 md:col-span-1" label={t("events.type")} name="type" value={f.values.type} onChange={(e) => f.set("type", e.target.value)}>
              <option value="">{t("common.all")}</option>
              {(list.data?.data_types ?? []).map((d) => <option key={d} value={d}>{d}</option>)}
            </SelectField>
            {f.active && (
              <div className="filters__actions filters__actions--inline col-span-6 md:col-span-2">
                <Button variant="ghost" onClick={f.clear}>{t("common.clearFilters")}</Button>
              </div>
            )}
          </div>
        </div>
        {list.isError ? <div className="panel-inset"><ErrorState error={list.error} onRetry={() => void list.refetch()} /></div> : (
          <div className="tbl-wrap border-t border-rule-2">
            <table className="tbl tbl--dense">
              <thead>
                <tr>
                  <th>{t("events.received")}</th><th>{t("common.hotel")}</th><th>{t("events.type")}</th><th>{t("events.eventTime")}</th>
                  <th>{t("events.applied")}</th><th className="num">{t("events.size")}</th><th>{t("events.eventId")}</th>
                  <th className="act"><span className="visually-hidden">{t("common.details")}</span></th>
                </tr>
              </thead>
              {list.isLoading ? <SkeletonRows cols={8} /> : (
                <tbody>
                  {items.length === 0 ? (
                    <tr><td colSpan={8} className="blank">
                      {f.active
                        ? <EmptyState title={t("events.noMatch")} action={<Button size="sm" onClick={f.clear}>{t("common.clearFilters")}</Button>}>{t("events.noMatchText")}</EmptyState>
                        : <EmptyState title={t("events.none")}>{t("events.noneText")}</EmptyState>}
                    </td></tr>
                  ) : items.map((e) => (
                    <tr key={`${e.source}-${e.sha256}`}>
                      <td><When iso={e.received_at} /></td>
                      <td><EventHotel e={e} /></td>
                      <td><Mono className="text-xs">{e.data_type || "-"}</Mono></td>
                      <td><When iso={e.event_time} /></td>
                      <td className="nowrap"><AppliedChip appliedAt={e.applied_at} /></td>
                      <td className="num">{formatBytes(e.size)}</td>
                      <td><Mono className="clip text-xs" title={e.source_event_id}>{e.source_event_id}</Mono></td>
                      <td className="act"><Link className="link" to={eventPath(e)}>{t("common.details")}</Link></td>
                    </tr>
                  ))}
                </tbody>
              )}
            </table>
            <Pager page={f.page} hasMore={Boolean(list.data?.has_more)} onPage={f.setPage} />
          </div>
        )}
      </section>
    </>
  );
}
