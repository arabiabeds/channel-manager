// Shapes of the admin API (internal/admin, internal/store/admin.go). Times are RFC3339; null = not set.

export interface Info {
  version: string;
  /** false = closures are recorded but not sent to Juniper. */
  stop_sale_writes: boolean;
  /** false = /hub/events is off: no availability or rates arrive. */
  hub_events: boolean;
}

export interface ListPage<T> {
  items: T[];
  has_more: boolean;
}

export interface Incident {
  id: number;
  kind: string;
  priority: "high" | "normal";
  hotel_id: number | null;
  hotel_name: string;
  booking_code: string;
  seq: number;
  detail: string;
  first_at: string;
  last_at: string;
  count: number;
  resolved_at: string | null;
}

export interface Overview extends Info {
  hotels_enabled: number;
  hotels_total: number;
  reservations_waiting: number;
  oldest_waiting_at: string | null;
  reservations_blocked: number;
  incidents_open: number;
  incidents_open_high: number;
  stop_sale_pending: number;
  events_pending: number;
  oldest_event_at: string | null;
  cursor_fetched_at: string | null;
  cursor_booking_code: string;
  high_incidents: Incident[];
}

export interface Hotel {
  id: number;
  name: string;
  source: string;
  source_hotel_ref: string;
  target_hotel_code: string;
  enabled: boolean;
  /** true = nights from today are held closed in Juniper because the relay was switched off. */
  sale_closed: boolean;
  credentials_present: boolean;
  created_at: string;
  waiting: number;
  blocked: number;
  open_incidents: number;
}

export interface CodeMap {
  target_code: string;
  source_ref: string;
}

export interface HotelDetail extends Hotel {
  source_settings: Record<string, unknown>;
  target_settings: Record<string, unknown>;
  rooms: CodeMap[];
  boards: CodeMap[];
  reservations: Reservation[];
  /** Open incidents only. */
  incidents: Incident[];
}

export type ResState = "sent" | "waiting" | "blocked" | "cancelled";
export const RES_STATES: ResState[] = ["blocked", "waiting", "sent", "cancelled"];

export interface Reservation {
  booking_code: string;
  seq: number;
  hotel_id: number;
  hotel_name: string;
  hotel_enabled: boolean;
  state: ResState;
  desired_status: "active" | "cancelled";
  /** "" = nothing applied at the source yet. */
  applied_status: "" | "active" | "cancelled";
  check_in: string;
  check_out: string;
  room_code: string;
  board_code: string;
  guest: string;
  desired_at: string;
  attempts: number;
  next_attempt_at: string;
  blocked_reason: string;
  source_ref: string;
  created_at: string;
}

export interface ReservationDetail extends Reservation {
  line_id: string;
  room_index: number;
  desired: Record<string, unknown>;
  applied?: Record<string, unknown> | null;
  blocked_desired_at?: string | null;
  room_mapped: boolean;
  board_mapped: boolean;
  incidents: Incident[];
}

export interface InboundEvent {
  source: string;
  source_event_id: string;
  sha256: string;
  hub_event_id: string;
  source_hotel_ref: string;
  hotel_id: number | null;
  hotel_name: string;
  data_type: string;
  event_time: string | null;
  received_at: string;
  applied_at: string | null;
  size: number;
  body?: string;
}

export interface EventPage extends ListPage<InboundEvent> {
  data_types: string[];
}

export interface StopSaleHotel {
  hotel_id: number;
  hotel_name: string;
  enabled: boolean;
  /** true = nights from today are held closed in Juniper because the relay was switched off. */
  sale_closed: boolean;
  closed_ahead: number;
  pending: number;
  failing: number;
  last_change: string | null;
}

export interface StopSaleDay {
  room_code: string;
  night: string;
  closed: boolean;
  /** null = nothing written to Juniper yet. */
  applied_closed: boolean | null;
  /** "relay off", "relay on", "availability 0", "availability", "manual", "source refused <locator>-<seq>"; anything else is shown raw. */
  reason: string;
  changed_at: string;
  attempts: number;
  next_attempt_at: string;
}

export interface StopSaleGrid {
  hotel_id: number;
  hotel_name: string;
  from: string;
  to: string;
  rooms: CodeMap[];
  days: StopSaleDay[];
  stop_sale_writes: boolean;
  /** true = this hotel's nights from today are held closed in Juniper because the relay was switched off. */
  sale_closed: boolean;
}
