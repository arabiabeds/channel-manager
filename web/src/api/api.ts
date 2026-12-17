// Every call the screens make. One function per endpoint of internal/admin.
import { request, withQuery, type Query } from "./client";
import type {
  EventPage, HotelDetail, Hotel, InboundEvent, Incident, Info, ListPage, Overview, Reservation, ReservationDetail,
  StopSaleGrid, StopSaleHotel,
} from "./types";

const enc = encodeURIComponent;

export const api = {
  login: (password: string) => request<Info>("POST", "/login", { password }, { quiet401: true }),
  logout: () => request<void>("POST", "/logout"),
  session: () => request<Info>("GET", "/session", undefined, { quiet401: true }),
  overview: () => request<Overview>("GET", "/overview"),

  hotels: () => request<{ items: Hotel[] }>("GET", "/hotels"),
  hotel: (id: string) => request<HotelDetail>("GET", `/hotels/${enc(id)}`),
  /** Switching off must say whether to close sale in Juniper; switching on must not (the API rejects it). */
  setHotelEnabled: (id: number, body: { enabled: true } | { enabled: false; close_sale: boolean }) =>
    request<HotelDetail>("POST", `/hotels/${id}/enabled`, body),

  reservations: (q: Query) => request<ListPage<Reservation>>("GET", withQuery("/reservations", q)),
  reservation: (code: string, seq: string) => request<ReservationDetail>("GET", `/reservations/${enc(code)}/${enc(seq)}`),
  retryReservation: (code: string, seq: number) => request<ReservationDetail>("POST", `/reservations/${enc(code)}/${seq}/retry`, {}),

  incidents: (q: Query) => request<ListPage<Incident>>("GET", withQuery("/incidents", q)),
  resolveIncident: (id: number) => request<void>("POST", `/incidents/${id}/resolve`, {}),

  events: (q: Query) => request<EventPage>("GET", withQuery("/events", q)),
  event: (source: string, sha: string) => request<InboundEvent>("GET", `/events/${enc(source)}/${enc(sha)}`),

  stopSaleHotels: () => request<{ items: StopSaleHotel[]; stop_sale_writes: boolean }>("GET", "/stop-sale"),
  stopSaleGrid: (hotel: string, from: string, days: number) =>
    request<StopSaleGrid>("GET", withQuery(`/stop-sale/${enc(hotel)}`, { from, days })),
};
