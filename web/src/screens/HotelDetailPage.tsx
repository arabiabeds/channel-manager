import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../api/api";
import type { CodeMap, HotelDetail } from "../api/types";
import { useInfo } from "../auth/AuthContext";
import { Dialog } from "../components/Dialog";
import { IncidentTable } from "../components/IncidentTable";
import { ReservationTable } from "../components/ReservationTable";
import { EmptyState, ErrorState, Loading, errorMessage } from "../components/states";
import { Button, Chip, Facts, Mono, PageHeader, Panel, Switch, Time } from "../components/ui";
import { formatCount } from "../lib/format";
import { useT } from "../lib/i18n";
import { HotelChip, SaleClosedChip } from "../lib/status";

function settingValue(v: unknown): string {
  return typeof v === "string" ? v : JSON.stringify(v);
}

function Settings({ value }: { value: Record<string, unknown> }) {
  const t = useT();
  const entries = Object.entries(value ?? {});
  if (entries.length === 0) return <p className="text-muted">{t("hotel.noSettings")}</p>;
  return <Facts items={entries.map(([k, v]) => [<Mono key={k}>{k}</Mono>, <Mono key={k}>{settingValue(v)}</Mono>])} />;
}

function MapTable({ title, rows, targetLabel, sourceLabel, emptyText }: {
  title: string; rows: CodeMap[]; targetLabel: string; sourceLabel: string; emptyText: string;
}) {
  const t = useT();
  return (
    <Panel title={title} bodyClass="tbl-wrap">
      <table className="tbl tbl--dense">
        <thead><tr><th>{targetLabel}</th><th>{sourceLabel}</th></tr></thead>
        <tbody>
          {rows.length === 0
            ? <tr><td colSpan={2} className="blank"><EmptyState title={t("hotel.noMaps")}>{emptyText}</EmptyState></td></tr>
            : rows.map((m) => <tr key={m.target_code}><td><Mono>{m.target_code}</Mono></td><td><Mono>{m.source_ref}</Mono></td></tr>)}
        </tbody>
      </table>
    </Panel>
  );
}

function SwitchDialog({ hotel, open, onClose }: { hotel: HotelDetail; open: boolean; onClose: () => void }) {
  const t = useT();
  const qc = useQueryClient();
  const info = useInfo();
  const turningOn = !hotel.enabled;
  // Every opening starts with the closure ticked; the state is put back whenever the dialog ends.
  const [closeSale, setCloseSale] = useState(true);
  const finish = () => { setCloseSale(true); onClose(); };
  const m = useMutation({
    mutationFn: () => api.setHotelEnabled(hotel.id, turningOn ? { enabled: true } : { enabled: false, close_sale: closeSale }),
    onSuccess: (h) => {
      qc.setQueryData(["hotel", String(hotel.id)], h);
      void qc.invalidateQueries();
      finish();
    },
  });
  const close = () => { m.reset(); finish(); };
  return (
    <Dialog open={open} onClose={close} dismissible={!m.isPending}
      title={t(turningOn ? "hotel.onTitle" : "hotel.offTitle", { name: hotel.name })}
      footer={(
        <>
          <Button variant="ghost" onClick={close} disabled={m.isPending}>{t("common.cancel")}</Button>
          <Button variant={turningOn ? "primary" : "danger"} loading={m.isPending} onClick={() => m.mutate()}>
            {t(turningOn ? "hotel.onConfirm" : "hotel.offConfirm")}
          </Button>
        </>
      )}>
      <div className="grid gap-3">
        {turningOn ? (
          <>
            <p className="note note--warn"><strong>{t("hotel.onLive")}</strong></p>
            <p>{hotel.waiting > 0 ? t("hotel.onText", { count: hotel.waiting }) : t("hotel.onTextNone")}</p>
            {!hotel.credentials_present && <p className="text-warn">{t("hotel.onNoCredentials")}</p>}
            {hotel.sale_closed && <p>{t("hotel.onReopenSale")}</p>}
          </>
        ) : (
          <>
            <p>{t("hotel.offText")}</p>
            <label className="flex items-start gap-2">
              <input type="checkbox" checked={closeSale} disabled={m.isPending} onChange={(e) => setCloseSale(e.target.checked)} />
              <span className="font-medium">{t("hotel.closeSale")}</span>
            </label>
            {closeSale ? (
              <>
                <p>{hotel.rooms.length > 0 ? t("hotel.closeSaleRooms", { count: hotel.rooms.length }) : t("hotel.closeSaleNoRooms")}</p>
                {!info.stop_sale_writes && <p className="text-warn">{t("hotel.closeSaleWritesOff")}</p>}
              </>
            ) : <p className="note note--warn">{t("hotel.keepSaleOpen")}</p>}
          </>
        )}
        {m.isError && <p role="alert" className="note note--bad">{errorMessage(m.error)}</p>}
      </div>
    </Dialog>
  );
}

export function HotelDetailPage() {
  const { id = "" } = useParams();
  const t = useT();
  const [switching, setSwitching] = useState(false);
  const q = useQuery({ queryKey: ["hotel", id], queryFn: () => api.hotel(id), refetchInterval: 30_000 });
  const h = q.data;

  if (q.isLoading) return <Loading />;
  if (!h) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;

  return (
    <>
      <p className="mb-2"><Link className="link" to="/hotels">{t("hotel.back")}</Link></p>
      <PageHeader title={h.name}
        description={<span className="inline-flex flex-wrap items-center gap-2"><HotelChip enabled={h.enabled} />{h.sale_closed && <SaleClosedChip />}
          <span>{t(h.enabled ? "hotel.onMeans" : "hotel.offMeans")}</span></span>}
        actions={<Switch label={t("hotel.relaySwitch")} checked={h.enabled} onChange={() => setSwitching(true)} />} />

      <div className="grid gap-6">
        {!h.credentials_present && (
          <p className="note note--warn">{t("hotel.noCredentialsNote")}</p>
        )}
        {h.sale_closed && (
          <p className="note note--warn">
            {t("hotel.saleClosedNote")} <Link className="link" to={`/stop-sale/${h.id}`}>{t("hotel.stopSaleLink")}</Link>
          </p>
        )}
        {!h.enabled && !h.sale_closed && h.rooms.length > 0 && (
          <p className="note note--bad">{t("hotel.relayOffSaleOpen")}</p>
        )}
        <div className="grid gap-6 xl:grid-cols-2">
          <Panel title={t("hotel.identity")}>
            <Facts items={[
              [t("hotel.id"), <Mono key="id">{h.id}</Mono>],
              [t("hotel.source"), <Mono key="s">{h.source}</Mono>],
              [t("hotel.sourceRef"), <Mono key="r">{h.source_hotel_ref}</Mono>],
              [t("hotel.jpCode"), <Mono key="j">{h.target_hotel_code}</Mono>],
              [t("hotel.credentials"), h.credentials_present ? <Chip tone="ok">{t("hotel.credentialsYes")}</Chip> : <Chip tone="warn">{t("hotel.credentialsNo")}</Chip>],
              [t("hotel.created"), <Time key="c" iso={h.created_at} />],
            ]} />
          </Panel>
          <Panel title={t("hotel.settings")}>
            <h3 className="mb-2">{t("hotel.sourceSettings")}</h3>
            <Settings value={h.source_settings} />
            <h3 className="mb-2 mt-4">{t("hotel.targetSettings")}</h3>
            <Settings value={h.target_settings} />
          </Panel>
        </div>

        <div className="grid gap-6 xl:grid-cols-2">
          <MapTable title={t("hotel.rooms")} rows={h.rooms} targetLabel={t("hotel.jpRoom")} sourceLabel={t("hotel.sourceRoom")} emptyText={t("hotel.noRoomsText")} />
          <MapTable title={t("hotel.boards")} rows={h.boards} targetLabel={t("hotel.jpBoard")} sourceLabel={t("hotel.sourceRate")} emptyText={t("hotel.noBoardsText")} />
        </div>
        <p className="text-ink-2">{t("hotel.mapsReadOnly")}</p>

        <Panel title={t("hotel.openIncidents")} bodyClass="">
          <IncidentTable items={h.incidents} hideHotel
            empty={<EmptyState title={t("hotel.noIncidents")}>{t("hotel.noIncidentsText")}</EmptyState>} />
        </Panel>

        <Panel title={t("hotel.recent")} bodyClass=""
          actions={(
            <>
              {h.blocked > 0 && <Link className="link text-bad" to={`/reservations?state=blocked&hotel=${h.id}`}>{t("hotel.blockedLink", { count: formatCount(h.blocked) })}</Link>}
              {h.waiting > 0 && <Link className="link" to={`/reservations?state=waiting&hotel=${h.id}`}>{t("hotel.waitingLink", { count: formatCount(h.waiting) })}</Link>}
              <Link className="link" to={`/reservations?hotel=${h.id}`}>{t("hotel.allReservations")}</Link>
              <Link className="link" to={`/stop-sale/${h.id}`}>{t("hotel.stopSaleLink")}</Link>
            </>
          )}>
          <ReservationTable items={h.reservations} hideHotel
            empty={<EmptyState title={t("hotel.noReservations")}>{t("hotel.noReservationsText")}</EmptyState>} />
        </Panel>
      </div>
      <SwitchDialog hotel={h} open={switching} onClose={() => setSwitching(false)} />
    </>
  );
}
