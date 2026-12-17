// State words and their chips. A chip always carries a word; the colour only repeats it.
import type { ResState } from "../api/types";
import { Chip, type ChipTone } from "../components/ui";
import { useT, type Key } from "./i18n";

const RES_KEY: Record<ResState, Key> = {
  sent: "res.sent", waiting: "res.waiting", blocked: "res.blocked", cancelled: "res.cancelled",
};
const RES_TONE: Record<ResState, ChipTone> = { sent: "ok", waiting: "warn", blocked: "bad", cancelled: "quiet" };

export function resStateKey(state: ResState): Key {
  return RES_KEY[state];
}

export function ResStateChip({ state }: { state: ResState }) {
  const t = useT();
  return <Chip tone={RES_TONE[state] ?? "plain"}>{RES_KEY[state] ? t(RES_KEY[state]) : state}</Chip>;
}

export function HotelChip({ enabled }: { enabled: boolean }) {
  const t = useT();
  return enabled ? <Chip tone="ok">{t("hotel.on")}</Chip> : <Chip tone="quiet">{t("hotel.off")}</Chip>;
}

/** Nights from today are held closed in Juniper because the relay was switched off. */
export function SaleClosedChip() {
  const t = useT();
  return <Chip tone="bad" title={t("sale.closedTitle")}>{t("sale.closed")}</Chip>;
}

export function PriorityChip({ priority }: { priority: string }) {
  const t = useT();
  return priority === "high" ? <Chip tone="bad">{t("incident.high")}</Chip> : <Chip>{t("incident.normal")}</Chip>;
}

const KIND_KEY: Record<string, Key> = {
  relay_blocked: "kind.relay_blocked",
  hotel_disabled: "kind.hotel_disabled",
  relay_off_waiting: "kind.relay_off_waiting",
  booking_unreadable: "kind.booking_unreadable",
  stop_sale_failed: "kind.stop_sale_failed",
  event_unreadable: "kind.event_unreadable",
};

/** The incident kind in words, the code in the title. */
export function KindLabel({ kind }: { kind: string }) {
  const t = useT();
  return <span title={kind}>{KIND_KEY[kind] ? t(KIND_KEY[kind]) : kind}</span>;
}

export function AppliedChip({ appliedAt }: { appliedAt: string | null }) {
  const t = useT();
  return appliedAt ? <Chip tone="ok">{t("event.applied")}</Chip> : <Chip tone="warn">{t("event.pending")}</Chip>;
}
