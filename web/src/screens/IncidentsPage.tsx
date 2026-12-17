import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api } from "../api/api";
import { HotelSelect } from "../components/HotelSelect";
import { IncidentTable } from "../components/IncidentTable";
import { EmptyState, ErrorState, Loading, Pager } from "../components/states";
import { Button, PageHeader, SelectField } from "../components/ui";
import { useT } from "../lib/i18n";
import { useUrlFilters } from "../lib/url";

export function IncidentsPage() {
  const t = useT();
  const f = useUrlFilters(["status", "priority", "hotel"] as const);
  const resolved = f.values.status === "resolved";
  const query = { ...f.values, page: f.page > 1 ? f.page : undefined };
  const list = useQuery({
    queryKey: ["incidents", query], queryFn: () => api.incidents(query),
    placeholderData: keepPreviousData, refetchInterval: 30_000,
  });
  const narrowed = Boolean(f.values.priority || f.values.hotel);

  return (
    <>
      <PageHeader title={t("nav.incidents")} description={t("incidents.description")} />
      <section className="panel">
        <div className="tabbar">
          <div className="tabs" role="tablist" aria-label={t("common.state")}>
            <button type="button" role="tab" className="tab" aria-selected={!resolved} onClick={() => f.set("status", "")}>{t("incidents.open")}</button>
            <button type="button" role="tab" className="tab" aria-selected={resolved} onClick={() => f.set("status", "resolved")}>{t("incidents.resolved")}</button>
          </div>
        </div>
        <div className="filters" role="search" aria-label={t("incidents.filters")}>
          <div className="filters__row filters__row--bare grid grid-cols-6 gap-x-4">
            <SelectField className="col-span-6 md:col-span-2" label={t("incident.priority")} name="priority" value={f.values.priority}
              onChange={(e) => f.set("priority", e.target.value)}>
              <option value="">{t("common.all")}</option>
              <option value="high">{t("incident.high")}</option>
              <option value="normal">{t("incident.normal")}</option>
            </SelectField>
            <HotelSelect className="col-span-6 md:col-span-2" value={f.values.hotel} onChange={(v) => f.set("hotel", v)} />
            {narrowed && (
              <div className="filters__actions filters__actions--inline col-span-6 md:col-span-2">
                <Button variant="ghost" onClick={() => f.update({ priority: "", hotel: "" })}>{t("common.clearFilters")}</Button>
              </div>
            )}
          </div>
        </div>
        <div className="border-t border-rule-2">
          {list.isError ? <div className="panel-inset pt-4"><ErrorState error={list.error} onRetry={() => void list.refetch()} /></div>
            : list.isLoading ? <Loading />
              : (
                <>
                  <IncidentTable items={list.data?.items ?? []}
                    empty={narrowed
                      ? <EmptyState title={t("incidents.noMatch")}>{t("incidents.noMatchText")}</EmptyState>
                      : resolved
                        ? <EmptyState title={t("incidents.noResolved")}>{t("incidents.noResolvedText")}</EmptyState>
                        : <EmptyState title={t("incidents.noOpen")}>{t("incidents.noOpenText")}</EmptyState>} />
                  <Pager page={f.page} hasMore={Boolean(list.data?.has_more)} onPage={f.setPage} />
                </>
              )}
        </div>
      </section>
    </>
  );
}
