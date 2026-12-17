import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api } from "../api/api";
import { EmptyState, ErrorState, SkeletonRows } from "../components/states";
import { Button, Chip, Mono, PageHeader, TextField } from "../components/ui";
import { formatCount } from "../lib/format";
import { useT } from "../lib/i18n";
import { HotelChip, SaleClosedChip } from "../lib/status";
import { useUrlFilters } from "../lib/url";

const quiet = (n: number) => (n > 0 ? "" : "text-muted");

export function HotelsPage() {
  const t = useT();
  const f = useUrlFilters(["q"] as const);
  const q = useQuery({ queryKey: ["hotels"], queryFn: api.hotels, refetchInterval: 30_000 });
  const needle = f.values.q.trim().toLowerCase();
  const items = (q.data?.items ?? []).filter((h) => !needle
    || [h.name, h.source_hotel_ref, h.target_hotel_code, String(h.id)].some((v) => v.toLowerCase().includes(needle)));

  return (
    <>
      <PageHeader title={t("nav.hotels")} description={t("hotels.description")} />
      <section className="panel">
        <div className="filters">
          <div className="grid max-w-[28rem]">
            <TextField label={t("hotels.search")} type="search" name="q" value={f.values.q} help={t("hotels.searchHelp")}
              onChange={(e) => f.set("q", e.target.value)} />
          </div>
        </div>
        {q.isError ? <div className="panel-inset"><ErrorState error={q.error} onRetry={() => void q.refetch()} /></div> : (
          <div className="tbl-wrap border-t border-rule-2">
            <table className="tbl">
              <thead>
                <tr>
                  <th>{t("common.hotel")}</th><th>{t("hotel.relay")}</th><th>{t("hotel.credentials")}</th><th>{t("hotel.sourceRef")}</th><th>{t("hotel.jpCode")}</th>
                  <th className="num">{t("res.blocked")}</th><th className="num">{t("res.waiting")}</th><th className="num">{t("hotel.openIncidents")}</th>
                </tr>
              </thead>
              {q.isLoading ? <SkeletonRows cols={8} rows={3} /> : (
                <tbody>
                  {items.length === 0 ? (
                    <tr><td colSpan={8} className="blank">
                      {needle
                        ? <EmptyState title={t("hotels.noMatch")} action={<Button size="sm" onClick={f.clear}>{t("common.clearFilters")}</Button>}>{t("hotels.noMatchText")}</EmptyState>
                        : <EmptyState title={t("hotels.none")}>{t("hotels.noneText")}</EmptyState>}
                    </td></tr>
                  ) : items.map((h) => (
                    <tr key={h.id}>
                      <td><Link className="link font-medium" to={`/hotels/${h.id}`}>{h.name}</Link></td>
                      <td><span className="inline-flex flex-wrap items-center gap-2"><HotelChip enabled={h.enabled} />{h.sale_closed && <SaleClosedChip />}</span></td>
                      <td>{h.credentials_present ? <Chip tone="ok">{t("common.yes")}</Chip> : <Chip tone="warn">{t("common.no")}</Chip>}</td>
                      <td><Mono>{h.source} {h.source_hotel_ref}</Mono></td>
                      <td><Mono>{h.target_hotel_code}</Mono></td>
                      <td className={`num ${h.blocked > 0 ? "text-bad" : "text-muted"}`}>
                        {h.blocked > 0 ? <Link className="link text-bad" to={`/reservations?state=blocked&hotel=${h.id}`}>{formatCount(h.blocked)}</Link> : 0}
                      </td>
                      <td className={`num ${h.waiting > 0 ? "text-warn" : "text-muted"}`}>
                        {h.waiting > 0 ? <Link className="link text-warn" to={`/reservations?state=waiting&hotel=${h.id}`}>{formatCount(h.waiting)}</Link> : 0}
                      </td>
                      <td className={`num ${quiet(h.open_incidents)}`}>
                        {h.open_incidents > 0 ? <Link className="link" to={`/incidents?hotel=${h.id}`}>{formatCount(h.open_incidents)}</Link> : 0}
                      </td>
                    </tr>
                  ))}
                </tbody>
              )}
            </table>
          </div>
        )}
      </section>
    </>
  );
}
