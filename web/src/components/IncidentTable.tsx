// Incidents as a table with the resolve action; used by the overview, hotel, reservation and incidents screens.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { api } from "../api/api";
import type { Incident } from "../api/types";
import { formatCount } from "../lib/format";
import { useT } from "../lib/i18n";
import { KindLabel, PriorityChip } from "../lib/status";
import { Dialog } from "./Dialog";
import { errorMessage } from "./states";
import { Button, Chip, Mono, When } from "./ui";

export function IncidentTable({ items, empty, hideHotel }: { items: Incident[]; empty: ReactNode; hideHotel?: boolean }) {
  const t = useT();
  const [resolving, setResolving] = useState<Incident | null>(null);
  const cols = hideHotel ? 7 : 8;
  return (
    <>
      <div className="tbl-wrap">
        <table className="tbl tbl--dense">
          <thead>
            <tr>
              <th>{t("incident.priority")}</th><th>{t("incident.kind")}</th>{!hideHotel && <th>{t("common.hotel")}</th>}
              <th>{t("common.booking")}</th><th>{t("incident.detail")}</th><th>{t("incident.lastSeen")}</th>
              <th className="num">{t("incident.count")}</th><th className="act"><span className="visually-hidden">{t("common.actions")}</span></th>
            </tr>
          </thead>
          <tbody>
            {items.length === 0 ? (
              <tr><td colSpan={cols} className="blank">{empty}</td></tr>
            ) : items.map((i) => (
              <tr key={i.id}>
                <td><PriorityChip priority={i.priority} /></td>
                <td className="nowrap"><KindLabel kind={i.kind} /></td>
                {!hideHotel && (
                  <td>{i.hotel_id ? <Link className="link clip" to={`/hotels/${i.hotel_id}`} title={i.hotel_name}>{i.hotel_name}</Link> : <span className="text-muted">-</span>}</td>
                )}
                <td className="nowrap">
                  {i.booking_code
                    ? (i.seq > 0
                      ? <Link className="link measured" to={`/reservations/${encodeURIComponent(i.booking_code)}/${i.seq}`}>{i.booking_code}-{i.seq}</Link>
                      : <Mono>{i.booking_code}</Mono>)
                    : <span className="text-muted">-</span>}
                </td>
                <td className="wrap">{i.detail}</td>
                <td><When iso={i.last_at} /></td>
                <td className="num">{formatCount(i.count)}</td>
                <td className="act">
                  {i.resolved_at
                    ? <Chip tone="quiet" title={i.resolved_at}>{t("incident.resolved")}</Chip>
                    : <Button size="sm" onClick={() => setResolving(i)}>{t("incident.resolve")}</Button>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <ResolveDialog incident={resolving} onClose={() => setResolving(null)} />
    </>
  );
}

function ResolveDialog({ incident, onClose }: { incident: Incident | null; onClose: () => void }) {
  const t = useT();
  const qc = useQueryClient();
  const m = useMutation({
    mutationFn: (id: number) => api.resolveIncident(id),
    onSuccess: () => {
      void qc.invalidateQueries();
      onClose();
    },
  });
  const close = () => { m.reset(); onClose(); };
  return (
    <Dialog open={incident !== null} onClose={close} title={t("incident.resolveTitle")} dismissible={!m.isPending}
      footer={(
        <>
          <Button variant="ghost" onClick={close} disabled={m.isPending}>{t("common.cancel")}</Button>
          <Button variant="primary" loading={m.isPending} onClick={() => incident && m.mutate(incident.id)}>{t("incident.resolveConfirm")}</Button>
        </>
      )}>
      {incident && (
        <div className="grid gap-3">
          <p><KindLabel kind={incident.kind} />{incident.hotel_name ? ` · ${incident.hotel_name}` : ""}</p>
          <p className="text-ink-2">{incident.detail}</p>
          <p>{t(incident.kind === "relay_blocked" ? "incident.resolveBlockedText" : "incident.resolveText")}</p>
          {m.isError && <p role="alert" className="note note--bad">{errorMessage(m.error)}</p>}
        </div>
      )}
    </Dialog>
  );
}
