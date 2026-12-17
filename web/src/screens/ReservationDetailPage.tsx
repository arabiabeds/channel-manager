import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../api/api";
import type { ReservationDetail, ResState } from "../api/types";
import { Dialog } from "../components/Dialog";
import { IncidentTable } from "../components/IncidentTable";
import { EmptyState, ErrorState, Loading, errorMessage } from "../components/states";
import { Button, Chip, Facts, Mono, PageHeader, Panel, Time } from "../components/ui";
import { useT, type Key } from "../lib/i18n";
import { HotelChip, ResStateChip } from "../lib/status";

const MEANS: Record<ResState, Key> = {
  sent: "res.means.sent", waiting: "res.means.waiting", blocked: "res.means.blocked", cancelled: "res.means.cancelled",
};

// The order a person reads a room in; the database returns the keys in its own order.
const FIELD_ORDER = ["room_code", "board_code", "check_in", "check_out", "guests", "holder", "net_cost", "cost_currency", "contract_id", "line_rooms"];
function fieldRank(path: string): number {
  const i = FIELD_ORDER.indexOf(path.split(".")[0]);
  return i < 0 ? FIELD_ORDER.length : i;
}

/** Leaves of a JSON value as dotted paths: holder.first, guests.0.age … */
function flatten(value: unknown, prefix = "", out: Map<string, string> = new Map()): Map<string, string> {
  if (value !== null && typeof value === "object") {
    const entries = Array.isArray(value) ? value.map((v, i) => [String(i), v] as const) : Object.entries(value);
    if (entries.length === 0) out.set(prefix, Array.isArray(value) ? "[]" : "{}");
    for (const [k, v] of entries) flatten(v, prefix ? `${prefix}.${k}` : k, out);
  } else if (prefix) {
    out.set(prefix, value === null || value === undefined ? "" : String(value));
  }
  return out;
}

function Comparison({ r }: { r: ReservationDetail }) {
  const t = useT();
  const desired = flatten(r.desired);
  const applied = r.applied ? flatten(r.applied) : new Map<string, string>();
  const keys = [...new Set([...desired.keys(), ...applied.keys()])].sort((a, b) => fieldRank(a) - fieldRank(b) || a.localeCompare(b, "en", { numeric: true }));
  const rows: [string, string, string][] = [
    [t("res.statusRow"), t(r.desired_status === "active" ? "res.active" : "res.cancelledWord"),
      r.applied_status ? t(r.applied_status === "active" ? "res.active" : "res.cancelledWord") : ""],
    ...keys.map((k) => [k, desired.get(k) ?? "", applied.get(k) ?? ""] as [string, string, string]),
  ];
  // Before anything was sent there is nothing to compare; a cancelled room keeps its last applied details,
  // so only the status must match then.
  const changed = (i: number, d: string, a: string) => Boolean(r.applied) && (i === 0 ? r.desired_status !== r.applied_status : r.desired_status === "active" && d !== a);
  const count = rows.filter(([, d, a], i) => changed(i, d, a)).length;
  return (
    <Panel title={t("res.compareTitle")} bodyClass=""
      actions={!r.applied ? <Chip tone="warn">{t("res.notSent")}</Chip>
        : count > 0 ? <Chip tone="warn">{t("res.differences", { count })}</Chip> : <Chip tone="ok">{t("res.same")}</Chip>}>
      {!r.applied && <p className="note m-4">{t("res.nothingApplied")}</p>}
      <div className="tbl-wrap">
        <table className="tbl tbl--dense diff">
          <thead><tr><th>{t("res.field")}</th><th>{t("res.desired")}</th><th>{t("res.applied")}</th></tr></thead>
          <tbody>
            {rows.map(([k, d, a], i) => (
              <tr key={k} data-changed={changed(i, d, a) || undefined}>
                <td className="nowrap"><Mono className="text-xs">{k}</Mono></td>
                <td className="diff__v">{d || <span className="text-muted">-</span>}</td>
                <td className="diff__v">{a || <span className="text-muted">-</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Panel>
  );
}

function RetryDialog({ r, open, onClose }: { r: ReservationDetail; open: boolean; onClose: () => void }) {
  const t = useT();
  const qc = useQueryClient();
  const m = useMutation({
    mutationFn: () => api.retryReservation(r.booking_code, r.seq),
    onSuccess: (next) => {
      qc.setQueryData(["reservation", r.booking_code, String(r.seq)], next);
      void qc.invalidateQueries();
      onClose();
    },
  });
  const close = () => { m.reset(); onClose(); };
  return (
    <Dialog open={open} onClose={close} dismissible={!m.isPending} title={t("res.retryTitle", { code: `${r.booking_code}-${r.seq}` })}
      footer={(
        <>
          <Button variant="ghost" onClick={close} disabled={m.isPending}>{t("common.cancel")}</Button>
          <Button variant="primary" loading={m.isPending} onClick={() => m.mutate()}>{t("res.retry")}</Button>
        </>
      )}>
      <div className="grid gap-3">
        <p>{t(r.hotel_enabled ? "res.retryText" : "res.retryHotelOff")}</p>
        {r.state === "blocked" && <p className="text-ink-2">{t("res.retryBlocked")}</p>}
        {m.isError && <p role="alert" className="note note--bad">{errorMessage(m.error)}</p>}
      </div>
    </Dialog>
  );
}

export function ReservationDetailPage() {
  const { code = "", seq = "" } = useParams();
  const t = useT();
  const [retrying, setRetrying] = useState(false);
  const q = useQuery({ queryKey: ["reservation", code, seq], queryFn: () => api.reservation(code, seq), refetchInterval: 15_000 });
  const r = q.data;

  if (q.isLoading) return <Loading />;
  if (!r) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;

  const delayed = r.state === "waiting" && new Date(r.next_attempt_at).getTime() > Date.now();
  const canRetry = r.state === "blocked" || delayed;

  return (
    <>
      <p className="mb-2"><Link className="link" to="/reservations">{t("res.back")}</Link></p>
      <PageHeader title={`${r.booking_code}-${r.seq}`}
        description={<span className="inline-flex flex-wrap items-center gap-2"><ResStateChip state={r.state} /><span>{t(MEANS[r.state])}</span></span>}
        actions={canRetry ? <Button variant="primary" onClick={() => setRetrying(true)}>{t("res.retry")}</Button> : undefined} />

      <div className="grid gap-6">
        {r.state === "blocked" && (
          <section className="note note--bad note--block" aria-labelledby="why-h">
            <h2 id="why-h" className="note__title">{t("res.blockedTitle")}</h2>
            <p className="mt-1">{r.blocked_reason}</p>
            <p className="mt-2 text-ink-2">{t("res.blockedHelp")}</p>
          </section>
        )}
        {r.state === "waiting" && !r.hotel_enabled && <p className="note note--warn">{t("res.waitingHotelOff")}</p>}
        {r.desired_status === "active" && (!r.room_mapped || !r.board_mapped) && (
          <p className="note note--warn">{t("res.unmapped", { room: r.room_mapped ? "" : r.room_code, board: r.board_mapped ? "" : r.board_code })}</p>
        )}

        <div className="grid gap-6 xl:grid-cols-[minmax(0,26rem)_minmax(0,1fr)]">
          <Panel title={t("res.status")}>
            <Facts items={([
              [t("common.hotel"), <span key="h" className="inline-flex flex-wrap items-center gap-2"><Link className="link" to={`/hotels/${r.hotel_id}`}>{r.hotel_name}</Link><HotelChip enabled={r.hotel_enabled} /></span>],
              [t("res.pmsRef"), r.source_ref ? <Mono key="s">{r.source_ref}</Mono> : <span key="s" className="text-muted">{t("res.noPmsRef")}</span>],
              [t("res.voucher"), <Mono key="v">{r.booking_code}-{r.seq}</Mono>],
              [t("res.attemptsLabel"), <Mono key="a">{r.attempts}</Mono>],
              [t("res.nextAttempt"), r.state === "waiting" ? <Time key="n" iso={r.next_attempt_at} /> : <span key="n" className="text-muted">-</span>],
              [t("res.changed"), <Time key="d" iso={r.desired_at} />],
              [t("res.created"), <Time key="c" iso={r.created_at} />],
              [t("res.line"), <Mono key="l">{r.line_id} · {r.room_index}</Mono>],
              ...(r.state !== "blocked" && r.blocked_reason ? [[t("res.earlierBlock"), <span key="b" className="text-ink-2">{r.blocked_reason}</span>]] : []),
            ] as [ReactNode, ReactNode][])} />
          </Panel>
          <Comparison r={r} />
        </div>

        <Panel title={t("res.incidents")} bodyClass="">
          <IncidentTable items={r.incidents} hideHotel
            empty={<EmptyState title={t("res.noIncidents")}>{t("res.noIncidentsText")}</EmptyState>} />
        </Panel>
      </div>
      <RetryDialog r={r} open={retrying} onClose={() => setRetrying(false)} />
    </>
  );
}
