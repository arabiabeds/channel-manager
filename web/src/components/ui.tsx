// Copied from Push Hub (integration-hub/web/src/components/ui.tsx); Time shows how long ago as well, When is new.
import {
  forwardRef, useId, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode, type SelectHTMLAttributes,
} from "react";
import { formatRelative, formatTime } from "../lib/format";
import { useT } from "../lib/i18n";

type BtnVariant = "primary" | "secondary" | "ghost" | "danger";

// Full class names (not built by template) so Tailwind keeps the component rules.
const VARIANT_CLASS: Record<BtnVariant, string> = { primary: "btn--primary", secondary: "", ghost: "btn--ghost", danger: "btn--danger" };

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: BtnVariant;
  size?: "md" | "sm";
  loading?: boolean;
}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button(
  { variant = "secondary", size = "md", loading = false, className = "", children, disabled, type = "button", ...rest },
  ref,
) {
  const cls = ["btn", VARIANT_CLASS[variant], size === "sm" ? "btn--sm" : "", className].filter(Boolean).join(" ");
  return (
    <button ref={ref} type={type} className={cls} disabled={disabled || loading} aria-busy={loading || undefined} {...rest}>
      {loading && <span className="spinner keep-motion" aria-hidden="true" />}
      {children}
    </button>
  );
});

interface FieldProps {
  label: ReactNode;
  help?: ReactNode;
  error?: string;
  children: (ids: { id: string; describedBy: string; invalid: boolean }) => ReactNode;
  className?: string;
}

/** A label above the control and one reserved line below it for help or the error. */
export function Field({ label, help, error, children, className = "" }: FieldProps) {
  const id = useId();
  const helpId = `${id}-help`;
  return (
    <div className={`field ${className}`}>
      <label className="field__label" htmlFor={id}>{label}</label>
      {children({ id, describedBy: helpId, invalid: Boolean(error) })}
      <p id={helpId} className={`field__help ${error ? "field__help--error" : ""}`} role={error ? "alert" : undefined}>
        {error || help}
      </p>
    </div>
  );
}

interface TextFieldProps extends Omit<InputHTMLAttributes<HTMLInputElement>, "children"> {
  label: ReactNode;
  help?: ReactNode;
  error?: string;
  mono?: boolean;
}

export function TextField({ label, help, error, mono, className, ...rest }: TextFieldProps) {
  return (
    <Field label={label} help={help} error={error} className={className}>
      {({ id, describedBy, invalid }) => (
        <input id={id} aria-describedby={describedBy} aria-invalid={invalid || undefined}
          className={`input ${mono ? "input--mono" : ""}`} {...rest} />
      )}
    </Field>
  );
}

interface SelectFieldProps extends Omit<SelectHTMLAttributes<HTMLSelectElement>, "children"> {
  label: ReactNode;
  help?: ReactNode;
  error?: string;
  children: ReactNode;
}

export function SelectField({ label, help, error, className, children, ...rest }: SelectFieldProps) {
  return (
    <Field label={label} help={help} error={error} className={className}>
      {({ id, describedBy, invalid }) => (
        <select id={id} aria-describedby={describedBy} aria-invalid={invalid || undefined} className="input" {...rest}>
          {children}
        </select>
      )}
    </Field>
  );
}

export function Switch({ label, hideLabel, ...rest }: InputHTMLAttributes<HTMLInputElement> & { label: string; hideLabel?: boolean }) {
  return (
    <label className="switch">
      <input type="checkbox" role="switch" aria-label={hideLabel ? label : undefined} {...rest} />
      <span className="switch__track" aria-hidden="true" />
      {!hideLabel && <span>{label}</span>}
    </label>
  );
}

export type ChipTone = "ok" | "bad" | "warn" | "cool" | "quiet" | "plain";

const CHIP_CLASS: Record<ChipTone, string> = {
  ok: "chip--ok", bad: "chip--bad", warn: "chip--warn", cool: "chip--cool", quiet: "chip--quiet", plain: "",
};

export function Chip({ tone = "plain", children, title }: { tone?: ChipTone; children: ReactNode; title?: string }) {
  return <span className={`chip ${CHIP_CLASS[tone]}`} title={title}>{children}</span>;
}

/** Clock time and, after it, how long ago (or how soon): "2026-12-17 10:31 (5 minutes ago)". */
export function Time({ iso, className = "" }: { iso: string | null | undefined; className?: string }) {
  useT();
  if (!iso) return <span className="text-muted">-</span>;
  return (
    <span className={className}>
      <time dateTime={iso} title={iso} className="measured text-ink-2">{formatTime(iso)}</time>
      <span className="text-muted"> ({formatRelative(iso)})</span>
    </span>
  );
}

/** A time in a table cell: how long ago on top, the clock time under it. */
export function When({ iso }: { iso: string | null | undefined }) {
  useT();
  if (!iso) return <span className="text-muted">-</span>;
  return (
    <time dateTime={iso} title={iso} className="when-cell">
      {formatRelative(iso)}
      <span className="when-cell__abs measured">{formatTime(iso)}</span>
    </time>
  );
}

export function Mono({ children, className = "", title }: { children: ReactNode; className?: string; title?: string }) {
  return <span className={`measured ${className}`} title={title}>{children}</span>;
}

export function Panel({ title, actions, children, className = "", bodyClass = "panel__body", headingLevel = 2 }: {
  title?: ReactNode; actions?: ReactNode; children: ReactNode; className?: string; bodyClass?: string; headingLevel?: 2 | 3;
}) {
  const H = headingLevel === 2 ? "h2" : "h3";
  return (
    <section className={`panel ${className}`}>
      {(title || actions) && (
        <div className="panel__head">
          {title && <H className="panel__title">{title}</H>}
          {actions && <div className="page-head__actions">{actions}</div>}
        </div>
      )}
      <div className={bodyClass}>{children}</div>
    </section>
  );
}

export function PageHeader({ title, description, actions }: { title: string; description?: ReactNode; actions?: ReactNode }) {
  return (
    <header className="page-head">
      <div className="min-w-0">
        <h1>{title}</h1>
        {description && <p className="page-head__desc">{description}</p>}
      </div>
      {actions && <div className="page-head__actions">{actions}</div>}
    </header>
  );
}

/** A description list row set: label in the body face, value beside it. */
export function Facts({ items }: { items: [ReactNode, ReactNode][] }) {
  return (
    <dl className="facts">
      {items.map(([k, v], i) => (
        <div key={i} className="contents">
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}
