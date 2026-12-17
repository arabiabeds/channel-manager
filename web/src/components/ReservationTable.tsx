// Rooms of bookings as a table; used by the reservations screen and the hotel screen.
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Reservation } from "../api/types";
import { useT } from "../lib/i18n";
import { ResStateChip } from "../lib/status";
import { SkeletonRows } from "./states";
import { Chip, Mono, When } from "./ui";

export function ReservationTable({ items, loading, empty, hideHotel }: {
  items: Reservation[]; loading?: boolean; empty: ReactNode; hideHotel?: boolean;
}) {
  const t = useT();
  const cols = hideHotel ? 7 : 8;
  return (
    <div className="tbl-wrap">
      <table className="tbl tbl--dense">
        <thead>
          <tr>
            <th>{t("common.booking")}</th><th>{t("common.state")}</th>{!hideHotel && <th>{t("common.hotel")}</th>}
            <th>{t("res.stay")}</th><th>{t("res.roomBoard")}</th><th>{t("res.guest")}</th><th>{t("res.why")}</th><th>{t("res.changed")}</th>
          </tr>
        </thead>
        {loading ? <SkeletonRows cols={cols} /> : (
          <tbody>
            {items.length === 0 ? (
              <tr><td colSpan={cols} className="blank">{empty}</td></tr>
            ) : items.map((r) => (
              <tr key={`${r.booking_code}-${r.seq}`}>
                <td className="nowrap">
                  <Link className="link measured font-medium" to={`/reservations/${encodeURIComponent(r.booking_code)}/${r.seq}`}>{r.booking_code}-{r.seq}</Link>
                </td>
                <td className="nowrap">
                  <ResStateChip state={r.state} />
                  {r.state === "waiting" && !r.hotel_enabled && <div className="cell-sub text-warn">{t("res.hotelOff")}</div>}
                  {r.state === "waiting" && r.hotel_enabled && r.attempts > 0 && <div className="cell-sub text-ink-2">{t("res.attempts", { count: r.attempts })}</div>}
                </td>
                {!hideHotel && <td><Link className="link clip" to={`/hotels/${r.hotel_id}`} title={r.hotel_name}>{r.hotel_name}</Link></td>}
                <td className="nowrap"><Mono className="text-xs">{r.check_in}</Mono><div className="cell-sub measured text-ink-2">→ {r.check_out}</div></td>
                <td className="nowrap"><Mono className="text-xs">{r.room_code} / {r.board_code}</Mono></td>
                <td><span className="clip" title={r.guest}>{r.guest || "-"}</span></td>
                <td className="wrap">
                  {r.state === "blocked" ? <span className="text-bad">{r.blocked_reason}</span>
                    : r.desired_status === "cancelled" && r.state === "waiting" ? <Chip tone="quiet">{t("res.cancelPending")}</Chip>
                      : <span className="text-muted">-</span>}
                </td>
                <td><When iso={r.desired_at} /></td>
              </tr>
            ))}
          </tbody>
        )}
      </table>
    </div>
  );
}
