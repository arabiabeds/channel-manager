// Loading, empty and error states (from Push Hub), and the pager every list uses.
import type { ReactNode } from "react";
import { ApiError } from "../api/client";
import { translate, useT } from "../lib/i18n";
import { Button } from "./ui";

export function errorMessage(err: unknown): string {
  if (err instanceof ApiError && err.code === "no_credentials") return translate("error.noCredentials");
  if (err instanceof ApiError && err.code === "nothing_to_retry") return translate("error.nothingToRetry");
  if (err instanceof ApiError && err.code === "not_open") return translate("error.notOpen");
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error) return err.message;
  return translate("states.unexpected");
}

export function ErrorState({ error, onRetry, title }: { error: unknown; onRetry?: () => void; title?: string }) {
  const t = useT();
  const notFound = error instanceof ApiError && error.status === 404;
  return (
    <div role="alert" className="note note--bad flex flex-wrap items-center justify-between gap-3">
      <div className="min-w-0">
        <p className="note__title">{notFound ? t("states.notFound") : title ?? t("states.loadFailed")}</p>
        <p>{notFound ? t("states.notFoundText") : errorMessage(error)}</p>
      </div>
      {onRetry && !notFound && <Button size="sm" onClick={onRetry}>{t("states.retry")}</Button>}
    </div>
  );
}

export function EmptyState({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <p className="empty__title">{title}</p>
      {children && <p className="empty__text">{children}</p>}
      {action && <div className="mt-2">{action}</div>}
    </div>
  );
}

/** Skeleton rows in the shape of the table that is coming. */
export function SkeletonRows({ cols, rows = 6 }: { cols: number; rows?: number }) {
  return (
    <tbody aria-hidden="true">
      {Array.from({ length: rows }, (_, r) => (
        <tr key={r}>
          {Array.from({ length: cols }, (_, c) => (
            <td key={c}><span className="skel" style={{ width: `${40 + ((r * 7 + c * 13) % 50)}%` }} /></td>
          ))}
        </tr>
      ))}
    </tbody>
  );
}

export function Loading({ label }: { label?: string }) {
  const t = useT();
  return (
    <div className="loading" role="status">
      <span className="spinner keep-motion" aria-hidden="true" />
      <span>{label ?? t("states.loading")}</span>
    </div>
  );
}

/** Previous and next under a server-paged list; hidden when everything fits on page 1. */
export function Pager({ page, hasMore, onPage }: { page: number; hasMore: boolean; onPage: (page: number) => void }) {
  const t = useT();
  if (page <= 1 && !hasMore) return null;
  return (
    <nav className="pager" aria-label={t("pager.label")}>
      <Button size="sm" disabled={page <= 1} onClick={() => onPage(page - 1)}>{t("pager.prev")}</Button>
      <span className="text-ink-2">{t("pager.page", { page })}</span>
      <Button size="sm" disabled={!hasMore} onClick={() => onPage(page + 1)}>{t("pager.next")}</Button>
    </nav>
  );
}
