import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useEffect, useState, type FormEvent } from "react";
import { api } from "../api/api";
import { RES_STATES, type ResState } from "../api/types";
import { HotelSelect } from "../components/HotelSelect";
import { ReservationTable } from "../components/ReservationTable";
import { EmptyState, ErrorState, Pager } from "../components/states";
import { Button, PageHeader, TextField } from "../components/ui";
import { useT, type Key } from "../lib/i18n";
import { resStateKey } from "../lib/status";
import { useUrlFilters } from "../lib/url";

const EMPTY_KEY: Record<ResState | "", [Key, Key]> = {
  "": ["res.noneTitle", "res.noneText"],
  blocked: ["res.noBlockedTitle", "res.noBlockedText"],
  waiting: ["res.noWaitingTitle", "res.noWaitingText"],
  sent: ["res.noSentTitle", "res.noSentText"],
  cancelled: ["res.noCancelledTitle", "res.noCancelledText"],
};

export function ReservationsPage() {
  const t = useT();
  const f = useUrlFilters(["state", "hotel", "q"] as const);
  const [code, setCode] = useState(f.values.q);
  useEffect(() => { setCode(f.values.q); }, [f.values.q]);
  const query = { ...f.values, page: f.page > 1 ? f.page : undefined };
  const list = useQuery({
    queryKey: ["reservations", query], queryFn: () => api.reservations(query),
    placeholderData: keepPreviousData, refetchInterval: 30_000,
  });
  const state = (RES_STATES as string[]).includes(f.values.state) ? (f.values.state as ResState) : "";
  const narrowed = Boolean(f.values.hotel || f.values.q);
  const [emptyTitle, emptyText] = EMPTY_KEY[state];

  function search(e: FormEvent) {
    e.preventDefault();
    f.set("q", code.trim());
  }

  return (
    <>
      <PageHeader title={t("nav.reservations")} description={t("res.description")} />
      <section className="panel">
        <div className="tabbar">
          <div className="tabs" role="tablist" aria-label={t("common.state")}>
            {(["", ...RES_STATES] as (ResState | "")[]).map((s) => (
              <button key={s || "all"} type="button" role="tab" className="tab" aria-selected={state === s} onClick={() => f.set("state", s)}>
                {s ? t(resStateKey(s)) : t("common.all")}
              </button>
            ))}
          </div>
        </div>
        <form onSubmit={search} className="filters" aria-label={t("res.filters")}>
          <div className="filters__row filters__row--bare grid grid-cols-6 gap-x-4">
            <HotelSelect className="col-span-6 md:col-span-2" value={f.values.hotel} onChange={(v) => f.set("hotel", v)} />
            <TextField className="col-span-6 md:col-span-2" label={t("res.code")} name="q" mono value={code} onChange={(e) => setCode(e.target.value)} />
            <div className="filters__actions col-span-6 md:col-span-2 filters__actions--inline">
              <Button type="submit">{t("common.search")}</Button>
              {f.active && <Button variant="ghost" onClick={f.clear}>{t("common.clearFilters")}</Button>}
            </div>
          </div>
        </form>
        {list.isError ? <div className="panel-inset"><ErrorState error={list.error} onRetry={() => void list.refetch()} /></div> : (
          <div className="border-t border-rule-2">
            <ReservationTable items={list.data?.items ?? []} loading={list.isLoading}
              empty={narrowed
                ? <EmptyState title={t("res.noMatch")} action={<Button size="sm" onClick={f.clear}>{t("common.clearFilters")}</Button>}>{t("res.noMatchText")}</EmptyState>
                : <EmptyState title={t(emptyTitle)}>{t(emptyText)}</EmptyState>} />
            <Pager page={f.page} hasMore={Boolean(list.data?.has_more)} onPage={f.setPage} />
          </div>
        )}
      </section>
    </>
  );
}
