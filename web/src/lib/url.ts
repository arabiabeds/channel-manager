import { useSearchParams } from "react-router-dom";

/**
 * Filters kept in the URL, so a filtered list can be linked to and survives a reload.
 * Changing a filter goes back to page 1; `page` itself is one of the parameters.
 */
export function useUrlFilters<K extends string>(keys: readonly K[]) {
  const [params, setParams] = useSearchParams();
  const values = Object.fromEntries(keys.map((k) => [k, params.get(k) ?? ""])) as Record<K, string>;
  const page = Math.max(1, Number(params.get("page")) || 1);

  function write(next: Partial<Record<K | "page", string>>) {
    const p = new URLSearchParams(params);
    for (const [k, v] of Object.entries(next) as [string, string | undefined][]) {
      if (v) p.set(k, v);
      else p.delete(k);
    }
    setParams(p, { replace: true });
  }

  return {
    values,
    page,
    active: keys.some((k) => values[k] !== ""),
    set: (k: K, v: string) => write({ [k]: v, page: "" } as Partial<Record<K | "page", string>>),
    /** Several filters at once (one URL change). */
    update: (next: Partial<Record<K, string>>) => write({ ...next, page: "" } as Partial<Record<K | "page", string>>),
    setPage: (n: number) => write({ page: n > 1 ? String(n) : "" } as Partial<Record<K | "page", string>>),
    clear: () => setParams(new URLSearchParams(), { replace: true }),
  };
}
