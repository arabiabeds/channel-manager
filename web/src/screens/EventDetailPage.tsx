import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import { api } from "../api/api";
import { ErrorState, Loading } from "../components/states";
import { Facts, Mono, PageHeader, Panel, Time } from "../components/ui";
import { formatBytes, prettyJson } from "../lib/format";
import { useT } from "../lib/i18n";
import { AppliedChip } from "../lib/status";
import { EventHotel } from "./EventsPage";

export function EventDetailPage() {
  const { source = "", sha = "" } = useParams();
  const t = useT();
  const q = useQuery({ queryKey: ["event", source, sha], queryFn: () => api.event(source, sha) });
  const e = q.data;

  if (q.isLoading) return <Loading />;
  if (!e) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const body = prettyJson(e.body ?? "");

  return (
    <>
      <p className="mb-2"><Link className="link" to="/events">{t("events.back")}</Link></p>
      <PageHeader title={e.data_type || t("events.untyped")}
        description={<span className="inline-flex flex-wrap items-center gap-2"><AppliedChip appliedAt={e.applied_at} />
          <span>{t(e.applied_at ? "events.appliedMeans" : "events.pendingMeans")}</span></span>} />
      <div className="grid gap-6">
        <Panel title={t("events.summary")}>
          <Facts items={[
            [t("common.hotel"), <EventHotel key="h" e={e} />],
            [t("events.source"), <Mono key="s">{e.source}</Mono>],
            [t("events.eventId"), <Mono key="i">{e.source_event_id}</Mono>],
            [t("events.hubEventId"), <Mono key="hub">{e.hub_event_id || "-"}</Mono>],
            [t("events.eventTime"), <Time key="et" iso={e.event_time} />],
            [t("events.received"), <Time key="r" iso={e.received_at} />],
            [t("events.appliedAt"), <Time key="a" iso={e.applied_at} />],
            [t("events.size"), <Mono key="z">{formatBytes(e.size)}</Mono>],
            [t("events.sha"), <Mono key="sha" className="text-xs">{e.sha256}</Mono>],
          ]} />
        </Panel>
        <Panel title={t(body.json ? "events.body" : "events.bodyRaw")}>
          <pre className="code" tabIndex={0} aria-label={t("events.body")}>{body.text}</pre>
        </Panel>
      </div>
    </>
  );
}
