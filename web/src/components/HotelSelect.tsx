import { useQuery } from "@tanstack/react-query";
import { api } from "../api/api";
import { useT } from "../lib/i18n";
import { SelectField } from "./ui";

/** Hotel filter: "All hotels" or one hotel; value is the hotel id as text. */
export function HotelSelect({ value, onChange, className }: { value: string; onChange: (id: string) => void; className?: string }) {
  const t = useT();
  const q = useQuery({ queryKey: ["hotels"], queryFn: api.hotels });
  return (
    <SelectField className={className} label={t("common.hotel")} name="hotel" value={value} onChange={(e) => onChange(e.target.value)}>
      <option value="">{t("common.allHotels")}</option>
      {(q.data?.items ?? []).map((h) => <option key={h.id} value={String(h.id)}>{h.name}</option>)}
    </SelectField>
  );
}
